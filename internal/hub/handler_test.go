package hub

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/is"
)

var testKey = sync.OnceValues(func() ([]byte, error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}), nil
})

// fixture is a store on a temp file, a fake of GitHub and a broker on both.
type fixture struct {
	dir    string // the store's directory
	store  *Store
	fake   *githubtest.Fake
	broker *Broker
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	h := &fixture{dir: dir, store: open(t, filepath.Join(dir, "hub.db")), fake: githubtest.New(t, "acme/widgets", "issuedog")}
	h.broker = h.newBroker(t)
	return h
}

// newBroker returns another broker on the hub's store and fake, as the hub
// would start after a restart.
func (h *fixture) newBroker(t *testing.T) *Broker {
	t.Helper()
	key, err := testKey()
	is.NoErr(t, err)
	b, err := NewBroker(Config{AppID: githubtest.AppID, Key: key, BaseURL: h.fake.URL(), Transport: h.fake.Transport()}, h.store)
	is.NoErr(t, err)
	return b
}

// issue registers repo on an installation and returns a worker token for it.
func (h *fixture) issue(t *testing.T, repo string, installationID int64) string {
	t.Helper()
	userID, regID := register(t, h.store, "octocat", repo, installationID)
	token, err := h.store.IssueWorkerToken(context.Background(), regID, userID)
	is.NoErr(t, err)
	return token
}

// do sends a request to a broker's handler, with workerToken as a bearer
// token unless it is empty, and returns the status and the body.
func do(t *testing.T, b *Broker, method, target, workerToken string) (int, string) {
	t.Helper()
	r := httptest.NewRequest(method, target, nil)
	if workerToken != "" {
		r.Header.Set("Authorization", "Bearer "+workerToken)
	}
	w := httptest.NewRecorder()
	b.Handler().ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	is.NoErr(t, json.Unmarshal([]byte(body), &v), body)
	return v
}

func mintVia(t *testing.T, b *Broker, workerToken string) TokenReply {
	t.Helper()
	status, body := do(t, b, http.MethodPost, TokenPath, workerToken)
	is.Equal(t, http.StatusOK, status, body)
	return decode[TokenReply](t, body)
}

func infoVia(t *testing.T, b *Broker, workerToken string) InfoReply {
	t.Helper()
	status, body := do(t, b, http.MethodGet, InfoPath, workerToken)
	is.Equal(t, http.StatusOK, status, body)
	return decode[InfoReply](t, body)
}

// deletes returns the DELETE /installation/token requests the fake had.
func deletes(f *githubtest.Fake) []githubtest.Request {
	var out []githubtest.Request
	for _, r := range f.Requests() {
		if r.Method == http.MethodDelete && r.Path == "/installation/token" {
			out = append(out, r)
		}
	}
	return out
}

func TestTokenEndpointMintsForTheRepoAlone(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	worker := h.issue(t, "acme/widgets", 42)

	status, body := do(t, h.broker, http.MethodPost, TokenPath, worker)
	is.Equal(t, http.StatusOK, status, body)
	got := decode[TokenReply](t, body)
	is.Equal(t, "fake-token-1", got.Token)
	is.True(t, got.ExpiresAt.After(time.Now()), "expires_at is ahead")
	expires, err := time.Parse(time.RFC3339, decode[map[string]string](t, body)["expires_at"])
	is.NoErr(t, err, "expires_at in RFC 3339")
	is.True(t, expires.Equal(got.ExpiresAt), "expires_at to the second")
	is.Equal(t, []githubtest.Mint{{InstallationID: 42, Repositories: []string{"widgets"}, Token: "fake-token-1"}}, h.fake.Mints())

	for _, r := range h.fake.Requests() {
		if strings.HasSuffix(r.Path, "/access_tokens") {
			is.True(t, strings.HasPrefix(r.Authorization, "Bearer "), "the mint goes with the App's JWT")
		}
	}
}

func TestInfoEndpoint(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	worker := h.issue(t, "acme/widgets", 42)

	is.Equal(t, InfoReply{AppID: githubtest.AppID, AppSlug: "issuedog", InstallationID: 42, Repo: "acme/widgets"}, infoVia(t, h.broker, worker))
	status, body := do(t, h.broker, http.MethodGet, InfoPath, worker)
	is.Equal(t, http.StatusOK, status, body)
	is.Equal(t, map[string]any{"app_id": float64(githubtest.AppID), "app_slug": "issuedog", "installation_id": float64(42), "repo": "acme/widgets"},
		decode[map[string]any](t, body), "the App's ID from the broker's config beside the slug")
	var apps int
	for _, r := range h.fake.Requests() {
		if r.Method == http.MethodGet && r.Path == "/app" {
			apps++
			is.True(t, strings.HasPrefix(r.Authorization, "Bearer "), "GET /app goes with the App's JWT")
		}
	}
	is.Equal(t, 1, apps, "the slug is read once and kept")
	is.Len(t, 0, h.fake.Mints(), "info mints nothing")
}

