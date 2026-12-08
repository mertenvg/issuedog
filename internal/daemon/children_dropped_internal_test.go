package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/state"
)

// The comment of a dropped child's close names the revision and the item,
// and for an issue below the child, the child too, and links the plan.
func TestDroppedText(t *testing.T) {
	t.Parallel()
	d := droppedItem{parent: 1, rev: 3, root: 4, item: "S2", plan: "https://github.com/o/r/issues/1#issuecomment-9", key: state.Key{Field: "event", ID: "p8"}}
	for _, tt := range []struct {
		n    int
		want string
	}{
		{4, "Closed as not planned, since #1's plan, rev 3, drops S2 ([the plan](https://github.com/o/r/issues/1#issuecomment-9))."},
		{7, "Closed as not planned, since #1's plan, rev 3, drops S2, #4, which this issue is below ([the plan](https://github.com/o/r/issues/1#issuecomment-9))."},
	} {
		if got := droppedText(d, tt.n); got != tt.want {
			t.Errorf("droppedText for #%d = %q, want %q", tt.n, got, tt.want)
		}
	}
}

// A finished story whose record names no children, after a revision that
// dropped them all (state.CreatedNone), says so, rather than listing none.
func TestDroppedWaitDoneNone(t *testing.T) {
	t.Parallel()
	got := waitDoneLines([]int{})
	if len(got) != 2 || got[1].Text != "Its plan's latest revision left it no children." {
		t.Errorf("waitDoneLines(none) = %+v, want its second line to say it has no children", got)
	}
	if got := waitDoneLines([]int{2, 3}); !slices.ContainsFunc(got, func(l waitLine) bool { return l.Text == "Its children: #2, #3." }) {
		t.Errorf("waitDoneLines(#2, #3) = %+v, want them listed", got)
	}
}

// A hold's comment opens with why the issue is dropped, for a stale item
// too, and says its PR merged when it did, or is open when it is.
func TestDroppedHoldTextWhy(t *testing.T) {
	t.Parallel()
	plan := "https://github.com/o/r/issues/1#issuecomment-9"
	stale := droppedItem{parent: 1, rev: 3, root: 4, item: "S2", plan: plan, stale: true}
	dropped := droppedItem{parent: 1, rev: 3, root: 4, item: "S2", plan: plan}
	for _, tt := range []struct {
		d      droppedItem
		merged bool
		want   string
	}{
		{stale, true, "On hold, not closed, since #1's plan was written again, as rev 3, before all of its items were created, and this issue was filed for item S2 of the plan before it, but its PR #6 merged first ([the plan](" + plan + ")).\n\n"},
		{stale, false, "On hold, not closed, since #1's plan was written again, as rev 3, before all of its items were created, and this issue was filed for item S2 of the plan before it, while its PR #6 is open ([the plan](" + plan + ")).\n\n"},
		{dropped, true, "On hold, not closed, since #1's plan, rev 3, drops S2, but its PR #6 merged first ([the plan](" + plan + ")).\n\n"},
	} {
		if got := droppedHoldText(tt.d, 4, 6, tt.merged); !strings.HasPrefix(got, tt.want) {
			t.Errorf("droppedHoldText(stale %v, merged %v) = %q, want it to start %q", tt.d.stale, tt.merged, got, tt.want)
		}
	}
}
