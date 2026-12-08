package daemon_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// A send-back's unassign waits for the pass's stage work (SPEC §9.6,
// #333). Plan review is no longer a stage, so the send-back here is
// mertenvg's answer to the planner's question round at planning, which
// sends the epic back to the planner in the same pass. When the planner
// asks the next round there, the epic waits on him again, so notify stays
// assigned with no write. When it posts the plan, which moves the epic
// straight to planned, nothing waits on him, and a run that fails leaves
// nothing to wait on either: both unassign, after the run.

// assignSendBackStart starts l, as a restart does (planReviewRunLoop.start),
// with run IDs that follow the fake claude's count of runs, so a restart
// doesn't name a run as one before it.
func assignSendBackStart(l *planReviewRunLoop) {
	l.start()
	g := l.g
	g.r.NewID = func() string { return "run" + strconv.Itoa(g.runs()+1) }
}

// assignSendBackAnswer is mertenvg's answer to the planner's round 1
// (the golden questions), which takes neither recommended option.
const assignSendBackAnswer = "1: add mcp to the scopes list first. 2: fixed at 24 hours in code."

// assignSendBackLoop starts a loop on f, o and root: mertenvg's epic #1 at
// planning, its spec approved, whose planner's run asks round 1 (the
// golden questions), listed in the digest, #2, and assigned to mertenvg.
// The fake claude prints round 1, then outs, one a run. Then mertenvg's
// comment answers the round, which it returns the ID of. The fake's write
// log starts after it, so Replay counts the writes of the passes after.
func assignSendBackLoop(t *testing.T, f *githubtest.Fake, o *origin, root string, outs ...map[string]any) (*planReviewRunLoop, int64) {
	t.Helper()
	f.SetPermission(planReviewRunOwner, "admin")
	epic, _ := planReviewRunEpic(f)
	l := &planReviewRunLoop{t: t, f: f, o: o, root: root}
	assignSendBackStart(l)
	l.outs(append([]map[string]any{plGolden(t, "questions")}, outs...)...)
	l.step("the first pass", 1, "POST /issues", "POST /graphql", "PATCH /issues/2", "POST /issues/1/comments")
	if round := l.newest("round 1", epic); !strings.HasPrefix(round.Body, "### Questions for #1 (round 1)\n\n") {
		t.Fatalf("round 1: #1's newest comment =\n%s\nwant the planner's round 1", round.Body)
	}
	l.step("round 1 listed", 1, "PATCH /issues/2", "POST /issues/1/assignees")
	assignWant(t, f, "round 1 listed", map[int][]string{epic: {planReviewRunOwner}})
	answer := f.AddComment(epic, planReviewRunOwner, assignSendBackAnswer)
	f.ForgetWrites()
	return l, answer
}

// assignSendBackWrites are the writes of the pass in which comment answer
// sends #1 back to the planner: the App's 👍 on it, the digest, #2, edited
// for the round's item ended, then the planner's run's, ending with
// then.
func assignSendBackWrites(answer int64, then ...string) []string {
	return append([]string{discRunReact(answer), "PATCH /issues/2"}, then...)
}

