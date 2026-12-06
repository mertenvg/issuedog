package daemon_test

import (
	"fmt"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// A plan comment made dirty (#315): its move to planned no longer counts,
// but once its children are created, the issue stays at planned, as its
// label shows, with the move recorded again in an App comment of its own,
// and no state error. The record is no plan revision, so nothing is
// created or changed from it. Made dirty before its children are all
// created, the plan can't create them, so the issue goes back to planning
// instead, for a new plan (#1111).
// approvePass's trust knows no write collaborator who isn't trusted (it's
// no github.DiscTrust), so mallory's edit holds nothing, and gets the
// record, as the owner's does. plan_dirty_run_test.go has a write
// collaborator's edit, which holds the issue instead.

// planDirtyRecorded is the App's comment recording again the planner's
// move to planned that dirty comment id hid, with seen, the bound of the
// latest move the clean markers show.
func planDirtyRecorded(id, seen int64) string {
	return "A comment of mine was edited without approval, and it held this issue's move to `planned`, so I've recorded the move again here. " +
		"It's no revision of the plan, so no more items are created or changed from it.\n\n" +
		fmt.Sprintf("<!-- issuedog:transition from=planning to=planned event=plan-dirty-%d seen=%d -->", id, seen)
}

// planDirtyReplanned is the App's comment recording the move back to
// planning in place of the planner's move to planned that dirty comment id
// hid before the plan's children were all created, with seen as for
// planDirtyRecorded.
func planDirtyReplanned(id, seen int64) string {
	return "A comment of mine was edited without approval, and it held this issue's move to `planned`, before the plan's items were all created. " +
		"The plan can't be read back from it, so no items can be created from it: this issue goes back to `planning`, and the planner writes a new plan.\n\n" +
		fmt.Sprintf("<!-- issuedog:transition from=planning to=planning event=plan-dirty-%d seen=%d -->", id, seen)
}

// planDirtyCreated is the App's record of plan revision 1's children, #2.
const planDirtyCreated = "I've created the children of plan rev 1:\n- T1 #2: Do it.\n\n<!-- issuedog:created rev=1 children=2 -->"

// planDirtyDisagreed is the state error, keyed by label event key, for
// stage labels labels that disagree with a latest move to stage.
func planDirtyDisagreed(stage state.Stage, labels string, key int64) string {
	return fmt.Sprintf("The stage labels didn't match this issue's latest transition, to `%s`, so I've set them to match. They were: %s.\n\n"+
		"<!-- issuedog:error kind=disagreement key=%d -->", stage, labels, key)
}

// planAtPlanned files issue 1, an epic with body "body", at planning, set
// by the App: label event 9001, comment 1001, revision 1 of its spec, and
// comment 1002, its approval. Comment 1003 is plan revision 1, posted with
// the planner's move to planned. Then it runs more, and forgets the
// writes, so a pass's are counted from 1.
func planAtPlanned(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return filed(nil, func(t testing.TB, f *githubtest.Fake) {
		f.SetType(1, "Epic")
		labelEvent(t, f.AddLabel(1, app, "stage:planning"), 9001)
		post(t, f, 1001, app, revision(1, "body"))
		post(t, f, 1002, app, approvedRev(1, "owner's 👍", "r9", "1001"))
		moveOn(t, f, 1, daemon.Move{To: state.Planned, Trigger: state.TriggerPlanValid, Key: state.Key{Field: "run", ID: "p1"},
			PlanRev: 1, Text: planText(1, 1)}, 1003)
		more(t, f)
		f.ForgetWrites()
	})
}

// planRevised is planAtPlanned with plan revision 1's children
// created, recorded in comment 1004, then the owner's move back to
// planning, by override, in 1005, and plan revision 2, posted with the
// planner's move to planned, in 1006. Then it runs more.
func planRevised(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
		post(t, f, 1004, app, planDirtyCreated)
		post(t, f, 1005, app, "Moved.\n\n<!-- issuedog:transition "+revByOwner+" -->")
		f.RemoveLabel(1, app, "stage:planned")
		f.AddLabel(1, app, "stage:planning")
		moveOn(t, f, 1, daemon.Move{To: state.Planned, Trigger: state.TriggerPlanValid, Key: state.Key{Field: "run", ID: "p2"},
			PlanRev: 2, Text: planText(1, 2)}, 1006)
		more(t, f)
	})
}

