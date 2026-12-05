package daemon_test

import (
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/logtest"
)

// While main's tip is judged failure, the pick takes main's bug first,
// holds every other task with no parent, and cuts no story's branch
// (SPEC §7.5, §8.1), on a verdictRig wired as main's that checks main's
// tip (newMainTipRig), with real temporary repos, whose main fails once it
// holds breaks.txt. Once a pass judges a tip of main success, the pick and
// the cut go on as before.

// pickMainBreak commits breaks.txt on main in v's origin, so main's tip
// fails mainTipBreaks, and returns the tip.
func (v *verdictRig) pickMainBreak() string {
	v.t.Helper()
	return v.prMainCommit("breaks.txt", "main is broken\n")
}

// pickMainFix deletes breaks.txt on main in v's origin, so main's tip
// passes mainTipBreaks again, and returns the tip.
func (v *verdictRig) pickMainFix() string {
	v.t.Helper()
	gitIn(v.t, v.o.work, "rm", "--quiet", "breaks.txt")
	gitIn(v.t, v.o.work, "commit", "--quiet", "-m", "fix main")
	gitIn(v.t, v.o.work, "push", "--quiet", v.o.url, "main")
	return v.mainSHA()
}

// pickMainBug is the number of the bug filed for main's failing tip tip
// in v's fake, which must be at ready.
func (v *verdictRig) pickMainBug(tip string) int {
	v.t.Helper()
	for i, is := range v.f.State().Issues {
		if strings.HasSuffix(is.Body, "<!-- issuedog:origin main="+tip+" -->") && pickStage(v.f, i+1) == "stage:ready" {
			return i + 1
		}
	}
	v.t.Fatalf("no bug is filed at ready for main's failing tip %s", tip)
	return 0
}

// pickMainFiled runs the pass of v that judges main's tip tip failure,
// which files its bug at ready and picks nothing, then closes the bug, as
// its owner may, so the pick has no bug of main's to take.
func (v *verdictRig) pickMainFiled(tip string) {
	v.t.Helper()
	runs := v.runs()
	v.pass()
	bug := v.pickMainBug(tip)
	if v.runs() != runs {
		v.t.Fatalf("the pass on main's failing tip %s ran claude %d times; want none", tip, v.runs()-runs)
	}
	v.f.CloseBy(bug, "owner")
}

// With main's tip judged failure and its bug at ready, the pick takes the
// bug, though a task with no parent at p0 comes first by number: the pass
// that judges the tip files the bug and picks nothing, and the pass after
// picks the bug and starts its run, leaving the task at ready.
func TestPickMainBugFirst(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	task := pickReady(f, "p0")
	f.AddLabel(task, "owner", "scope:booking")
	v := newMainTipRig(t, f)
	tip := v.pickMainBreak()
	v.out(1, ivResult(t, implementerOutput(t, "commits")))
	v.mainTipJudged(tip, mainTipCheck(tip, "failure"))
	bug := v.pickMainBug(tip)
	if pickStage(f, bug) != "stage:ready" || pickStage(f, task) != "stage:ready" {
		t.Fatalf("after main's check, the bug #%d is at %s, and the task at %s; want both at ready", bug, pickStage(f, bug), pickStage(f, task))
	}
	v.pass()
	if v.runs() != 1 || v.leaseOf("1").Issue != bug || pickStage(f, task) != "stage:ready" {
		t.Errorf("the pick's pass ran claude %d times, on #%d, leaving the task at %s; want once, on the bug #%d, and the task at ready",
			v.runs(), v.leaseOf("1").Issue, pickStage(f, task), bug)
	}
}

// With main's tip judged failure, a task with no parent at ready isn't
// picked, logged once across the passes, and the passes after make no
// request for it. Once a pass judges main's new tip success, the next pass
// picks it, with no owner action. It reads logr, so it isn't parallel.
func TestPickMainHoldsNoParent(t *testing.T) {
	f := newFake(t)
	task := pickReady(f, "p1")
	f.AddLabel(task, "owner", "scope:booking")
	v := newMainTipRig(t, f)
	tip := v.pickMainBreak()
	v.out(1, ivResult(t, implementerOutput(t, "commits")))
	v.pickMainFiled(tip)
	stop := logtest.Capture(t, logr.I)
	v.passes(2)
	logs := stop()
	if v.runs() != 0 || pickStage(f, task) != "stage:ready" {
		t.Fatalf("with main failing, claude ran %d times, and the task is at %s; want none, and ready", v.runs(), pickStage(f, task))
	}
	if got := strings.Count(logs, "o/r: no task with no parent but main's bug is picked, as main's tip "+tip+" fails its checks"); got != 1 {
		t.Errorf("the hold was logged %d times; want once, in\n%s", got, logs)
	}
	v.tipQuiet("with main failing")

	fixed := v.pickMainFix()
	v.mainTipJudged(fixed, mainTipCheck(tip, "failure"), mainTipCheck(fixed, "success"))
	v.pass()
	if v.runs() != 1 || v.leaseOf("1").Issue != task {
		t.Errorf("once main passes, the pass ran claude %d times, on #%d; want once, on #%d", v.runs(), v.leaseOf("1").Issue, task)
	}
}

// With main's tip judged failure, a story with no branch gets no cut, and
// its task waits, uncounted, logged once across the passes, and the
// passes after make no request for it. Once a pass judges main's new tip
// success, the next pass cuts the branch from it. It reads logr, so it
// isn't parallel.
func TestPickMainHoldsCut(t *testing.T) {
	f := newFake(t)
	tipStory(t, f)
	task := pickStoryTask(f, "Refuse an expired quote")
	v := newMainTipRig(t, f)
	tip := v.pickMainBreak()
	v.pickMainFiled(tip)
	stop := logtest.Capture(t, logr.I)
	v.passes(2)
	logs := stop()
	if got := pickStoryBranches(f); len(got) != 0 || v.runs() != 0 || pickStage(f, task) != "stage:ready" {
		t.Fatalf("with main failing, the branches are %+v, claude ran %d times, and the task is at %s; want none, none, and ready",
			got, v.runs(), pickStage(f, task))
	}
	if got := strings.Count(logs, "o/r#1: no task in it is picked, and no branch is cut for it, as main's tip "+tip+" fails its checks"); got != 1 {
		t.Errorf("the hold was logged %d times; want once, in\n%s", got, logs)
	}
	v.tipQuiet("with main failing")

	fixed := v.pickMainFix()
	v.mainTipJudged(fixed, mainTipCheck(tip, "failure"), mainTipCheck(fixed, "success"))
	if cut := v.pickStoryCut(tipBranch, task); cut != fixed {
		t.Errorf("the branch is cut at %s; want main's passing tip %s", cut, fixed)
	}
}

// With main's tip judged failure, a task in a story whose branch's tip is
// checked as success is picked as before, and its run starts from that
// tip: the branch is cut from main before main breaks, and checked on the
// pass after main's failing tip is judged, and step 2 merges no main
// into it meanwhile, so the pick's pass leaves it as it is.
func TestPickMainStoryTask(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	tipStory(t, f)
	task := pickStoryTask(f, "Refuse an expired quote")
	v := newMainTipRig(t, f)
	cut := v.tipCut(tipBranch)
	tip := v.pickMainBreak()
	v.out(1, ivResult(t, implementerOutput(t, "commits")))
	v.pickMainFiled(tip)
	v.mainTipJudged(cut, mainTipCheck(tip, "failure"), tipCheck(cut, tipBranch, "success"))
	v.pickStoryPicked(task, cut, "1")
}
