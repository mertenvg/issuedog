// Package hubtest is an HTTP fake of the hub's worker endpoints, for tests
// of code that asks them through hub.Source.
package hubtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/hub"
)

// Config is what the fake serves: the worker token it takes, the App's ID
// and slug, the worker token's installation and repo, and how long each
// token it mints lives. A zero TokenExpiry means an hour, as GitHub's.
type Config struct {
	WorkerToken    string
	AppID          int64
	Slug           string
	InstallationID int64
	Repo           string // owner/name
	TokenExpiry    time.Duration
}

// Request is one request the fake had: its method, its path and the bearer
// token it carried, "" if none.
type Request struct {
	Method, Path, Bearer string
}

// Fake serves hub.TokenPath and hub.InfoPath as the hub does, with the
// answer types the hub's handler sends. A request without Config's worker
// token as Authorization: Bearer gets 401, as does every request once
// Revoke is called. Each token it mints is its own, "hub-token-1",
// "hub-token-2" and so on, expiring Config.TokenExpiry from the mint.
type Fake struct {
	cfg Config
	srv *httptest.Server

	mu       sync.Mutex
	requests []Request
	minted   int
	revoked  bool
}

// New starts a fake serving cfg, closed when the test ends.
func New(t testing.TB, cfg Config) *Fake {
	t.Helper()
	if cfg.TokenExpiry == 0 {
		cfg.TokenExpiry = time.Hour
	}
	f := &Fake{cfg: cfg}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+hub.TokenPath, f.token)
	mux.HandleFunc("GET "+hub.InfoPath, f.info)
	f.srv = httptest.NewServer(f.logged(mux))
	t.Cleanup(f.srv.Close)
	return f
}

// URL is the fake hub's URL, for hub.NewSource.
func (f *Fake) URL() string { return f.srv.URL }

// Transport carries requests to the fake, for hub.NewSource. It is the
// fake's own, not http.DefaultTransport, so that closing one fake's server
// can't break another test's requests when tests run in parallel.
func (f *Fake) Transport() http.RoundTripper { return f.srv.Client().Transport }

// Requests returns every request so far, in order.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// Revoke makes the fake answer 401 to every request from now on.
func (f *Fake) Revoke() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = true
}

// logged records each request, and answers 401 to one without the worker
// token or after Revoke before it reaches next.
func (f *Fake) logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			bearer = ""
		}
		f.mu.Lock()
		f.requests = append(f.requests, Request{Method: r.Method, Path: r.URL.Path, Bearer: bearer})
		refused := f.revoked || bearer == "" || bearer != f.cfg.WorkerToken
		f.mu.Unlock()
		if refused {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (f *Fake) token(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	f.minted++
	n := f.minted
	f.mu.Unlock()
	reply(w, hub.TokenReply{Token: fmt.Sprintf("hub-token-%d", n), ExpiresAt: time.Now().Add(f.cfg.TokenExpiry).UTC().Truncate(time.Second)})
}

func (f *Fake) info(w http.ResponseWriter, _ *http.Request) {
	reply(w, hub.InfoReply{AppID: f.cfg.AppID, AppSlug: f.cfg.Slug, InstallationID: f.cfg.InstallationID, Repo: f.cfg.Repo})
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
