package daemon_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
)

// While main's tip is judged failure, a task with no parent starts no run
// at in-progress, gets no checks and no verifier run at verifying, and no
// checks on its PR's merge with main at pr-open, uncounted, but main's bug
// does (SPEC §7.5), on a verdictRig wired as main's that checks main's tip
// (newMainTipRig), whose main fails once it holds breaks.txt. Once a pass
// judges a tip of main success, each starts on the pass after, with no
// owner action. A task in a story follows its story branch's tip instead,
// as verify_story_test.go, pr_story_test.go and story_run_test.go test.

// mainHoldTask files a task with no parent at in-progress, as an owner
// set it there, and returns its number.
func mainHoldTask(f *githubtest.Fake) int {
	n := f.AddIssue(wholeRunOwner, "Refuse an expired quote", "Booking an expired quote returns 410.", "type:task", "priority:p1", "scope:booking")
	f.AddLabel(n, wholeRunOwner, "stage:in-progress")
	return n
}

// With main's tip judged failure, a task with no parent at in-progress
// starts no implementer run across the passes, writes nothing on the
// task, and is logged once, and the passes after make no request for it.
// Once a pass judges main's fixed tip success, the next pass starts its
// run, as its first attempt. It reads logr, so it isn't parallel.
func TestMainHoldRun(t *testing.T) {
	f := newFake(t)
	task := mainHoldTask(f)
	v := newMainTipRig(t, f)
	tip := v.pickMainBreak()
	v.out(1, ivResult(t, implementerOutput(t, "commits")))
	v.pickMainFiled(tip)
	comments := len(f.State().Issues[task-1].Comments)
	stop := logtest.Capture(t, logr.I)
	v.passes(2)
	logs := stop()
	if got := len(f.State().Issues[task-1].Comments); v.runs() != 0 || pickStage(f, task) != "stage:in-progress" || got != comments {
		t.Fatalf("with main failing, claude ran %d times, the task is at %s with %d comments; want none, in-progress, and %d",
			v.runs(), pickStage(f, task), got, comments)
	}
	if got := strings.Count(logs, "#1: no implementer run: main's tip "+tip+" fails its checks"); got != 1 {
		t.Errorf("the hold was logged %d times; want once, in\n%s", got, logs)
	}
	v.tipQuiet("with main failing")

	fixed := v.pickMainFix()
	v.mainTipJudged(fixed, mainTipCheck(tip, "failure"), mainTipCheck(fixed, "success"))
	v.pass()
	if l := v.leaseOf("1"); v.runs() != 1 || l.Issue != task || l.Attempt != 1 {
		t.Errorf("once main passes, claude ran %d times, on #%d, attempt %d; want once, on #%d, attempt 1", v.runs(), l.Issue, l.Attempt, task)
	}
}

// With main's tip judged failure, main's bug isn't held by its own
// failure: the pass after the one that files it picks it past the task
// with no parent that holds the worker at in-progress, which starts no
// run, and starts the bug's run, and once its run moves it to verifying,
// the pass after runs its checks.
func TestMainHoldBugRuns(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	task := mainHoldTask(f)
	v := newMainTipRig(t, f)
	tip := v.pickMainBreak()
	v.out(1, ivResult(t, implementerOutput(t, "commits")))
	v.mainTipJudged(tip, mainTipCheck(tip, "failure"))
	bug := v.pickMainBug(tip)
	v.pass()
	if v.runs() != 1 || v.leaseOf("1").Issue != bug || pickStage(f, task) != "stage:in-progress" {
		t.Fatalf("the pass ran claude %d times, on #%d, with the task at %s; want once, on the bug #%d, and the task at in-progress",
			v.runs(), v.leaseOf("1").Issue, pickStage(f, task), bug)
	}
	if pickStage(f, bug) != "stage:verifying" {
		t.Fatalf("the bug is at %s; want verifying", pickStage(f, bug))
	}
	ran := v.checksRan()
	v.pass()
	if v.checksRan() != ran+1 || v.runs() != 1 {
		t.Errorf("the pass after ran the commands %d times, and claude %d; want the bug's checks once, and no run", v.checksRan()-ran, v.runs()-1)
	}
}

