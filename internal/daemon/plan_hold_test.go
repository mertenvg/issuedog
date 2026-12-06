package daemon_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// Plan review across a hold (#271, SPEC §6.4): /approve, /revise and a 👍
// on a plan revision, given while the issue is held from plan-review,
// wait (state.Command.Waits). Plan review is no longer a stage, so once
// the issue is back at plan-review, by /resume or by the interviewer's
// unchanged move, none of them approves the plan or sends it back: an
// /approve or a /revise is rejected there, as at any stage but
// spec-review, and a 👍 on the plan comment approves nothing. Nor does the
// interviewer's move back say a plan revision still stands. Instead
// PlanReviewEndedVisit, which the loop runs right after step 1, moves the
// issue on: to planned with plan revision 1 while it matches its hash,
// else to planning for a new plan. After a discussion hold, the
// interviewer gets no /revise that waited as its revision notes, as it
// would after a hold from spec-review (ivHoldRevises): its move names
// none, and the /revise waits for a stage where it's applied or rejected
// as usual.

// planHoldMallory is mallory's comment that holds the issue for
// discussion.
const planHoldMallory = "Should T1 come later?"

// planHoldAt files issue 1 on f, the owner's epic "Quotes" with body
// "body", typed by the owner's label, at plan-review: revision 1 of its
// spec in comment 1001, its approval in 1002, and plan revision 1 in 1003,
// posted with the planner's move. Then the owner's /hold, if owner, or
// else mallory's comment, is comment 1004, and a pass holds the issue from
// plan-review (resolvePass), in comment 1005.
func planHoldAt(t testing.TB, f *githubtest.Fake, owner bool) {
	t.Helper()
	n := f.AddIssue("owner", "Quotes", "body")
	f.AddLabel(n, "owner", "type:epic")
	f.AddLabel(n, app, "stage:planning")
	post(t, f, 1001, app, revision(1, "body"))
	post(t, f, 1002, app, approvedRev(1, "owner's 👍", "r9", "1001"))
	postPlan(t, f, n, 1, 1003)
	if owner {
		post(t, f, 1004, "owner", "/hold")
	} else {
		post(t, f, 1004, "mallory", planHoldMallory)
	}
	if err := resolvePass(t, n)(f); err != nil {
		t.Fatal(err)
	}
	cs := ivHoldComments(t, f)
	if hold := cs[len(cs)-1]; hold.ID != 1005 || !strings.Contains(hold.Body, "to=held at=plan-review") {
		t.Fatalf("newest comment %d %q; want the hold at plan-review in 1005", hold.ID, hold.Body)
	}
}

// planHeld is planHoldAt on a new fake, then do, with the writes
// forgotten.
func planHeld(owner bool, do func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return func(t testing.TB) *githubtest.Fake {
		f := newFake(t)
		planHoldAt(t, f, owner)
		do(t, f)
		f.ForgetWrites()
		return f
	}
}

// planHoldResumed is the move out of a hold from plan-review back to it by
// the /resume in comment cmd.
func planHoldResumed(cmd int64) string {
	return moved("Resumed by `/resume`, back to `plan-review`.", fmt.Sprintf("from=held to=plan-review cmd=%d seen=1003", cmd))
}

// planHoldChanged edits plan revision 1's comment as the App, so it no
// longer matches its hash, but isn't dirty.
func planHoldChanged(f *githubtest.Fake) {
	f.EditComment(1003, app, strings.Replace(planComment(1, 1), "Do it.", "Do it now.", 1))
}

// planHoldWrongStage is the App's reply rejecting body, an /approve or a
// /revise in comment id, at stage, as it applies only at spec-review.
func planHoldWrongStage(body string, id int64, stage string) string {
	return rejected(body, fmt.Sprintf("wrong stage: `%s` applies only at `spec-review`, and this issue is at `%s`", strings.Fields(body)[0], stage),
		strconv.FormatInt(id, 10))
}

