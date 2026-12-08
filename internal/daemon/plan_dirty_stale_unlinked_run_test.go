package daemon_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// As TestPlanDirtyRunStale, but the pass is cut short once S1's child,
// #3, is filed, before its link under the epic. Nothing updates #3 after
// that, so it's no sub-issue of the epic, nor among the issues updated
// since the new plan's approval. The pass creating the new plan's items
// still finds it, listing from the clean move before the plan's dirty
// record, and closes it as not planned, so it doesn't sit open, loose,
// at its first stage (#1262).
func TestPlanDirtyRunStaleUnlinked(t *testing.T) {
	t.Parallel()
	out := planReviewRunOutput(t, nil)
	l, rev1, _ := planDirtyRunAlone(t, out)
	f := l.f
	from := len(f.Writes())
	f.FailWrite(from + 2)
	if err := l.g.d.Iterate(context.Background()); err == nil || !strings.Contains(err.Error(), "#3") {
		t.Fatalf("the pass cut short: Iterate: %v; want #3's link failed", err)
	}
	if got, want := digestWrites(f, from), []string{"POST /issues", "POST /issues/1/sub_issues"}; !slices.Equal(got, want) {
		t.Fatalf("the pass cut short: writes %q; want %q", got, want)
	}

	f.EditComment(rev1.ID, planReviewRunOwner, "### Plan for #1 (rev 1)\n\nMine now.")
	l.step("the plan comment made dirty", 2, "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planned",
		fmt.Sprintf("PATCH /issues/comments/%d", rev1.ID),
		"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planning")
	cs := l.comments(1)
	plan := cs[len(cs)-1]
	l.planComment("the plan comment made dirty", plan, 1, 1, 2, cs[len(cs)-2].ID, out)
	if is := f.State().Issues[2]; is.Closed || is.Parent != 0 {
		t.Fatalf("the plan comment made dirty: #3 closed %v, under #%d; want it open and unlinked", is.Closed, is.Parent)
	}

	l.step("the new plan's items created", 2, "POST /issues", "POST /issues/1/sub_issues", "POST /issues/4/comments",
		"POST /issues", "POST /issues/1/sub_issues", "POST /issues/5/comments",
		"POST /issues", "POST /issues/1/sub_issues", "POST /issues/6/comments",
		"POST /issues/5/dependencies/blocked_by", "POST /issues/6/dependencies/blocked_by",
		"POST /issues/3/comments", "PATCH /issues/3", "POST /issues/1/comments")
	if record := l.newest("the new plan's items created", 1); !strings.HasSuffix(record.Body, "<!-- issuedog:created rev=1 children=4,5,6 -->") {
		t.Errorf("the new plan's items created: the record =\n%s\nwant #4, #5 and #6", record.Body)
	}
	if stale := f.State().Issues[2]; !stale.Closed {
		t.Errorf("the new plan's items created: #3 is open; want it closed")
	}
	want := fmt.Sprintf("Closed as not planned, since #1's plan was written again, as rev 1, before all of its items were created, "+
		"and this issue was filed for item S1 of the plan before it ([the plan](%s/o/r/issues/1#issuecomment-%d)).\n\n", "https://github.com", plan.ID)
	if cs := l.comments(3); len(cs) == 0 || !strings.HasPrefix(cs[len(cs)-1].Body, want) {
		t.Errorf("the new plan's items created: #3's comments =\n%v\nwant the newest to start\n%s", cs, want)
	}
	planDirtyRunNoError(t, l, "the new plan's items created")
}
