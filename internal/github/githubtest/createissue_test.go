package githubtest

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	gogithub "github.com/google/go-github/v92/github"
)

// Creating and reopening are writes, logged with their paths, and show in
// State.
func TestCreateReopenAreWrites(t *testing.T) {
	f := New(t, "o/r", "issuedog")
	ctx, c := context.Background(), f.Client(t)
	n, err := c.CreateIssue(ctx, "o", "r", "issuedog digest", "the body")
	if err != nil {
		t.Fatal(err)
	}
	f.Close(n)
	if !f.State().Issues[n-1].Closed {
		t.Error("open after Close, want closed")
	}
	if err := c.ReopenIssue(ctx, "o", "r", n); err != nil {
		t.Fatal(err)
	}
	is := f.State().Issues[n-1]
	if is.Closed || is.Author != "issuedog[bot]" || is.Title != "issuedog digest" || is.Body != "the body" {
		t.Errorf("issue = %+v, want the App's, open, with its title and body", is)
	}
	var got []string
	for _, w := range f.Writes() {
		got = append(got, w.Method+" "+w.Path)
	}
	if want := []string{"POST /issues", "PATCH /issues/1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("writes = %q, want %q", got, want)
	}
}

// PATCH edits only the title, the body, the state, which must be open or
// closed, and the type, and POST needs a title, as on GitHub.
func TestCreateAndEditIssueRefusals(t *testing.T) {
	f := New(t, "o/r", "issuedog")
	n := f.AddIssue("owner", "Title", "body")
	ctx, c := context.Background(), f.Client(t)
	for _, tc := range []struct {
		name string
		do   func() error
	}{
		{"no title", func() error {
			_, _, err := c.Issues.Create(ctx, "o", "r", gogithub.CreateIssueRequest{Body: new("body")})
			return err
		}},
		{"a bad state", func() error {
			_, _, err := c.Issues.Update(ctx, "o", "r", n, gogithub.UpdateIssueRequest{State: new("gone")})
			return err
		}},
		{"only a milestone", func() error {
			_, _, err := c.Issues.Update(ctx, "o", "r", n, gogithub.UpdateIssueRequest{Milestone: new(1)})
			return err
		}},
	} {
		var er *gogithub.ErrorResponse
		if err := tc.do(); !errors.As(err, &er) || er.Response.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s: err = %v, want a 422", tc.name, err)
		}
	}
	// Body and state together, then the state alone: closing works too.
	if _, _, err := c.Issues.Update(ctx, "o", "r", n, gogithub.UpdateIssueRequest{Body: new("new"), State: new("closed")}); err != nil {
		t.Fatal(err)
	}
	if is := f.State().Issues[0]; !is.Closed || is.Body != "new" || is.BodyEditedBy != "issuedog[bot]" {
		t.Errorf("issue = %+v, want closed with the App's new body", is)
	}
	if len(f.State().Issues) != 1 {
		t.Errorf("issues = %+v, want no issue created without a title", f.State().Issues)
	}
}

// Replay compares the closed flag: a pass that closes the issue only when
// it didn't reopen it first leaves it closed after a crash, and open in
// the clean run.
func TestReplayComparesClosed(t *testing.T) {
	setup := func(t testing.TB) *Fake {
		f := New(t, "o/r", "issuedog")
		f.Close(f.AddIssue("issuedog[bot]", "issuedog digest", ""))
		f.ForgetWrites()
		return f
	}
	pass := func(f *Fake) error {
		ctx, c := context.Background(), f.Client(t)
		is, _, err := c.Issues.Get(ctx, "o", "r", 1)
		if err != nil {
			return err
		}
		if is.GetState() == "closed" {
			return c.ReopenIssue(ctx, "o", "r", 1)
		}
		_, _, err = c.Issues.Update(ctx, "o", "r", 1, gogithub.UpdateIssueRequest{State: new("closed")})
		return err
	}
	problems := replay(t, setup, pass)
	if len(problems) == 0 || !strings.HasPrefix(problems[0], "crash after write 1 applied: the state") || !strings.Contains(problems[0], "Closed:true") {
		t.Errorf("problems = %q, want the close after a crash once the reopen applied", problems)
	}
	// A pass that creates without looking first makes a second issue.
	create := func(f *Fake) error {
		_, err := f.Client(t).CreateIssue(context.Background(), "o", "r", "issuedog digest", "")
		return err
	}
	problems = replay(t, func(t testing.TB) *Fake { return New(t, "o/r", "issuedog") }, create)
	if len(problems) == 0 || !strings.HasPrefix(problems[0], "crash after write 1 applied: the state") {
		t.Errorf("problems = %q, want a duplicate issue after write 1 applied", problems)
	}
}
