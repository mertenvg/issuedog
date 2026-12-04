package github_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// observed is an Observer that keeps each observation as "<key>
// confirmed" or "<key> refuted", and its summary.
type observed struct {
	mu        sync.Mutex
	got       []string
	summaries []string
}

func (o *observed) Observe(key evidence.Key, confirmed bool, summary string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	result := "refuted"
	if confirmed {
		result = "confirmed"
	}
	o.got, o.summaries = append(o.got, string(key)+" "+result), append(o.summaries, summary)
}

// take returns the observations since the last take, and forgets them.
func (o *observed) take() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	got := o.got
	o.got, o.summaries = nil, nil
	return got
}

// observing is f's client, observed.
func observing(t *testing.T, f *githubtest.Fake) (*github.Client, *observed) {
	t.Helper()
	c, o := f.Client(t), &observed{}
	c.Observer = o
	return c, o
}

// The closer query of a merged pull request's close confirms that the
// closed event's node is a ClosedEvent, with its state reason, and the
// closer's shape; a closer GitHub refuses with FORBIDDEN and a null closer
// confirms closer-forbidden. A second read of the same event observes
// nothing again.
func TestClosingEvidence(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	merged := f.CloseByPullRequest(f.AddIssue("owner", "A", ""), "mallory", githubtest.ClosingPR{Merged: true})
	m := f.AddIssue("owner", "B", "")
	forbidden := f.CloseByProject(m, "github-project-automation[bot]")
	f.ForbidCloser(m, forbidden)
	c, o := observing(t, f)
	ctx := context.Background()
	for _, tc := range []struct {
		id   int64
		want []string
	}{
		{merged, []string{"closed-event-node-id confirmed", "closed-state-reason confirmed", "closer-shape confirmed"}},
		{forbidden, []string{"closed-event-node-id confirmed", "closed-state-reason confirmed", "closer-forbidden confirmed"}},
		{merged, nil},
	} {
		if _, err := c.ClosingCloser(ctx, "o", "r", fmt.Sprintf("CE_%d", tc.id)); err != nil {
			t.Fatal(err)
		}
		if got := o.take(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("closer of %d observed %q; want %q", tc.id, got, tc.want)
		}
	}
}

// The snapshot's query confirms a deleted comment's event and its author,
// and a sub-issue's removal, each once, however often it's read.
func TestSnapshotEvidence(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	n := f.AddIssue("owner", "Issue", "")
	f.DeleteCommentBy("owner", f.AddComment(n, "alice", "hi"))
	f.DeleteCommentBy("bob", f.AddComment(n, "bob", "his own, with no event"))
	p := f.AddIssue("owner", "Parent", "")
	f.LinkSubIssue(p, "x/y", 5)
	f.UnlinkLinkedBy(p, "x/y", 5, "owner")
	c, o := observing(t, f)
	ctx := context.Background()
	for _, tc := range []struct {
		n    int
		want []string
	}{
		{n, []string{"comment-deleted-event confirmed", "comment-deleted-author confirmed"}},
		{n, nil},
		{p, []string{"sub-issue-removed-graphql confirmed"}},
	} {
		if _, err := c.Snapshot(ctx, "o", "r", tc.n); err != nil {
			t.Fatal(err)
		}
		if got := o.take(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("snapshot of #%d observed %q; want %q", tc.n, got, tc.want)
		}
	}
}

// nobodyTrusted trusts nobody.
type nobodyTrusted struct{}

func (nobodyTrusted) Trusted(context.Context, string) (bool, error) { return false, nil }

