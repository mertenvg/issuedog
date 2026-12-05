package daemon_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/workspace"
)

// Main's tip gets its issuedog/tip check (SPEC §7.5, §8.1 step 4, §10.4),
// on a verdictRig wired as main's that checks main's tip, with real
// temporary repos, and a third command that fails once main holds
// breaks.txt, printing it.

// mainTipBreaks is the rig's third command, as it's configured.
const mainTipBreaks = "if test -f breaks.txt; then cat breaks.txt; false; fi"

// newMainTipRig is newVerdictRigWith with mainTipBreaks, checking main's
// tip.
func newMainTipRig(t *testing.T, f *githubtest.Fake) *verdictRig {
	t.Helper()
	v := newVerdictRigWith(t, f, 3, "", `, "`+mainTipBreaks+`"`)
	v.mainTip = true
	v.r.SetMainTip(true)
	return v
}

// mainTipCheck is the App's issuedog/tip on tip, with conclusion, naming
// main, as State has it.
func mainTipCheck(tip, conclusion string) githubtest.CheckRunState {
	return tipCheck(tip, "main", conclusion)
}

// mainTipJudged runs a pass of v, which must check main's tip, running the
// commands once, and leave the check runs want, in any order.
func (v *verdictRig) mainTipJudged(tip string, want ...githubtest.CheckRunState) {
	v.t.Helper()
	ran, runs := v.checksRan(), v.runs()
	v.pass()
	got := slices.Clone(v.f.State().CheckRuns)
	sortChecks := func(a, b githubtest.CheckRunState) int {
		return strings.Compare(a.SHA+a.ExternalID, b.SHA+b.ExternalID)
	}
	slices.SortFunc(got, sortChecks)
	slices.SortFunc(want, sortChecks)
	if !slices.Equal(got, want) || v.checksRan() != ran+1 || v.runs() != runs {
		v.t.Fatalf("the pass on main's tip %s left the check runs %+v, ran the commands %d times, and claude %d; want %+v, once, and none",
			tip, got, v.checksRan()-ran, v.runs()-runs, want)
	}
}

// mainTipUnchanged runs a pass of v after main's tip is judged, which must
// make no request for a commit, write nothing, and run no command: the
// pass after a fresh rig's first, whose poll isn't all 304s yet, as
// tipQuiet's are.
func (v *verdictRig) mainTipUnchanged(step string) {
	v.t.Helper()
	from, writes, ran := len(v.f.Requests()), len(v.f.Writes()), v.checksRan()
	v.pass()
	for _, r := range v.f.Requests()[from:] {
		if strings.HasPrefix(r.Path, "/commits/") {
			v.t.Errorf("%s: the pass sent %+v; want nothing for a tip", step, r)
		}
	}
	if w := v.f.Writes(); len(w) != writes || v.checksRan() != ran {
		v.t.Errorf("%s: the pass wrote %+v, and ran the commands %d times; want nothing, and none", step, w[writes:], v.checksRan()-ran)
	}
}

// A first pass checks main's tip: the commands run once there, and
// issuedog/tip is posted on it as success, naming main in its external_id,
// titled for main's tip, its summary naming the tip with each command's
// result, linking the commit. The passes after make no request for it and
// run no command, and so does a fresh daemon's after its first, which
// reads the tip's checks once, finds the one naming main, and runs nothing.
func TestMainTipCheck(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newMainTipRig(t, f)
	tip := v.mainSHA()
	v.mainTipJudged(tip, mainTipCheck(tip, "success"))
	last := tipLast(t, f)
	summary := "issuedog checked `" + tip + "`, the tip of `main`. The checks passed.\n\n| Check | Result |\n|---|---|\n" +
		"| `echo ran >> '" + v.ran + "'` | pass |\n| `echo every test passed` | pass |\n| `" + mainTipBreaks + "` | pass |"
	if last.Name != github.TipCheck || last.Status != "completed" || last.Output.Title != "issuedog checked main's tip" ||
		last.Output.Summary != summary || last.DetailsURL != "https://github.com/o/r/commit/"+tip {
		t.Errorf("the check = %+v; want %s, completed, titled for main's tip, with the summary\n%s\nand a link to the commit", last, github.TipCheck, summary)
	}
	v.mainTipUnchanged("after the check")
	v.tipQuiet("again")

	v = v.restart()
	from, ran := len(f.Requests()), v.checksRan()
	v.pass()
	if got := tipReads(f, from, tip); got != 1 || v.checksRan() != ran || len(f.State().CheckRuns) != 1 {
		t.Errorf("the restart's first pass read the tip's checks %d times, ran the commands %d times, and left the checks %+v; want once, none, and one",
			got, v.checksRan()-ran, f.State().CheckRuns)
	}
	v.tipQuiet("after the restart")
}

