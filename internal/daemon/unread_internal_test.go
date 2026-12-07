package daemon

import (
	"context"
	"fmt"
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

// A comment Unread found with neither the App's 👀 nor its 👎 isn't read
// for its reactions again on later passes (#1319), until the App reacts to
// it: then they're read once more, and a 👀 ends its listing.
func TestUnreadReadsUnmarkedReactionsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := githubtest.New(t, "o/r", "issuedog")
	n := f.AddIssue("owner", "Task", "do it")
	f.AddComment(n, "issuedog[bot]", "<!-- issuedog:transition from=intake to=ready event=5 -->")
	first := f.AddComment(n, "owner", "Make it faster too.")
	second := f.AddComment(n, "owner", "And log it.")
	st := &Step{Applier: &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}}
	counts := map[int64]bool{first: true, second: true}
	// pass lists the unread comments, and the comments whose reactions it
	// read.
	pass := func() (unread, reads []int64) {
		t.Helper()
		s, err := st.Client.Snapshot(ctx, "o", "r", n)
		if err != nil {
			t.Fatal(err)
		}
		before := len(f.Requests())
		cs, err := st.Unread(ctx, s, Dirt{}, counts)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cs {
			unread = append(unread, c.ID)
		}
		for _, r := range f.Requests()[before:] {
			var id int64
			if _, err := fmt.Sscanf(r.Path, "/issues/comments/%d/reactions", &id); err == nil && r.Method == "GET" {
				reads = append(reads, id)
			}
		}
		return unread, reads
	}
	if unread, reads := pass(); !slices.Equal(unread, []int64{first, second}) || !slices.Equal(reads, []int64{first, second}) {
		t.Fatalf("first pass: unread %v, reactions read %v; want both, both", unread, reads)
	}
	for i := range 3 {
		if unread, reads := pass(); !slices.Equal(unread, []int64{first, second}) || reads != nil {
			t.Fatalf("pass %d: unread %v, reactions read %v; want both, none", i+2, unread, reads)
		}
	}
	if err := st.markRead(ctx, first); err != nil {
		t.Fatal(err)
	}
	if unread, reads := pass(); !slices.Equal(unread, []int64{second}) || !slices.Equal(reads, []int64{first}) {
		t.Errorf("after markRead: unread %v, reactions read %v; want %v, %v", unread, reads, []int64{second}, []int64{first})
	}
	if err := st.react(ctx, second, "-1"); err != nil {
		t.Fatal(err)
	}
	if unread, reads := pass(); unread != nil || !slices.Equal(reads, []int64{second}) {
		t.Errorf("after a 👎: unread %v, reactions read %v; want none, %v", unread, reads, []int64{second})
	}
	if unread, reads := pass(); unread != nil || reads != nil {
		t.Errorf("a pass later: unread %v, reactions read %v; want none, none", unread, reads)
	}
}
