package hub_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/hub"
	"github.com/mertenvg/issuedog/internal/hub/hubtest"
	"github.com/mertenvg/issuedog/internal/is"
)

// hubConfig is what the fake hub serves in these tests: an App other than
// githubtest's own, so a client that asked GitHub for it would show.
var hubConfig = hubtest.Config{WorkerToken: "worker-token", AppID: 77, Slug: "issuedog-hub", InstallationID: 42, Repo: "acme/widgets"}

func newSource(f *hubtest.Fake) *hub.Source {
	return hub.NewSource(f.URL(), hubConfig.WorkerToken, f.Transport())
}

// bearers returns the bearer token of each request the fake hub had.
func bearers(f *hubtest.Fake) []string {
	var out []string
	for _, r := range f.Requests() {
		out = append(out, r.Bearer)
	}
	return out
}

// A GitHub client on the source carries the hub's installation token, and
// asks the hub for a new one before the one it has expires.
func TestAClientOnTheSourceRenewsBeforeExpiry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := hubConfig
	cfg.TokenExpiry = 30 * time.Second // within the client's minute of renewal
	h := hubtest.New(t, cfg)
	gh := githubtest.New(t, "acme/widgets", "issuedog")
	n := gh.AddIssue("owner", "Title", "body")

	c, err := github.NewFromSource(ctx, newSource(h), github.Config{BaseURL: gh.URL(), Transport: gh.Transport()})
	is.NoErr(t, err)
	is.Equal(t, int64(77), c.AppID())
	slug, err := c.AppSlug(ctx)
	is.NoErr(t, err)
	is.Equal(t, "issuedog-hub", slug)
	for range 2 {
		_, _, err := c.Issues.Get(ctx, "acme", "widgets", n)
		is.NoErr(t, err)
	}

	var auths []string
	for _, r := range gh.Requests() {
		auths = append(auths, r.Authorization)
	}
	is.Equal(t, []string{"token hub-token-1", "token hub-token-2"}, auths, "the hub's tokens on GitHub's requests")
	is.Equal(t, []hubtest.Request{
		{Method: http.MethodGet, Path: hub.InfoPath, Bearer: "worker-token"},
		{Method: http.MethodPost, Path: hub.TokenPath, Bearer: "worker-token"},
		{Method: http.MethodPost, Path: hub.TokenPath, Bearer: "worker-token"},
	}, h.Requests())
}

// The source asks the hub nothing until a token or the App is asked for,
// and every request carries the worker token as a bearer token.
func TestSourceAsksNothingUntilAsked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := hubtest.New(t, hubConfig)
	src := newSource(h)
	is.Len(t, 0, h.Requests(), "NewSource asked nothing")

	tok, err := src.Token(ctx)
	is.NoErr(t, err)
	is.Equal(t, "hub-token-1", tok.Value)
	is.True(t, time.Until(tok.ExpiresAt) > 59*time.Minute, "the fake's expiry, not", tok.ExpiresAt)
	is.Equal(t, []hubtest.Request{{Method: http.MethodPost, Path: hub.TokenPath, Bearer: "worker-token"}}, h.Requests())

	tok, err = src.Token(ctx)
	is.NoErr(t, err)
	is.Equal(t, "hub-token-2", tok.Value, "the source keeps no token")
	_, err = src.App(ctx)
	is.NoErr(t, err)
	is.Equal(t, []string{"worker-token", "worker-token", "worker-token"}, bearers(h))
}

// The App, the installation and the repo are the hub's, read once however
// often and however many ask together.
func TestSourceReadsInfoOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := hubtest.New(t, hubConfig)
	src := newSource(h)

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			app, err := src.App(ctx)
			is.NoErr(t, err)
			is.Equal(t, github.AppInfo{ID: 77, Slug: "issuedog-hub"}, app)
			id, err := src.InstallationID(ctx)
			is.NoErr(t, err)
			is.Equal(t, int64(42), id)
			repo, err := src.Repo(ctx)
			is.NoErr(t, err)
			is.Equal(t, "acme/widgets", repo)
		})
	}
	wg.Wait()
	is.Equal(t, []hubtest.Request{{Method: http.MethodGet, Path: hub.InfoPath, Bearer: "worker-token"}}, h.Requests())
}

// A 401 from either endpoint is ErrUnauthorized, with the hub's status and
// body, whether the worker token was revoked or never known.
func TestSourceUnauthorized(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := hubtest.New(t, hubConfig)
	revoked := newSource(h)
	_, err := revoked.Token(ctx)
	is.NoErr(t, err)
	h.Revoke()
	unknown := hub.NewSource(h.URL(), "never-issued", h.Transport())

	for _, src := range []*hub.Source{revoked, unknown} {
		_, err := src.Token(ctx)
		is.ErrIs(t, err, hub.ErrUnauthorized)
		is.Err(t, err, hub.TokenPath, "401 Unauthorized", `"Unauthorized"`)
		_, err = src.App(ctx)
		is.ErrIs(t, err, hub.ErrUnauthorized)
		is.Err(t, err, hub.InfoPath, "401 Unauthorized", `"Unauthorized"`)
		_, err = src.Repo(ctx)
		is.ErrIs(t, err, hub.ErrUnauthorized, "a refused read isn't kept")
	}
}

// flaky is a hub whose first fails answers are status and body, and whose
// later ones are the info endpoint's for hubConfig. It counts the requests.
func flaky(t *testing.T, fails int32, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) <= fails {
			http.Error(w, body, status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(hub.InfoReply{AppID: hubConfig.AppID, AppSlug: hubConfig.Slug, InstallationID: hubConfig.InstallationID, Repo: hubConfig.Repo})
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// Any other failing status names the status and the hub's body, and is no
// ErrUnauthorized. A failed info read is tried again on the next ask, and a
// good one is kept.
func TestSourceFailingStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, n := flaky(t, 2, http.StatusInternalServerError, "the hub broke")
	src := hub.NewSource(srv.URL, "worker-token", srv.Client().Transport)

	_, err := src.Token(ctx)
	is.Err(t, err, hub.TokenPath, "500 Internal Server Error", "the hub broke")
	is.False(t, errors.Is(err, hub.ErrUnauthorized), "a 500 is no ErrUnauthorized")
	_, err = src.InstallationID(ctx)
	is.Err(t, err, hub.InfoPath, "500 Internal Server Error", "the hub broke")
	is.False(t, errors.Is(err, hub.ErrUnauthorized), "a 500 is no ErrUnauthorized")

	for range 2 {
		id, err := src.InstallationID(ctx)
		is.NoErr(t, err)
		is.Equal(t, int64(42), id)
	}
	is.Equal(t, int32(3), n.Load(), "the failed read was tried again, and the good one kept")
}

// An answer that doesn't decode is an error naming the endpoint.
func TestSourceUndecodableAnswer(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>not the hub</html>"))
	}))
	t.Cleanup(srv.Close)
	src := hub.NewSource(srv.URL+"/", "worker-token", srv.Client().Transport)

	_, err := src.Token(context.Background())
	is.Err(t, err, hub.TokenPath, "decode")
	_, err = src.App(context.Background())
	is.Err(t, err, hub.InfoPath, "decode")
}