// A push to main that breaks a command gets the commands run once on the
// new tip, and a failure check there naming main, titled for main's
// failing tip, whose summary names the tip, each command's result, and
// the failed command with its output. The old tip's success stays, and
// the passes after it files its bug (main_failure_test.go) are quiet. A
// fresh daemon reads the failure once, and runs nothing.
func TestMainTipCheckFails(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newMainTipRig(t, f).pickOff()
	old := v.mainSHA()
	v.mainTipJudged(old, mainTipCheck(old, "success"))
	tip := v.prMainCommit("breaks.txt", "main is broken\n")
	v.mainTipJudged(tip, mainTipCheck(old, "success"), mainTipCheck(tip, "failure"))
	last := tipLast(t, f)
	if last.HeadSHA != tip || last.Conclusion != "failure" || last.Output.Title != "main's tip fails its checks" {
		t.Errorf("the check = %+v; want failure on %s, titled for main's failing tip", last, tip)
	}
	for _, want := range []string{
		"issuedog checked `" + tip + "`, the tip of `main`. It fails its checks.",
		"| `echo every test passed` | pass |\n| `" + mainTipBreaks + "` | fail |",
		"### Rule 1: verify.commands\n\nThis command failed, ",
		mainTipBreaks + "\n```",
		"Its output ends:\n\n```text\nmain is broken\n",
	} {
		if !strings.Contains(last.Output.Summary, want) {
			t.Errorf("the check's summary =\n%s\nwant it to hold\n%s", last.Output.Summary, want)
		}
	}
	v.tipSettle()
	v.tipQuiet("after the failure")

	v = v.restart()
	from, ran := len(f.Requests()), v.checksRan()
	v.pass()
	if got := tipReads(f, from, tip); got != 1 || v.checksRan() != ran || len(f.State().CheckRuns) != 2 {
		t.Errorf("the restart's first pass read the tip's checks %d times, ran the commands %d times, and left the checks %+v; want once, none, and two",
			got, v.checksRan()-ran, f.State().CheckRuns)
	}
	v.tipQuiet("after the restart")
}

// A pass that checks main's tip does nothing else in Work: with a task at
// ready, it picks nothing and starts no run, and the next pass picks the
// task and starts its run.
func TestMainTipCheckBeforeThePick(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newMainTipRig(t, f)
	next := fileAt(f, "ready", "The next task.", "priority:p1", "scope:booking", "type:task")
	tip := v.mainSHA()
	v.mainTipJudged(tip, mainTipCheck(tip, "success"))
	if pickStage(f, next) != "stage:ready" {
		t.Fatalf("the ready task is at %s after main's check; want it still at ready", pickStage(f, next))
	}
	v.out(1, ivResult(t, implementerOutput(t, "question")))
	v.pass()
	if v.runs() != 1 || v.leaseOf("1").Issue != next {
		t.Errorf("after %d runs, the pass after picked #%d; want the implementer's run on #%d", v.runs(), v.leaseOf("1").Issue, next)
	}
}

// A pass that checks main's tip checks no story branch's tip: a story
// whose branch is cut from main gets its tip checked on the next pass, on
// the same commit, naming its branch.
func TestMainTipCheckBeforeTheStoryTip(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newMainTipRig(t, f)
	tipStory(t, f)
	tip := v.tipCut(tipBranch)
	v.mainTipJudged(tip, mainTipCheck(tip, "success"))
	v.tipJudged(tip, 1, []githubtest.CheckRunState{mainTipCheck(tip, "success"), tipCheck(tip, tipBranch, "success")})
	v.tipQuiet("after both checks")
}