// The send-back's pass gets the plan from the planner, which moves the
// epic straight to planned, so nothing waits on mertenvg, and he's
// unassigned after the run. The pass after creates the plan's stories,
// with no assignee write, and the digest lists nothing. Replay passes for
// the send-back's pass and the one after, on a restart, whatever write a
// crash comes at: a crash in the planner's apply keeps mertenvg, as its
// result is left for the next pass to apply, which unassigns him then.
func TestAssignSendBackReplay(t *testing.T) {
	t.Parallel()
	o := planReviewRunOrigin(t)
	f := newFake(t)
	l, answer := assignSendBackLoop(t, f, o, t.TempDir(), planReviewRunOutput(t, nil))
	l.step("the send-back", 2, assignSendBackWrites(answer,
		"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planning", "DELETE /issues/1/assignees")...)
	l.labels("the send-back", 1, "stage:planned", "type:epic")
	if plan := l.newest("the send-back", 1); !strings.HasPrefix(plan.Body, "### Plan for #1 (rev 1)\n\n") ||
		!strings.Contains(plan.Body, "\n\n<!-- issuedog:transition from=planning to=planned rev=1 run=run2 ") {
		t.Errorf("the send-back: #1's newest comment =\n%s\nwant the planner's plan revision 1, moving it to planned", plan.Body)
	}
	assignWant(t, f, "the send-back", nil)
	l.step("the stories", 2, slices.Concat(childWrites(1, 3, 4, 5), blockWrites(4, 5), []string{recordWrite(1)})...)
	if got := l.digest(2); len(got) != 0 {
		t.Errorf("the stories: items %q; want none", got)
	}
	assignWant(t, f, "the stories", nil)

	// Each fake gets its own state directory, kept for its passes, as the
	// state volume outlives a crash.
	roots := map[*githubtest.Fake]string{}
	githubtest.Replay(t, func(tb testing.TB) *githubtest.Fake {
		f := newFake(tb)
		roots[f] = t.TempDir()
		assignSendBackLoop(t, f, o, roots[f], planReviewRunOutput(t, nil))
		return f
	}, func(f *githubtest.Fake) error {
		l := &planReviewRunLoop{t: t, f: f, o: o, root: roots[f]}
		assignSendBackStart(l)
		// The digest shows a stage run's writes only on the next pass
		// (SPEC §8.1), so a pass after a crash would differ from the clean
		// pass's: it's off here, and assignment alone is on.
		l.g.d.Digest = false
		// A pass after a crash that came once the plan was posted creates
		// the stories at once, as the clean run does on the pass after the
		// send-back's, so the passes replayed are those two.
		if err := l.g.d.Iterate(context.Background()); err != nil {
			return err
		}
		return l.g.d.Iterate(context.Background())
	})
}

// A send-back whose planner run asks the next question round instead of
// posting the plan leaves the epic at planning, waiting on mertenvg for
// his answer, so he stays assigned with no write in that pass (SPEC §9.6,
// #456), and the pass after lists the round in the digest, with no
// assignee write either. An unchanged pass makes no request but
// conditional GETs answered 304. Replay passes for the send-back's pass,
// on a restart, whatever write a crash comes at.
func TestAssignSendBackRoundReplay(t *testing.T) {
	t.Parallel()
	o := planReviewRunOrigin(t)
	f := newFake(t)
	l, answer := assignSendBackLoop(t, f, o, t.TempDir(), plGolden(t, "questions"))
	l.step("the send-back", 2, assignSendBackWrites(answer, "POST /issues/1/comments")...)
	l.labels("the send-back", 1, "stage:planning", "type:epic")
	if round := l.newest("the send-back", 1); !strings.HasPrefix(round.Body, "### Questions for #1 (round 2)\n\n") {
		t.Errorf("the send-back: #1's newest comment =\n%s\nwant the planner's round 2", round.Body)
	}
	assignWant(t, f, "the send-back", map[int][]string{1: {planReviewRunOwner}})
	l.step("round 2 listed", 2, "PATCH /issues/2")
	if got, want := l.digest(2), []string{"#1 Question round p2 1"}; !slices.Equal(got, want) {
		t.Errorf("round 2 listed: items %q; want %q", got, want)
	}
	assignWant(t, f, "round 2 listed", map[int][]string{1: {planReviewRunOwner}})
	l.quiet("round 2")

	// Each fake gets its own state directory, kept for its passes, as the
	// state volume outlives a crash.
	roots := map[*githubtest.Fake]string{}
	githubtest.Replay(t, func(tb testing.TB) *githubtest.Fake {
		f := newFake(tb)
		roots[f] = t.TempDir()
		assignSendBackLoop(t, f, o, roots[f], plGolden(t, "questions"))
		return f
	}, func(f *githubtest.Fake) error {
		l := &planReviewRunLoop{t: t, f: f, o: o, root: roots[f]}
		assignSendBackStart(l)
		// The digest shows a stage run's writes only on the next pass
		// (SPEC §8.1), so a pass after a crash would list round 2 where
		// the clean pass didn't: it's off here, and assignment alone is on.
		l.g.d.Digest = false
		return l.g.d.Iterate(context.Background())
	})
}

