package github_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// The App's two check runs of one name on a commit, one posted with an
// external_id and one with none, listed with its app_id, confirm that only
// the App's runs are listed, that both are listed, and that each reads
// back what it was posted with. A listing again observes nothing more.
func TestCheckRunEvidence(t *testing.T) {
	t.Parallel()
	f, git := pullsFake(t, "issuedog/7-task")
	sha := git("rev-parse", "refs/heads/issuedog/7-task")
	c, o := observing(t, f)
	ctx := context.Background()
	for _, ext := range []string{"issuedog/7-task", ""} {
		if _, err := c.PostCheck(ctx, "o", "r", github.TipCheck, github.NewCheckRun{HeadSHA: sha, Conclusion: "success", Title: "T", Summary: "S", ExternalID: ext}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.CheckRuns(ctx, "o", "r", sha, github.TipCheck); err != nil {
		t.Fatal(err)
	}
	got := o.take()
	slices.Sort(got)
	want := []string{"check-run-external-id confirmed", "check-run-external-id confirmed", "check-runs-app-id-filter confirmed", "check-runs-filter-all confirmed"}
	if !slices.Equal(got, want) {
		t.Errorf("the listing observed %q; want %q", got, want)
	}
	if _, err := c.CheckRuns(ctx, "o", "r", sha, github.TipCheck); err != nil {
		t.Fatal(err)
	}
	if got := o.take(); len(got) != 0 {
		t.Errorf("a second listing observed %q; want nothing", got)
	}
}

// The App's delete of one of its branches confirms that its bypass lets
// it delete, and a delete of the branch once it's gone that GitHub answers
// a gone branch with a 422. A 404 for a gone branch refutes that, and a
// 403 refutes the bypass.
func TestDeleteEvidence(t *testing.T) {
	t.Parallel()
	f, _ := pullsFake(t, "issuedog/7-task", "issuedog/5-story", "issuedog/6-story")
	c, o := observing(t, f)
	ctx := context.Background()
	isDelete := func(r githubtest.Request) bool { return r.Method == http.MethodDelete }
	for _, tt := range []struct {
		branch string
		status int
		want   []string
	}{
		{"issuedog/7-task", 0, []string{"app-bypass-delete confirmed"}},
		{"issuedog/7-task", 0, []string{"delete-ref-gone-422 confirmed"}},
		{"issuedog/5-story", http.StatusNotFound, []string{"delete-ref-gone-422 refuted"}},
		{"issuedog/6-story", http.StatusForbidden, []string{"app-bypass-delete refuted"}},
	} {
		if tt.status != 0 {
			f.AnswerOnce(isDelete, tt.status)
		}
		_, _ = c.DeleteBranch(ctx, "o", "r", tt.branch)
		if got := o.take(); !slices.Equal(got, tt.want) {
			t.Errorf("deleting %s, answered %d, observed %q; want %q", tt.branch, tt.status, got, tt.want)
		}
	}
}

// A review's reviewed event, read from the PR's timeline, confirms its
// shape, and its comment on a line confirms its line field. Its comment on
// the whole file observes nothing.
func TestReviewEvidence(t *testing.T) {
	t.Parallel()
	f, _ := pullsFake(t, "issuedog/7-task")
	c, o := observing(t, f)
	ctx := context.Background()
	pr, err := c.CreatePullRequest(ctx, "o", "r", github.NewPullRequest{Title: "T", Head: "issuedog/7-task", Base: "main", Body: "B"})
	if err != nil {
		t.Fatal(err)
	}
	id := f.ReviewPR(pr.Number, "owner", github.ReviewCommented, "Look.",
		[]githubtest.ReviewLine{{Path: "a.go", Line: 3, Body: "Here."}, {Path: "b.go", Body: "The whole file."}})
	if _, err := c.TimelineSince(ctx, "o", "r", pr.Number, githubtest.Start); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReviewComments(ctx, "o", "r", pr.Number, id); err != nil {
		t.Fatal(err)
	}
	if got, want := o.take(), []string{"reviewed-event-shape confirmed", "review-comment-line confirmed"}; !slices.Equal(got, want) {
		t.Errorf("the review's reads observed %q; want %q", got, want)
	}
}