// planHoldEnded runs PlanReviewEndedVisit on issue 1 of f, at plan-review,
// as the loop does right after step 1, and fails t unless it moves the
// epic on: to planned with plan revision 1, or, once changed, as that
// revision's comment no longer matches its hash, to planning. A second
// visit writes nothing.
func planHoldEnded(t testing.TB, f *githubtest.Fake, changed bool) {
	t.Helper()
	visit := func() {
		t.Helper()
		c := f.Client(t)
		s, err := c.Snapshot(context.Background(), "o", "r", 1)
		if err != nil {
			t.Fatal(err)
		}
		st := &daemon.Step{Applier: &daemon.Applier{Client: c, Owner: "o", Repo: "r", AppSlug: slug}, Trust: discTrust{}}
		if err := st.PlanReviewEndedVisit(context.Background(), s); err != nil {
			t.Fatal(err)
		}
	}
	if l := ivLabels(f, 1); !slices.Equal(l, []string{"stage:plan-review", "type:epic"}) {
		t.Fatalf("labels %q before the visit; want plan-review", l)
	}
	visit()
	to, fields := "planned", fmt.Sprintf("rev=1 body=%s event=o", planHash(1, 1))
	if changed {
		to, fields = "planning", "event=o"
	}
	if l, c := ivLabels(f, 1), newestComment(f, 1); !slices.Equal(l, []string{"stage:" + to, "type:epic"}) ||
		!strings.HasPrefix(c, "Plan review is no longer a stage") || !strings.Contains(c, "from=plan-review to="+to+" "+fields) {
		t.Errorf("labels %q, newest comment %q; want PlanReviewEndedVisit's move to %s", l, c, to)
	}
	writes := len(f.Writes())
	visit()
	if w := f.Writes(); len(w) != writes {
		t.Errorf("a second visit wrote %+v; want nothing", w[writes:])
	}
}

// planHoldWritesNothing runs resolvePass on f, failing t unless it writes
// nothing and leaves the issue held.
func planHoldWritesNothing(t *testing.T, f *githubtest.Fake) {
	t.Helper()
	if err := resolvePass(t, 1)(f); err != nil {
		t.Fatal(err)
	}
	if w := f.Writes(); len(w) != 0 {
		t.Errorf("a pass while held wrote %+v; want nothing", w)
	}
	if l := f.State().Issues[0].Labels; !slices.Contains(l, "stage:held") {
		t.Errorf("labels %q; want the issue still held", l)
	}
}

// While the issue is held from plan-review by /hold, an /approve, a
// /revise and a 👍 on the plan revision wait: a pass neither applies nor
// rejects them, and writes nothing, even once the plan comment no longer
// matches its hash. So does a 👍 while it's held for discussion: a
// trusted comment there counters mallory's, which ends the hold, so the
// commands wait at the clarifying after it (TestPlanHoldWaitsAtClarifying).
func TestPlanHoldWaits(t *testing.T) {
	t.Parallel()
	thumb := func(t testing.TB, f *githubtest.Fake) { f.AddReaction(1003, "owner", "+1") }
	for _, tt := range []struct {
		name  string
		owner bool
		do    func(t testing.TB, f *githubtest.Fake)
	}{
		{"/approve", true, func(t testing.TB, f *githubtest.Fake) { f.AddComment(1, "owner", "/approve") }},
		{"/approve on a changed plan", true, func(t testing.TB, f *githubtest.Fake) {
			planHoldChanged(f)
			f.AddComment(1, "owner", "/approve")
		}},
		{"/revise", true, func(t testing.TB, f *githubtest.Fake) { f.AddComment(1, "owner", "/revise split T1") }},
		{"a 👍", true, thumb},
		{"a 👍 during a discussion hold", false, thumb},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := planHeld(tt.owner, tt.do)(t)
			planHoldWritesNothing(t, f)
			for _, c := range f.State().Issues[0].Comments[5:] {
				if len(c.Reactions) != 0 {
					t.Errorf("reactions on %q: %q; want none while it waits", c.Body, c.Reactions)
				}
			}
		})
	}
}

