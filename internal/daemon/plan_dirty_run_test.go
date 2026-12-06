package daemon_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// A plan comment made dirty (#315), in a whole run through the real
// Planner and step 1 wired as main wires it (planDirtyRunAlone). Every
// valid plan moves its issue straight to planned now, so it's the move to
// planned that a dirty plan comment hides.

// planDirtyRunWorked is the closing line of a plan comment on issue n,
// which moves it to planned, to be worked (planWorkedLine).
func planDirtyRunWorked(n int) string {
	return fmt.Sprintf("This plan is being worked: #%d moves to `planned`, and its items are created in the next pass. "+
		"To overrule a decision in it, comment on this issue naming the decision. To pause the work, post `/hold`.", n)
}

// planDirtyRunAlone is a loop on a fake holding only mertenvg's epic, 1,
// at planning (planReviewRunEpic), whose fake claude prints the golden
// epic plan (planReviewRunOutput), then more, one a run. Its first pass
// creates the digest, 2, and the planner posts plan revision 1, which
// moves the epic to planned, its items not created yet. It returns the
// loop, plan revision 1's comment, and the ID of the spec's approval,
// which put the epic at planning.
func planDirtyRunAlone(t *testing.T, more ...map[string]any) (*planReviewRunLoop, github.Comment, int64) {
	t.Helper()
	f := newFake(t)
	f.SetPermission(planReviewRunOwner, "admin")
	epic, entry := planReviewRunEpic(f)
	l := newPlanReviewRunLoop(t, f, append([]map[string]any{planReviewRunOutput(t, nil)}, more...)...)
	l.step("the first pass", 1, "POST /issues", "POST /graphql", "PATCH /issues/2",
		"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planning")
	rev1 := l.newest("plan revision 1", epic)
	if want := fmt.Sprintf("\n\n%s\n\n<!-- issuedog:transition from=planning to=planned rev=1 run=run1 seen=%d -->\n<!-- issuedog:plan-data ",
		planDirtyRunWorked(epic), entry); !strings.HasPrefix(rev1.Body, "### Plan for #1 (rev 1)\n\n") || !strings.Contains(rev1.Body, want) {
		t.Fatalf("plan revision 1 =\n%s\nwant the plan, ending in\n%s", rev1.Body, want)
	}
	l.labels("plan revision 1", epic, "stage:planned", "type:epic")
	return l, rev1, entry
}

// planDirtyRunNoError fails t if any comment on issue 1 carries a state
// error.
func planDirtyRunNoError(t *testing.T, l *planReviewRunLoop, step string) {
	t.Helper()
	for _, c := range l.comments(1) {
		if strings.Contains(c.Body, "<!-- issuedog:error ") {
			t.Errorf("%s: comment %d carries a state error: %q", step, c.ID, c.Body)
		}
	}
}

// planDirtyRunChildren is the title, body and labels of each issue on f
// after the epic and the digest, the plan's items, as "#<n> <title>
// <labels>: <body>".
func planDirtyRunChildren(f *githubtest.Fake) []string {
	var got []string
	for _, is := range f.State().Issues[2:] {
		got = append(got, fmt.Sprintf("#%d %s %v: %s", is.Number, is.Title, is.Labels, is.Body))
	}
	return got
}

// planDirtyRunRounds runs the passes after S1's, #3's, round 1: the
// planner's run k on S2, #4, then k+1 on S3, #5, each asking its round 1,
// which the pass after lists and assigns, as the rounds of the plan's
// items, filed as the stories (TestPlanReviewRun).
func planDirtyRunRounds(l *planReviewRunLoop, k int) {
	l.t.Helper()
	l.step("S2's round", k, "PATCH /issues/2", "POST /issues/3/assignees", "POST /issues/4/comments")
	l.step("S3's round", k+1, "PATCH /issues/2", "POST /issues/4/assignees", "POST /issues/5/comments")
	l.step("S3's round listed", k+1, "PATCH /issues/2", "POST /issues/5/assignees")
	if got, want := l.digest(2), []string{"#3 Question round p1 3", "#4 Question round p2 1", "#5 Question round p2 1"}; !slices.Equal(got, want) {
		l.t.Errorf("the stories' rounds: items %q; want %q", got, want)
	}
}

