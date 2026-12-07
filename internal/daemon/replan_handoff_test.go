package daemon_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file is the hand-offs of a task re-planned at its attempt cap
// (SPEC §8.3): the planner's failed runs re-planning it hand it off from
// planning with round one's account, and a second cap, from failed
// implementer runs, the checks' findings or the verifier's, hands it off
// with round one's account, the re-plan's reason and round two's account,
// and a later cap with each later round's too. A trusted /done or 👍 on
// any of them sends the task back to ready.

// The re-plan of historyTask, as the daemon writes it: round 1's account
// in its notice, and the planner's reason in its move to ready.
const (
	historyAccount = "- Attempt 1: the run failed before it committed:\n\n  ```text\n  run failed with subtype \"error_max_turns\"\n  ```"
	historyReason  = "Split the refusal from the new-quote link."
)

// historyTask files a task, re-planned on an earlier round's cap, as the
// daemon leaves it: the App's notice of its move to planning, with round
// 1's account (historyAccount), the planner's move to ready, with
// historyReason, then the move that picked it.
func historyTask(f *githubtest.Fake, stage string) int {
	n := f.AddIssue("owner", "Refuse an expired quote", "Booking an expired quote returns 410.", "type:task", "priority:p1", "scope:booking")
	f.AddLabel(n, app, "stage:"+stage)
	f.AddComment(n, app, replanOpening(1)+historyAccount+replanClosing+
		"<!-- issuedog:transition from=in-progress to=planning event=ain-progress-0 replan=1 -->")
	f.AddComment(n, app, "I've re-planned this task after its round's attempts failed, and rewritten it in the description above.\n\n"+
		"Why: "+historyReason+"\n\nIt starts a new round at `ready`.\n\n<!-- issuedog:transition from=planning to=ready run=rp replan=1 -->")
	f.AddComment(n, app, "<!-- issuedog:transition from=ready to=in-progress run=rpick -->")
	return n
}

// historyOf is the history a second cap's hand-off on historyTask gives
// after its opening: round 1's account, the reason, then round 2's,
// bullets, its attempts attempts.
func historyOf(attempts int, bullets ...string) string {
	return "**Round 1, 1 attempt:**\n\n" + historyAccount + "\n\n**The re-plan:**\n\nWhy: " + historyReason + "\n\n" +
		strings.TrimPrefix(replannedHistory(attempts, bullets...), strings.TrimSuffix(replannedHistoryStart, "**Round 2"))
}

// handoffEnds checks that a trusted /done, or a trusted 👍 on comment id,
// the hand-off, sends task n back to ready on handoff-done.
func handoffEnds(t *testing.T, f *githubtest.Fake, n int, id int64, how string) {
	t.Helper()
	if how == "/done" {
		f.AddComment(n, "owner", "/done")
	} else {
		f.AddReaction(id, "owner", "+1")
	}
	iterate(t, handbackDaemon(t, f, newOrigin(t)))
	is := f.State().Issues[n-1]
	if last := is.Comments[len(is.Comments)-1].Body; !slices.Contains(is.Labels, "stage:ready") ||
		!strings.Contains(last, "<!-- issuedog:transition from=needs-human to=ready ") {
		t.Errorf("after %s, labels %q, the newest comment\n%s\nwant ready, on the move there", how, is.Labels, last)
	}
}