// A child the App creates, with labels and a type, is confirmed listed once
// a poll covering its creation and its parent's sub-issues both show it,
// and confirmed to carry the App's label and type events when its
// timeline is first read. A sub-issue list confirms a closed child's state
// reason.
func TestChildrenEvidence(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	f.IssueTypeID("Task")
	parent := f.AddIssue("owner", "Story", "")
	c, o := observing(t, f)
	ctx := context.Background()
	labels := []string{"scope:daemon", "priority:p2"}
	is, err := c.CreateChild(ctx, "o", "r", github.NewChild{Title: "Task", Body: "body", Labels: labels, Type: "Task"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AddSubIssue(ctx, "o", "r", parent, is.GetID()); err != nil {
		t.Fatal(err)
	}
	step := func(what string, do func() error, want ...string) {
		t.Helper()
		if err := do(); err != nil {
			t.Fatal(err)
		}
		if got := o.take(); !reflect.DeepEqual(got, want) && (len(got) > 0 || len(want) > 0) {
			t.Errorf("%s observed %q; want %q", what, got, want)
		}
	}
	since := func(at time.Time) func() error {
		return func() error { _, err := c.IssuesSince(ctx, "o", "r", at); return err }
	}
	subs := func() error { _, err := c.SubIssues(ctx, "o", "r", parent); return err }
	step("a poll since after its creation", since(time.Now().Add(time.Hour)))
	step("a poll covering its creation", since(time.Time{}))
	step("the parent's sub-issues", subs, "new-issue-listed confirmed")
	step("its label rules", func() error {
		_, err := c.CheckLabels(ctx, "o", "r", is.GetNumber(), labels, "issuedog", nobodyTrusted{}, func(int64) bool { return false }, nil, nil)
		return err
	}, "create-writes-label-events confirmed")
	closed, err := c.CreateChild(ctx, "o", "r", github.NewChild{Title: "Closed", Body: "body"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AddSubIssue(ctx, "o", "r", parent, closed.GetID()); err != nil {
		t.Fatal(err)
	}
	f.CloseAs(closed.GetNumber(), "owner", "not_planned")
	step("the parent's sub-issues with a closed child", subs, "sub-issues-state-reason confirmed")
}

// The edit history after the App's one patch of a title and body confirms
// patch-title-body-edit when its newest entry names the App, and refutes it
// when someone edited the body since. A history read of a body not patched
// observes nothing.
func TestPatchEvidence(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	c, o := observing(t, f)
	ctx := context.Background()
	for _, tc := range []struct {
		edit string
		want []string
	}{
		{"", []string{"patch-title-body-edit confirmed"}},
		{"mallory", []string{"patch-title-body-edit refuted"}},
	} {
		n := f.AddIssue("issuedog[bot]", "Title", "body")
		s, err := c.Snapshot(ctx, "o", "r", n)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.Issues.Update(ctx, "o", "r", n, gogithub.UpdateIssueRequest{Title: new("New"), Body: new("new body")}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.History(ctx, []string{s.BodyNode}); err != nil {
			t.Fatal(err)
		}
		c.NotePatch(s.BodyNode, "issuedog[bot]")
		if tc.edit != "" {
			f.EditBody(n, tc.edit, "theirs")
		}
		if _, err := c.History(ctx, []string{s.BodyNode}); err != nil {
			t.Fatal(err)
		}
		if got := o.take(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("history after the patch, edited by %q, observed %q; want %q", tc.edit, got, tc.want)
		}
	}
}

// An issue_type_removed event that carries only prev_issue_type confirms
// its shape.
func TestTypeRemovedEvidence(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	n := f.AddIssue("owner", "Issue", "")
	f.SetTypeBy(n, "owner", "Task")
	f.SetTypeBy(n, "owner", "")
	c, o := observing(t, f)
	if _, err := c.TimelineSince(context.Background(), "o", "r", n, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got, want := o.take(), []string{"issue-type-removed-shape confirmed"}; !reflect.DeepEqual(got, want) {
		t.Errorf("observed %q; want %q", got, want)
	}
}

// An add of a login GitHub can't assign, answered 201 without it, confirms
// assign-unassignable; an add of assignable logins observes nothing. A
// write to a transferred issue confirms its 301, naming the sub-path its
// Location points to.
func TestAssignEvidence(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	f.Unassignable("bob")
	n, moved := f.AddIssue("owner", "Issue", ""), f.AddIssue("owner", "Moved", "")
	c, o := observing(t, f)
	ctx := context.Background()
	if _, err := c.AddAssignees(ctx, "o", "r", n, []string{"alice"}); err != nil {
		t.Fatal(err)
	}
	if got := o.take(); got != nil {
		t.Errorf("an assignable add observed %q; want nothing", got)
	}
	if _, err := c.AddAssignees(ctx, "o", "r", n, []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	if got, want := o.take(), []string{"assign-unassignable confirmed"}; !reflect.DeepEqual(got, want) {
		t.Errorf("an unassignable add observed %q; want %q", got, want)
	}
	f.Transfer(moved, "o/other")
	_, _ = c.AddAssignees(ctx, "o", "r", moved, []string{"alice"})
	o.mu.Lock()
	got, summaries := o.got, o.summaries
	o.mu.Unlock()
	if want := []string{"transferred-write-301 confirmed"}; !reflect.DeepEqual(got, want) || !strings.Contains(summaries[0], "a sub-path") {
		t.Errorf("a write to a transferred issue observed %q, %q; want %q, at a sub-path", got, summaries, want)
	}
}

// A pin that succeeds confirms pin-issue-permission, and one GitHub refuses
// with FORBIDDEN or an HTTP 403 refutes it. A 500 observes nothing.
func TestPinEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fail func(f *githubtest.Fake)
		want []string
	}{
		{func(*githubtest.Fake) {}, []string{"pin-issue-permission confirmed"}},
		{func(f *githubtest.Fake) { f.FailPin("Resource not accessible by integration") }, []string{"pin-issue-permission refuted"}},
		{func(f *githubtest.Fake) { f.FailPinStatus(403) }, []string{"pin-issue-permission refuted"}},
		{func(f *githubtest.Fake) { f.FailPinStatus(500) }, nil},
	} {
		f := githubtest.New(t, "o/r", "issuedog")
		n := f.AddIssue("issuedog[bot]", "Digest", "")
		tc.fail(f)
		c, o := observing(t, f)
		_ = c.PinIssue(context.Background(), "o", "r", n)
		if got := o.take(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("observed %q; want %q", got, tc.want)
		}
	}
}

// Observe tells the Observer of each key and subject once, and a client
// with no Observer, or none, observes nothing.
func TestObserveOnce(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	c, o := observing(t, f)
	c.Observe("closer-shape", "a", true, "first")
	c.Observe("closer-shape", "a", false, "again")
	c.Observe("closer-shape", "b", false, "another")
	c.Observe("closed-state-reason", "a", true, "another key")
	if got, want := o.take(), []string{"closer-shape confirmed", "closer-shape refuted", "closed-state-reason confirmed"}; !reflect.DeepEqual(got, want) {
		t.Errorf("observed %q; want %q", got, want)
	}
	var none *github.Client
	none.Observe("closer-shape", "a", true, "no client")
	(&github.Client{}).Observe("closer-shape", "a", true, "no Observer")
}