// mertenvg's edit of the plan comment makes it dirty, which used to put
// the epic back at planning, with a disagreement, for a planner run of
// its own. Now, once its items are created, the pass records the move to
// planned again (planDirtyRecorded), and notes the edit on the plan
// comment, with no state error and no run, and an unchanged pass costs no
// rate limit. The record is no revision of the plan, so no items are
// created or changed from it: made dirty after the pass that creates
// them, its stories stay as they were, and go on to their planner runs.
// Made dirty before that pass, the plan can't create its items, so the
// pass records the move back to planning in its place
// (planDirtyReplanned), with no state error, and the planner writes a new
// plan in the same pass, whose items the pass after creates (#1111). A
// restart writes nothing.
func TestPlanDirtyRun(t *testing.T) {
	t.Parallel()
	t.Run("before its items are created", func(t *testing.T) {
		t.Parallel()
		out := planReviewRunOutput(t, nil)
		l, rev1, _ := planDirtyRunAlone(t, out)
		f := l.f
		f.EditComment(rev1.ID, planReviewRunOwner, "### Plan for #1 (rev 1)\n\nMine now.")
		l.step("the plan comment made dirty", 2, "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planned",
			fmt.Sprintf("PATCH /issues/comments/%d", rev1.ID),
			"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planning")
		// The record's seen is that of the spec's approval, which put the
		// epic at planning: spec revision 1, the epic's first comment. The
		// new plan's is the record, the newest comment when its run began.
		cs := l.comments(1)
		record := cs[len(cs)-2]
		if want := planDirtyReplanned(rev1.ID, cs[0].ID); record.Body != want {
			t.Errorf("the plan comment made dirty: the record =\n%s\nwant\n%s", record.Body, want)
		}
		l.planComment("the plan comment made dirty", cs[len(cs)-1], 1, 1, 2, record.ID, out)
		l.labels("the plan comment made dirty", 1, "stage:planned", "type:epic")
		planDirtyRunNoError(t, l, "the plan comment made dirty")
		if n := len(f.State().Issues); n != 2 {
			t.Errorf("the plan comment made dirty: %d issues; want the epic and the digest", n)
		}

		l.step("the new plan's items created", 2, "POST /issues", "POST /issues/1/sub_issues", "POST /issues/3/comments",
			"POST /issues", "POST /issues/1/sub_issues", "POST /issues/4/comments",
			"POST /issues", "POST /issues/1/sub_issues", "POST /issues/5/comments",
			"POST /issues/4/dependencies/blocked_by", "POST /issues/5/dependencies/blocked_by", "POST /issues/1/comments")
		if children := planDirtyRunChildren(f); len(children) != 3 {
			t.Errorf("the new plan's items created: %q; want its 3 stories", children)
		}
		l.labels("the new plan's items created", 1, "stage:planned", "type:epic")
		planDirtyRunNoError(t, l, "the new plan's items created")
	})
	t.Run("after its items are created", func(t *testing.T) {
		t.Parallel()
		ask := plGolden(t, "questions")
		l, rev1, _ := planDirtyRunAlone(t, ask, ask, ask)
		f := l.f
		l.step("the plan's items created", 1, "POST /issues", "POST /issues/1/sub_issues", "POST /issues/3/comments",
			"POST /issues", "POST /issues/1/sub_issues", "POST /issues/4/comments",
			"POST /issues", "POST /issues/1/sub_issues", "POST /issues/5/comments",
			"POST /issues/4/dependencies/blocked_by", "POST /issues/5/dependencies/blocked_by", "POST /issues/1/comments")
		children := planDirtyRunChildren(f)
		if len(children) != 3 {
			t.Fatalf("the plan's items created: %q; want its 3 stories", children)
		}

		f.EditComment(rev1.ID, planReviewRunOwner, "### Plan for #1 (rev 1)\n\nMine now.")
		l.step("the plan comment made dirty", 2, "POST /issues/1/comments", fmt.Sprintf("PATCH /issues/comments/%d", rev1.ID), "POST /issues/3/comments")
		if record, want := l.newest("the plan comment made dirty", 1), planDirtyRecorded(rev1.ID, l.comments(1)[0].ID); record.Body != want {
			t.Errorf("the plan comment made dirty: the newest comment =\n%s\nwant\n%s", record.Body, want)
		}
		l.labels("the plan comment made dirty", 1, "stage:planned", "type:epic")
		planDirtyRunNoError(t, l, "the plan comment made dirty")
		planDirtyRunRounds(l, 3)
		if got := planDirtyRunChildren(f); !slices.Equal(got, children) {
			t.Errorf("the stories' rounds: the items =\n%q\nwant them as created\n%q", got, children)
		}
		l.quiet("the stories' rounds")
		l.restart("the end")
	})
}