// replanLoop is restartCapRig on implementerTask with the planner at
// planning, after the implementer's 3 failed runs re-planned the task.
func replanLoop(t *testing.T, f *githubtest.Fake) (*rig, int) {
	t.Helper()
	n := implementerTask(f)
	o := newOrigin(t)
	o.commit(config.Path, "types: labels\nnotify: [owner]\nscopes: [booking, docs]\nloop:\n  idle_sleep: 7s\n")
	g := restartCapRig(t, f, o, t.TempDir())
	if err := os.WriteFile(g.path("claude", "claude"), []byte(planReplanClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	g.r.Stages[state.Planning] = &daemon.Planner{Daemon: g.d}
	for range 3 {
		g.pass()
	}
	if stage := pickStage(f, n); stage != "stage:planning" {
		t.Fatalf("after the cap, #%d is at %s, want planning", n, stage)
	}
	return g, n
}

// The planner's runs re-planning a task fail loop.max_attempts times in a
// row: the task moves planning → needs-human on attempt-cap, keyed by the
// planner's round, with a hand-off saying the re-plan's runs failed, why
// the last did, and round one's account, and no state error.
func TestReplanPlannerCapHandsOff(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"/done", "👍"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			g, n := replanLoop(t, f)
			for range 3 {
				g.pass()
			}
			if stage := pickStage(f, n); stage != "stage:needs-human" || g.runs() != 6 || len(errorMarkers(f, n)) != 0 {
				t.Fatalf("after 3 planner runs, #%d is at %s, after %d runs, with errors %q; want needs-human, 6, and none",
					n, stage, g.runs(), errorMarkers(f, n))
			}
			why := "the run failed before it committed:\n\n  ```text\n  run failed with subtype \"error_max_turns\"\n  ```"
			cs := implementerComments(t, f, n)
			last := cs[len(cs)-1]
			for _, part := range []string{
				"This task's attempts in its round failed, so I re-planned it, but the planner's 3 runs re-planning it failed, so I've stopped running the planner here.\n\n" +
					"The last run failed:\n\n```text\nrun failed with subtype \"error_max_turns\"\n```\n\n" +
					"**Round 1, 3 attempts:**\n\n- Attempt 1: " + why + "\n\n- Attempt 2: " + why + "\n\n- Attempt 3: " + why + "\n\n**Goal:** ",
				"or narrow this task by hand.\n**Kind:** settings\n",
				"\n\ncc @owner\n\n" + fmt.Sprintf("<!-- issuedog:transition from=planning to=needs-human event=a%s seen=", g.leaseOf("6").AttemptKey),
			} {
				if !strings.Contains(last.Body, part) {
					t.Errorf("the hand-off =\n%s\nwant it to hold\n%s", last.Body, part)
				}
			}
			handoffEnds(t, f, n, last.ID, how)
		})
	}
}

// After the re-plan, the rewritten task's implementer runs fail
// loop.max_attempts times: the cap hands it off as today, and its comment
// gives round one's account, the planner's reason and round two's account
// after its opening.
func TestReplanSecondCapFromRuns(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	g, n := replanLoop(t, f)
	g.claude(ivResult(t, planReplanOutput(t, "docs")), 0)
	g.pass()
	g.claude(failOut, 1)
	for range 3 {
		g.pass()
	}
	cs := implementerComments(t, f, n)
	last := cs[len(cs)-1]
	turns := []string{maxTurnsBullet(1), maxTurnsBullet(2), maxTurnsBullet(3)}
	want := "This task's 3 attempts in this round failed, so I've stopped running the implementer here.\n\n" +
		"The last attempt, a run, failed:\n\n```text\nrun failed with subtype \"error_max_turns\"\n```\n\n" +
		"**Round 1, 3 attempts:**\n\n" + strings.Join(turns, "\n\n") + "\n\n**The re-plan:**\n\nWhy: " + planReplanReason + "\n\n" +
		"**Round 2, 3 attempts:**\n\n" + strings.Join(turns, "\n\n") + "\n\n**Goal:** Set what only you hold that the implementer's runs on this task need: "
	if pickStage(f, n) != "stage:needs-human" || !strings.HasPrefix(last.Body, want) || !strings.Contains(last.Body, " to=needs-human event=a") {
		t.Fatalf("#%d is at %s, its newest comment\n%s\nwant needs-human, on the cap's hand-off starting\n%s", n, pickStage(f, n), last.Body, want)
	}
	handoffEnds(t, f, n, last.ID, "👍")
}

// After a second cap's hand-off, a /done starts a third round, whose
// implementer runs fail loop.max_attempts times too: its hand-off gives
// round one's account, the planner's reason, round two's account, as the
// second cap's hand-off gave it, and the third round's, each under its
// own number.
func TestReplanThirdCapFromRuns(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	g, n := replanLoop(t, f)
	g.claude(ivResult(t, planReplanOutput(t, "docs")), 0)
	g.pass()
	g.claude(failOut, 1)
	for range 3 {
		g.pass()
	}
	cs := implementerComments(t, f, n)
	handoffEnds(t, f, n, cs[len(cs)-1].ID, "/done")
	for range 3 {
		g.pass()
	}
	cs = implementerComments(t, f, n)
	last := cs[len(cs)-1]
	turns := strings.Join([]string{maxTurnsBullet(1), maxTurnsBullet(2), maxTurnsBullet(3)}, "\n\n")
	want := "This task's 3 attempts in this round failed, so I've stopped running the implementer here.\n\n" +
		"The last attempt, a run, failed:\n\n```text\nrun failed with subtype \"error_max_turns\"\n```\n\n" +
		"**Round 1, 3 attempts:**\n\n" + turns + "\n\n**The re-plan:**\n\nWhy: " + planReplanReason + "\n\n" +
		"**Round 2, 3 attempts:**\n\n" + turns + "\n\n**Round 3, 3 attempts:**\n\n" + turns +
		"\n\n**Goal:** Set what only you hold that the implementer's runs on this task need: "
	if pickStage(f, n) != "stage:needs-human" || !strings.HasPrefix(last.Body, want) || !strings.Contains(last.Body, " to=needs-human event=a") {
		t.Fatalf("#%d is at %s, its newest comment\n%s\nwant needs-human, on the cap's hand-off starting\n%s", n, pickStage(f, n), last.Body, want)
	}
}

