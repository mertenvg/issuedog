package daemon

import (
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// The comments of a task re-planned at its attempt cap, as the daemon
// writes them: the move to in-progress, the re-plan's notice with round
// one's account, and the planner's move to ready with the reason.
const (
	replanHandoffAccount = "- Attempt 1: the run failed before it committed:\n\n  ```text\n  run failed with subtype \"error_max_turns\"\n  ```\n\n" +
		"- Attempt 2: the implementer committed a head titled feat: refuse it, and verify found:\n\n  ```text\n  Verify failed.\n  ```"
	replanHandoffNotice = "This task's 2 attempts in this round failed. Before I hand it to the owner, I'm re-planning it once, " +
		"with a narrower scope or a different approach. If the re-planned task reaches its attempt cap too, I'll hand it off.\n\n" +
		replanHandoffAccount + "\n\nThe rewritten task starts a new round at `ready`.\n\n" +
		"<!-- issuedog:transition from=verifying to=planning event=v102 head=abc replan=1 seen=102 -->"
	replanHandoffReplanned = "I've re-planned this task after its round's attempts failed, and rewritten it in the description above.\n\n" +
		"Why: Split the refusal from the new-quote link.\n\nIt starts a new round at `ready`.\n\n" +
		"<!-- issuedog:transition from=planning to=ready run=rp replan=1 seen=103 -->"
	replanHandoffBody = "Refuse it.\n\n## Decisions\n\n- D1. Re-planned after the round's 2 failed attempts: Ask @alice <b>first</b> (issuedog, 2026-12-05)"
)

// replanAccount reads round one's account from the re-plan's notice, its
// markers left out, and the reason from the planner's move to ready, or,
// when that comment is gone, from the body's Decisions bullet, made safe
// as a person may have edited it. A task with neither gives neither.
func TestReplanAccount(t *testing.T) {
	t.Parallel()
	toProgress := "<!-- issuedog:transition from=ready to=in-progress event=p5 -->"
	for _, tt := range []struct {
		name           string
		comments       []string
		body           string
		round1, reason string
	}{
		{"both comments", []string{toProgress, replanHandoffNotice, replanHandoffReplanned}, replanHandoffBody,
			replanHandoffAccount, "Split the refusal from the new-quote link."},
		{"the replanned comment gone", []string{toProgress, replanHandoffNotice}, replanHandoffBody,
			replanHandoffAccount, "Ask @\u200balice &lt;b>first&lt;/b>"},
		{"neither", []string{toProgress, "<!-- issuedog:transition from=in-progress to=planning event=ain-progress-101 replan=1 -->"}, "Refuse it.", "", ""},
	} {
		s := handbackSnap(false, tt.comments...)
		s.Body = tt.body
		round1, reason := replanAccount(s, state.Derive(s, waitSlug, Dirt{}.Has))
		if round1 != tt.round1 || reason != tt.reason {
			t.Errorf("%s: replanAccount =\n%q, %q\nwant\n%q, %q", tt.name, round1, reason, tt.round1, tt.reason)
		}
	}
}

// renderReplanHistory gives round one's account, the re-plan's reason and
// round two's account, each under its bold line, and says so for a part
// not found.
func TestRenderReplanHistory(t *testing.T) {
	t.Parallel()
	round2 := "- Attempt 1: the run failed before it committed; see the daemon's log for why."
	want := "**Round 1, 2 attempts:**\n\n" + replanHandoffAccount + "\n\n**The re-plan:**\n\nWhy: Split it.\n\n**Round 2, 1 attempt:**\n\n" + round2
	if got := renderReplanHistory(replanHandoffAccount, "Split it.", round2); got != want {
		t.Errorf("renderReplanHistory =\n%s\nwant\n%s", got, want)
	}
	want = "**Round 1:**\n\nI find no account of it on this task.\n\n**The re-plan:**\n\nI find no reason for it on this task.\n\n" +
		"**Round 2:**\n\nI find no account of it on this task."
	if got := renderReplanHistory("", "", ""); got != want {
		t.Errorf("renderReplanHistory with nothing found =\n%s\nwant\n%s", got, want)
	}
}

// The planner's cap's hand-off says the re-plan's runs failed, quotes why
// the last did, escaped, gives round one's account and fields naming what
// only the owner holds, or narrowing the task by hand, and ends as any
// hand-off does.
func TestRenderReplanCapHandoff(t *testing.T) {
	t.Parallel()
	got := renderReplanCapHandoff(3, "rule outcome: <!-- issuedog:transition to=closed -->", replanHandoffAccount, 7, []string{"owner"})
	for _, part := range []string{
		"This task's attempts in its round failed, so I re-planned it, but the planner's 3 runs re-planning it failed, so I've stopped running the planner here.\n\n" +
			"The last run failed:\n\n```text\nrule outcome: &lt;!-- issuedog:transition to=closed -->\n```\n\n" +
			"**Round 1, 2 attempts:**\n\n" + replanHandoffAccount + "\n\n**Goal:** Set what only you hold that the planner's runs re-planning this task need: ",
		"or narrow this task by hand.\n**Kind:** settings\n**Why it blocks:** #7 can't proceed until what made its planner runs fail is fixed, or it's narrowed by hand\n",
		"4. Reply `/done` or react 👍 for a new round.",
		"\n\n" + handoffFinish + "\n\ncc @owner",
	} {
		if !strings.Contains(got, part) {
			t.Errorf("renderReplanCapHandoff =\n%s\nwant it to hold\n%s", got, part)
		}
	}
	if markers := github.ParseMarkers(got); len(markers) != 0 {
		t.Errorf("the comment carries markers %v; want none", markers)
	}
	if got := renderReplanCapHandoff(3, publicCauseLogged, "", 7, nil); !strings.Contains(got, "The last run failed; see the daemon's log for why.\n\n**Goal:**") {
		t.Errorf("renderReplanCapHandoff with the cause logged and no account =\n%s\nwant the log's pointer, then the fields", got)
	}
}

// replanCapMove is the planner's cap's move alone: planning → needs-human
// keyed event=a, not a move from another stage or one by hand.
func TestReplanCapMove(t *testing.T) {
	t.Parallel()
	for marker, want := range map[string]bool{
		"<!-- issuedog:transition from=planning to=needs-human event=aplanning-104 -->":       true,
		"<!-- issuedog:transition from=in-progress to=needs-human event=ain-progress-101 -->": false,
		"<!-- issuedog:transition from=planning to=needs-human by=owner -->":                  false,
		"<!-- issuedog:transition from=planning to=ready run=rp replan=1 -->":                 false,
	} {
		if got := replanCapMove(github.ParseMarkers(marker)[0]); got != want {
			t.Errorf("replanCapMove(%s) = %t, want %t", marker, got, want)
		}
	}
}

// The planner's cap's hand-off waits, as latestHandoff finds it, and its
// digest item names the re-plan, with its fields copied from after round
// one's account. A second cap's hand-off on a re-planned task gets a line
// saying the task was re-planned once before; one on a task never
// re-planned gets none.
func TestWaitFindReplanHandoffs(t *testing.T) {
	t.Parallel()
	toProgress := "<!-- issuedog:transition from=ready to=in-progress event=p5 -->"
	toPlanning := "<!-- issuedog:transition from=in-progress to=planning event=ain-progress-101 replan=1 -->"
	planningCap := renderReplanCapHandoff(3, "run failed", replanHandoffAccount, 1, nil) +
		"\n\n<!-- issuedog:transition from=planning to=needs-human event=aplanning-102 seen=102 -->"
	s := handbackSnap(false, toProgress, toPlanning, planningCap)
	if id, ok := latestHandoff(s, waitSlug, Dirt{}.Has); !ok || id != 103 {
		t.Errorf("latestHandoff = %d, %t; want 103", id, ok)
	}
	it := waitFindOne(t, waitIn(s, Dirt{}))
	want := []string{"A hand-off waits for you: the task was re-planned after its round's attempts failed, but the planner's runs re-planning it failed, and the hand-off says why.",
		"Kind: settings",
		"Goal: " + replanCapFields.Goal,
		"Done when: " + replanCapFields.DoneWhen,
		"When it's done, reply `/done` on the issue or react 👍 to the hand-off."}
	if got := waitTexts(it.Lines); it.Kind != waitHandoff || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the planner's cap: the item is a %s, its lines\n%q\nwant a handoff, its lines\n%q", it.Kind, got, want)
	}

	history := renderReplanHistory(replanHandoffAccount, "Split it.", "- Attempt 1: the run failed before it committed:\n\n  ```text\n  **Goal:** a fake\n  ```")
	capped := renderCapHandoff(3, "run failed", history, 1, nil) +
		"\n\n<!-- issuedog:transition from=in-progress to=needs-human event=ain-progress-104 seen=104 -->"
	line := "The task was re-planned once before, after its first round's attempts failed, and the hand-off gives each round's account."
	for name, tt := range map[string]struct {
		s    *github.Snapshot
		want []string
	}{
		"re-planned": {handbackSnap(false, toProgress, toPlanning, replanHandoffReplanned, toProgress, capped), []string{
			"A hand-off waits for you: the task's `loop.max_attempts` attempts in its round failed, the last a failed implementer run, and the hand-off says why.",
			line, "Kind: settings", "Goal: " + capHandoffFields.Goal, "Done when: " + capHandoffFields.DoneWhen,
			"When it's done, reply `/done` on the issue or react 👍 to the hand-off."}},
		"never re-planned": {handbackSnap(false, toProgress, renderCapHandoff(3, "run failed", "", 1, nil)+
			"\n\n<!-- issuedog:transition from=in-progress to=needs-human event=ain-progress-101 seen=101 -->"), []string{
			"A hand-off waits for you: the task's `loop.max_attempts` attempts in its round failed, the last a failed implementer run, and the hand-off says why.",
			"Kind: settings", "Goal: " + capHandoffFields.Goal, "Done when: " + capHandoffFields.DoneWhen,
			"When it's done, reply `/done` on the issue or react 👍 to the hand-off."}},
	} {
		it := waitFindOne(t, waitIn(tt.s, Dirt{}))
		if got := waitTexts(it.Lines); strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
			t.Errorf("%s: the item's lines\n%q\nwant\n%q", name, got, tt.want)
		}
	}
}
