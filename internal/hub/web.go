package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"
)

// The pages' paths that GitHub's OAuth goes through.
const (
	// LoginPath redirects to GitHub's authorize URL.
	LoginPath = "/login"
	// CallbackPath is where GitHub sends the user back, which the App's
	// settings name as its callback URL, below the hub's URL.
	CallbackPath = "/oauth/callback"
)

const (
	sessionCookie = "hub_session"
	stateCookie   = "hub_oauth_state"
	// sessionTTL is how long a sign-in lasts: as long as a GitHub App's
	// user token, which expires after eight hours.
	sessionTTL = 8 * time.Hour
	// stateTTL is how long a sign-in may take at GitHub.
	stateTTL = 10 * time.Minute
)

// Installations looks up the App's installation on a repo, with the App's
// JWT: 0 with no error when the App isn't installed there.
// *github.Client's RepositoryInstallation, on the key, is one.
type Installations interface {
	RepositoryInstallation(ctx context.Context, owner, repo string) (int64, error)
}

// WebConfig is what the hub's pages need beside the broker.
type WebConfig struct {
	// ClientID and ClientSecret are the App's OAuth client credentials.
	ClientID, ClientSecret string
	// URL is the hub's public base URL, such as https://hub.example.com.
	// The callback URL is URL with CallbackPath, and the session cookie is
	// Secure when URL is https.
	URL string
	// APIURL is the API root. Empty means https://api.github.com.
	APIURL string
	// OAuthURL is GitHub's web root, of its authorize and token endpoints.
	// Empty means https://github.com.
	OAuthURL string
	// Transport carries the requests to GitHub. Nil means
	// http.DefaultTransport.
	Transport http.RoundTripper
	// App looks up the App's installation on a repo being registered.
	App Installations
}

// Web serves the hub's pages: sign-in with GitHub through the App's OAuth,
// the signed-in user's worker tokens, the registration of a repo and the
// revoke of a token.
//
// A session is one cookie, sealed (session.go) under a key drawn when Web
// is made, so a restart signs everyone out. It holds the user's GitHub
// token, which the hub uses for the checks of the request it came with and
// keeps nowhere else. Each form carries the session's CSRF token, and a
// POST without it is refused with 403.
type Web struct {
	cfg      WebConfig
	broker   *Broker
	store    *Store
	sessions *sealer
	callback string // the callback URL
	secure   bool   // the cookies are Secure
	client   *http.Client
	now      func() time.Time
}

//go:embed pages/*.html
var pageFiles embed.FS

var pages = template.Must(template.New("").Funcs(template.FuncMap{
	"when": func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05 UTC") },
}).ParseFS(pageFiles, "pages/*.html"))

// NewWeb returns the pages for cfg on broker and the store it is built on.
// It makes no requests.
func NewWeb(cfg WebConfig, broker *Broker) (*Web, error) {
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, errors.New("web: the App's OAuth client ID and secret are both needed")
	}
	if cfg.App == nil {
		return nil, errors.New("web: an installation lookup is needed")
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("web: the hub's URL %q is not an http or https URL", cfg.URL)
	}
	if cfg.OAuthURL == "" {
		cfg.OAuthURL = "https://github.com"
	}
	cfg.OAuthURL = strings.TrimRight(cfg.OAuthURL, "/")
	sessions, err := newSealer()
	if err != nil {
		return nil, fmt.Errorf("web: %w", err)
	}
	transport := cfg.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &Web{
		cfg:      cfg,
		broker:   broker,
		store:    broker.store,
		sessions: sessions,
		callback: strings.TrimRight(cfg.URL, "/") + CallbackPath,
		secure:   u.Scheme == "https",
		// It follows no redirect: a user token or the client secret goes
		// on every request.
		client: &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		now:    time.Now,
	}, nil
}