// mallory, a write collaborator CODEOWNERS doesn't trust, edits the plan
// comment: her edit holds the epic for discussion from planned, as any
// edit of hers to the App's content does (SPEC §6.4), and the move to
// planned isn't recorded again. mertenvg's /resume takes it back to
// planned, by a move of its own, which needs no record either. The plan
// comment is dirty, so no items are created from it.
func TestPlanDirtyRunUntrusted(t *testing.T) {
	t.Parallel()
	l, rev1, _ := planDirtyRunAlone(t)
	f := l.f
	owner := []string{planReviewRunOwner}
	f.EditComment(rev1.ID, "mallory", "Mine now.")
	l.step("mallory's edit", 1, "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planned",
		fmt.Sprintf("PATCH /issues/comments/%d", rev1.ID), "PATCH /issues/2", "POST /issues/1/assignees")
	hold := l.newest("mallory's edit", 1)
	if !strings.HasPrefix(hold.Body, "On hold for discussion, from `planned`: `mallory` edited") {
		t.Errorf("mallory's edit: the newest comment =\n%s\nwant the hold", hold.Body)
	}
	l.labels("mallory's edit", 1, "stage:held", "type:epic")
	if got, want := l.digest(2), []string{"#1 Discussion hold p2 1"}; !slices.Equal(got, want) {
		t.Errorf("mallory's edit: items %q; want %q", got, want)
	}
	assignWant(t, f, "mallory's edit", map[int][]string{1: owner})
	l.quiet("held")

	resume := f.AddComment(1, planReviewRunOwner, "/resume")
	l.step("the /resume", 1, "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:held", discRunReact(resume),
		"PATCH /issues/2", "DELETE /issues/1/assignees")
	l.labels("the /resume", 1, "stage:planned", "type:epic")
	cs := l.comments(1)
	if slices.ContainsFunc(cs, func(c github.Comment) bool { return strings.Contains(c.Body, "event=plan-dirty-") }) {
		t.Errorf("the /resume: a move recorded again, in %+v", cs)
	}
	if want := fmt.Sprintf("<!-- issuedog:transition from=held to=planned cmd=%d ", resume); !strings.Contains(cs[len(cs)-1].Body, want) {
		t.Errorf("the /resume: the newest comment =\n%s\nwant the move back to planned, with %q", cs[len(cs)-1].Body, want)
	}
	if n, items := len(f.State().Issues), l.digest(2); n != 2 || len(items) != 0 {
		t.Errorf("the /resume: %d issues, items %q; want the epic and the digest, and nothing waiting", n, items)
	}
	planDirtyRunNoError(t, l, "the /resume")
	l.quiet("resumed")
	l.restart("the end")
}