// planHoldResumeCases are the holds from plan-review that /resume ends,
// with or without plan revision 1's comment changed since, so it no longer
// matches its hash.
var planHoldResumeCases = []struct {
	name           string
	owner, changed bool
}{
	{"/hold, the hash matches", true, false},
	{"/hold, the plan changed", true, true},
	{"a discussion hold, the hash matches", false, false},
	{"a discussion hold, the plan changed", false, true},
}

// An /approve posted while held from plan-review waits, and once /resume
// takes the issue back to plan-review, in the same pass, it's rejected
// there, as an /approve applies only at spec-review, whether or not plan
// revision 1 still matches its hash, so it approves nothing. The /resume's
// move says no plan revision stands, and PlanReviewEndedVisit then moves
// the issue on. Under /hold, the /approve comes first, to show it waits;
// under a discussion hold, the /resume does, as an /approve before it
// would counter mallory's comment (TestResolveCounterThenResume).
func TestPlanHoldApproveAfterResume(t *testing.T) {
	t.Parallel()
	for _, tt := range planHoldResumeCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var approve, resume int64
			setup := planHeld(tt.owner, func(t testing.TB, f *githubtest.Fake) {
				if tt.changed {
					planHoldChanged(f)
				}
				if tt.owner {
					approve = f.AddComment(1, "owner", "/approve")
					resume = f.AddComment(1, "owner", "/resume")
				} else {
					resume = f.AddComment(1, "owner", "/resume")
					approve = f.AddComment(1, "owner", "/approve")
				}
			})
			resolveCheck(t, setup, 1, func(*githubtest.Fake) issueWant {
				return issueWant{[]string{"stage:plan-review", "type:epic"}, []string{planHoldResumed(resume),
					planHoldWrongStage("/approve", approve, "plan-review")}}
			})
			planHoldEnded(t, run(t, setup, resolvePass(t, 1)), tt.changed)
		})
	}
}

// A trusted 👍 on plan revision 1, given while held from plan-review,
// approves nothing once /resume takes the issue back there, whether or not
// the revision still matches its hash: the issue stays at plan-review, and
// PlanReviewEndedVisit then moves it on, by no 👍.
func TestPlanHoldThumbAfterResume(t *testing.T) {
	t.Parallel()
	for _, tt := range planHoldResumeCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var resume int64
			setup := planHeld(tt.owner, func(t testing.TB, f *githubtest.Fake) {
				if tt.changed {
					planHoldChanged(f)
				}
				f.AddReaction(1003, "owner", "+1")
				resume = f.AddComment(1, "owner", "/resume")
			})
			resolveCheck(t, setup, 1, func(*githubtest.Fake) issueWant {
				return issueWant{[]string{"stage:plan-review", "type:epic"}, []string{planHoldResumed(resume)}}
			})
			planHoldEnded(t, run(t, setup, resolvePass(t, 1)), tt.changed)
		})
	}
}

// A /revise posted while held from plan-review waits, and once /resume
// takes the issue back there, in the same pass, it's rejected, as a
// /revise applies only at spec-review, so it sends nothing back.
// PlanReviewEndedVisit then moves the issue to planned with plan revision
// 1, which the /revise didn't send back.
func TestPlanHoldReviseAfterResume(t *testing.T) {
	t.Parallel()
	for name, owner := range map[string]bool{"/hold": true, "a discussion hold": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var revise, resume int64
			setup := planHeld(owner, func(t testing.TB, f *githubtest.Fake) {
				if owner {
					revise = f.AddComment(1, "owner", "/revise split T1")
					resume = f.AddComment(1, "owner", "/resume")
				} else {
					resume = f.AddComment(1, "owner", "/resume")
					revise = f.AddComment(1, "owner", "/revise split T1")
				}
			})
			resolveCheck(t, setup, 1, func(*githubtest.Fake) issueWant {
				return issueWant{[]string{"stage:plan-review", "type:epic"}, []string{planHoldResumed(resume),
					planHoldWrongStage("/revise split T1", revise, "plan-review")}}
			})
			planHoldEnded(t, run(t, setup, resolvePass(t, 1)), false)
		})
	}
}