// appGets returns the GET /app requests the fake had.
func appGets(f *githubtest.Fake) []githubtest.Request {
	var out []githubtest.Request
	for _, r := range f.Requests() {
		if r.Method == http.MethodGet && r.Path == "/app" {
			out = append(out, r)
		}
	}
	return out
}

func isAppGet(r githubtest.Request) bool { return r.Method == http.MethodGet && r.Path == "/app" }

func TestASlowSlugReadHoldsNoMintUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newFixture(t)
	worker := h.issue(t, "acme/widgets", 42)

	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	h.fake.BeforeRequest(isAppGet, func() {
		close(started)
		<-release
	})

	type result struct {
		info Info
		err  error
	}
	infos := make(chan result, 2)
	go func() {
		i, err := h.broker.Info(ctx, worker)
		infos <- result{i, err}
	}()
	<-started
	go func() {
		i, err := h.broker.Info(ctx, worker)
		infos <- result{i, err}
	}()

	minted := make(chan error, 1)
	go func() {
		_, err := h.broker.Mint(ctx, worker)
		minted <- err
	}()
	select {
	case err := <-minted:
		is.NoErr(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the mint waited on GET /app")
	}
	is.Len(t, 1, h.fake.Mints())

	unblock()
	for range 2 {
		r := <-infos
		is.NoErr(t, r.err)
		is.Equal(t, Info{AppID: githubtest.AppID, AppSlug: "issuedog", InstallationID: 42, Repo: "acme/widgets"}, r.info)
	}
	is.Len(t, 1, appGets(h.fake), "two Info calls together read the slug once")
}

func TestAFailedSlugReadIsTriedAgain(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	worker := h.issue(t, "acme/widgets", 42)
	h.fake.AnswerOnce(isAppGet, http.StatusInternalServerError)

	status, _ := do(t, h.broker, http.MethodGet, InfoPath, worker)
	is.Equal(t, http.StatusInternalServerError, status)
	is.Equal(t, InfoReply{AppID: githubtest.AppID, AppSlug: "issuedog", InstallationID: 42, Repo: "acme/widgets"}, infoVia(t, h.broker, worker))
	infoVia(t, h.broker, worker)

	gets := appGets(h.fake)
	is.Len(t, 2, gets, "the failed read was not kept, and the good one was")
	is.Equal(t, http.StatusInternalServerError, gets[0].Status)
	is.Equal(t, http.StatusOK, gets[1].Status)
}

