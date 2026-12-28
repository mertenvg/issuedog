package githubtest

import (
	"fmt"
	"net/http"
	"strings"

	gogithub "github.com/google/go-github/v92/github"
)

// The App's OAuth client credentials, which the fake's token endpoint
// takes, as GitHub takes the ones the App's settings give.
const (
	OAuthClientID     = "fake-client-id"
	OAuthClientSecret = "fake-client-secret"
)

// oauthState is what the fake knows of users signing in through the App's
// OAuth (oauth.go): the codes it issued and the user tokens it exchanged
// them for, each by its login, and each login's user ID.
type oauthState struct {
	codes   map[string]string // the code to the login it was issued for
	tokens  map[string]string // the user token to its login
	userIDs map[string]int64  // the login, in lower case, to its ID
	issued  int               // codes and tokens issued, for their names
}

// handleOAuth registers the OAuth token endpoint, GET /user and the repo
// itself, which a signed-in user reads for their permissions and the daemon
// for its default branch.
func (f *Fake) handleOAuth() {
	f.mux.HandleFunc("POST /login/oauth/access_token", f.exchangeCode)
	f.mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		f.serve(w, r, false, func(c *call) (int, any) {
			login, ok := f.userToken(c.r)
			if !ok {
				return http.StatusUnauthorized, message("Bad credentials")
			}
			u := user(login)
			u.ID = new(f.userID(login))
			return http.StatusOK, u
		})
	})
	f.mux.HandleFunc("GET /repos/{owner}/{name}", f.getRepo)
}

// OAuthCode issues an OAuth code for login, as GitHub gives one when login
// authorizes the App, for the token endpoint to exchange, once, for a user
// token of login's.
func (f *Fake) OAuthCode(login string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.oauth.codes == nil {
		f.oauth.codes, f.oauth.tokens, f.oauth.userIDs = map[string]string{}, map[string]string{}, map[string]int64{}
	}
	f.oauth.issued++
	code := fmt.Sprintf("fake-code-%d", f.oauth.issued)
	f.oauth.codes[code] = login
	return code
}

// exchangeCode serves POST /login/oauth/access_token, which takes the
// App's client ID and secret and a code, as form fields, and answers a
// user token for the code's login in JSON. As on GitHub, a refusal is a
// 200 whose error names it: incorrect_client_credentials for a wrong ID or
// secret, and bad_verification_code for a code the fake never issued or
// has exchanged already.
func (f *Fake) exchangeCode(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		send(w, http.StatusBadRequest, message(err.Error()))
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.PostForm.Get("client_id") != OAuthClientID || r.PostForm.Get("client_secret") != OAuthClientSecret {
		send(w, http.StatusOK, map[string]string{"error": "incorrect_client_credentials", "error_description": "The client_id and/or client_secret passed are incorrect."})
		return
	}
	code := r.PostForm.Get("code")
	login, ok := f.oauth.codes[code]
	if !ok {
		send(w, http.StatusOK, map[string]string{"error": "bad_verification_code", "error_description": "The code passed is incorrect or expired."})
		return
	}
	delete(f.oauth.codes, code)
	f.oauth.issued++
	token := fmt.Sprintf("fake-user-token-%d", f.oauth.issued)
	f.oauth.tokens[token] = login
	send(w, http.StatusOK, map[string]string{"access_token": token, "token_type": "bearer", "scope": ""})
}

// userToken is the login whose user token r carries as Authorization, in
// the "token" or the "Bearer" form, if the fake issued it. f is locked.
func (f *Fake) userToken(r *http.Request) (string, bool) {
	auth := r.Header.Get("Authorization")
	token, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok {
		token, ok = strings.CutPrefix(auth, "token ")
	}
	if !ok {
		return "", false
	}
	login, ok := f.oauth.tokens[token]
	return login, ok
}

// userID is login's user ID, the same for it, in any case, each time. f is
// locked.
func (f *Fake) userID(login string) int64 {
	key := strings.ToLower(login)
	id, ok := f.oauth.userIDs[key]
	if !ok {
		id = int64(100 + len(f.oauth.userIDs))
		f.oauth.userIDs[key] = id
	}
	return id
}

// getRepo serves GET /repos/{owner}/{repo}: the fake's own repo, named in
// any case, with main as its default branch, and a 404 for any other.
// Asked with a user token the fake issued, it carries that user's
// permissions, from the role SetPermission gave them: admin for the admin
// role alone, and none for a user with no role. Asked with another token,
// it carries none.
func (f *Fake) getRepo(w http.ResponseWriter, r *http.Request) {
	f.serve(w, r, false, func(c *call) (int, any) {
		if !strings.EqualFold(r.PathValue("owner")+"/"+r.PathValue("name"), f.repo) {
			return http.StatusNotFound, message("Not Found")
		}
		owner, name, _ := strings.Cut(f.repo, "/")
		repo := gogithub.Repository{Name: &name, FullName: &f.repo, Owner: user(owner), DefaultBranch: new("main")}
		if login, ok := f.userToken(c.r); ok {
			role := f.perms[strings.ToLower(login)]
			at := func(roles ...string) *bool {
				for _, r := range roles {
					if role == r {
						return new(true)
					}
				}
				return new(false)
			}
			repo.Permissions = &gogithub.RepositoryPermissions{
				Admin:    at("admin"),
				Maintain: at("admin", "maintain"),
				Push:     at("admin", "maintain", "write"),
				Triage:   at("admin", "maintain", "write", "triage"),
				Pull:     at("admin", "maintain", "write", "triage", "read"),
			}
		}
		return http.StatusOK, repo
	})
}
