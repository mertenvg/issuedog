package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/issuedog/internal/workspace"
)

// The pick's order (SPEC §8.1): by side, then priority, then the parent's
// priority, then the open stories the story blocks, most first, then
// number. Each pair differs in one field and ties on those before it, so
// each field decides in turn, and one later field that disagrees doesn't.
func TestPickKeyLess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		first, then pickKey
	}{
		{"side before priority", pickKey{Side: pickStarted, Priority: 3, Number: 9}, pickKey{Side: pickNoStory, Priority: 0, Number: 1}},
		{"no story before not started", pickKey{Side: pickNoStory, Priority: 3}, pickKey{Side: pickNotStarted, Priority: 0}},
		{"priority before parent", pickKey{Priority: 1, Parent: 3, Number: 9}, pickKey{Priority: 2, Parent: 0, Number: 1}},
		{"parent before blocks", pickKey{Priority: 1, Parent: 1, Blocks: 0}, pickKey{Priority: 1, Parent: 2, Blocks: 5}},
		{"more blocks first", pickKey{Priority: 1, Parent: 1, Blocks: 2, Number: 9}, pickKey{Priority: 1, Parent: 1, Blocks: 1, Number: 1}},
		{"number last", pickKey{Side: pickNotStarted, Priority: 1, Parent: 1, Blocks: 1, Number: 4}, pickKey{Side: pickNotStarted, Priority: 1, Parent: 1, Blocks: 1, Number: 5}},
	} {
		if got := pickKeyLess(tc.first, tc.then); got >= 0 {
			t.Errorf("%s: pickKeyLess(%+v, %+v) = %d; want it first", tc.name, tc.first, tc.then, got)
		}
		if got := pickKeyLess(tc.then, tc.first); got <= 0 {
			t.Errorf("%s: pickKeyLess(%+v, %+v) = %d; want it after", tc.name, tc.then, tc.first, got)
		}
	}
	if k := (pickKey{Side: pickStarted, Priority: 1, Parent: 2, Blocks: 3, Number: 4}); pickKeyLess(k, k) != 0 {
		t.Errorf("pickKeyLess(%+v, itself) = %d; want 0", k, pickKeyLess(k, k))
	}
}

// pickRank's key of a candidate with no story (SPEC §8.1): its side is
// pickNoStory, with no blocks, and its parent's priority is its parent's
// snapshot's, or its own when it has no parent or no snapshot holds its
// parent, as when the Stage at in-progress is no Committer.
func TestPickRankNoStory(t *testing.T) {
	t.Parallel()
	task := func(n int, p string, parent int) *github.Snapshot {
		return &github.Snapshot{Number: n, Labels: []string{"priority:" + p}, Parent: parent}
	}
	r := &Runs{Daemon: &Daemon{snaps: map[int]*github.Snapshot{100: task(100, "p0", 0), 101: task(101, "p3", 0)}}}
	for _, tc := range []struct {
		s    *github.Snapshot
		want pickKey
	}{
		{task(1, "p1", 101), pickKey{Side: pickNoStory, Priority: 1, Parent: 3, Number: 1}},
		{task(2, "p2", 0), pickKey{Side: pickNoStory, Priority: 2, Parent: 2, Number: 2}},
		{task(3, "p1", 100), pickKey{Side: pickNoStory, Priority: 1, Parent: 0, Number: 3}},
		{task(4, "p1", 999), pickKey{Side: pickNoStory, Priority: 1, Parent: 1, Number: 4}},
	} {
		got, err := r.pickRank(context.Background(), pickCand{Ready: Ready{S: tc.s}})
		if err != nil || got != tc.want {
			t.Errorf("#%d: pickRank = %+v, %v; want %+v", tc.s.Number, got, err, tc.want)
		}
	}
}

// A lease that holds a run holds the worker, whatever the stages; an
// ended run's lease, the record of its failed attempts, doesn't (SPEC
// §8.1, §8.2). Nothing at in-progress or verifying, nor an issue closed
// there, holds it either.
func TestPickHeldByLease(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		lease *Lease
		held  bool
	}{
		{name: "no lease"},
		{name: "a run's lease", lease: &Lease{Issue: 9, Stage: state.Clarifying, RunID: "run1"}, held: true},
		{name: "an ended run's", lease: &Lease{Issue: 9, Stage: state.Clarifying, RunID: "run1", Attempt: 1, Failed: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			r := &Runs{Daemon: &Daemon{snaps: map[int]*github.Snapshot{
				2: {Number: 2, Labels: []string{"stage:verifying"}, Closed: true},
				3: {Number: 3, Labels: []string{"stage:pr-open"}},
			}}, Runner: &agent.Runner{StateDir: dir}, Workspace: &workspace.Workspace{RunsDir: t.TempDir()}}
			if tt.lease != nil {
				if err := r.writeLease(*tt.lease); err != nil {
					t.Fatal(err)
				}
			}
			ready := []Ready{{S: &github.Snapshot{Number: 1, Labels: []string{"stage:ready"}}}}
			if held, holders, err := r.pickHeld(context.Background(), ready); err != nil || held != tt.held || len(holders) != 0 {
				t.Errorf("pickHeld = %v, %+v, %v; want %v, and no task holding it", held, holders, err, tt.held)
			}
		})
	}
}

// A started story's pick logs each other story with a candidate after it,
// and each candidate after it with no story, as passed over, once (SPEC
// §8.1): not again while the same story's task is picked, but again once
// another story's is. A candidate in the picked story isn't logged. It
// reads logr, so it isn't parallel.
func TestPickPassed(t *testing.T) {
	r := &Runs{Daemon: &Daemon{Step: &Step{Applier: &Applier{Owner: "o", Repo: "r"}}}}
	story := func(n int) *github.Snapshot { return &github.Snapshot{Number: n} }
	cand := func(n int, s *github.Snapshot) pickCand {
		return pickCand{Ready: Ready{S: &github.Snapshot{Number: n}}, story: s}
	}
	a, b, c := story(1), story(2), story(3)
	later := []pickCand{cand(11, b), cand(12, b), cand(13, nil), cand(14, a)}
	stop := logtest.Capture(t, logr.I)
	r.pickPassed(cand(10, a), later)
	r.pickPassed(cand(10, a), later)
	r.pickPassed(cand(20, c), later)
	logs := stop()
	for want, n := range map[string]int{
		"o/r#2: its task #11 isn't picked, as started story #1's task #10 is": 1,
		"o/r#2: its task #12 isn't picked":                                    0,
		"o/r#13 isn't picked, as started story #1's task #10 is":              1,
		"o/r#1: its task #14 isn't picked, as started story #1's":             0,
		"o/r#2: its task #11 isn't picked, as started story #3's task #20 is": 1,
		"o/r#13 isn't picked, as started story #3's task #20 is":              1,
		"o/r#1: its task #14 isn't picked, as started story #3's task #20 is": 1,
	} {
		if got := strings.Count(logs, want); got != n {
			t.Errorf("%q was logged %d times; want %d, in\n%s", want, got, n, logs)
		}
	}
}
