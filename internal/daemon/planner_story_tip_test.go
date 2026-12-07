package daemon_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// The planner's run on a task in a story, re-planned at its attempt cap,
// starts from its story branch's checked tip, which holds its siblings'
// merged work, not from main (#1158, SPEC §3.4, §8.3), on a verdictRig
// wired as main's, with real temporary repos.

// planStoryReplanTask files task 2, app's "T1. Refuse expired quotes", in
// story 1, at planning after the re-plan's move from in-progress, as
// planReplanned's task is, and returns its number.
func planStoryReplanTask(t testing.TB, f *githubtest.Fake) int {
	t.Helper()
	n := f.AddIssue(app, "T1. Refuse expired quotes", "Refuse an expired quote.\n\n<!-- issuedog:origin plan=#1 rev=1 item=T1 -->")
	if n != 2 {
		t.Fatalf("the task is #%d, want #2", n)
	}
	for _, l := range []string{"type:task", "scope:booking", "priority:p1", "stage:planning"} {
		f.AddLabel(n, app, l)
	}
	f.SetParent(n, 1)
	pick := f.AddComment(n, app, "<!-- issuedog:transition from=ready to=in-progress event=p5 -->")
	f.AddComment(n, app, fmt.Sprintf("This task's 3 attempts in this round failed. Before I hand it to the owner, I'm re-planning it once.\n\n"+
		"<!-- issuedog:transition from=in-progress to=planning event=ain-progress-%d replan=1 seen=%d -->", pick, pick))
	return n
}

