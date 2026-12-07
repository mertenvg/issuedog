package daemon_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// unreadIssue files issue 1 at ready, as the App moved it there, and
// returns the ID of the comment holding that move: the round bound.
func unreadIssue(f *githubtest.Fake) int64 {
	n := f.AddIssue("owner", "Task", "do it")
	f.AddLabel(n, app, "stage:ready")
	return f.AddComment(n, app, "<!-- issuedog:transition from=intake to=ready event=5 -->")
}

// unreadStep is step 1 on o/r of f, trusting owner alone, with the
// commands.
func unreadStep(t *testing.T, f *githubtest.Fake) *daemon.Step {
	tr := trusted{"owner": true}
	a := &daemon.Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: slug}
	return &daemon.Step{Applier: a, Trust: tr, Commands: daemon.Commands(tr)}
}

// unreadRun runs st on issue 1 of f, read afresh, and returns the IDs of
// the unread comments it lists.
func unreadRun(t *testing.T, f *githubtest.Fake, st *daemon.Step) []int64 {
	t.Helper()
	s, err := st.Client.Snapshot(context.Background(), "o", "r", 1)
	if err != nil {
		t.Fatal(err)
	}
	in, err := st.Run(context.Background(), s)
	if err != nil {
		t.Fatalf("step 1: %v", err)
	}
	var ids []int64
	for _, c := range in.Unread {
		ids = append(ids, c.ID)
	}
	return ids
}

// reactionReads counts the reads of comment id's reactions among f's
// requests from from on.
func reactionReads(f *githubtest.Fake, from int, id int64) int {
	reads := 0
	for _, r := range f.Requests()[from:] {
		if r.Method == http.MethodGet && r.Path == fmt.Sprintf("/issues/comments/%d/reactions", id) {
			reads++
		}
	}
	return reads
}

// Step 1 lists a trusted, clean, plain comment posted after the round and
// after every run's seen, that no marker names and that the App neither
// 👀'd nor 👎'd, as unread, oldest first (SPEC §9.2, Plain words). No
// other comment is.
func TestUnreadCandidates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// setup adds the comment to issue 1, at ready since round, and
		// returns its ID.
		setup  func(f *githubtest.Fake, round int64) int64
		listed bool
	}{
		{"a trusted plain comment after the round", func(f *githubtest.Fake, _ int64) int64 {
			return f.AddComment(1, "owner", "Make it faster too.")
		}, true},
		{"one with the App's 👍", func(f *githubtest.Fake, _ int64) int64 {
			c := f.AddComment(1, "owner", "Make it faster too.")
			f.AddReaction(c, app, "+1")
			return c
		}, true},
		{"a command", func(f *githubtest.Fake, _ int64) int64 {
			return f.AddComment(1, "owner", "/priority p1")
		}, false},
		{"a bot's", func(f *githubtest.Fake, _ int64) int64 {
			return f.AddComment(1, "helper[bot]", "Make it faster too.")
		}, false},
		{"an untrusted user's", func(f *githubtest.Fake, _ int64) int64 {
			return f.AddComment(1, "eve", "Make it faster too.")
		}, false},
		{"a dirty one", func(f *githubtest.Fake, _ int64) int64 {
			c := f.AddComment(1, "owner", "Make it faster too.")
			f.EditComment(c, "eve", "Make it slower.")
			return c
		}, false},
		{"one below the round bound", func(f *githubtest.Fake, _ int64) int64 {
			c := f.AddComment(1, "owner", "Make it faster too.")
			f.AddComment(1, app, "<!-- issuedog:transition from=ready to=ready event=6 -->")
			return c
		}, false},
		{"one a run's seen covers, above the latest bound", func(f *githubtest.Fake, round int64) int64 {
			c := f.AddComment(1, "owner", "Make it faster too.")
			f.AddComment(1, app, fmt.Sprintf("<!-- issuedog:transition from=ready to=ready run=r1 seen=%d -->", c))
			f.AddComment(1, app, fmt.Sprintf("<!-- issuedog:transition from=ready to=ready event=6 seen=%d -->", round))
			return c
		}, false},
		{"one a cmd marker names", func(f *githubtest.Fake, round int64) int64 {
			c := f.AddComment(1, "owner", "Make it faster too.")
			f.AddReaction(c, app, "+1")
			f.AddComment(1, app, fmt.Sprintf("<!-- issuedog:transition from=ready to=ready cmd=%d seen=%d -->", c, round))
			return c
		}, false},
		{"one a read marker names", func(f *githubtest.Fake, _ int64) int64 {
			c := f.AddComment(1, "owner", "Make it faster too.")
			f.AddComment(1, app, fmt.Sprintf("<!-- issuedog:read comment=%d as=none -->", c))
			return c
		}, false},
		{"one the App 👀'd", func(f *githubtest.Fake, _ int64) int64 {
			c := f.AddComment(1, "owner", "Make it faster too.")
			f.AddReaction(c, app, "eyes")
			return c
		}, false},
		{"one the App 👎'd", func(f *githubtest.Fake, _ int64) int64 {
			c := f.AddComment(1, "owner", "Make it faster too.")
			f.AddReaction(c, app, "-1")
			return c
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			c := tc.setup(f, unreadIssue(f))
			later := f.AddComment(1, "owner", "And log it.")
			want := []int64{later}
			if tc.listed {
				want = []int64{c, later}
			}
			if got := unreadRun(t, f, unreadStep(t, f)); !slices.Equal(got, want) {
				t.Errorf("unread = %v, want %v", got, want)
			}
		})
	}
}

