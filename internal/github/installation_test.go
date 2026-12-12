package github_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// RepositoryInstallation asks GET /repos/{owner}/{repo}/installation with
// the App's JWT, which the fake requires, and gives the installation's ID,
// the repo named in any case. A repo the App isn't installed on is 0 with
// no error. Neither mints a token.
func TestRepositoryInstallation(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	ctx, c := context.Background(), f.Client(t)
	if id, err := c.RepositoryInstallation(ctx, "O", "R"); id != 1 || err != nil {
		t.Errorf("RepositoryInstallation(O/R) = %d, %v; want 1", id, err)
	}
	if id, err := c.RepositoryInstallation(ctx, "o", "elsewhere"); id != 0 || err != nil {
		t.Errorf("RepositoryInstallation(o/elsewhere) = %d, %v; want 0 and no error", id, err)
	}
	f.AnswerOnce(func(r githubtest.Request) bool { return r.Path == "/installation" }, http.StatusForbidden)
	if id, err := c.RepositoryInstallation(ctx, "o", "r"); err == nil || !strings.HasPrefix(err.Error(), "the installation on o/r: ") {
		t.Errorf("RepositoryInstallation on a 403 = %d, %v; want an error naming the repo", id, err)
	}
	for _, r := range f.Requests() {
		if strings.HasSuffix(r.Path, "/access_tokens") {
			t.Errorf("a token was minted: %+v", r)
		}
	}
}

// ForInstallation makes a client for another installation that shares the
// key, the API root and the transport: it makes no request until used, and
// then mints its own token, once, through the App's JWT.
func TestForInstallation(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	n := f.AddIssue("owner", "Title", "body")
	ctx, c := context.Background(), f.Client(t)
	other, err := c.ForInstallation(1)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(f.Requests()); got != 0 {
		t.Fatalf("ForInstallation made %d requests, want none", got)
	}
	for range 2 {
		if is, _, err := other.Issues.Get(ctx, "o", "r", n); err != nil || is.GetTitle() != "Title" {
			t.Fatalf("read through the other installation: %v, %v", is, err)
		}
	}
	mints := 0
	for _, r := range f.Requests() {
		if r.Method == http.MethodPost && r.Path == "/app/installations/1/access_tokens" {
			mints++
		}
	}
	if mints != 1 {
		t.Errorf("the other installation minted %d tokens for two reads, want 1", mints)
	}
}