// The checks' findings on the round's last attempt of a re-planned task
// hand it off as today, with each round's account and the reason between
// the opening and the findings.
func TestReplanSecondCapFromChecks(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := historyTask(f, "in-progress")
	commits := ivResult(t, implementerOutput(t, "commits"))
	g := roundRig(t, f, roundConfig(2, "high"), commits, commits)
	main := gitIn(t, g.d.Clone.Dir(), "rev-parse", "main")
	var move int64
	for range 2 {
		g.pass()
		cs := implementerComments(t, f, n)
		move = cs[len(cs)-1].ID
		g.pass()
	}
	head1, head2 := g.trimmed("commit.1"), g.trimmed("commit.2")
	history := historyOf(2, foundBullet(1, roundTitle, falseFindings(1, 2, head1, main, true)), foundBullet(2, roundTitle, falseFindings(2, 2, head2, main, false)))
	cs := implementerComments(t, f, n)
	last := cs[len(cs)-1]
	if want := verifyCapText(2, 2, head2, main, history) + "\n\n" + verifyCapMarker(move, move); last.Body != want || pickStage(f, n) != "stage:needs-human" {
		t.Fatalf("the newest comment =\n%s\nwith the task at %s; want\n%s\nat needs-human", last.Body, pickStage(f, n), want)
	}
	handoffEnds(t, f, n, last.ID, "/done")
}

// The verifier's request_changes on the round's last attempt of a
// re-planned task hands it off as today, with each round's account and the
// reason between the opening and the findings.
func TestReplanSecondCapFromVerifier(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newVerdictRig(t, f, 1)
	head := v.head()
	n := historyTask(f, "verifying")
	f.AddComment(n, app, "The implementer committed.\n\n<!-- issuedog:transition from=in-progress to=verifying attempt=1 run=r1 head="+head+" -->")
	v.out(1, ivResult(t, verifierOutput(t, "request_changes")))
	v.passes(2)
	if pickStage(f, n) != "stage:needs-human" {
		t.Fatalf("after the verdict, the task is at %s, want needs-human", pickStage(f, n))
	}
	findings := "The verifier asked for changes on attempt 1 of 1, at `" + head + "`.\n\n### A quote past its expiry time can't be booked\n\n"
	body := verifierNewest(f, n)
	for _, part := range []string{
		"This task's 1 attempts in this round failed, so I've stopped running the implementer here.\n\n" +
			strings.TrimSuffix(historyOf(1), "\n\n") + "- Attempt 1: the implementer committed a head, with no PR title kept, and verify found:\n\n  ```text\n  " + strings.ReplaceAll(findings, "\n\n", "\n\n  "),
		"  ```\n\n" + findings,
		"\n\ncc @" + wholeRunOwner + "\n\n<!-- issuedog:transition from=verifying to=needs-human ",
	} {
		if !strings.Contains(body, part) {
			t.Errorf("the hand-off =\n%s\nwant it to hold\n%s", body, part)
		}
	}
	cs := implementerComments(t, f, n)
	handoffEnds(t, f, n, cs[len(cs)-1].ID, "👍")
}

// A pass after the planner's cap starts no run, and writes no second
// hand-off: the task waits on the owner.
func TestReplanPlannerCapOnce(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	g, n := replanLoop(t, f)
	for range 4 {
		g.pass()
	}
	var handoffs int
	for _, c := range implementerComments(t, f, n) {
		if slices.ContainsFunc(github.ParseMarkers(c.Body), func(m github.Marker) bool {
			return m.Kind == "transition" && m.Fields["from"] == "planning" && m.Fields["to"] == "needs-human"
		}) {
			handoffs++
		}
	}
	if handoffs != 1 || g.runs() != 6 {
		t.Errorf("%d hand-offs from planning, after %d runs; want one, after 6: a pass after the cap writes nothing", handoffs, g.runs())
	}
}