// A comment found with the App's 👀 has its reactions read once while the
// Step lives, however many passes it runs, and isn't listed after a
// restart either, which reads them once more. A plain one without is read
// once too, as only the App adds its reactions, and it reacted to none (#1319).
func TestUnreadReadsReactionsOnce(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	unreadIssue(f)
	eyes := f.AddComment(1, "owner", "Make it faster too.")
	f.AddReaction(eyes, app, "eyes")
	down := f.AddComment(1, "owner", "Make it slower.")
	f.AddReaction(down, app, "-1")
	plain := f.AddComment(1, "owner", "And log it.")
	st := unreadStep(t, f)
	from := len(f.Requests())
	for pass := 1; pass <= 3; pass++ {
		if got := unreadRun(t, f, st); !slices.Equal(got, []int64{plain}) {
			t.Errorf("pass %d: unread = %v, want %v", pass, got, []int64{plain})
		}
	}
	if eyesN, downN, plainN := reactionReads(f, from, eyes), reactionReads(f, from, down), reactionReads(f, from, plain); eyesN != 1 || downN != 1 || plainN != 1 {
		t.Errorf("three passes read the reactions of the 👀'd comment %d times, the 👎'd %d, the plain one %d; want 1, 1 and 1", eyesN, downN, plainN)
	}
	from = len(f.Requests())
	if got := unreadRun(t, f, unreadStep(t, f)); !slices.Equal(got, []int64{plain}) {
		t.Errorf("after a restart: unread = %v, want %v", got, []int64{plain})
	}
	if n := reactionReads(f, from, eyes); n != 1 {
		t.Errorf("after a restart, read the 👀'd comment's reactions %d times, want once", n)
	}
}

// Work gets each issue's unread comments in its Ready, and the stage run's
// Input carries them, also on a pass in which step 1 doesn't run on the
// issue, which keeps the list from its last good step 1.
func TestUnreadReachesWork(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	fileAt(f, "clarifying", "the idea")
	first := f.AddComment(1, "owner", "Make it faster too.")
	second := f.AddComment(1, "owner", "And log it.")
	g := newRig(t, f, newOrigin(t), t.TempDir())
	var visits int
	g.d.Step.Reactions = func(context.Context, *daemon.Applier, *github.Snapshot, daemon.Dirt) error {
		visits++
		return nil
	}
	var ready, input [][]int64
	ids := func(cs []github.Comment) []int64 {
		var ids []int64
		for _, c := range cs {
			ids = append(ids, c.ID)
		}
		return ids
	}
	g.stage.pending = func(in daemon.Input) bool {
		input = append(input, ids(in.Unread))
		return false
	}
	g.d.Work = func(ctx context.Context, rs []daemon.Ready) error {
		for _, r := range rs {
			if r.S.Number == 1 {
				ready = append(ready, ids(r.Unread))
			}
		}
		return g.r.Work(ctx, rs)
	}
	iterate(t, g.d)
	iterate(t, g.d)
	if visits != 1 {
		t.Fatalf("step 1 ran on the issue %d times in two passes, want once: the second should skip it", visits)
	}
	want := [][]int64{{first, second}, {first, second}}
	if !slices.EqualFunc(ready, want, slices.Equal) {
		t.Errorf("Work got unread %v, want %v", ready, want)
	}
	if !slices.EqualFunc(input, want, slices.Equal) {
		t.Errorf("the stage's Input got unread %v, want %v", input, want)
	}
}