// mertenvg's epic was held from plan-review before plan review ended: its
// plan revision 1 moved it there (legacyPlanMove), and his /hold, which
// the first pass applies, held it. His /resume takes it back to
// plan-review, and the same pass moves it on to planned, as plan review
// is no longer a stage (PlanReviewEndedVisit), and creates the plan's
// items. Then his edit of the App's comment applying the /resume, which
// at plan-review needed the move back there recorded again (#485), hides
// nothing: the move on to planned is the epic's latest, so the pass only
// notes the edit, with no record, no state error and no item changed, and
// the stories go on to their planner runs. A restart writes nothing.
func TestPlanDirtyRunResume(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.SetPermission(planReviewRunOwner, "admin")
	epic, entry := planReviewRunEpic(f)
	s, err := f.Client(t).Snapshot(context.Background(), "o", "r", epic)
	if err != nil {
		t.Fatal(err)
	}
	out := planReviewRunOutput(t, nil)
	rev1 := legacyPlanMove(t, f, s, daemon.Move{To: state.PlanReview, Trigger: state.TriggerPlanValid, Key: state.Key{Field: "run", ID: "run0"},
		Fields: map[string]string{state.FieldSeen: fmt.Sprint(entry)}, PlanRev: 1, Text: planText(epic, 1), Markers: []github.Marker{changedPlanData(t, out)}})
	hold := f.AddComment(epic, planReviewRunOwner, "/hold")
	ask := plGolden(t, "questions")
	l := newPlanReviewRunLoop(t, f, ask, ask, ask)
	l.step("the /hold", 0, "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:plan-review", discRunReact(hold),
		"POST /issues", "POST /graphql", "PATCH /issues/2")
	l.labels("the /hold", epic, "stage:held", "type:epic")
	l.quiet("held")

	resume := f.AddComment(epic, planReviewRunOwner, "/resume")
	l.step("the /resume", 0, "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:held", discRunReact(resume),
		"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:plan-review",
		"POST /issues", "POST /issues/1/sub_issues", "POST /issues/3/comments",
		"POST /issues", "POST /issues/1/sub_issues", "POST /issues/4/comments",
		"POST /issues", "POST /issues/1/sub_issues", "POST /issues/5/comments",
		"POST /issues/4/dependencies/blocked_by", "POST /issues/5/dependencies/blocked_by", "POST /issues/1/comments")
	l.labels("the /resume", epic, "stage:planned", "type:epic")
	resumed := discRunFind(t, f, epic, "Resumed by")
	cs := l.comments(epic)
	plan := cs[slices.IndexFunc(cs, func(c github.Comment) bool { return c.ID == rev1 })]
	hash := state.BodyHash(plan.Body[:strings.LastIndex(plan.Body, "\n")])
	ended := fmt.Sprintf("Plan review is no longer a stage: revision 1 of the plan is being worked, so this issue moves to `planned`.\n\n"+
		"<!-- issuedog:transition from=plan-review to=planned rev=1 body=%s event=o%d seen=%d -->", hash, resumed, resume)
	if added := l.added(epic); len(added) != 3 || !strings.Contains(added[0], fmt.Sprintf("from=held to=plan-review cmd=%d ", resume)) || added[1] != ended {
		t.Fatalf("the /resume: added %q; want the move back to plan-review, then\n%s\nthen the record of the items created", added, ended)
	}
	children := planDirtyRunChildren(f)
	if len(children) != 3 {
		t.Fatalf("the /resume: the items %q; want the plan's 3 stories", children)
	}

	f.EditComment(resumed, planReviewRunOwner, "Resumed, mine now.")
	l.step("the /resume's move made dirty", 1, fmt.Sprintf("PATCH /issues/comments/%d", resumed), "POST /issues/3/comments")
	if added := l.added(epic); len(added) != 0 {
		t.Errorf("the /resume's move made dirty: added %q; want nothing", added)
	}
	l.labels("the /resume's move made dirty", epic, "stage:planned", "type:epic")
	planDirtyRunNoError(t, l, "the /resume's move made dirty")
	planDirtyRunRounds(l, 2)
	if got := planDirtyRunChildren(f); !slices.Equal(got, children) {
		t.Errorf("the stories' rounds: the items =\n%q\nwant them as created\n%q", got, children)
	}
	l.quiet("the stories' rounds")
	l.restart("the end")
}