// A task a person moved to planning by hand, with no re-plan's move there,
// whose planner's runs failed loop.max_attempts times, as a run the
// daemon left ended before a restart: it was never re-planned, so it gets
// the planner's kind=attempts state error, not the re-plan's hand-off, and
// stays at planning (#1164).
func TestPlannerCapOnTaskMovedByHand(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := fileAt(f, "in-progress", "Refuse an expired quote.", "priority:p1", "scope:booking")
	f.SetType(n, "Task")
	f.RemoveLabel(n, app, "stage:in-progress")
	f.AddLabel(n, app, "stage:planning")
	moved := f.AddComment(n, app, "<!-- issuedog:transition from=in-progress to=planning event=9001 by=owner -->")
	key := "planning-" + strconv.FormatInt(moved, 10)
	root := t.TempDir()
	l, err := json.Marshal(daemon.Lease{Issue: n, Stage: state.Planning, RunID: "old", Failed: true, Attempt: 3,
		AttemptKey: key, PublicFailure: "run failed with subtype \"error_max_turns\""})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "state", "lease.json"), l, 0o600); err != nil {
		t.Fatal(err)
	}
	g := newRig(t, f, newOrigin(t), root)
	g.d.Config.Loop.MaxAttempts = 3
	g.r.Stages[state.Planning] = &daemon.Planner{Daemon: g.d}
	g.claude(okOut, 0)
	if err := g.work(n); err != nil {
		t.Fatal(err)
	}
	want := "The planner run failed 3 times in a row, so I've stopped running it here. New input, or a move to another stage, lets it run again.\n\n" +
		"The last attempt failed:\n\n```text\nrun failed with subtype \"error_max_turns\"\n```"
	got := newestComment(f, n)
	if stage := pickStage(f, n); stage != "stage:planning" || g.runs() != 0 || !strings.HasPrefix(got, want) ||
		!slices.Equal(errorMarkers(f, n), []string{"<!-- issuedog:error kind=attempts key=" + key + " -->"}) || strings.Contains(got, "re-plan") {
		t.Errorf("after the planner's cap, #%d is at %s, after %d runs, its newest comment\n%s\nwant planning, no run, and the cap's state error\n%s\nkeyed %s",
			n, stage, g.runs(), got, want, key)
	}
}

// On a re-planned task, the verifier's runs on round two's head fail
// loop.max_attempts times: its hand-off gives each round's account after
// why the last run failed. A /done starts round three, whose head's
// verifier runs fail too, and that hand-off keeps round two's number and
// its account, read from the first, before round three's own.
func TestReplanVerifierCapThenCap(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newVerdictRig(t, f, 2)
	head := v.head()
	n := historyTask(f, "verifying")
	into := "The implementer committed.\n\n<!-- issuedog:transition from=in-progress to=verifying attempt=1 run=%s head=" + head + " -->"
	f.AddComment(n, app, fmt.Sprintf(into, "r1"))
	for k := 1; k <= 4; k++ {
		v.out(k, failOut)
	}
	v.passes(3)
	bullet := "- Attempt 1: the implementer committed a head, with no PR title kept, and its findings aren't on the issue."
	opening := "The verifier's 2 runs on this head failed, so I've stopped running it here. " +
		"That says nothing about the head, and uses none of this task's attempts.\n\n" +
		"The last run failed:\n\n```text\nrun failed with subtype \"error_max_turns\"\n```\n\n"
	want := opening + historyOf(1, bullet) + "**Goal:** "
	if body := verifierNewest(f, n); pickStage(f, n) != "stage:needs-human" || !strings.HasPrefix(body, want) {
		t.Fatalf("#%d is at %s, its newest comment\n%s\nwant needs-human, on the hand-off starting\n%s", n, pickStage(f, n), body, want)
	}
	cs := implementerComments(t, f, n)
	handoffEnds(t, f, n, cs[len(cs)-1].ID, "/done")
	f.RemoveLabel(n, app, "stage:ready")
	f.AddLabel(n, app, "stage:verifying")
	f.AddComment(n, app, "<!-- issuedog:transition from=ready to=in-progress run=rpick2 -->")
	f.AddComment(n, app, fmt.Sprintf(into, "r2"))
	v.passes(3)
	want = opening + historyOf(1, bullet) + "**Round 3, 1 attempt:**\n\n" + bullet + "\n\n**Goal:** "
	if body := verifierNewest(f, n); pickStage(f, n) != "stage:needs-human" || !strings.HasPrefix(body, want) {
		t.Fatalf("#%d is at %s, its newest comment\n%s\nwant needs-human, on the hand-off starting\n%s", n, pickStage(f, n), body, want)
	}
}
