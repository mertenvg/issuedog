package daemon_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// A pass creating plan revision 1's items is cut short once S1's child,
// #3, is filed and linked, before its first move, and the owner then
// edits the plan comment. The pass after records the move back to
// planning, and the planner writes the plan again, as rev 1 too, as the
// dirty one is no revision. The pass after that creates the new plan's 3
// items, #4 to #6, and closes #3 as not planned, filed from the plan
// before, so the epic holds no item twice: its record names the new
// children alone (#1212). Without it, #3 was taken for S1's child.
func TestPlanDirtyRunStale(t *testing.T) {
	t.Parallel()
	out := planReviewRunOutput(t, nil)
	l, rev1, _ := planDirtyRunAlone(t, out)
	f := l.f
	from := len(f.Writes())
	f.FailWrite(from + 3)
	if err := l.g.d.Iterate(context.Background()); err == nil || !strings.Contains(err.Error(), "first move of #3") {
		t.Fatalf("the pass cut short: Iterate: %v; want #3's first move failed", err)
	}
	if got, want := digestWrites(f, from), []string{"POST /issues", "POST /issues/1/sub_issues", "POST /issues/3/comments"}; !slices.Equal(got, want) {
		t.Fatalf("the pass cut short: writes %q; want %q", got, want)
	}

	f.EditComment(rev1.ID, planReviewRunOwner, "### Plan for #1 (rev 1)\n\nMine now.")
	l.step("the plan comment made dirty", 2, "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planned",
		fmt.Sprintf("PATCH /issues/comments/%d", rev1.ID),
		"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planning")
	cs := l.comments(1)
	plan := cs[len(cs)-1]
	l.planComment("the plan comment made dirty", plan, 1, 1, 2, cs[len(cs)-2].ID, out)

	l.step("the new plan's items created", 2, "POST /issues", "POST /issues/1/sub_issues", "POST /issues/4/comments",
		"POST /issues", "POST /issues/1/sub_issues", "POST /issues/5/comments",
		"POST /issues", "POST /issues/1/sub_issues", "POST /issues/6/comments",
		"POST /issues/5/dependencies/blocked_by", "POST /issues/6/dependencies/blocked_by",
		"POST /issues/3/comments", "PATCH /issues/3", "POST /issues/1/comments")
	if record := l.newest("the new plan's items created", 1); !strings.HasSuffix(record.Body, "<!-- issuedog:created rev=1 children=4,5,6 -->") {
		t.Errorf("the new plan's items created: the record =\n%s\nwant #4, #5 and #6", record.Body)
	}
	st := f.State()
	if stale := st.Issues[2]; !stale.Closed {
		t.Errorf("the new plan's items created: #3 is open; want it closed")
	}
	want := fmt.Sprintf("Closed as not planned, since #1's plan was written again, as rev 1, before all of its items were created, "+
		"and this issue was filed for item S1 of the plan before it ([the plan](%s/o/r/issues/1#issuecomment-%d)).\n\n"+
		"<!-- issuedog:transition from=intake to=closed reason=not_planned event=p%d -->", "https://github.com", plan.ID, plan.ID)
	if cs := l.comments(3); cs[len(cs)-1].Body != want {
		t.Errorf("the new plan's items created: #3's newest comment =\n%s\nwant\n%s", cs[len(cs)-1].Body, want)
	}
	for _, is := range st.Issues[3:] {
		if is.Closed || is.Parent != 1 {
			t.Errorf("the new plan's items created: #%d closed %v, under #%d; want it open under #1", is.Number, is.Closed, is.Parent)
		}
	}
	planDirtyRunNoError(t, l, "the new plan's items created")
}
