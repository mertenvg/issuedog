package daemon_test

import (
	"fmt"
	"strings"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// replannedBefore is a task's move to planning on an earlier round's
// attempt cap, with replan=1: a task whose markers hold it was re-planned
// once already, so its next cap hands it off.
const replannedBefore = "<!-- issuedog:transition from=in-progress to=planning event=ain-progress-0 replan=1 -->"

// replannedTask is implementerTask's task, but re-planned before: the App
// comment holding its move to in-progress holds replannedBefore first, so
// its comments keep their IDs.
func replannedTask(f *githubtest.Fake) int {
	n := f.AddIssue("owner", "Issue", "Refuse an expired quote.")
	for _, l := range []string{"stage:in-progress", "priority:p1", "scope:booking"} {
		f.AddLabel(n, app, l)
	}
	f.AddComment(n, app, replannedBefore+"\n<!-- issuedog:transition from=intake to=in-progress run=rin-progress -->")
	f.SetType(n, "Task")
	return n
}

// replannedVerifierTask is verifierTask's task, but re-planned before:
// the App comment holding its move to verifying holds replannedBefore
// first.
func replannedVerifierTask(f *githubtest.Fake, head string) (int, int64) {
	n := f.AddIssue("owner", "Refuse an expired quote", "Booking an expired quote returns 410.", "type:task", "priority:p1", "scope:booking")
	f.AddLabel(n, app, "stage:verifying")
	return n, f.AddComment(n, app, "The implementer committed.\n\n"+replannedBefore+
		"\n<!-- issuedog:transition from=in-progress to=verifying attempt=1 run=r1 head="+head+" -->")
}

// replannedVerifying is roundVerifying's task 1, but re-planned before
// (replannedTask).
func replannedVerifying(f *githubtest.Fake, head string) int64 {
	n := replannedTask(f)
	f.RemoveLabel(n, app, "stage:in-progress")
	f.AddLabel(n, app, "stage:verifying")
	return f.AddComment(n, app, "The implementer committed.\n\n"+
		"<!-- issuedog:transition from=in-progress to=verifying attempt=2 run=r2 head="+head+" -->")
}

// replannedRoundTask is roundTask's task 1, its findings on attempt of
// head, but re-planned before (replannedTask).
func replannedRoundTask(f *githubtest.Fake, attempt int, head string) {
	n := replannedTask(f)
	moved := f.AddComment(n, app, fmt.Sprintf("The implementer committed.\n\n"+
		"<!-- issuedog:transition from=in-progress to=verifying attempt=%d run=r%d head=%s -->", attempt, attempt, head))
	f.AddComment(n, app, fmt.Sprintf("Verify failed on attempt %d of 4, at `%s`.\n\n", attempt, head)+findingsAttemptMarker(moved, head, attempt, moved))
}

// replannedReplayTask is verifierReplayTask's task, but re-planned before:
// the App comment holding its move to verifying holds replannedBefore
// first.
func replannedReplayTask(f *githubtest.Fake, attempt int, head string) int64 {
	n := f.AddIssue("owner", "Refuse an expired quote", "Booking an expired quote returns 410.", "type:task", "priority:p1", "scope:booking")
	f.AddLabel(n, app, "stage:verifying")
	return f.AddComment(n, app, fmt.Sprintf("The implementer committed.\n\n%s\n"+
		"<!-- issuedog:transition from=in-progress to=verifying attempt=%d run=r1 head=%s -->", replannedBefore, attempt, head))
}

// replannedVerifierRoundTask is verifierRoundTask's task, but re-planned
// before: an App comment holding replannedBefore comes before the owner
// sets it to in-progress.
func replannedVerifierRoundTask(f *githubtest.Fake) int {
	n := f.AddIssue(wholeRunOwner, "Refuse an expired quote", "Booking an expired quote returns 410.", "type:task", "priority:p1", "scope:booking")
	f.AddComment(n, app, "Re-planned once.\n\n"+replannedBefore)
	f.AddLabel(n, wholeRunOwner, "stage:in-progress")
	return n
}

// replannedHistory is the account a hand-off on a task re-planned before,
// as these fixtures hold it, gives after its opening: no account of round
// 1 and no reason, as the fixtures hold no notice and no re-planned move,
// then round 2's, bullets, its attempts attempts, under its bold line.
func replannedHistory(attempts int, bullets ...string) string {
	noun := "attempts"
	if attempts == 1 {
		noun = "attempt"
	}
	return replannedHistoryStart + fmt.Sprintf(", %d %s:**\n\n", attempts, noun) + strings.Join(bullets, "\n\n") + "\n\n"
}

// maxTurnsBullet is round 2's account of attempt k, a run that failed on
// its turns.
func maxTurnsBullet(k int) string {
	return fmt.Sprintf("- Attempt %d: the run failed before it committed:\n\n  ```text\n  run failed with subtype \"error_max_turns\"\n  ```", k)
}

// loggedBullet is round 2's account of attempt k, a run that failed with
// no cause kept.
func loggedBullet(k int) string {
	return fmt.Sprintf("- Attempt %d: the run failed before it committed; see the daemon's log for why.", k)
}

// roundTitle is the PR title implementerOutput's commits give.
const roundTitle = "feat: refuse booking an expired quote, with a link to a new one"

// foundBullet is round 2's account of attempt k, whose head, titled
// title, or with no PR title kept for "", failed verify with findings,
// quoted in a fence of four backticks, indented under the bullet.
func foundBullet(k int, title, findings string) string {
	committed := "the implementer committed a head, with no PR title kept"
	if title != "" {
		committed = "the implementer committed a head titled " + title
	}
	lines := strings.Split("````text\n"+findings+"\n````", "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = "  " + l
		}
	}
	return fmt.Sprintf("- Attempt %d: %s, and verify found:\n\n", k, committed) + strings.Join(lines, "\n")
}

// replannedHistoryStart is replannedHistory up to round 2's bold line's
// count of attempts.
const replannedHistoryStart = "**Round 1:**\n\nI find no account of it on this task.\n\n**The re-plan:**\n\nI find no reason for it on this task.\n\n**Round 2"
