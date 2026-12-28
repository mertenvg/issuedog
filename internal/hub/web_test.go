package hub

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/is"
)

// newWeb returns the pages on the fixture's broker, for a hub at hubURL,
// with the fake as GitHub's API and web roots.
func (h *fixture) newWeb(t *testing.T, hubURL string) *Web {
	t.Helper()
	web, err := NewWeb(WebConfig{
		ClientID: githubtest.OAuthClientID, ClientSecret: githubtest.OAuthClientSecret,
		URL: hubURL, APIURL: h.fake.URL(), OAuthURL: h.fake.URL(), Transport: h.fake.Transport(),
		App: h.fake.Client(t),
	}, h.broker)
	is.NoErr(t, err)
	return web
}

// browser sends requests to a handler as a browser would to the hub at
// base, keeping cookies in a jar, and follows no redirect.
type browser struct {
	t    *testing.T
	h    http.Handler
	base *url.URL
	jar  *cookiejar.Jar
}

func newBrowser(t *testing.T, h http.Handler, base string) *browser {
	t.Helper()
	u, err := url.Parse(base)
	is.NoErr(t, err)
	jar, err := cookiejar.New(nil)
	is.NoErr(t, err)
	return &browser{t: t, h: h, base: u, jar: jar}
}

// page is an answer: its status, its body, HTML-unescaped, and the
// response itself, for its headers and cookies.
type page struct {
	status int
	body   string
	resp   *http.Response
}

