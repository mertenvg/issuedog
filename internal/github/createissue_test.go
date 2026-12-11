package github_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// CreateIssue files the App's issue and returns its number. ReopenIssue
// reopens it, and reopening an open issue changes nothing.
func TestCreateAndReopenIssue(t *testing.T) {
	f := githubtest.New(t, "o/r", "issuedog")
	f.AddIssue("owner", "First", "")
	ctx, c := context.Background(), f.Client(t)
	n, err := c.CreateIssue(ctx, "o", "r", "issuedog digest", "<!-- issuedog:digest -->")
	if err != nil || n != 2 {
		t.Fatalf("CreateIssue = %d, %v; want #2", n, err)
	}
	f.Close(n)
	for range 2 {
		if err := c.ReopenIssue(ctx, "o", "r", n); err != nil {
			t.Fatal(err)
		}
	}
	is := f.State().Issues[n-1]
	if is.Closed || is.Author != "issuedog[bot]" || is.Title != "issuedog digest" || is.Body != "<!-- issuedog:digest -->" {
		t.Errorf("issue = %+v, want the App's, open, with its title and body", is)
	}
	if err := c.ReopenIssue(ctx, "o", "r", 9); err == nil || !strings.Contains(err.Error(), "reopen o/r#9: ") {
		t.Errorf("reopen of a missing issue: err = %v, want one naming o/r#9", err)
	}
	f.FailWrite(len(f.Writes()) + 1)
	if _, err := c.CreateIssue(ctx, "o", "r", "issuedog digest", ""); err == nil || !strings.Contains(err.Error(), `create issue "issuedog digest" in o/r: `) {
		t.Errorf("a failed create: err = %v, want one naming the title and repo", err)
	}
}

// markedPass finds the App's issue with a marker, creating it if there is
// none, and reopens it if it's closed, each write checked before it's made.
func markedPass(t *testing.T) func(*githubtest.Fake) error {
	return func(f *githubtest.Fake) error {
		ctx, c := context.Background(), f.Client(t)
		all, err := c.IssuesSince(ctx, "o", "r", githubtest.Start.AddDate(-1, 0, 0))
		if err != nil {
			return err
		}
		n, closed := 0, false
		for _, is := range all {
			if is.GetUser().GetLogin() == "issuedog[bot]" && strings.Contains(is.GetBody(), "<!-- issuedog:digest -->") {
				n, closed = is.GetNumber(), is.GetState() == "closed"
			}
		}
		if n == 0 {
			_, err = c.CreateIssue(ctx, "o", "r", "issuedog digest", "<!-- issuedog:digest -->")
			return err
		}
		if closed {
			return c.ReopenIssue(ctx, "o", "r", n)
		}
		return nil
	}
}

// Replay sees create and reopen as writes, and a crash at either replays
// to the clean run's state.
func TestReplayCreateReopen(t *testing.T) {
	for name, tt := range map[string]struct {
		setup  func(testing.TB) *githubtest.Fake
		writes []string
	}{
		"create": {func(t testing.TB) *githubtest.Fake {
			f := githubtest.New(t, "o/r", "issuedog")
			f.AddIssue("owner", "Someone's issue", "<!-- issuedog:digest -->")
			return f
		}, []string{"POST /issues"}},
		"reopen": {func(t testing.TB) *githubtest.Fake {
			f := githubtest.New(t, "o/r", "issuedog")
			f.Close(f.AddIssue("issuedog[bot]", "issuedog digest", "<!-- issuedog:digest -->"))
			return f
		}, []string{"PATCH /issues/1"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := tt.setup(t)
			if err := markedPass(t)(f); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, w := range f.Writes() {
				got = append(got, w.Method+" "+w.Path)
			}
			if strings.Join(got, ", ") != strings.Join(tt.writes, ", ") {
				t.Errorf("writes = %q, want %q", got, tt.writes)
			}
			if is := f.State().Issues; is[len(is)-1].Closed || is[len(is)-1].Author != "issuedog[bot]" {
				t.Errorf("issues = %+v, want the App's issue open", is)
			}
			githubtest.Replay(t, tt.setup, markedPass(t))
		})
	}
}
