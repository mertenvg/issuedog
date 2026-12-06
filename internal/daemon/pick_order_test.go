package daemon_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// The pick's order (SPEC §7.5, §8.1), on a verdictRig wired as main's,
// with real temporary repos: a started story's task, one whose story has
// its branch or a closed child, comes before a task with no parent, and
// that before a story not started's first task, so a new story's branch
// is cut only on a pass where no started story's task is picked. Among
// stories not started, one that blocks another open story by its plan's
// dependencies comes first.

// pickOrderTask files a task titled title in story, at ready, as its
// plan's approval moved it there, with priority:p1 and scope:booking, and
// returns its number.
func pickOrderTask(f *githubtest.Fake, title string, story int) int {
	n := f.AddIssue("owner", title, "Booking an expired quote returns 410.", "type:task", "priority:p1", "scope:booking")
	f.SetParent(n, story)
	f.AddLabel(n, app, "stage:ready")
	f.AddComment(n, app, "<!-- issuedog:transition from=intake to=ready run=rready -->")
	return n
}

// pickOrderStoryBranches are the branches of f's git remote with story
// n's prefix.
func pickOrderStoryBranches(f *githubtest.Fake, n int) []string {
	var names []string
	for _, b := range f.State().Branches {
		if strings.HasPrefix(b.Name, "issuedog/"+strconv.Itoa(n)+"-") {
			names = append(names, b.Name)
		}
	}
	return names
}

// newPickOrderRig is a verdictRig with story 1, A, and its task 2 at
// ready, whose branch is cut and its tip checked as success, so A is
// started and its task is picked on the next pass. It returns the tip.
func newPickOrderRig(t *testing.T) (*githubtest.Fake, *verdictRig, string) {
	t.Helper()
	f := newFake(t)
	v := newVerdictRig(t, f, 3)
	tipStory(t, f)
	if n := pickOrderTask(f, "Refuse an expired quote", 1); n != 2 {
		t.Fatalf("A's task is #%d, want #2", n)
	}
	tip := v.tipCut(tipBranch)
	v.pickStoryChecked(tipBranch, tip, "success", 2)
	return f, v, tip
}

// pickOrderHold has the owner hold task n, at verifying, which releases
// the worker, and runs a pass, which must pick task next, as run k, from
// story 1's checked tip, or, for next with no story, from main, and leave
// story b with no branch.
func (v *verdictRig) pickOrderHold(n, next int, k, b int) {
	v.t.Helper()
	v.f.AddComment(n, "owner", "/hold")
	v.pass()
	if pickStage(v.f, n) != "stage:held" || pickStage(v.f, next) != "stage:verifying" || v.runs() != k {
		v.t.Fatalf("after the hold, #%d is at %s, #%d at %s, with %d runs; want held, verifying, and %d",
			n, pickStage(v.f, n), next, pickStage(v.f, next), v.runs(), k)
	}
	if l := v.leaseOf(strconv.Itoa(k)); l.Issue != next {
		v.t.Errorf("run %d's lease = %+v; want it on #%d", k, l, next)
	}
	if got := pickOrderStoryBranches(v.f, b); len(got) != 0 {
		v.t.Errorf("story #%d has the branches %v; want none, as a task before its first is picked", b, got)
	}
}

// A started story's task is picked before an unstarted story's first
// task, with no cut, and before a task with no parent, which in turn is
// picked before the unstarted story's first task: A's three tasks first,
// over three passes, then the task with no parent, and then the unstarted
// story B's branch is cut for its first task. The pass that picks A's
// first task logs B, and the task with no parent, as passed over for A's
// once each, and the passes that pick A's next tasks don't log them again.
// It reads logr, so it isn't parallel.
func TestPickOrderStartedFirst(t *testing.T) {
	f, v, tip := newPickOrderRig(t)
	b := tipStoryAt(f, "Quote refunds", "planned", "type:story")
	b1 := pickOrderTask(f, "Refund an expired quote", b)
	a2 := pickOrderTask(f, "Show when a quote expires", 1)
	a3 := pickOrderTask(f, "Warn before a quote expires", 1)
	alone := pickReady(f, "p1")
	f.AddLabel(alone, "owner", "scope:booking")
	for k := range 4 {
		v.out(k+1, ivResult(t, implementerOutput(t, "commits")))
	}

	stop := logtest.Capture(t, logr.I)
	v.pickStoryPicked(2, tip, "1")
	if got := pickOrderStoryBranches(f, b); len(got) != 0 || pickStage(f, b1) != "stage:ready" {
		t.Fatalf("the pass picking A's task left B the branches %v, and its task at %s; want none, and ready", got, pickStage(f, b1))
	}
	v.pickOrderHold(2, a2, 2, b)
	v.pickOrderHold(a2, a3, 3, b)
	logs := stop()
	for _, want := range []string{
		fmt.Sprintf("o/r#%d: its task #%d isn't picked, as started story #1's task", b, b1),
		fmt.Sprintf("o/r#%d isn't picked, as started story #1's task", alone),
	} {
		if got := strings.Count(logs, want); got != 1 {
			t.Errorf("%q was logged %d times; want once, in\n%s", want, got, logs)
		}
	}

	v.pickOrderHold(a3, alone, 4, b)
	f.AddComment(alone, "owner", "/hold")
	v.pass()
	if got, want := pickOrderStoryBranches(f, b), []string{"issuedog/" + strconv.Itoa(b) + "-quote-refunds"}; !slices.Equal(got, want) ||
		pickStage(f, alone) != "stage:held" || pickStage(f, b1) != "stage:ready" || v.runs() != 4 {
		t.Errorf("with A's tasks and the task with no parent held, the pass left B the branches %v, the task with no parent at %s, B's task at %s, with %d runs; want %v, held, ready, and 4",
			got, pickStage(f, alone), pickStage(f, b1), v.runs(), want)
	}
}