// do sends a request for target, below the base, with form as its body
// when it isn't nil.
func (b *browser) do(method, target string, form url.Values) page {
	b.t.Helper()
	ref, err := url.Parse(target)
	is.NoErr(b.t, err)
	u := b.base.ResolveReference(ref)
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r := httptest.NewRequest(method, u.String(), body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range b.jar.Cookies(u) {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	resp := w.Result()
	b.jar.SetCookies(u, resp.Cookies())
	raw, err := io.ReadAll(resp.Body)
	is.NoErr(b.t, err)
	return page{status: resp.StatusCode, body: html.UnescapeString(string(raw)), resp: resp}
}

func (b *browser) get(target string) page { b.t.Helper(); return b.do(http.MethodGet, target, nil) }

func (b *browser) post(target string, form url.Values) page {
	b.t.Helper()
	return b.do(http.MethodPost, target, form)
}

// login follows GET /login and returns the state it sent to GitHub.
func (b *browser) login() string {
	b.t.Helper()
	p := b.get(LoginPath)
	is.Equal(b.t, http.StatusFound, p.status)
	loc, err := url.Parse(p.resp.Header.Get("Location"))
	is.NoErr(b.t, err)
	return loc.Query().Get("state")
}

// signIn signs login in through the fake's OAuth and returns their CSRF
// token, from the home page's forms.
func (b *browser) signIn(f *githubtest.Fake, login string) string {
	b.t.Helper()
	state := b.login()
	p := b.get(CallbackPath + "?" + url.Values{"code": {f.OAuthCode(login)}, "state": {state}}.Encode())
	is.Equal(b.t, http.StatusSeeOther, p.status, p.body)
	is.Equal(b.t, "/", p.resp.Header.Get("Location"))
	return b.csrf()
}

var csrfField = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// csrf is the CSRF token in the home page's forms.
func (b *browser) csrf() string {
	b.t.Helper()
	p := b.get("/")
	m := csrfField.FindStringSubmatch(p.body)
	if m == nil {
		b.t.Fatalf("no CSRF field on the home page:\n%s", p.body)
	}
	return m[1]
}

// register posts the registration form for repo.
func (b *browser) register(csrf, repo string) page {
	b.t.Helper()
	return b.post("/repos", url.Values{"csrf": {csrf}, "repo": {repo}})
}

var shownToken = regexp.MustCompile(`<code class="token">([^<]+)</code>`)

// tokenOn is the worker token a page shows.
func tokenOn(t *testing.T, p page) string {
	t.Helper()
	m := shownToken.FindStringSubmatch(p.body)
	if m == nil {
		t.Fatalf("no worker token on the page:\n%s", p.body)
	}
	return m[1]
}

var revokeAction = regexp.MustCompile(`action="(/tokens/\d+/revoke)"`)

// cookieNamed is the cookie a response set by name.
func cookieNamed(t *testing.T, resp *http.Response, name string) *http.Cookie {
	t.Helper()
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no %s cookie set", name)
	return nil
}

// exchanges counts the fake's token endpoint's requests.
func exchanges(f *githubtest.Fake) int {
	n := 0
	for _, r := range f.Requests() {
		if r.Path == "/login/oauth/access_token" {
			n++
		}
	}
	return n
}

func TestLoginRedirectsToGitHub(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	b := newBrowser(t, h.newWeb(t, "http://hub.test").Handler(), "http://hub.test")

	p := b.get(LoginPath)
	is.Equal(t, http.StatusFound, p.status)
	loc, err := url.Parse(p.resp.Header.Get("Location"))
	is.NoErr(t, err)
	is.Equal(t, h.fake.URL()+"/login/oauth/authorize", loc.Scheme+"://"+loc.Host+loc.Path)
	is.Equal(t, githubtest.OAuthClientID, loc.Query().Get("client_id"))
	is.Equal(t, "http://hub.test/oauth/callback", loc.Query().Get("redirect_uri"))
	state := loc.Query().Get("state")
	is.True(t, len(state) >= 32, "a random state")
	c := cookieNamed(t, p.resp, stateCookie)
	is.Equal(t, state, c.Value)
	is.True(t, c.HttpOnly, "the state cookie is HttpOnly")
	is.Equal(t, http.SameSiteLaxMode, c.SameSite)
	is.True(t, b.login() != state, "each sign-in draws its own state")
}

func TestCallbackRefusesAWrongOrMissingState(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	web := h.newWeb(t, "http://hub.test")

	fresh := newBrowser(t, web.Handler(), "http://hub.test")
	p := fresh.get(CallbackPath + "?code=" + h.fake.OAuthCode("octocat") + "&state=anything")
	is.Equal(t, http.StatusBadRequest, p.status, "no state cookie")

	b := newBrowser(t, web.Handler(), "http://hub.test")
	state := b.login()
	for _, q := range []url.Values{
		{"code": {h.fake.OAuthCode("octocat")}, "state": {state + "x"}},
		{"code": {h.fake.OAuthCode("octocat")}, "state": {""}},
		{"code": {h.fake.OAuthCode("octocat")}},
	} {
		p := b.get(CallbackPath + "?" + q.Encode())
		is.Equal(t, http.StatusBadRequest, p.status, q.Encode())
		is.Contains(t, p.body, "state")
		is.Len(t, 0, p.resp.Cookies(), "no session")
	}
	is.Equal(t, 0, exchanges(h.fake), "no code was exchanged")
	is.Contains(t, b.get("/").body, "Sign in with GitHub")
}

func TestCallbackStartsASession(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	b := newBrowser(t, h.newWeb(t, "http://hub.test").Handler(), "http://hub.test")

	state := b.login()
	p := b.get(CallbackPath + "?" + url.Values{"code": {h.fake.OAuthCode("octocat")}, "state": {state}}.Encode())
	is.Equal(t, http.StatusSeeOther, p.status, p.body)
	c := cookieNamed(t, p.resp, sessionCookie)
	is.True(t, c.HttpOnly, "HttpOnly")
	is.Equal(t, http.SameSiteLaxMode, c.SameSite)
	is.False(t, c.Secure, "not Secure for an http hub")
	is.Equal(t, -1, cookieNamed(t, p.resp, stateCookie).MaxAge, "the state cookie is cleared")
	is.Equal(t, 1, exchanges(h.fake))

	var userToken string
	for _, r := range h.fake.Requests() {
		if r.Path == "/user" {
			is.Equal(t, http.StatusOK, r.Status)
			userToken = strings.TrimPrefix(r.Authorization, "Bearer ")
		}
	}
	is.True(t, userToken != "", "GET /user with the user's token")
	is.NotContains(t, c.Value, userToken, "the cookie is sealed")

	home := b.get("/")
	is.Equal(t, http.StatusOK, home.status)
	is.Contains(t, home.body, "Signed in as octocat")
	is.NotContains(t, home.body, userToken)
	is.Equal(t, "no-store", home.resp.Header.Get("Cache-Control"))

	// The code is spent: the callback again is refused at GitHub.
	again := b.get(CallbackPath + "?" + url.Values{"code": {"never-issued"}, "state": {b.login()}}.Encode())
	is.Equal(t, http.StatusBadGateway, again.status)
}

func TestSessionCookieIsSecureOnAnHTTPSHub(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	b := newBrowser(t, h.newWeb(t, "https://hub.test").Handler(), "https://hub.test")

	state := b.login()
	p := b.get(CallbackPath + "?" + url.Values{"code": {h.fake.OAuthCode("octocat")}, "state": {state}}.Encode())
	is.Equal(t, http.StatusSeeOther, p.status, p.body)
	c := cookieNamed(t, p.resp, sessionCookie)
	is.True(t, c.Secure, "Secure")
	is.True(t, c.HttpOnly, "HttpOnly")
	is.Equal(t, http.SameSiteLaxMode, c.SameSite)
	is.Contains(t, b.get("/").body, "Signed in as octocat")
}

func TestARestartSignsEveryoneOut(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	b := newBrowser(t, h.newWeb(t, "http://hub.test").Handler(), "http://hub.test")
	b.signIn(h.fake, "octocat")

	b.h = h.newWeb(t, "http://hub.test").Handler()
	is.Contains(t, b.get("/").body, "Sign in with GitHub")
}

// installationLookups counts the fake's repo installation lookups.
func installationLookups(f *githubtest.Fake) int {
	n := 0
	for _, r := range f.Requests() {
		if strings.HasSuffix(r.Path, "/installation") {
			n++
		}
	}
	return n
}

// tokensOf lists the worker tokens login issued.
func tokensOf(t *testing.T, s *Store, login string) []WorkerToken {
	t.Helper()
	id, err := s.PutUser(context.Background(), login)
	is.NoErr(t, err)
	tokens, err := s.WorkerTokens(context.Background(), id)
	is.NoErr(t, err)
	return tokens
}

func TestRegisterRefusesAUserWithoutAdmin(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	h.fake.SetPermission("octocat", "write")
	b := newBrowser(t, h.newWeb(t, "http://hub.test").Handler(), "http://hub.test")
	csrf := b.signIn(h.fake, "octocat")

	p := b.register(csrf, "acme/widgets")
	is.Equal(t, http.StatusForbidden, p.status)
	is.Contains(t, p.body, "You have no admin on acme/widgets.")
	is.False(t, shownToken.MatchString(p.body), "no token shown")

	p = b.register(csrf, "acme/elsewhere")
	is.Equal(t, http.StatusForbidden, p.status, "a repo GitHub shows the user none of")
	is.Contains(t, p.body, "You have no admin on acme/elsewhere")

	is.Equal(t, 0, installationLookups(h.fake), "the installation isn't looked up for a user without admin")
	is.Len(t, 0, tokensOf(t, h.store, "octocat"), "no token issued")
}

func TestRegisterRefusesARepoTheAppIsNotInstalledOn(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	h.fake.SetPermission("octocat", "admin")
	b := newBrowser(t, h.newWeb(t, "http://hub.test").Handler(), "http://hub.test")
	csrf := b.signIn(h.fake, "octocat")
	h.fake.AnswerOnce(func(r githubtest.Request) bool { return r.Path == "/installation" }, http.StatusNotFound)

	p := b.register(csrf, "acme/widgets")
	is.Equal(t, http.StatusUnprocessableEntity, p.status)
	is.Contains(t, p.body, "The App isn't installed on acme/widgets.")
	is.False(t, shownToken.MatchString(p.body), "no token shown")
	is.Len(t, 0, tokensOf(t, h.store, "octocat"), "no token issued")
	for _, r := range h.fake.Requests() {
		if r.Path == "/installation" {
			is.True(t, strings.HasPrefix(r.Authorization, "Bearer ey"), "the lookup goes with the App's JWT")
		}
	}
}

func TestRegisterRefusesAMalformedRepo(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	b := newBrowser(t, h.newWeb(t, "http://hub.test").Handler(), "http://hub.test")
	csrf := b.signIn(h.fake, "octocat")
	before := len(h.fake.Requests())

	for _, repo := range []string{"", "acme", "acme/widgets/x", "../x", "acme/..", "-acme/widgets", "acme/wid gets"} {
		p := b.register(csrf, repo)
		is.Equal(t, http.StatusBadRequest, p.status, repo)
		is.Contains(t, p.body, "owner/name")
	}
	is.Len(t, before, h.fake.Requests(), "nothing asked of GitHub")
}

func TestRegisterShowsTheTokenOnceAndListsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newFixture(t)
	h.fake.SetPermission("octocat", "admin")
	h.fake.SetPermission("hubot", "admin")
	web := h.newWeb(t, "http://hub.test")
	b := newBrowser(t, web.Handler(), "http://hub.test")
	csrf := b.signIn(h.fake, "octocat")

	p := b.register(csrf, " ACME/Widgets ")
	is.Equal(t, http.StatusOK, p.status, p.body)
	is.Contains(t, p.body, "acme/widgets is registered", "under the name GitHub gives it")
	first := tokenOn(t, p)
	w, err := h.store.LookupWorkerToken(ctx, first)
	is.NoErr(t, err)
	is.Equal(t, Registration{ID: w.Registration.ID, Repo: "acme/widgets", InstallationID: 1}, w.Registration)
	is.Equal(t, "octocat", w.Issuer)
	is.Equal(t, "no-store", p.resp.Header.Get("Cache-Control"))

	second := tokenOn(t, b.register(csrf, "acme/widgets"))
	is.True(t, first != second, "each registration issues its own token")

	other := newBrowser(t, web.Handler(), "http://hub.test")
	theirs := tokenOn(t, other.register(other.signIn(h.fake, "hubot"), "acme/widgets"))

	home := b.get("/")
	is.Equal(t, http.StatusOK, home.status)
	is.Contains(t, home.body, "acme/widgets")
	for _, token := range []string{first, second, theirs, hash(first), hash(second)} {
		is.NotContains(t, home.body, token, "no plaintext or hash listed")
	}
	tokens := tokensOf(t, h.store, "octocat")
	is.Len(t, 2, tokens)
	for _, tk := range tokens {
		is.Contains(t, home.body, tk.IssuedAt.UTC().Format("2006-01-02 15:04:05 UTC"))
	}
	is.Len(t, 2, revokeAction.FindAllString(home.body, -1), "a revoke button for each of the user's own tokens")
	is.Equal(t, "/tokens/1/revoke", revokeAction.FindStringSubmatch(home.body)[1], "the oldest first")
}

func TestRevokeThroughThePage(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	h.fake.SetPermission("octocat", "admin")
	h.fake.SetPermission("hubot", "admin")
	web := h.newWeb(t, "http://hub.test")
	b := newBrowser(t, web.Handler(), "http://hub.test")
	csrf := b.signIn(h.fake, "octocat")
	worker := tokenOn(t, b.register(csrf, "acme/widgets"))
	last := mintVia(t, h.broker, worker)
	infoVia(t, h.broker, worker)

	other := newBrowser(t, web.Handler(), "http://hub.test")
	otherCSRF := other.signIn(h.fake, "hubot")
	theirs := tokenOn(t, other.register(otherCSRF, "acme/widgets"))

	action := revokeAction.FindStringSubmatch(b.get("/").body)[1]
	p := other.post(action, url.Values{"csrf": {otherCSRF}})
	is.Equal(t, http.StatusNotFound, p.status, "another user's token")
	mintVia(t, h.broker, worker)

	p = b.post(action, url.Values{"csrf": {csrf}})
	is.Equal(t, http.StatusSeeOther, p.status, p.body)
	is.Equal(t, "/", p.resp.Header.Get("Location"))

	for _, c := range []struct{ method, target string }{{http.MethodPost, TokenPath}, {http.MethodGet, InfoPath}} {
		status, _ := do(t, h.broker, c.method, c.target, worker)
		is.Equal(t, http.StatusUnauthorized, status, c.target)
	}
	is.Equal(t, []githubtest.Request{{
		Method: http.MethodDelete, Path: "/installation/token", Status: http.StatusNoContent, Authorization: "token fake-token-2",
	}}, deletes(h.fake), "the last installation token handed out is revoked")
	is.True(t, last.Token != "fake-token-2")
	home := b.get("/")
	is.Contains(t, home.body, "revoked")
	is.Len(t, 0, revokeAction.FindAllString(home.body, -1), "no button for a revoked token")

	mintVia(t, h.broker, theirs)
	is.Equal(t, http.StatusNotFound, b.post("/tokens/999/revoke", url.Values{"csrf": {csrf}}).status)
	is.Equal(t, http.StatusNotFound, b.post("/tokens/x/revoke", url.Values{"csrf": {csrf}}).status)
}

func TestAPostWithoutTheCSRFTokenIsRefused(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	h.fake.SetPermission("octocat", "admin")
	web := h.newWeb(t, "http://hub.test")
	b := newBrowser(t, web.Handler(), "http://hub.test")
	csrf := b.signIn(h.fake, "octocat")
	worker := tokenOn(t, b.register(csrf, "acme/widgets"))
	action := revokeAction.FindStringSubmatch(b.get("/").body)[1]

	other := newBrowser(t, web.Handler(), "http://hub.test")
	otherCSRF := other.signIn(h.fake, "octocat")
	is.True(t, otherCSRF != csrf, "each session has its own CSRF token")

	for _, form := range []url.Values{{}, {"csrf": {""}}, {"csrf": {"forged"}}, {"csrf": {otherCSRF}}} {
		for _, target := range []string{"/repos", action, "/logout"} {
			f := url.Values{"repo": {"acme/widgets"}}
			for k, v := range form {
				f[k] = v
			}
			p := b.post(target, f)
			is.Equal(t, http.StatusForbidden, p.status, target+" with "+form.Encode())
		}
	}
	is.Len(t, 1, tokensOf(t, h.store, "octocat"), "no token issued")
	w, err := h.store.LookupWorkerToken(context.Background(), worker)
	is.NoErr(t, err)
	is.False(t, w.Revoked(), "the token is live")
	is.Contains(t, b.get("/").body, "Signed in as octocat", "still signed in")

	signedOut := newBrowser(t, web.Handler(), "http://hub.test")
	is.Equal(t, http.StatusForbidden, signedOut.post("/repos", url.Values{"csrf": {csrf}, "repo": {"acme/widgets"}}).status, "signed out")
}

func TestLogout(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	b := newBrowser(t, h.newWeb(t, "http://hub.test").Handler(), "http://hub.test")
	csrf := b.signIn(h.fake, "octocat")

	p := b.post("/logout", url.Values{"csrf": {csrf}})
	is.Equal(t, http.StatusSeeOther, p.status)
	is.Equal(t, -1, cookieNamed(t, p.resp, sessionCookie).MaxAge)
	is.Contains(t, b.get("/").body, "Sign in with GitHub")
}

func TestNewWebRefusesAnIncompleteConfig(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	good := WebConfig{ClientID: "id", ClientSecret: "secret", URL: "https://hub.test", App: h.fake.Client(t)}
	for _, c := range []struct {
		change func(*WebConfig)
		want   string
	}{
		{func(c *WebConfig) { c.ClientID = "" }, "client ID"},
		{func(c *WebConfig) { c.ClientSecret = "" }, "secret"},
		{func(c *WebConfig) { c.URL = "" }, "URL"},
		{func(c *WebConfig) { c.URL = "hub.test" }, "URL"},
		{func(c *WebConfig) { c.URL = "ftp://hub.test" }, "URL"},
		{func(c *WebConfig) { c.App = nil }, "installation"},
	} {
		cfg := good
		c.change(&cfg)
		_, err := NewWeb(cfg, h.broker)
		is.Err(t, err, c.want)
	}
	_, err := NewWeb(good, h.broker)
	is.NoErr(t, err)
}