// A dirty plan comment at planned, once a record of its children follows
// it, records planning → planned again, keyed by the dirty comment, and
// the issue stays at planned. With no such record, it records planning →
// planning instead, keyed the same way, and the issue goes back to
// planning, as nothing could create its children (#1111).
func TestPlanDirtyStaysAtPlanned(t *testing.T) {
	t.Parallel()
	planned, planning := []string{"stage:planned"}, []string{"stage:planning"}
	for _, tt := range []struct {
		name  string
		setup func(testing.TB) *githubtest.Fake
		want  outcome
	}{
		{"the owner's edit to the plan comment, its children created, leaves the issue at planned",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1004, app, planDirtyCreated)
				f.EditComment(1003, "owner", "### Plan for #1 (rev 1)\n\nT1. Do it better.")
			}),
			outcome{comments: []string{planDirtyRecorded(1003, 1001)}, labels: planned}},
		{"so does an edit by someone untrusted that holds nothing",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1004, app, planDirtyCreated)
				f.EditComment(1003, "mallory", "Mine now.")
			}),
			outcome{comments: []string{planDirtyRecorded(1003, 1001)}, labels: planned}},
		{"the owner's edit to the plan comment before its children are created sends the issue back to planning",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				f.EditComment(1003, "owner", "### Plan for #1 (rev 1)\n\nT1. Do it better.")
			}),
			outcome{comments: []string{planDirtyReplanned(1003, 1001)}, labels: planning}},
		{"so does an edit by someone untrusted that holds nothing",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) { f.EditComment(1003, "mallory", "Mine now.") }),
			outcome{comments: []string{planDirtyReplanned(1003, 1001)}, labels: planning}},
		// A revision's plan comment counts only a record of its children
		// after the move back to planning, not the first plan's (planned).
		{"a revision's plan comment made dirty before the revision is applied sends the issue back to planning",
			planRevised(func(t testing.TB, f *githubtest.Fake) { f.EditComment(1006, "owner", "Edited.") }),
			outcome{comments: []string{planDirtyReplanned(1006, 1005)}, labels: planning}},
		{"a revision's plan comment made dirty once the revision is applied leaves the issue at planned",
			planRevised(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1007, app, "I've created the children of plan rev 2:\n- T1 #2: Do it.\n\n<!-- issuedog:created rev=2 children=2 -->")
				f.EditComment(1006, "owner", "Edited.")
			}),
			outcome{comments: []string{planDirtyRecorded(1006, 1005)}, labels: planned}},
		// A record of the children that's dirty counts for nothing, as
		// Derive skips it.
		{"a dirty record of its children sends the issue back to planning too",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1004, app, planDirtyCreated)
				f.EditComment(1004, "owner", "Edited.")
				f.EditComment(1003, "owner", "Edited.")
			}),
			outcome{comments: []string{planDirtyReplanned(1004, 1001)}, labels: planning}},
		// The edited text is never read: a forged move on to closed, in
		// the dirty comment, moves nothing.
		{"a move forged in the edit isn't read",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				f.EditComment(1003, "owner", planText(1, 1)+"\n\n<!-- issuedog:transition from=planned to=closed reason=completed event=p1003 -->")
			}),
			outcome{comments: []string{planDirtyReplanned(1003, 1001)}, labels: planning}},
		{"a record made dirty in turn is recorded again",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1004, app, planDirtyCreated)
				f.EditComment(1003, "owner", "Edited.")
				post(t, f, 1005, app, planDirtyRecorded(1003, 1001))
				f.EditComment(1005, "owner2", "Edited too.")
			}),
			outcome{comments: []string{planDirtyRecorded(1005, 1001)}, labels: planned}},
		// Only a dirty comment counts: a deleted plan comment leaves no
		// edit to point at, and the disagreement stands, as before, though
		// a later App comment is still there.
		{"a deleted plan comment still disagrees",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1004, app, "Noted.")
				f.DeleteCommentBy("owner", 1003)
			}),
			outcome{comments: []string{planDirtyDisagreed(state.Planning, "`stage:planned`", 9003)}, labels: []string{"stage:planning"}}},
		// But a dirty App comment after the move to planning keys the
		// record, though the plan comment was deleted (SPEC §5.1): the
		// label shows the App's move to planned all the same.
		{"a deleted plan comment, with a dirty App comment after it, is recorded again",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1004, app, planDirtyCreated)
				post(t, f, 1005, app, "Noted.")
				f.EditComment(1005, "owner", "Edited.")
				f.DeleteCommentBy("owner", 1003)
			}),
			outcome{comments: []string{planDirtyRecorded(1005, 1001)}, labels: planned}},
		{"a deleted plan comment, with a dirty App comment after it and no children created, goes back to planning",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1004, app, "Noted.")
				f.EditComment(1004, "owner", "Edited.")
				f.DeleteCommentBy("owner", 1003)
			}),
			outcome{comments: []string{planDirtyReplanned(1004, 1001)}, labels: planning}},
		// Nor does a dirty comment that isn't the App's: only an App
		// comment can have held the App's move.
		{"a deleted plan comment, with someone else's comment dirty after it, still disagrees",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1004, "owner", "Noted.")
				f.EditComment(1004, "mallory", "Mine now.")
				f.DeleteCommentBy("owner", 1003)
			}),
			outcome{comments: []string{planDirtyDisagreed(state.Planning, "`stage:planned`", 9003)}, labels: []string{"stage:planning"}}},
		// A type the table has no move to planned for gets no record, and
		// no state error of its own, so step 1 doesn't fail on every pass:
		// the disagreement stands, as before.
		{"a type with no move to planned still disagrees",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				f.EditComment(1003, "owner", "Edited.")
				f.SetType(1, "Task")
			}),
			outcome{comments: []string{planDirtyDisagreed(state.Planning, "`stage:planned`", 9003)}, labels: []string{"stage:planning"}}},
		// An owner's override wins, as before: it's recorded, and
		// nothing else is.
		{"the owner's override after the edit wins",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				f.EditComment(1003, "owner", "Edited.")
				f.RemoveLabel(1, "owner", "stage:planned")
				f.AddLabel(1, "owner", "stage:planned")
			}),
			outcome{comments: []string{overridden(state.Planned, "from=planning to=planned by=owner event=9005")}, labels: planned}},
	} {
		t.Run(tt.name, func(t *testing.T) { check(t, tt.setup, approvePass(t), tt.want) })
	}
}