// planHoldDisc files issue 1 on f held for discussion from plan-review
// (planHoldAt), and resolves the discussion by the owner's 👍 on
// mallory's comment, then runs more, with the writes forgotten.
func planHoldDisc(t testing.TB, f *githubtest.Fake, more func(f *githubtest.Fake)) {
	t.Helper()
	planHoldAt(t, f, false)
	f.AddReaction(1004, "owner", "+1")
	if more != nil {
		more(f)
	}
	f.ForgetWrites()
}

// planHoldUnchanged is the start of the interviewer's unchanged move back
// to plan-review, after which come its message, if any, then its marker:
// no plan revision stands, and no cc line asks the owner for anything.
const planHoldUnchanged = "Nothing in the discussion during the hold changes this issue, so it goes back to `plan-review`.\n\n"

// planHoldUnchangedMove fails t unless body, the newest comment, is the
// interviewer's unchanged move back to plan-review with message, if any,
// and no line on a plan revision that still stands, nor a cc line.
func planHoldUnchangedMove(t testing.TB, body, message string) {
	t.Helper()
	want := planHoldUnchanged
	if message != "" {
		want += message + "\n\n"
	}
	want += "<!-- issuedog:transition "
	if !strings.HasPrefix(body, want) || strings.Contains(body, "still stands") || strings.Contains(body, "cc @owner") {
		t.Errorf("the unchanged move =\n%s\nwant it to start\n%s\nwith no revision that stands, nor a cc line", body, want)
	}
}

// planHoldNew is a rig on f with ivHoldRig, whose fake claude returns
// unchanged.
func planHoldNew(t *testing.T, f *githubtest.Fake) *rig {
	t.Helper()
	return ivHoldNew(t, f, map[string]any{"outcome": "unchanged"})
}

// After a discussion hold from plan-review where nothing changed, the
// interviewer's unchanged move takes the issue back to plan-review, in the
// same pass the discussion ends, with origin and no revision. Its comment
// names no plan revision that still stands, as nothing approves one, and
// has no cc line. The pass after makes no write and no run, and nor does
// one after a 👍 on plan revision 1, which approves nothing:
// PlanReviewEndedVisit then moves the issue to planned with that revision.
// The unchanged pass is safe to replay.
func TestPlanHoldUnchanged(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	planHoldDisc(t, f, nil)
	g := planHoldNew(t, f)
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	body := newestComment(f, 1)
	planHoldUnchangedMove(t, body, "")
	ivHoldFields(t, ivHoldMove(t, body), map[string]string{"from": "clarifying", "to": "plan-review", "run": "run1", "origin": "plan-review",
		"rev": "", "body": "", "cmd": ""})
	if l := ivLabels(f, 1); !slices.Equal(l, []string{"stage:plan-review", "type:epic"}) || g.runs() != 1 {
		t.Errorf("labels %q after %d runs; want plan-review after one", l, g.runs())
	}
	writes := len(f.Writes())
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	if w := f.Writes(); len(w) != writes || g.runs() != 1 {
		t.Errorf("a second pass wrote %+v with %d runs; want nothing, after one run", w[writes:], g.runs())
	}
	f.AddReaction(1003, "owner", "+1")
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	if w := f.Writes(); len(w) != writes || g.runs() != 1 {
		t.Errorf("a pass after the 👍 wrote %+v with %d runs; want nothing: the 👍 approves nothing", w[writes:], g.runs())
	}
	planHoldEnded(t, f, false)
	replayRuns(t, func(tb testing.TB, f *githubtest.Fake, _ string) { planHoldDisc(tb, f, nil) }, func(g *rig) {
		ivHoldRig(g)
		g.claude(ivResult(t, map[string]any{"outcome": "unchanged"}), 0)
	})
}

