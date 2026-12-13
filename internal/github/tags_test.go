package github_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	gogithub "github.com/google/go-github/v92/github"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// CreateTag creates a lightweight tag on a commit with one POST of
// refs/tags/{name}, and the remote has it there. A name the repo has a
// tag of, at that commit or another, wraps ErrTagExists beside GitHub's
// 422, and moves nothing. Any other failure is GitHub's alone.
func TestCreateTag(t *testing.T) {
	t.Parallel()
	f, git := pullsFake(t, "other")
	c, ctx := f.Client(t), context.Background()
	main, other := git("rev-parse", "refs/heads/main"), git("rev-parse", "refs/heads/other")
	if err := c.CreateTag(ctx, "o", "r", "v0.1.0", main); err != nil {
		t.Fatal(err)
	}
	if got := git("for-each-ref", "--format=%(refname) %(objectname)", "refs/tags/"); got != "refs/tags/v0.1.0 "+main {
		t.Errorf("the remote's tags %q; want v0.1.0 at %s", got, main)
	}
	if w := f.Writes(); len(w) != 1 || w[0].Method != http.MethodPost || w[0].Path != "/git/refs" || w[0].Body != `{"ref":"refs/tags/v0.1.0","sha":"`+main+`"}`+"\n" {
		t.Errorf("writes %+v; want one POST /git/refs of refs/tags/v0.1.0 at %s", w, main)
	}
	var er *gogithub.ErrorResponse
	for _, sha := range []string{main, other} {
		err := c.CreateTag(ctx, "o", "r", "v0.1.0", sha)
		if !errors.Is(err, github.ErrTagExists) || !errors.As(err, &er) || er.Response.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("tag v0.1.0 again at %s: %v; want ErrTagExists beside GitHub's 422", sha, err)
		}
	}
	if got := git("rev-parse", "refs/tags/v0.1.0"); got != main {
		t.Errorf("the tag at %s after the refusals; want it left at %s", got, main)
	}
	isPost := func(r githubtest.Request) bool { return r.Method == http.MethodPost }
	for _, status := range []int{http.StatusUnprocessableEntity, http.StatusInternalServerError} {
		f.AnswerOnce(isPost, status)
		err := c.CreateTag(ctx, "o", "r", "v0.2.0", main)
		if errors.Is(err, github.ErrTagExists) || !errors.As(err, &er) || er.Response.StatusCode != status {
			t.Errorf("tag answered %d alone: %v; want GitHub's %d, not ErrTagExists", status, err, status)
		}
	}
	if got := git("for-each-ref", "--format=%(refname)", "refs/tags/"); got != "refs/tags/v0.1.0" {
		t.Errorf("the remote's tags %q after the answers alone; want v0.1.0 alone", got)
	}
}