// With no Commands, main's tip gets no check, and no pass makes a request
// for it or runs a command.
func TestMainTipCheckNoCommands(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newMainTipRig(t, f)
	v.r.Commands = nil
	from := len(f.Requests())
	v.passes(2)
	for _, r := range f.Requests()[from:] {
		if strings.HasPrefix(r.Path, "/commits/") {
			t.Errorf("a pass with no commands sent %+v; want nothing for a tip", r)
		}
	}
	v.tipQuiet("no commands")
	if got := f.State().CheckRuns; len(got) != 0 || v.checksRan() != 0 {
		t.Errorf("the check runs = %+v, the commands run %d times; want none, and none", got, v.checksRan())
	}
}

// The log says when main's tip is checked, with its conclusion, at info,
// and why a tip is skipped, at debug: judged already, or read back after a
// restart. It reads logr, so it isn't parallel.
func TestMainTipCheckLogged(t *testing.T) {
	f := newFake(t)
	v := newMainTipRig(t, f)
	old := v.mainSHA()
	stop := logtest.Capture(t, logr.I|logr.D)
	v.pass()
	v.pass()
	tip := v.prMainCommit("breaks.txt", "main is broken\n")
	v.pass()
	v = v.restart()
	v.pass()
	logs := stop()
	for _, want := range []string{
		"o/r: main's tip " + old + " passes its checks",
		"o/r: main's tip " + old + " has issuedog/tip as success, check run ",
		"o/r: main's tip " + old + " is judged success already, so it isn't checked again",
		"o/r: main's tip " + tip + " fails its checks, in 1 commands",
		"o/r: main's tip " + tip + " has issuedog/tip as failure, check run ",
		"o/r: main's tip " + tip + " has the App's issuedog/tip naming it as failure already, so nothing runs",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log lacks %q, in\n%s", want, logs)
		}
	}
}

// A tip of main whose commands fail to run, as when its checkout can't be
// made, holds up no work: the pass returns the error after the rest of
// step 4, which picks the ready task and starts its run all the same. It
// backs the tip off, so the passes after don't try again, read nothing for
// the tip and return no error, till 5 minutes have passed, by GitHub's
// clock, and then the tip is tried again: once the fault clears, it's
// judged as any tip is.
func TestMainTipCheckBackoff(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newMainTipRig(t, f)
	next := fileAt(f, "ready", "The next task.", "priority:p1", "scope:booking", "type:task")
	v.out(1, ivResult(t, implementerOutput(t, "question")))
	commands := v.r.Commands
	broken := *commands
	broken.Workspace = &workspace.Workspace{Bare: v.r.Workspace.Bare, RunsDir: v.r.Workspace.RunsDir,
		ContextDir: filepath.Join(t.TempDir(), "gone")}
	v.r.Commands = &broken
	tip := v.mainSHA()
	failing := func(step string) {
		t.Helper()
		if err := v.d.Iterate(context.Background()); err == nil || !strings.Contains(err.Error(), "the checks on main's tip") {
			t.Fatalf("%s: the pass whose commands failed to run gave %v; want main's tip's error", step, err)
		}
		if got := f.State().CheckRuns; len(got) != 0 || v.checksRan() != 0 {
			t.Fatalf("%s: the check runs = %+v, the commands run %d times; want none, and none", step, got, v.checksRan())
		}
	}
	backedOff := func(step string) {
		t.Helper()
		from := len(f.Requests())
		v.pass()
		if got := tipReads(f, from, tip); got != 0 || len(f.State().CheckRuns) != 0 {
			t.Fatalf("%s: the pass read the tip's checks %d times and left the check runs %+v; want none, and none",
				step, got, f.State().CheckRuns)
		}
	}

	failing("the first pass")
	if v.runs() != 1 || v.leaseOf("1").Issue != next {
		t.Fatalf("after %d runs, the failing pass picked #%d; want the implementer's run on #%d", v.runs(), v.leaseOf("1").Issue, next)
	}
	backedOff("at once")
	f.Advance(4 * time.Minute)
	backedOff("4 minutes on")
	f.Advance(2 * time.Minute)
	failing("6 minutes on")
	backedOff("6 minutes on, at once")

	v.r.Commands = commands
	f.Advance(6 * time.Minute)
	v.mainTipJudged(tip, mainTipCheck(tip, "success"))
	v.mainTipUnchanged("after the check")
}