// Once plan revision 1 no longer matches its hash, the unchanged move is
// the same, naming no revision that stands and with no cc line, and
// PlanReviewEndedVisit then moves the issue to planning for a new plan.
func TestPlanHoldUnchangedNoneStands(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	planHoldDisc(t, f, planHoldChanged)
	g := planHoldNew(t, f)
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	planHoldUnchangedMove(t, newestComment(f, 1), "")
	planHoldEnded(t, f, true)
}

// planHoldReacted fails t if issue 1's comment with body has any reaction:
// a waiting command has neither the App's 👍 nor its 👎.
func planHoldReacted(t testing.TB, f *githubtest.Fake, body string) {
	t.Helper()
	found := false
	for _, c := range f.State().Issues[0].Comments {
		if c.Body == body {
			found = true
			if len(c.Reactions) != 0 {
				t.Errorf("reactions on %q: %q; want none while it waits", body, c.Reactions)
			}
		}
	}
	if !found {
		t.Errorf("no comment on #1 is %q", body)
	}
}

// planHoldCommands are the commands posted while held for discussion from
// plan-review, by the owner: each counters mallory's comment, so the
// issue leaves its hold for clarifying in the next pass.
var planHoldCommands = []struct {
	name, body string
	changed    bool // the plan comment no longer matches its hash
}{
	{"/approve", "/approve", false},
	{"/approve on a changed plan", "/approve", true},
	{"/revise", "/revise split T1", false},
}

// At the clarifying after a discussion hold from plan-review, an /approve
// or a /revise posted during the hold still waits: the pass that ends the
// hold neither applies nor rejects it, and gives it no reaction, and the
// pass after writes nothing (resolveCheck).
func TestPlanHoldWaitsAtClarifying(t *testing.T) {
	t.Parallel()
	for _, tt := range planHoldCommands {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var cmd int64
			setup := planHeld(false, func(t testing.TB, f *githubtest.Fake) {
				if tt.changed {
					planHoldChanged(f)
				}
				cmd = f.AddComment(1, "owner", tt.body)
			})
			resolveCheck(t, setup, 1, func(f *githubtest.Fake) issueWant {
				return issueWant{[]string{"stage:clarifying", "type:epic"}, []string{ivHoldLeaveText("`owner`", "plan-review",
					fmt.Sprintf("from=held to=clarifying at=plan-review origin=plan-review event=h1005 resolved=%d seen=1003", resolveCommentAt(t, f, 1, cmd)))}}
			})
			planHoldReacted(t, run(t, setup, resolvePass(t, 1)), tt.body)
		})
	}
}