// A run whose apply is held back by a label a rename put on during it
// (ErrLabelsHeld) waits for a later pass to apply it, and that pass
// judges the assignees, as for a failed apply (SPEC §9.6): owner, assigned
// to the interview at clarifying, stays assigned with no write in the
// run's pass, through the hold, and once the result is applied at
// spec-review.
func TestAssignHeldApplyKeepsNotify(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	answer := interview(f) // #1, at clarifying, with its round answered
	f.SetAssignees(1, "owner")
	f.AddLabel(1, "mallory", "foo") // unguarded, so it stands
	f.Advance(time.Hour)
	g := newRig(t, f, digestNotifyOrigin(t), t.TempDir())
	g.d.Assign = true
	g.claude(okOut, 0)
	g.stage.during = func() { f.RenameLabel("foo", "priority:p0") }
	from := len(f.Writes())
	g.pass()
	if l := g.lease(); l.RunID != "run1" || specApplied(f, 1, "run1", answer) {
		t.Fatalf("the run's pass: lease %+v; want run1's kept, its result not applied, as priority:p0 is held back", l)
	}
	assignWant(t, f, "the run's pass", map[int][]string{1: {"owner"}})
	g.stage.during = nil
	f.Advance(github.HoldBound)
	g.pass()
	if !specApplied(f, 1, "run1", answer) {
		t.Fatalf("the hold's end: labels %q; want run1 applied at spec-review", f.State().Issues[0].Labels)
	}
	assignWant(t, f, "the hold's end", map[int][]string{1: {"owner"}})
	g.pass()
	assignWant(t, f, "the pass after", map[int][]string{1: {"owner"}})
	for _, w := range f.Writes()[from:] {
		if strings.Contains(w.Path, "/assignees") {
			t.Errorf("the passes wrote %s %s; want no assignee write", w.Method, w.Path)
		}
	}
	if g.runs() != 1 {
		t.Errorf("claude ran %d times; want once", g.runs())
	}
}

// An unassign at a stage whose stage work can't bring the issue back to
// the owner, such as ready, is made before Work, as every other assignee
// write is (SPEC §9.6): issue 2's comes before the run on issue 1, at
// clarifying, and its writes.
func TestAssignSendBackOnlyAtClarifyingOrPlanning(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	interview(f) // #1, at clarifying, with its round answered
	ready := fileAt(f, "ready", "do it")
	f.SetAssignees(ready, "owner")
	g := newRig(t, f, digestNotifyOrigin(t), t.TempDir())
	g.d.Assign = true
	g.claude(okOut, 0)
	from := len(f.Writes())
	g.pass()
	var got []string
	for _, w := range f.Writes()[from:] {
		got = append(got, w.Method+" "+w.Path)
	}
	if len(got) < 2 || got[0] != "DELETE /issues/2/assignees" || !slices.ContainsFunc(got[1:], func(w string) bool { return strings.Contains(w, " /issues/1/") }) {
		t.Errorf("the pass wrote %q; want issue 2's unassign first, then the run's writes to issue 1", got)
	}
	if g.runs() != 1 {
		t.Errorf("claude ran %d times; want once, on issue 1", g.runs())
	}
	assignWant(t, f, "the pass", nil)
}

// A send-back whose planner run fails leaves the epic at planning, waiting
// on nobody, so mertenvg is unassigned in that pass, after the run.
func TestAssignSendBackRunFails(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	// The fake claude has no output for run 2, so that run fails.
	l, answer := assignSendBackLoop(t, f, planReviewRunOrigin(t), t.TempDir())
	l.step("the send-back", 2, assignSendBackWrites(answer, "DELETE /issues/1/assignees")...)
	l.labels("the send-back", 1, "stage:planning", "type:epic")
	assignWant(t, f, "the send-back", nil)
}
