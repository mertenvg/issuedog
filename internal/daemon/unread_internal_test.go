package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// markRead's 👀 is the App's record that it read a comment's plain words:
// Unread lists the comment no more, and markRead adds nothing else.
func TestMarkReadEndsUnread(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := githubtest.New(t, "o/r", "issuedog")
	n := f.AddIssue("owner", "Task", "do it")
	f.AddComment(n, "issuedog[bot]", "<!-- issuedog:transition from=intake to=ready event=5 -->")
	read := f.AddComment(n, "owner", "Make it faster too.")
	plain := f.AddComment(n, "owner", "And log it.")
	st := &Step{Applier: &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}}
	counts := map[int64]bool{read: true, plain: true}
	unread := func() []int64 {
		t.Helper()
		s, err := st.Client.Snapshot(ctx, "o", "r", n)
		if err != nil {
			t.Fatal(err)
		}
		cs, err := st.Unread(ctx, s, Dirt{}, counts)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, c := range cs {
			ids = append(ids, c.ID)
		}
		return ids
	}
	if got := unread(); !slices.Equal(got, []int64{read, plain}) {
		t.Fatalf("unread = %v, want %v", got, []int64{read, plain})
	}
	writes := len(f.Writes())
	if err := st.markRead(ctx, read); err != nil {
		t.Fatal(err)
	}
	if w := f.Writes()[writes:]; len(w) != 1 {
		t.Errorf("markRead wrote %+v, want one write", w)
	}
	mine, err := st.appReactions(ctx, read)
	if _, eyes := mine["eyes"]; err != nil || !eyes || len(mine) != 1 {
		t.Errorf("the App's reactions = %v, %v; want its 👀 alone", mine, err)
	}
	if got := unread(); !slices.Equal(got, []int64{plain}) {
		t.Errorf("unread after markRead = %v, want %v", got, []int64{plain})
	}
}