// planHoldBack is a setup of issue 1 held for discussion from plan-review
// (planHoldDisc), with more during the hold, then a pass of the rig on t,
// whose interviewer returns unchanged, back to plan-review, with the
// writes forgotten. It fails tb unless more's command, if body is set,
// still waits, with no reaction, and the interviewer's move names none.
func planHoldBack(t *testing.T, body string, more func(f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return func(tb testing.TB) *githubtest.Fake {
		f := newFake(tb)
		planHoldDisc(tb, f, more)
		if err := planHoldNew(t, f).work(1); err != nil {
			tb.Fatal(err)
		}
		move := newestComment(f, 1)
		if !strings.HasPrefix(move, "Nothing in the discussion during the hold changes this issue") {
			tb.Fatalf("newest comment %q; want the interviewer's unchanged move", move)
		}
		ivHoldFields(tb, ivHoldMove(tb, move), map[string]string{"to": "plan-review", "origin": "plan-review", "cmd": ""})
		if body != "" {
			planHoldReacted(tb, f, body)
		}
		f.ForgetWrites()
		return f
	}
}

// After the interviewer's unchanged move back to plan-review, the next
// pass handles what waited through the hold, and approves nothing
// (resolveCheck: under Replay, and a second pass writes nothing):
//   - an /approve is rejected, as it applies only at spec-review, whether
//     or not plan revision 1 still matches its hash;
//   - a trusted 👍 on plan revision 1 approves nothing, and writes
//     nothing.
//
// The issue stays at plan-review, and PlanReviewEndedVisit then moves it
// on. A /revise is among them too (TestPlanHoldReviseUnchanged).
func TestPlanHoldAfterUnchanged(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		body    string // the command posted during the hold, if any
		changed bool
	}{
		{"/approve", "/approve", false},
		{"/approve on a changed plan", "/approve", true},
		{"a 👍", "", false},
		{"a 👍 on a changed plan", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var cmd int64
			setup := planHoldBack(t, tt.body, func(f *githubtest.Fake) {
				if tt.changed {
					planHoldChanged(f)
				}
				if tt.body != "" {
					cmd = f.AddComment(1, "owner", tt.body)
				} else {
					f.AddReaction(1003, "owner", "+1")
				}
			})
			resolveCheck(t, setup, 1, func(*githubtest.Fake) issueWant {
				want := issueWant{labels: []string{"stage:plan-review", "type:epic"}}
				if tt.body != "" {
					want.comments = []string{planHoldWrongStage(tt.body, cmd, "plan-review")}
				}
				return want
			})
			planHoldEnded(t, run(t, setup, resolvePass(t, 1)), tt.changed)
		})
	}
}

// planHoldRevise is the owner's /revise posted during the discussion hold
// from plan-review.
const planHoldRevise = "/revise split T1"

// planHoldRevised is planHoldDisc with the owner's /revise during the
// hold.
func planHoldRevised(t testing.TB, f *githubtest.Fake) {
	t.Helper()
	planHoldDisc(t, f, func(f *githubtest.Fake) { f.AddComment(1, "owner", planHoldRevise) })
}

// planHoldReviseReactions fails t unless the /revise has the reactions
// want, in order.
func planHoldReviseReactions(t testing.TB, f *githubtest.Fake, want ...string) {
	t.Helper()
	for _, c := range f.State().Issues[0].Comments {
		if c.Body == planHoldRevise && !slices.Equal(c.Reactions, want) {
			t.Errorf("reactions on the /revise %q; want %q", c.Reactions, want)
		}
	}
}

// planHoldReplay checks under Replay a pass of passes rig works on issue
// 1, set up by setup, with ivHoldRig, whose fake claude prints out, as
// replayRuns does for one: a /revise that waited through a hold from
// plan-review is handled in the work after the interviewer's move, so the
// pass that gets the issue back to a stage takes two.
func planHoldReplay(t *testing.T, setup func(testing.TB, *githubtest.Fake), out map[string]any, passes int) {
	t.Helper()
	o := newOrigin(t)
	roots := map[*githubtest.Fake]string{}
	githubtest.Replay(t, func(tb testing.TB) *githubtest.Fake {
		f := newFake(tb)
		roots[f] = t.TempDir()
		setup(tb, f)
		return f
	}, func(f *githubtest.Fake) error {
		g := newRig(t, f, o, roots[f])
		ivHoldRig(g)
		g.claude(ivResult(t, out), 0)
		for range passes {
			if err := g.work(1); err != nil {
				return err
			}
		}
		return nil
	})
}

