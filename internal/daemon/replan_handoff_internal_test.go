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
// each later round's account, each under its bold line, numbered from 2,
// and says so for a part not found.
func TestRenderReplanHistory(t *testing.T) {
	t.Parallel()
	round2 := "- Attempt 1: the run failed before it committed; see the daemon's log for why."
	want := "**Round 1, 2 attempts:**\n\n" + replanHandoffAccount + "\n\n**The re-plan:**\n\nWhy: Split it.\n\n**Round 2, 1 attempt:**\n\n" + round2
	if got := renderReplanHistory(replanHandoffAccount, "Split it.", []string{round2}); got != want {
		t.Errorf("renderReplanHistory =\n%s\nwant\n%s", got, want)
	}
	want = "**Round 1:**\n\nI find no account of it on this task.\n\n**The re-plan:**\n\nI find no reason for it on this task.\n\n" +
		"**Round 2:**\n\nI find no account of it on this task."
	if got := renderReplanHistory("", "", []string{""}); got != want {
		t.Errorf("renderReplanHistory with nothing found =\n%s\nwant\n%s", got, want)
	}
	want = "**Round 1:**\n\nI find no account of it on this task.\n\n**The re-plan:**\n\nWhy: Split it.\n\n**Round 2, 1 attempt:**\n\n" + round2 +
		"\n\n**Round 3:**\n\nI find no account of it on this task.\n\n**Round 4, 2 attempts:**\n\n" + replanHandoffAccount
	if got := renderReplanHistory("", "Split it.", []string{round2, "", replanHandoffAccount}); got != want {
		t.Errorf("renderReplanHistory with later rounds =\n%s\nwant\n%s", got, want)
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

	history := renderReplanHistory(replanHandoffAccount, "Split it.", []string{"- Attempt 1: the run failed before it committed:\n\n  ```text\n  **Goal:** a fake\n  ```"})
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

// Each cap since the re-plan keeps its round's account: a later cap's
// history reads each earlier round's from its own cap's hand-off, the
// verify cap's or the attempt cap's, as the last round that hand-off
// gives, even one labelled as the old code did, and numbers the rounds
// in order, the latest last.
func TestReplanHistoryLaterRounds(t *testing.T) {
	t.Parallel()
	round2 := "- Attempt 1: the run failed before it committed; see the daemon's log for why."
	round3 := replanHandoffAccount
	round4 := "- Attempt 1: the implementer committed a head, with no PR title kept, and its findings aren't on the issue."
	findings := "Verify failed at `abc`.\n\n### Rule 3: Tests\n\n```text\n- not an attempt\n```"
	verifyCap := renderVerifyCapHandoff(2, renderReplanHistory(replanHandoffAccount, "Split it.", []string{round2}), findings, 1, nil) +
		"\n\n<!-- issuedog:transition from=verifying to=needs-human event=v105 seen=105 -->"
	// The old code labelled the third round's account "Round 2".
	attemptCap := renderCapHandoff(2, "run failed", renderReplanHistory(replanHandoffAccount, "Split it.", []string{round3}), 1, []string{"owner"}) +
		"\n\n<!-- issuedog:transition from=in-progress to=needs-human event=ain-progress-108 seen=108 -->"
	s := handbackSnap(false, "<!-- issuedog:transition from=ready to=in-progress event=p5 -->", replanHandoffNotice, replanHandoffReplanned,
		"<!-- issuedog:transition from=ready to=in-progress event=s103 -->", verifyCap,
		"<!-- issuedog:transition from=needs-human to=ready cmd=900 -->", "<!-- issuedog:transition from=ready to=in-progress event=s106 -->", attemptCap,
		"<!-- issuedog:transition from=needs-human to=ready cmd=901 -->", "<!-- issuedog:transition from=ready to=in-progress event=s109 -->")
	is := state.Derive(s, waitSlug, Dirt{}.Has)
	want := "**Round 1, 2 attempts:**\n\n" + replanHandoffAccount + "\n\n**The re-plan:**\n\nWhy: Split the refusal from the new-quote link.\n\n" +
		"**Round 2, 1 attempt:**\n\n" + round2 + "\n\n**Round 3, 2 attempts:**\n\n" + round3 + "\n\n**Round 4, 1 attempt:**\n\n" + round4
	if got := replanHistory(s, is, round4); got != want {
		t.Errorf("replanHistory =\n%s\nwant\n%s", got, want)
	}
}

// lastRoundAccount reads the last round a cap's hand-off gives, up to what
// follows it, and nothing from a round not found or a comment with no
// history.
func TestLastRoundAccount(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, body, want string
	}{
		{"the attempt cap's", renderCapHandoff(3, "", renderReplanHistory("", "", []string{"- Attempt 1: old", replanHandoffAccount}), 1, nil), replanHandoffAccount},
		{"the verify cap's", renderVerifyCapHandoff(1, renderReplanHistory("", "Why.", []string{replanHandoffAccount}), "Verify failed.\n\n- not one", 1, nil), replanHandoffAccount},
		{"a round not found", renderCapHandoff(3, "", renderReplanHistory(replanHandoffAccount, "", []string{""}), 1, nil), ""},
		{"no history", renderCapHandoff(3, "", "", 1, nil), ""},
	} {
		if got := lastRoundAccount(tt.body); got != tt.want {
			t.Errorf("%s: lastRoundAccount =\n%q\nwant\n%q", tt.name, got, tt.want)
		}
	}
}

// A round the verifier's failed runs ended keeps its number and its
// account in a later cap's history, read from that hand-off as the other
// caps' are; one whose hand-off gives no account, as for a person's head,
// ends no numbered round.
func TestReplanHistoryVerifierCapRound(t *testing.T) {
	t.Parallel()
	round2 := "- Attempt 1: the implementer committed a head, with no PR title kept, and its findings aren't on the issue."
	round3 := "- Attempt 1: the run failed before it committed; see the daemon's log for why."
	verifierCap := renderVerifierCapHandoff(2, "run timed out after 1s", renderReplanHistory(replanHandoffAccount, "Split it.", []string{round2}), 1, nil) +
		"\n\n<!-- issuedog:transition from=verifying to=needs-human event=averifying-105 seen=105 -->"
	noAccount := renderVerifierCapHandoff(2, "", "", 1, nil) +
		"\n\n<!-- issuedog:transition from=verifying to=needs-human event=averifying-109 seen=109 -->"
	s := handbackSnap(false, "<!-- issuedog:transition from=ready to=in-progress event=p5 -->", replanHandoffNotice, replanHandoffReplanned,
		"<!-- issuedog:transition from=ready to=in-progress event=s103 -->",
		"<!-- issuedog:transition from=in-progress to=verifying attempt=1 run=r1 head=abc -->", verifierCap,
		"<!-- issuedog:transition from=needs-human to=ready cmd=900 -->", "<!-- issuedog:transition from=ready to=in-progress event=s107 -->",
		"<!-- issuedog:transition from=in-progress to=verifying attempt=1 run=r2 head=abc -->", noAccount,
		"<!-- issuedog:transition from=needs-human to=ready cmd=901 -->", "<!-- issuedog:transition from=ready to=in-progress event=s111 -->")
	is := state.Derive(s, waitSlug, Dirt{}.Has)
	want := "**Round 1, 2 attempts:**\n\n" + replanHandoffAccount + "\n\n**The re-plan:**\n\nWhy: Split the refusal from the new-quote link.\n\n" +
		"**Round 2, 1 attempt:**\n\n" + round2 + "\n\n**Round 3, 1 attempt:**\n\n" + round3
	if got := replanHistory(s, is, round3); got != want {
		t.Errorf("replanHistory =\n%s\nwant\n%s", got, want)
	}
}

// The verifier's failed runs' hand-off on a re-planned task gives each
// round's account after why the last run failed, and its digest item
// says so, with its fields read from after the history; one with no
// history gets no such line.
func TestWaitFindReplannedVerifierCap(t *testing.T) {
	t.Parallel()
	toProgress := "<!-- issuedog:transition from=ready to=in-progress event=p5 -->"
	history := renderReplanHistory(replanHandoffAccount, "Split it.", []string{"- Attempt 1: the run failed before it committed:\n\n  ```text\n  **Goal:** a fake\n  ```"})
	marker := "\n\n<!-- issuedog:transition from=verifying to=needs-human event=averifying-105 seen=105 -->"
	withHistory := renderVerifierCapHandoff(3, "run timed out after 1s", history, 1, nil)
	if want := "The last run failed:\n\n```text\nrun timed out after 1s\n```\n\n" + history + "\n\n**Goal:** "; !strings.Contains(withHistory, want) {
		t.Fatalf("the hand-off =\n%s\nwant it to hold\n%s", withHistory, want)
	}
	first := "A hand-off waits for you: the verifier's runs on this head failed, and the hand-off says why."
	line := "The task was re-planned once before, after its first round's attempts failed, and the hand-off gives each round's account."
	fields := []string{"Kind: settings", "Goal: " + verifierCapFields.Goal, "Done when: " + verifierCapFields.DoneWhen,
		"When it's done, reply `/done` on the issue or react 👍 to the hand-off."}
	for name, tt := range map[string]struct {
		body string
		want []string
	}{
		"with history": {withHistory, append([]string{first, line}, fields...)},
		"no history":   {renderVerifierCapHandoff(3, "", "", 1, nil), append([]string{first}, fields...)},
	} {
		s := handbackSnap(false, toProgress, replanHandoffNotice, replanHandoffReplanned, toProgress, tt.body+marker)
		it := waitFindOne(t, waitIn(s, Dirt{}))
		if got := waitTexts(it.Lines); strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
			t.Errorf("%s: the item's lines\n%q\nwant\n%q", name, got, tt.want)
		}
	}
}
