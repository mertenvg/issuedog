package github_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// fakeSource is a TokenSource without the App's key, as the hub's will be.
// It counts the calls to it and hands out "src-1", "src-2" and so on, the
// nth expiring ttls[n-1] from now, or the last of ttls after them.
type fakeSource struct {
	app github.AppInfo

	mu           sync.Mutex
	ttls         []time.Duration
	tokens, apps int
	failToken    error
}

func (s *fakeSource) Token(context.Context) (github.InstallationToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failToken != nil {
		return github.InstallationToken{}, s.failToken
	}
	s.tokens++
	ttl := s.ttls[min(s.tokens, len(s.ttls))-1]
	return github.InstallationToken{Value: fmt.Sprintf("src-%d", s.tokens), ExpiresAt: time.Now().Add(ttl)}, nil
}

func (s *fakeSource) App(context.Context) (github.AppInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apps++
	return s.app, nil
}

func (s *fakeSource) calls() (tokens, apps int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tokens, s.apps
}

// sourceApp is a fakeSource's App, another than the fake's own (AppID), so
// a client that asked GET /app would show it.
var sourceApp = github.AppInfo{ID: 77, Slug: "issuedog-hub"}

// sourceClient is a client of f built on src.
func sourceClient(t *testing.T, f *githubtest.Fake, src github.TokenSource) *github.Client {
	t.Helper()
	c, err := github.NewFromSource(context.Background(), src, github.Config{BaseURL: f.URL(), Transport: f.Transport()})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A client on a token source sends the source's token on every request,
// reads, conditional reads and writes alike, and asks the source for it
// once while it's far from its expiry. Token gives git the same one.
func TestSourceTokenOnEveryRequest(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	n := f.AddIssue("owner", "Title", "body")
	src := &fakeSource{app: sourceApp, ttls: []time.Duration{time.Hour}}
	ctx, c := context.Background(), sourceClient(t, f, src)
	if tokens, _ := src.calls(); tokens != 0 || len(f.Requests()) != 0 {
		t.Fatalf("NewFromSource asked for %d tokens and made %d requests, want none", tokens, len(f.Requests()))
	}
	for range 2 {
		if _, _, err := c.Issues.Get(ctx, "o", "r", n); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := c.Issues.AddLabelsToIssue(ctx, "o", "r", n, []string{"x"}); err != nil {
		t.Fatal(err)
	}
	reqs := f.Requests()
	if len(reqs) != 3 || !reqs[1].Conditional {
		t.Fatalf("requests = %+v, want a read, a conditional read and a write", reqs)
	}
	for _, r := range reqs {
		if r.Authorization != "token src-1" {
			t.Errorf("%s %s carried Authorization %q, want the source's token", r.Method, r.Path, r.Authorization)
		}
	}
	if tok, err := c.Token(ctx); tok != "src-1" || err != nil {
		t.Errorf("Token = %q, %v; want the kept src-1", tok, err)
	}
	if tokens, _ := src.calls(); tokens != 1 {
		t.Errorf("the source was asked for %d tokens, want 1", tokens)
	}
}

// A token within a minute of its expiry is replaced before the next
// request, as ghinstallation replaces its own; the next, an hour from it,
// is kept.
func TestSourceTokenRefreshedNearExpiry(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	n := f.AddIssue("owner", "Title", "body")
	src := &fakeSource{app: sourceApp, ttls: []time.Duration{30 * time.Second, time.Hour}}
	ctx, c := context.Background(), sourceClient(t, f, src)
	for range 3 {
		if _, _, err := c.Issues.Get(ctx, "o", "r", n); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, r := range f.Requests() {
		got = append(got, r.Authorization)
	}
	if want := []string{"token src-1", "token src-2", "token src-2"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("Authorization headers = %q, want %q", got, want)
	}
	if tokens, _ := src.calls(); tokens != 2 {
		t.Errorf("the source was asked for %d tokens, want 2", tokens)
	}
}

// A source that gives no token fails the request, which isn't sent.
func TestSourceTokenFailure(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	refused := errors.New("revoked on purpose")
	src := &fakeSource{app: sourceApp, failToken: refused}
	ctx, c := context.Background(), sourceClient(t, f, src)
	if _, _, err := c.Issues.Get(ctx, "o", "r", 1); !errors.Is(err, refused) || !strings.Contains(err.Error(), "github installation token") {
		t.Errorf("a read without a token: %v, want the source's error, annotated", err)
	}
	if tok, err := c.Token(ctx); !errors.Is(err, refused) {
		t.Errorf("Token = %q, %v; want the source's error", tok, err)
	}
	if reqs := f.Requests(); len(reqs) != 0 {
		t.Errorf("the fake got %+v, want nothing", reqs)
	}
}

// Without the key, the calls only the App itself may make are refused with
// an error saying the key is needed, and send nothing.
func TestSourceAppOnlyCallsRefused(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	ctx, c := context.Background(), sourceClient(t, f, &fakeSource{app: sourceApp, ttls: []time.Duration{time.Hour}})
	errs := map[string]error{}
	_, errs["RepositoryInstallation"] = c.RepositoryInstallation(ctx, "o", "r")
	_, errs["ForInstallation"] = c.ForInstallation(2)
	_, errs["Installations"] = c.Installations(ctx)
	for call, err := range errs {
		if !errors.Is(err, github.ErrAppKeyNeeded) || !strings.Contains(err.Error(), "the App's key is needed") {
			t.Errorf("%s: %v, want an error saying the App's key is needed", call, err)
		}
	}
	if reqs := f.Requests(); len(reqs) != 0 {
		t.Errorf("the fake got %+v, want nothing", reqs)
	}
}

// AppSlug and AppID answer what the source gave, which NewFromSource asked
// for once, with no GET /app.
func TestSourceApp(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	src := &fakeSource{app: sourceApp, ttls: []time.Duration{time.Hour}}
	ctx, c := context.Background(), sourceClient(t, f, src)
	for range 2 {
		if slug, err := c.AppSlug(ctx); slug != sourceApp.Slug || err != nil {
			t.Errorf("AppSlug = %q, %v; want the source's %q", slug, err, sourceApp.Slug)
		}
	}
	if id := c.AppID(); id != sourceApp.ID {
		t.Errorf("AppID = %d, want the source's %d", id, sourceApp.ID)
	}
	if _, apps := src.calls(); apps != 1 {
		t.Errorf("the source was asked for the App %d times, want once", apps)
	}
	if reqs := f.Requests(); len(reqs) != 0 {
		t.Errorf("the fake got %+v, want no GET /app", reqs)
	}
}

// NewFromSource fails when the source gives no App, or one without its ID
// or slug.
func TestNewFromSourceNeedsTheApp(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	for _, app := range []github.AppInfo{{}, {ID: 77}, {Slug: "issuedog-hub"}} {
		_, err := github.NewFromSource(context.Background(), &fakeSource{app: app}, github.Config{BaseURL: f.URL(), Transport: f.Transport()})
		if err == nil || !strings.Contains(err.Error(), "github app from the token source") {
			t.Errorf("NewFromSource with the App %+v: %v, want an error", app, err)
		}
	}
}

// CheckRuns on a token source asks for the source's App's runs alone.
func TestSourceCheckRuns(t *testing.T) {
	t.Parallel()
	f, git := pullsFake(t, "issuedog/7-task")
	sha := git("rev-parse", "refs/heads/issuedog/7-task")
	f.SetCheckRun(sha, github.VerifyCheck, "success", sourceApp.ID)
	f.SetCheckRun(sha, github.VerifyCheck, "failure", githubtest.AppID)
	c := sourceClient(t, f, &fakeSource{app: sourceApp, ttls: []time.Duration{time.Hour}})
	runs, err := c.CheckRuns(context.Background(), "o", "r", sha, github.VerifyCheck)
	if err != nil || len(runs) != 1 || runs[0].AppID != sourceApp.ID || runs[0].Conclusion != "success" {
		t.Errorf("CheckRuns = %+v, %v; want the source's App's run alone", runs, err)
	}
	queries := checkRunsQueries(f, 0, sha)
	if len(queries) != 1 || !strings.Contains(queries[0], fmt.Sprintf("app_id=%d", sourceApp.ID)) {
		t.Errorf("check run queries = %q, want one with app_id=%d", queries, sourceApp.ID)
	}
	for _, r := range f.Requests() {
		if r.Method == http.MethodGet && r.Path == "/app" {
			t.Errorf("the client asked GET /app: %+v", r)
		}
	}
}