// With main's tip judged failure, a task with no parent at verifying gets
// no checks and no verifier run across the passes, logged once, and the
// passes after make no request for it. Once a pass judges main's fixed
// tip success, the next pass runs its checks, and the one after its
// verifier. Its head is made before main breaks. It reads logr, so it
// isn't parallel.
func TestMainHoldVerify(t *testing.T) {
	f := newFake(t)
	v := newMainTipRig(t, f)
	head := v.head()
	if n, _ := verifierTask(f, head); n != 1 {
		t.Fatalf("the task is #%d, want #1", n)
	}
	tip := v.pickMainBreak()
	v.pickMainFiled(tip)
	ran := v.checksRan()
	stop := logtest.Capture(t, logr.I)
	v.passes(2)
	logs := stop()
	if v.checksRan() != ran || v.runs() != 0 || pickStage(f, 1) != "stage:verifying" {
		t.Fatalf("with main failing, the commands ran %d times, claude %d, with the task at %s; want none, none, and verifying",
			v.checksRan()-ran, v.runs(), pickStage(f, 1))
	}
	if got := strings.Count(logs, "o/r#1 waits at verifying, as main's tip "+tip+" fails its checks"); got != 1 {
		t.Errorf("the hold was logged %d times; want once, in\n%s", got, logs)
	}
	v.tipQuiet("with main failing")

	fixed := v.pickMainFix()
	v.mainTipJudged(fixed, mainTipCheck(tip, "failure"), mainTipCheck(fixed, "success"))
	ran = v.checksRan()
	v.pass()
	if v.checksRan() != ran+1 || v.runs() != 0 || pickStage(f, 1) != "stage:verifying" {
		t.Fatalf("once main passes, the commands ran %d times, claude %d, with the task at %s; want once, none, and verifying",
			v.checksRan()-ran, v.runs(), pickStage(f, 1))
	}
	v.out(1, verifierPass(t, "Fine."))
	v.pass()
	if l := v.leaseOf("1"); v.runs() != 1 || l.Issue != 1 || l.Start != head {
		t.Errorf("the pass after ran claude %d times, on #%d at %s; want the verifier once, on #1 at %s", v.runs(), l.Issue, l.Start, head)
	}
}

// With main's tip judged failure, a task with no parent at pr-open gets no
// checks on its head's merge with main's failing tip, no check posted and
// no move back. Once a pass judges main's fixed tip success, the next pass
// checks the head's merge with it, which passes. The rig checks main's tip
// only once the PR is open, so main's earlier tips are never judged.
func TestMainHoldPROpen(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newVerdictRigWith(t, f, 3, "", `, "`+mainTipBreaks+`"`)
	head := v.prHeadOpen()
	v.mainTip = true
	v.r.SetMainTip(true)
	tip := v.pickMainBreak()
	v.pickMainFiled(tip)
	ran, checks := v.checksRan(), slices.Clone(f.State().CheckRuns)
	v.passes(2)
	if got := f.State().CheckRuns; v.checksRan() != ran || !slices.Equal(got, checks) || pickStage(f, 1) != "stage:pr-open" || len(prMainMoves(f)) != 0 {
		t.Fatalf("with main failing, the commands ran %d times, the check runs are %+v, the task at %s, its moves back %q; want none, %+v, pr-open, and none",
			v.checksRan()-ran, got, pickStage(f, 1), prMainMoves(f), checks)
	}
	v.tipQuiet("with main failing")

	fixed := v.pickMainFix()
	v.mainTipJudged(fixed, append(checks, mainTipCheck(fixed, "success"))...)
	ran = v.checksRan()
	v.pass()
	if v.checksRan() != ran+1 || !slices.Contains(f.State().CheckRuns, prMainCheck(head, fixed, "success")) {
		t.Errorf("once main passes, the commands ran %d times, and the check runs are %+v; want once, with the merge's success on %s",
			v.checksRan()-ran, f.State().CheckRuns, fixed)
	}
	if pickStage(f, 1) != "stage:pr-open" || len(prMainMoves(f)) != 0 {
		t.Errorf("the task is at %s, its moves back %q; want pr-open, and none", pickStage(f, 1), prMainMoves(f))
	}
}