// Handler serves the pages:
//
//   - GET / shows a sign-in link, or the user's worker tokens by repo;
//   - GET LoginPath and GET CallbackPath sign in;
//   - POST /repos registers a repo and shows its worker token once;
//   - POST /tokens/{id}/revoke revokes one of the user's worker tokens;
//   - POST /logout signs out.
func (wb *Web) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", wb.home)
	mux.HandleFunc("GET "+LoginPath, wb.login)
	mux.HandleFunc("GET "+CallbackPath, wb.oauthCallback)
	mux.HandleFunc("POST /repos", wb.form(wb.register))
	mux.HandleFunc("POST /tokens/{id}/revoke", wb.form(wb.revoke))
	mux.HandleFunc("POST /logout", wb.form(wb.logout))
	return mux
}

// homePage is the home page's data: Login is empty for one signed out.
type homePage struct {
	Login, CSRF string
	Repos       []repoTokens
	Error       string // why a registration was refused
	Repo        string // the repo the refused registration named
}

// repoTokens is a repo's worker tokens, oldest first.
type repoTokens struct {
	Repo   string
	Tokens []WorkerToken
}

func (wb *Web) home(w http.ResponseWriter, r *http.Request) {
	s, ok := wb.session(r)
	if !ok {
		render(w, http.StatusOK, "home", homePage{})
		return
	}
	wb.renderHome(w, r, s, http.StatusOK, "", "")
}

// renderHome renders the home page for a signed-in user, with a refused
// registration's reason when refused isn't empty.
func (wb *Web) renderHome(w http.ResponseWriter, r *http.Request, s session, status int, refused, repo string) {
	tokens, err := wb.store.WorkerTokens(r.Context(), s.UserID)
	if err != nil {
		wb.fail(w, err)
		return
	}
	page := homePage{Login: s.Login, CSRF: s.CSRF, Error: refused, Repo: repo}
	for _, t := range tokens {
		if n := len(page.Repos); n == 0 || page.Repos[n-1].Repo != t.Registration.Repo {
			page.Repos = append(page.Repos, repoTokens{Repo: t.Registration.Repo})
		}
		last := &page.Repos[len(page.Repos)-1]
		last.Tokens = append(last.Tokens, t)
	}
	render(w, status, "home", page)
}

// login sends the user to GitHub's authorize URL with a random state, which
// a short-lived cookie keeps for the callback to compare.
func (wb *Web) login(w http.ResponseWriter, r *http.Request) {
	state, err := random()
	if err != nil {
		wb.fail(w, err)
		return
	}
	http.SetCookie(w, wb.cookie(stateCookie, state, CallbackPath, stateTTL))
	q := url.Values{"client_id": {wb.cfg.ClientID}, "redirect_uri": {wb.callback}, "state": {state}}
	http.Redirect(w, r, wb.cfg.OAuthURL+"/login/oauth/authorize?"+q.Encode(), http.StatusFound)
}

// oauthCallback compares the state GitHub sent the user back with to the
// state cookie's, exchanges the code for a user token, reads the user and
// starts their session.
func (wb *Web) oauthCallback(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(stateCookie)
	state := r.URL.Query().Get("state")
	if err != nil || c.Value == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(state)) != 1 {
		renderError(w, http.StatusBadRequest, "The sign-in's state doesn't match. Sign in again.")
		return
	}
	http.SetCookie(w, wb.cookie(stateCookie, "", CallbackPath, -1))
	code := r.URL.Query().Get("code")
	if code == "" {
		renderError(w, http.StatusBadRequest, "GitHub sent no code back. Sign in again.")
		return
	}
	ctx := r.Context()
	token, err := wb.exchange(ctx, code)
	if err != nil {
		logr.Warnf("hub: sign-in: %v", err)
		renderError(w, http.StatusBadGateway, "GitHub refused the sign-in. Sign in again.")
		return
	}
	gh, err := wb.userClient(token)
	if err != nil {
		wb.fail(w, err)
		return
	}
	u, _, err := gh.Users.Get(ctx, "")
	if err != nil || u.GetLogin() == "" {
		logr.Warnf("hub: sign-in: read the user: %v", err)
		renderError(w, http.StatusBadGateway, "GitHub didn't say who you are. Sign in again.")
		return
	}
	userID, err := wb.store.PutUser(ctx, u.GetLogin())
	if err != nil {
		wb.fail(w, err)
		return
	}
	csrf, err := random()
	if err != nil {
		wb.fail(w, err)
		return
	}
	sealed, err := wb.sessions.seal(session{Login: u.GetLogin(), UserID: userID, Token: token, CSRF: csrf, Expires: wb.now().Add(sessionTTL)})
	if err != nil {
		wb.fail(w, err)
		return
	}
	http.SetCookie(w, wb.cookie(sessionCookie, sealed, "/", sessionTTL))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// exchange exchanges an OAuth code for a user token at GitHub's token
