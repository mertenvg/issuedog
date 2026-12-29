package githubtest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	gogithub "github.com/google/go-github/v92/github"
)

// exchange posts a code to the fake's token endpoint with the client ID and
// secret, and returns its JSON answer.
func exchange(t *testing.T, f *Fake, clientID, secret, code string) map[string]string {
	t.Helper()
	form := url.Values{"client_id": {clientID}, "client_secret": {secret}, "code": {code}}
	req, err := http.NewRequest(http.MethodPost, f.URL()+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Transport: f.Transport()}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the token endpoint answered %d", resp.StatusCode)
	}
	var out map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// userClient is a go-github client of the fake acting with token, or with
// none for "".
func userClient(t *testing.T, f *Fake, token string) *gogithub.Client {
	t.Helper()
	root := f.URL() + "/"
	opts := []gogithub.ClientOptionsFunc{gogithub.WithTransport(f.Transport()), gogithub.WithURLs(&root, &root)}
	if token != "" {
		opts = append(opts, gogithub.WithAuthToken(token))
	}
	c, err := gogithub.NewClient(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A code exchanges once, with the App's client ID and secret, for a user
// token that GET /user answers the code's login for.
func TestOAuthCodeExchange(t *testing.T) {
	f := New(t, "o/r", "issuedog")
	code := f.OAuthCode("Octocat")

	if got := exchange(t, f, OAuthClientID, "wrong", code); got["error"] != "incorrect_client_credentials" || got["access_token"] != "" {
		t.Errorf("with a wrong secret: %v, want incorrect_client_credentials", got)
	}
	got := exchange(t, f, OAuthClientID, OAuthClientSecret, code)
	token := got["access_token"]
	if token == "" || got["token_type"] != "bearer" {
		t.Fatalf("the exchange = %v, want a bearer token", got)
	}
	if again := exchange(t, f, OAuthClientID, OAuthClientSecret, code); again["error"] != "bad_verification_code" {
		t.Errorf("the code again: %v, want bad_verification_code", again)
	}
	if never := exchange(t, f, OAuthClientID, OAuthClientSecret, "never-issued"); never["error"] != "bad_verification_code" {
		t.Errorf("a code never issued: %v, want bad_verification_code", never)
	}

	ctx := context.Background()
	u, _, err := userClient(t, f, token).Users.Get(ctx, "")
	if err != nil || u.GetLogin() != "Octocat" || u.GetID() == 0 {
		t.Fatalf("GET /user = %v, %v; want Octocat with an ID", u, err)
	}
	other, _, err := userClient(t, f, exchange(t, f, OAuthClientID, OAuthClientSecret, f.OAuthCode("hubot"))["access_token"]).Users.Get(ctx, "")
	if err != nil || other.GetLogin() != "hubot" || other.GetID() == u.GetID() {
		t.Errorf("GET /user for another login = %v, %v; want hubot with an ID of its own", other, err)
	}
	same, _, err := userClient(t, f, exchange(t, f, OAuthClientID, OAuthClientSecret, f.OAuthCode("octocat"))["access_token"]).Users.Get(ctx, "")
	if err != nil || same.GetID() != u.GetID() {
		t.Errorf("GET /user for the login in another case = %v, %v; want ID %d", same, err, u.GetID())
	}
	for _, token := range []string{"", "never-issued"} {
		if _, resp, err := userClient(t, f, token).Users.Get(ctx, ""); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET /user with token %q = %v, %v; want a 401", token, resp, err)
		}
	}
}