// planResumeDirty is planHeld by /hold, then the owner's /resume, comment
// 1007, applied by a pass, in comment 1008, which the owner then edits, so
// it's dirty, then more.
func planResumeDirty(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return planHeld(true, func(t testing.TB, f *githubtest.Fake) {
		f.AddComment(1, "owner", "/resume")
		if err := resolvePass(t, 1)(f); err != nil {
			t.Fatal(err)
		}
		if id := discRunFind(t, f, 1, "Resumed by"); id != 1008 {
			t.Fatalf("the /resume's move is in comment %d; want 1008", id)
		}
		f.EditComment(1008, "owner", "Resumed, edited.")
		more(t, f)
	})
}

// The App's comment applying a /resume, back to plan-review from held,
// made dirty: plan review is no longer a stage, so reviewDirtyRestore
// doesn't record the move again, as it did before plan review ended
// (#485). The label disagrees with the latest move the clean markers show,
// the hold, as with any other dirty move, so the disagreement is reported
// and the label set back to held, and the pass after writes nothing
// (resolveCheck). So does a /resume back to planning, before the planner's
// move to plan-review, as it always did.
func TestPlanDirtyResume(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		setup func(testing.TB) *githubtest.Fake
		want  issueWant
	}{
		{"the owner's edit to the /resume's move back to plan-review disagrees",
			planResumeDirty(func(testing.TB, *githubtest.Fake) {}),
			issueWant{[]string{"stage:held", "type:epic"}, []string{errCC(planDirtyDisagreed(state.Held, "`stage:plan-review`", 9008), "owner")}}},
		{"a /resume back to planning, with the plan after it, still disagrees",
			planDirtyResumedToPlanning,
			issueWant{[]string{"stage:held"}, []string{errCC(planDirtyDisagreed(state.Held, "`stage:plan-review`", 9008), "owner")}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			resolveCheck(t, tt.setup, 1, func(*githubtest.Fake) issueWant { return tt.want })
		})
	}
}

// planDirtyResumedToPlanning files issue 1, the owner's epic with body
// "body", held from planning and resumed back there, then at plan-review
// by the planner's move: spec revision 1 (comment 1001), approved by the
// owner's 👍 (reaction 1002, marker 1003), the owner's /hold (1004), 👍'd
// by the App, and its move (1006), the owner's /resume (1007), 👍'd too,
// and its move (1009), and plan revision 1 (1010). The App moved the
// labels with each move, plan-review's in event 9008. Then the owner edits
// the /resume's move and the plan comment, so the markers left show the
// hold, from planning.
func planDirtyResumedToPlanning(t testing.TB) *githubtest.Fake {
	return filed(nil, func(t testing.TB, f *githubtest.Fake) {
		f.SetType(1, "Epic")
		f.AddLabel(1, app, "stage:spec-review")
		post(t, f, 1001, app, revision(1, "body"))
		f.AddReaction(1001, "owner", "+1")
		post(t, f, 1003, app, approvedRev(1, "owner's 👍", "r1002", "1001"))
		f.AddLabel(1, app, "stage:planning")
		f.RemoveLabel(1, app, "stage:spec-review")
		post(t, f, 1004, "owner", "/hold")
		f.AddReaction(1004, app, "+1")
		post(t, f, 1006, app, moved("On hold by owner, from `planning`.", "from=planning to=held at=planning reason=owner cmd=1004 seen=1001"))
		f.AddLabel(1, app, "stage:held")
		f.RemoveLabel(1, app, "stage:planning")
		post(t, f, 1007, "owner", "/resume")
		f.AddReaction(1007, app, "+1")
		post(t, f, 1009, app, moved("Resumed by owner, back to `planning`.", "from=held to=planning cmd=1007 seen=1001"))
		f.AddLabel(1, app, "stage:planning")
		f.RemoveLabel(1, app, "stage:held")
		post(t, f, 1010, app, revisePlanComment(1, "1009"))
		labelEvent(t, f.AddLabel(1, app, "stage:plan-review"), 9008)
		f.RemoveLabel(1, app, "stage:planning")
		f.EditComment(1009, "owner", "Edited.")
		f.EditComment(1010, "owner", "Edited.")
	})(t)
}