// endpoint, which answers a refusal as a 200 with an error.
func (wb *Web) exchange(ctx context.Context, code string) (string, error) {
	form := url.Values{"client_id": {wb.cfg.ClientID}, "client_secret": {wb.cfg.ClientSecret}, "code": {code}, "redirect_uri": {wb.callback}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, wb.cfg.OAuthURL+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("exchange the code: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := wb.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("exchange the code: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("exchange the code: GitHub answered %s", resp.Status)
	}
	var reply struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&reply); err != nil {
		return "", fmt.Errorf("exchange the code: %w", err)
	}
	if reply.Error != "" {
		return "", fmt.Errorf("exchange the code: %s: %s", reply.Error, reply.Description)
	}
	if reply.AccessToken == "" {
		return "", errors.New("exchange the code: no token in the answer")
	}
	return reply.AccessToken, nil
}

// userClient is a client of the API acting with a user's token.
func (wb *Web) userClient(token string) (*gogithub.Client, error) {
	opts := []gogithub.ClientOptionsFunc{gogithub.WithHTTPClient(wb.client), gogithub.WithAuthToken(token)}
	if root := apiRoot(wb.cfg.APIURL); root != "" {
		opts = append(opts, gogithub.WithURLs(&root, &root))
	}
	c, err := gogithub.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("a user's github client: %w", err)
	}
	return c, nil
}