// A started story's task that waits, here on its open blocker, leaves the
// next its turn: the unstarted story B's branch is cut for its first task,
// and A's task stays at ready.
func TestPickOrderStartedBlocked(t *testing.T) {
	t.Parallel()
	f, v, _ := newPickOrderRig(t)
	blocker := tipStoryAt(f, "Something first", "planned", "type:story")
	f.SetBlockedBy(2, blocker)
	b := tipStoryAt(f, "Quote refunds", "planned", "type:story")
	b1 := pickOrderTask(f, "Refund an expired quote", b)
	v.pass()
	if got, want := pickOrderStoryBranches(f, b), []string{"issuedog/" + strconv.Itoa(b) + "-quote-refunds"}; !slices.Equal(got, want) ||
		pickStage(f, 2) != "stage:ready" || pickStage(f, b1) != "stage:ready" || v.runs() != 0 {
		t.Errorf("the pass left B the branches %v, A's task at %s, B's at %s, with %d runs; want %v, ready, ready, and none",
			got, pickStage(f, 2), pickStage(f, b1), v.runs(), want)
	}
}

// Among stories not started, of equal priority, the one that blocks
// another open story by its epic's plan comes first: under epic 1, planned
// into S1, #2, and S2, #3, which depends on S1, S2's task is filed first,
// so it has the lower number, but S1's branch is cut for its task, and
// S2's task and story aren't even read.
func TestPickOrderBlocksFirst(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newVerdictRig(t, f, 3)
	doneParent(t, f, "epic", twoStories)
	post(t, f, 1005, app, wantRecord(twoStories))
	for i, w := range wantChildren(twoStories) {
		n := f.AddIssue(app, w.title, fmt.Sprintf("A story.\n\n<!-- issuedog:origin plan=#1 rev=1 item=S%d -->", i+1), "type:story", "priority:p1")
		f.SetParent(n, 1)
		f.AddLabel(n, app, "stage:"+string(state.Planned))
		f.AddComment(n, app, "<!-- issuedog:transition from=plan-review to=planned run=rp -->")
	}
	second := pickOrderTask(f, "Show when a quote expires", 3)
	first := pickOrderTask(f, "Refuse an expired quote", 2)
	from := len(f.Requests())
	v.pass()
	if got := pickOrderStoryBranches(f, 2); len(got) != 1 || len(pickOrderStoryBranches(f, 3)) != 0 {
		t.Fatalf("the pass left S1 the branches %v, S2 %v; want one for S1, and none for S2", got, pickOrderStoryBranches(f, 3))
	}
	if got := pickStoryReads(f, from); got[second] != 0 || got[3] != 0 || got[first] != 1 || got[2] != 1 {
		t.Errorf("the pass read blocked_by %v; want S1's task's and S1's once, and neither S2's task's nor S2's", got)
	}
}

// A story with no branch but a closed child the poll listed is started:
// its task is judged before an unstarted story's task with a lower
// number, so its branch is cut, not the other's.
func TestPickOrderClosedChild(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newVerdictRig(t, f, 3)
	tipStory(t, f)
	b := tipStoryAt(f, "Quote refunds", "planned", "type:story")
	b1 := pickOrderTask(f, "Refund an expired quote", b)
	a1 := pickOrderTask(f, "Refuse an expired quote", 1)
	done := f.AddIssue("owner", "Agree the quote lifetime", "Done by hand.")
	f.SetParent(done, 1)
	f.Close(done)
	v.pass()
	if got := pickOrderStoryBranches(f, 1); !slices.Equal(got, []string{tipBranch}) || len(pickOrderStoryBranches(f, b)) != 0 {
		t.Errorf("the pass left A the branches %v, B %v; want %s for A, and none for B", got, pickOrderStoryBranches(f, b), tipBranch)
	}
	if pickStage(f, a1) != "stage:ready" || pickStage(f, b1) != "stage:ready" {
		t.Errorf("the pass left A's task at %s, B's at %s; want both at ready", pickStage(f, a1), pickStage(f, b1))
	}
}