// The planner's re-plan of a task in a story gets no run while its story
// branch's tip isn't checked, as an implementer run's wait, then starts
// from that tip, with no target, and the lease records it as story_tip.
// The checkout holds the sibling's file, which main lacks, system.md
// names the story branch as the checkout, not main's commit, and the
// task's rewrite lands it at ready.
func TestPlannerReplanStoryTip(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newVerdictRig(t, f, 3)
	// The planner commits nothing, so its fake claude doesn't either.
	if err := os.WriteFile(v.path("claude", "claude"), []byte(wholeRunClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	tipStory(t, f)
	n := planStoryReplanTask(t, f)
	main := v.mainSHA()
	v.tipCut(tipBranch)
	tip := v.tipPush(tipBranch, map[string]string{"sibling.txt": "a sibling's merged work\n"})
	v.out(1, ivResult(t, planReplanOutput(t, "booking")))

	v.storyRunChecked(tip, "success")
	if stage := pickStage(f, n); stage != "stage:planning" {
		t.Fatalf("before the tip's check, #%d is at %s, want planning", n, stage)
	}

	v.pass()
	if v.runs() != 1 {
		t.Fatalf("claude ran %d times once the tip is checked, want once", v.runs())
	}
	if l := v.leaseOf("1"); l.Stage != state.Planning || l.Issue != n || l.Start != tip || l.Target != "" || l.StoryTip != tip {
		t.Errorf("the planner's lease names stage %s, issue %d, start %q, target %q, story tip %q; want planning, #%d, start %s, no target, story tip %s (main %s)",
			l.Stage, l.Issue, l.Start, l.Target, l.StoryTip, n, tip, tip, main)
	}
	if got := v.trimmed("head.1"); got != tip {
		t.Errorf("the planner's clone was at %s, want the story branch's tip %s, not main's %s", got, tip, main)
	}
	if got := v.trimmed("refs.1"); got != "" {
		t.Errorf("the planner's clone had refs %q, want none", got)
	}
	system := v.file("ctx.1/system.md")
	if want := "- You run in a detached checkout of the tip of the task's story branch, `" + tipBranch + "`, which holds the work merged into the story so far,"; !strings.Contains(system, want) ||
		strings.Contains(system, "checkout of main's commit") {
		t.Errorf("system.md =\n%s\nwant it to say\n%s\nand nothing of main's commit", system, want)
	}
	if stage := pickStage(f, n); stage != "stage:ready" {
		t.Errorf("after the planner's run, #%d is at %s, want ready", n, stage)
	}
}

// A re-planned task whose parent is no open story, as one closed, has no
// story branch to start from: the planner's run starts from main's commit,
// as before its re-plan, and system.md says so.
func TestPlannerReplanNoStory(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newVerdictRig(t, f, 3)
	if err := os.WriteFile(v.path("claude", "claude"), []byte(wholeRunClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	tipStory(t, f)
	n := planStoryReplanTask(t, f)
	f.CloseBy(1, wholeRunOwner)
	main := v.mainSHA()
	v.out(1, ivResult(t, planReplanOutput(t, "booking")))

	v.pass()
	if v.runs() != 1 {
		t.Fatalf("claude ran %d times, want once", v.runs())
	}
	if l := v.leaseOf("1"); l.Stage != state.Planning || l.Start != main || l.StoryTip != "" {
		t.Errorf("the planner's lease names stage %s, start %q, story tip %q; want planning, main's %s, no story tip", l.Stage, l.Start, l.StoryTip, main)
	}
	if system := v.file("ctx.1/system.md"); !strings.Contains(system, "- You run in a detached checkout of main's commit,") {
		t.Errorf("system.md =\n%s\nwant main's commit as the checkout", system)
	}
	if stage := pickStage(f, n); stage != "stage:ready" {
		t.Errorf("after the planner's run, #%d is at %s, want ready", n, stage)
	}
}

// The planner's re-plan of a task in a story has its result dropped,
// uncounted, when its story branch's tip moves under it to one that fails
// rule 2, as an implementer run's is (SPEC §8.2's The named target moved):
// the run named the checked tip as story_tip, and its apply failed, so the
// lease waits while a person pushes a tip that changes a protected path,
// which the next pass's sync shows. That pass drops the result, rewriting
// nothing, and the task waits at planning, not in-progress, with no
// attempt counted. Once a push fixes the tip, and its check is success,
// the planner's next run starts from it, and its rewrite lands the task at
// ready.
func TestPlannerReplanStoryTipMovedFails(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.Capture).
	f := newFake(t)
	v := newVerdictRig(t, f, 3)
	if err := os.WriteFile(v.path("claude", "claude"), []byte(wholeRunClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	tipStory(t, f)
	n := planStoryReplanTask(t, f)
	body := f.State().Issues[n-1].Body
	tip := v.tipCut(tipBranch)
	v.out(1, ivResult(t, planReplanOutput(t, "booking")))
	v.storyRunChecked(tip, "success")

	f.FailWrite(len(f.Writes()) + 1)
	if err := v.d.Iterate(context.Background()); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("on #%d failed, 1 of 3 times", n)) {
		t.Fatalf("Iterate = %v; want the run's apply failed once", err)
	}
	l := v.lease()
	if v.runs() != 1 || l.Stage != state.Planning || l.Start != tip || l.StoryTip != tip {
		t.Fatalf("after the failed apply: %d runs, the kept lease %+v; want one, at planning, with start and story tip %s", v.runs(), l, tip)
	}

	bad := v.tipPush(tipBranch, map[string]string{".github/workflows/x.yml": "on: push\n"})
	stop := logtest.Capture(t, logr.I)
	v.pass()
	logs := stop()
	if want := "dropping the result of run " + l.RunID + ", uncounted: the story branch's tip moved to " + bad + ", which fails rule 2"; !strings.Contains(logs, want) ||
		!strings.Contains(logs, ".github/workflows/x.yml") {
		t.Errorf("the pass logged\n%s\nwant %q, naming the protected path", logs, want)
	}
	if got := f.State().Issues[n-1].Body; got != body {
		t.Errorf("after the drop, #%d's body is\n%s\nwant it as it was\n%s", n, got, body)
	}
	if stage := pickStage(f, n); stage != "stage:planning" || v.runs() != 1 {
		t.Errorf("after the drop: #%d at %s, with %d runs; want planning, and still one", n, stage, v.runs())
	}
	if l := v.lease(); l.RunID != "" || l.Attempt != 0 {
		t.Errorf("the lease is %+v; want none, and no attempt counted", l)
	}

	fixed := v.tipPush(tipBranch, map[string]string{".github/workflows/x.yml": ""})
	v.storyRunChecked(fixed, "success")
	v.out(2, ivResult(t, planReplanOutput(t, "booking")))
	v.pass()
	if v.runs() != 2 {
		t.Fatalf("claude ran %d times once the tip passes, want twice", v.runs())
	}
	if l := v.leaseOf("2"); l.Stage != state.Planning || l.Start != fixed || l.StoryTip != fixed || l.Target != "" {
		t.Errorf("the planner's next lease names stage %s, start %q, story tip %q, target %q; want planning, start and story tip %s, no target",
			l.Stage, l.Start, l.StoryTip, l.Target, fixed)
	}
	if stage := pickStage(f, n); stage != "stage:ready" {
		t.Errorf("after the planner's next run, #%d is at %s, want ready", n, stage)
	}
}