// repoName is a repo's name in owner/name form, as GitHub allows them.
var repoName = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?/[A-Za-z0-9._-]+$`)

// register registers the repo the form names for the signed-in user, when
// they have admin on it, which GET /repos/{owner}/{repo} with their token
// tells, and the App is installed on it, and shows the worker token issued
// for it once. The admin check comes first, so a user learns nothing of the
// App's installations on repos they can't administer.
func (wb *Web) register(w http.ResponseWriter, r *http.Request, s session) {
	ctx := r.Context()
	repo := strings.TrimSpace(r.PostFormValue("repo"))
	if !repoName.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
		wb.renderHome(w, r, s, http.StatusBadRequest, fmt.Sprintf("%q is not a repo in owner/name form.", repo), repo)
		return
	}
	owner, name, _ := strings.Cut(repo, "/")
	user, err := wb.userClient(s.Token)
	if err != nil {
		wb.fail(w, err)
		return
	}
	gh, resp, err := user.Repositories.Get(ctx, owner, name)
	switch {
	case resp != nil && resp.StatusCode == http.StatusUnauthorized:
		http.SetCookie(w, wb.cookie(sessionCookie, "", "/", -1))
		renderError(w, http.StatusUnauthorized, "GitHub no longer takes your sign-in. Sign in again.")
		return
	case resp != nil && resp.StatusCode == http.StatusNotFound:
		wb.renderHome(w, r, s, http.StatusForbidden, fmt.Sprintf("You have no admin on %s: GitHub shows you no such repo.", repo), repo)
		return
	case err != nil:
		logr.Warnf("hub: register %s: read the repo as %s: %v", repo, s.Login, err)
		renderError(w, http.StatusBadGateway, fmt.Sprintf("GitHub didn't answer for %s. Try again.", repo))
		return
	case !gh.GetPermissions().GetAdmin():
		wb.renderHome(w, r, s, http.StatusForbidden, fmt.Sprintf("You have no admin on %s.", repo), repo)
		return
	}
	if full := gh.GetFullName(); full != "" {
		repo = full // as GitHub writes it
		owner, name, _ = strings.Cut(repo, "/")
	}
	installationID, err := wb.cfg.App.RepositoryInstallation(ctx, owner, name)
	if err != nil {
		logr.Warnf("hub: register %s: look the installation up: %v", repo, err)
		renderError(w, http.StatusBadGateway, fmt.Sprintf("GitHub didn't say whether the App is installed on %s. Try again.", repo))
		return
	}
	if installationID == 0 {
		wb.renderHome(w, r, s, http.StatusUnprocessableEntity, fmt.Sprintf("The App isn't installed on %s. Install it there, then register the repo.", repo), repo)
		return
	}
	regID, err := wb.store.PutRegistration(ctx, repo, installationID)
	if err != nil {
		wb.fail(w, err)
		return
	}
	token, err := wb.store.IssueWorkerToken(ctx, regID, s.UserID)
	if err != nil {
		wb.fail(w, err)
		return
	}
	render(w, http.StatusOK, "token", struct{ Repo, Token string }{repo, token})
}

// revoke revokes one of the signed-in user's worker tokens, and the
// installation token the broker last handed out for it.
func (wb *Web) revoke(w http.ResponseWriter, r *http.Request, s session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		renderError(w, http.StatusNotFound, "You have no such worker token.")
		return
	}
	err = wb.broker.RevokeIssued(r.Context(), id, s.UserID)
	switch {
	case errors.Is(err, ErrNotFound):
		renderError(w, http.StatusNotFound, "You have no such worker token.")
		return
	case err != nil:
		logr.Warnf("hub: revoke worker token %d: %v", id, err)
		renderError(w, http.StatusBadGateway, "The worker token is revoked, but GitHub didn't revoke the installation token last handed out for it. Revoke it again to try again.")
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (wb *Web) logout(w http.ResponseWriter, r *http.Request, _ session) {
	http.SetCookie(w, wb.cookie(sessionCookie, "", "/", -1))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// form wraps a POST's handler: it serves only a signed-in user whose form
// carries their session's CSRF token, and refuses any other with 403.
func (wb *Web) form(next func(http.ResponseWriter, *http.Request, session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		s, ok := wb.session(r)
		if !ok {
			renderError(w, http.StatusForbidden, "You are not signed in.")
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.PostFormValue("csrf")), []byte(s.CSRF)) != 1 {
			renderError(w, http.StatusForbidden, "The form is stale or not the hub's. Reload the page and try again.")
			return
		}
		next(w, r, s)
	}
}

// session is the request's session, if its cookie holds one this hub
// sealed that hasn't ended.
func (wb *Web) session(r *http.Request) (session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return session{}, false
	}
	s, err := wb.sessions.open(c.Value, wb.now())
	return s, err == nil
}

// cookie is an HttpOnly, SameSite=Lax cookie on path, Secure when the
// hub's URL is https, that lasts ttl, or is cleared for a negative ttl.
func (wb *Web) cookie(name, value, path string, ttl time.Duration) *http.Cookie {
	c := &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: true, Secure: wb.secure, SameSite: http.SameSiteLaxMode}
	if ttl < 0 {
		c.MaxAge = -1
	} else {
		c.MaxAge = int(ttl / time.Second)
	}
	return c
}

// fail answers 500 for a failure of the hub's own, with no detail, and
// logs it.
func (wb *Web) fail(w http.ResponseWriter, err error) {
	logr.Errorf("hub: %v", err)
	renderError(w, http.StatusInternalServerError, "Something went wrong on the hub. Try again.")
}

// random is 32 random bytes in base64url, for a state or a CSRF token.
func random() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func renderError(w http.ResponseWriter, status int, message string) {
	render(w, status, "error", struct{ Message string }{message})
}

// render renders a page, which no cache keeps and no frame shows.
func render(w http.ResponseWriter, status int, name string, data any) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	var b bytes.Buffer
	if err := pages.ExecuteTemplate(&b, name, data); err != nil {
		logr.Errorf("hub: render %s: %v", name, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(status)
	_, _ = b.WriteTo(w)
}