// jwt is the shape of a JSON Web Token: three base64url parts, the first a
// JSON header.
var jwt = regexp.MustCompile(`eyJ[A-Za-z0-9_-]*\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)

func TestNoResponseCarriesTheKeyOrAJWT(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	worker := h.issue(t, "acme/widgets", 42)
	revoked := h.issue(t, "acme/gadgets", 43)
	is.NoErr(t, h.broker.Revoke(context.Background(), revoked))

	var bodies []string
	for _, c := range []struct{ method, target, token string }{
		{http.MethodPost, TokenPath, worker},
		{http.MethodGet, InfoPath, worker},
		{http.MethodPost, TokenPath, revoked},
		{http.MethodGet, InfoPath, revoked},
		{http.MethodPost, TokenPath, ""},
		{http.MethodGet, InfoPath, "never-issued"},
	} {
		_, body := do(t, h.broker, c.method, c.target, c.token)
		bodies = append(bodies, body)
	}
	var jwts []string
	for _, r := range h.fake.Requests() {
		if s, ok := strings.CutPrefix(r.Authorization, "Bearer "); ok {
			jwts = append(jwts, s)
		}
	}
	is.True(t, len(jwts) >= 2, "the fake saw the App's JWT on GET /app and the mint")
	for _, body := range bodies {
		is.NotContains(t, body, "-----BEGIN")
		is.False(t, jwt.MatchString(body), "a JWT in "+body)
		for _, s := range jwts {
			is.NotContains(t, body, s)
		}
	}
}

func TestRevokeRevokesTheLastTokenHandedOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newFixture(t)
	worker := h.issue(t, "acme/widgets", 42)
	other := h.issue(t, "acme/gadgets", 43)
	mintVia(t, h.broker, worker)
	last := mintVia(t, h.broker, worker)
	mintVia(t, h.broker, other)
	is.Equal(t, "fake-token-2", last.Token)

	is.NoErr(t, h.broker.Revoke(ctx, worker))

	is.Equal(t, []githubtest.Request{{
		Method: http.MethodDelete, Path: "/installation/token", Status: http.StatusNoContent, Authorization: "token " + last.Token,
	}}, deletes(h.fake))
	for _, c := range []struct{ method, target string }{{http.MethodPost, TokenPath}, {http.MethodGet, InfoPath}} {
		status, body := do(t, h.broker, c.method, c.target, worker)
		is.Equal(t, http.StatusUnauthorized, status, c.target)
		is.NotContains(t, body, "revoked", "a 401 says nothing of why")
	}
	is.Len(t, 3, h.fake.Mints(), "no mint after the revoke")
	infoVia(t, h.broker, other)

	is.NoErr(t, h.broker.Revoke(ctx, worker), "revoking again")
	is.Len(t, 1, deletes(h.fake), "the token was revoked once")
	is.ErrIs(t, h.broker.Revoke(ctx, "never-issued"), ErrNotFound)
}

func TestRevokeAfterRestartSendsNoDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newFixture(t)
	worker := h.issue(t, "acme/widgets", 42)
	mintVia(t, h.broker, worker)

	restarted := h.newBroker(t)
	is.NoErr(t, restarted.Revoke(ctx, worker))

	w, err := h.store.LookupWorkerToken(ctx, worker)
	is.NoErr(t, err)
	is.True(t, w.Revoked(), "the store has it revoked")
	is.Len(t, 0, deletes(h.fake), "no DELETE without a last token")
	for _, b := range []*Broker{restarted, h.broker} {
		status, _ := do(t, b, http.MethodPost, TokenPath, worker)
		is.Equal(t, http.StatusUnauthorized, status)
		status, _ = do(t, b, http.MethodGet, InfoPath, worker)
		is.Equal(t, http.StatusUnauthorized, status)
	}
}

func TestAWorkerTokenGetsItsOwnRepoAlone(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	widgets := h.issue(t, "acme/widgets", 42)
	gadgets := h.issue(t, "other/gadgets", 77)

	// A repo named in the query or the body is no part of the request.
	r := httptest.NewRequest(http.MethodPost, TokenPath+"?repo=other/gadgets", strings.NewReader(`{"repo":"other/gadgets"}`))
	r.Header.Set("Authorization", "Bearer "+widgets)
	w := httptest.NewRecorder()
	h.broker.Handler().ServeHTTP(w, r)
	is.Equal(t, http.StatusOK, w.Code)
	mintVia(t, h.broker, gadgets)

	is.Equal(t, []githubtest.Mint{
		{InstallationID: 42, Repositories: []string{"widgets"}, Token: "fake-token-1"},
		{InstallationID: 77, Repositories: []string{"gadgets"}, Token: "fake-token-2"},
	}, h.fake.Mints())
	is.Equal(t, InfoReply{AppID: githubtest.AppID, AppSlug: "issuedog", InstallationID: 42, Repo: "acme/widgets"}, infoVia(t, h.broker, widgets))
	is.Equal(t, InfoReply{AppID: githubtest.AppID, AppSlug: "issuedog", InstallationID: 77, Repo: "other/gadgets"}, infoVia(t, h.broker, gadgets))
	status, _ := do(t, h.broker, http.MethodGet, InfoPath+"?repo=other/gadgets", widgets)
	is.Equal(t, http.StatusOK, status)
}

func TestRefusesAMissingOrUnknownWorkerToken(t *testing.T) {
	t.Parallel()
	h := newFixture(t)
	h.issue(t, "acme/widgets", 42)

	for _, auth := range []string{"", "Bearer ", "Bearer never-issued", "Basic b2N0b2NhdDp4", "token never-issued"} {
		for _, c := range []struct{ method, target string }{{http.MethodPost, TokenPath}, {http.MethodGet, InfoPath}} {
			r := httptest.NewRequest(c.method, c.target, nil)
			if auth != "" {
				r.Header.Set("Authorization", auth)
			}
			w := httptest.NewRecorder()
			h.broker.Handler().ServeHTTP(w, r)
			is.Equal(t, http.StatusUnauthorized, w.Code, c.target+" with "+auth)
			is.Equal(t, "Bearer", w.Header().Get("WWW-Authenticate"))
		}
	}
	is.Len(t, 0, h.fake.Requests(), "nothing reached GitHub")
}