// The interviewer at the clarifying after a hold from plan-review doesn't
// read a /revise that waited through the hold as its revision notes, as
// it would after a hold from spec-review (TestIvHoldReviseContext): only a
// hold from spec-review hands it one (ivHoldRevises).
func TestPlanHoldReviseNotes(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	planHoldRevised(t, f)
	if err := resolvePass(t, 1)(f); err != nil {
		t.Fatal(err)
	}
	if l := ivLabels(f, 1); !slices.Equal(l, []string{"stage:clarifying", "type:epic"}) {
		t.Fatalf("labels %q; want clarifying after the hold", l)
	}
	files := ivContext(t, ivDaemon(t, f, newOrigin(t)), 1)
	if in := files["input.md"]; strings.Contains(in, planHoldRevise) || strings.Contains(in, "a `/revise` that waited through the hold") {
		t.Errorf("input.md has the /revise as revision notes:\n%s", in)
	}
}

// After unchanged, the /revise that waited through the hold from
// plan-review isn't the interviewer's: the move names no cmd, and gives it
// no reaction, nor says a plan revision still stands. The next pass, at
// plan-review, rejects it, as a /revise applies only at spec-review, so it
// sends nothing back; the pass after writes nothing, and
// PlanReviewEndedVisit then moves the issue to planned with plan revision
// 1. The unchanged pass and the next are safe to replay.
func TestPlanHoldReviseUnchanged(t *testing.T) {
	t.Parallel()
	out := map[string]any{"outcome": "unchanged", "message": "T1 is as small as it gets."}
	f := newFake(t)
	planHoldRevised(t, f)
	g := ivHoldNew(t, f, out)
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	id := ivHoldFind(t, f, planHoldRevise)
	body := newestComment(f, 1)
	planHoldUnchangedMove(t, body, "T1 is as small as it gets.")
	ivHoldFields(t, ivHoldMove(t, body), map[string]string{"from": "clarifying", "to": "plan-review", "run": "run1", "origin": "plan-review",
		"cmd": ""})
	planHoldReviseReactions(t, f)
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	if c := newestComment(f, 1); c != planHoldWrongStage(planHoldRevise, id, "plan-review") {
		t.Errorf("newest comment %q; want the /revise rejected at plan-review", c)
	}
	planHoldReviseReactions(t, f, app+" -1")
	writes := len(f.Writes())
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	if w := f.Writes(); len(w) != writes || g.runs() != 1 {
		t.Errorf("a pass at plan-review wrote %+v with %d runs; want nothing", w[writes:], g.runs())
	}
	planHoldEnded(t, f, false)
	planHoldReplay(t, func(tb testing.TB, f *githubtest.Fake) { planHoldRevised(tb, f) }, out, 2)
}

// A /revise that waited through a hold from plan-review, when the
// interviewer rewrites the spec instead, isn't named by its spec move,
// which gives it no reaction: it waits on, and at spec-review, the next
// pass applies it as usual, sending the new spec back to clarifying with
// it as the notes, and 👍s it.
func TestPlanHoldReviseSpec(t *testing.T) {
	t.Parallel()
	out := ivSpec()
	out["message"] = "The split you asked for needs a spec change first: quotes expire now."
	f := newFake(t)
	planHoldRevised(t, f)
	g := ivHoldNew(t, f, out)
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	id := ivHoldFind(t, f, planHoldRevise)
	ivHoldFields(t, ivHoldMove(t, newestComment(f, 1)), map[string]string{"from": "clarifying", "to": "spec-review", "run": "run1",
		"origin": "plan-review", "cmd": ""})
	planHoldReviseReactions(t, f)
	if l := ivLabels(f, 1); !slices.Equal(l, []string{"stage:spec-review", "type:epic"}) {
		t.Errorf("labels %q; want spec-review", l)
	}
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	ivHoldFind(t, f, fmt.Sprintf("The spec is sent back for revision, with owner's comment as the notes.\n\n"+
		"<!-- issuedog:transition from=spec-review to=clarifying cmd=%d seen=%d -->", id, id))
	planHoldReviseReactions(t, f, app+" +1")
}
