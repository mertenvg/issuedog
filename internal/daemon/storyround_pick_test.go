package daemon_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
)

// A story's tasks wait while a direction round a task asked on the story
// is open (SPEC §3.4's A story's waits, §8.1, §9.1), on verdictRigs wired
// as main's, with real temporary repos: none is picked, starts an
// implementer run, or moves into in-progress at pr-open, each uncounted,
// at no request, logged once a round, and each goes on the first pass a
// later move on the story answers the round. Other stories' tasks, and
// tasks with no parent, go on as before.

// storyRoundAsk files a task in story, at clarifying, whose run asked
// round on the story, and the story's round, as the implementer's
// question leaves them, and returns the task's number.
func storyRoundAsk(f *githubtest.Fake, story, round int) int {
	n := f.AddIssue("owner", "Show when a quote expires", "The booking page shows a quote's expiry.", "type:task", "priority:p1", "scope:booking")
	f.SetParent(n, story)
	f.AddLabel(n, app, "stage:clarifying")
	r, s, t := strconv.Itoa(round), strconv.Itoa(story), strconv.Itoa(n)
	f.AddComment(story, app, "Round "+r+".\n\n<!-- issuedog:transition from=planned to=planned round="+r+" run=rq"+r+" asker=implementer questions=1 task="+t+" -->")
	f.AddComment(n, app, "The implementer's questions are round "+r+" on story #"+s+".\n\n<!-- issuedog:transition from=in-progress to=clarifying round="+r+" run=rq"+r+" story="+s+" -->")
	return n
}

// storyRoundAnswer has story's latest move answer its open round, as a
// trusted answer's move does.
func storyRoundAnswer(f *githubtest.Fake, story int) {
	c := f.AddComment(story, "owner", "Refuse it.")
	id := strconv.FormatInt(c, 10)
	f.AddComment(story, app, "Answered.\n\n<!-- issuedog:transition from=planned to=planned cmd="+id+" seen="+id+" -->")
}

// storyRoundWait is the log's line on story 1's round 1, asked for task,
// waiting, as the pick logs it.
func storyRoundWait(task int) string {
	return "o/r#1: no task in it is picked, as its story #1's round 1, asked for #" + strconv.Itoa(task) + ", waits for an answer"
}

// newStoryRoundRig is a verdictRig with story 1, its branch cut and its
// tip checked as success, whose first implementer run commits.
func newStoryRoundRig(t *testing.T) (*githubtest.Fake, *verdictRig, string) {
	t.Helper()
	f := newFake(t)
	v := newVerdictRig(t, f, 3)
	tipStory(t, f)
	cut := v.tipCut(tipBranch)
	v.tipJudged(cut, 1, []githubtest.CheckRunState{tipCheck(cut, tipBranch, "success")})
	v.out(1, ivResult(t, implementerOutput(t, "commits")))
	return f, v, cut
}

// A ready task in a story whose round is open isn't picked, uncounted, with
// no blocked_by read, its own or its story's, and passes that wait are
// quiet, the wait logged once. Once a move answers the round, the next pass
// picks it, from the story branch's tip.
func TestStoryRoundPickWaits(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.Capture).
	f, v, cut := newStoryRoundRig(t)
	asker := storyRoundAsk(f, 1, 1)
	ready := pickStoryTask(f, "Refuse an expired quote")

	stop := logtest.Capture(t, logr.I)
	from := len(f.Requests())
	v.passes(2)
	v.quietPass("the round open")
	v.quietPass("again")
	logs := stop()
	if got := strings.Count(logs, storyRoundWait(asker)); got != 1 {
		t.Errorf("the wait was logged %d times; want once, in\n%s", got, logs)
	}
	if got := pickStoryReads(f, from); len(got) != 0 || v.runs() != 0 || pickStage(f, ready) != "stage:ready" {
		t.Errorf("the passes read blocked_by %v, ran claude %d times, and left #%d at %s; want no read, no run, and ready",
			got, v.runs(), ready, pickStage(f, ready))
	}

	storyRoundAnswer(f, 1)
	v.pickStoryPicked(ready, cut, "1")
}

// In the pass a story's task waits on its round, a task with no parent, or
// one in another story, is picked, and its run starts.
func TestStoryRoundOthersPicked(t *testing.T) {
	t.Parallel()
	for _, other := range []string{"no parent", "another story"} {
		t.Run(other, func(t *testing.T) {
			t.Parallel()
			f, v, _ := newStoryRoundRig(t)
			storyRoundAsk(f, 1, 1)
			ready := pickStoryTask(f, "Refuse an expired quote")
			var n int
			switch other {
			case "no parent":
				n = pickReady(f, "p2")
				f.AddLabel(n, "owner", "scope:booking")
			default:
				story := tipStoryAt(f, "Quote refunds", "planned", "type:story")
				branch := "issuedog/" + strconv.Itoa(story) + "-quote-refunds"
				tip := v.tipCut(branch)
				v.pass() // checks the other story's tip
				if !slices.Contains(f.State().CheckRuns, tipCheck(tip, branch, "success")) {
					t.Fatalf("the pass left the checks %+v; want the other story's tip %s checked as success", f.State().CheckRuns, tip)
				}
				n = f.AddIssue("owner", "Refund a quote", "Refunds work.", "type:task", "priority:p2", "scope:booking")
				f.SetParent(n, story)
				f.AddLabel(n, app, "stage:ready")
				f.AddComment(n, app, "<!-- issuedog:transition from=intake to=ready run=rready -->")
			}
			from := len(f.Requests())
			v.pass()
			if v.runs() != 1 || pickStage(f, n) != "stage:verifying" || pickStage(f, ready) != "stage:ready" {
				t.Fatalf("the pass ran claude %d times, and left #%d at %s, the story's task at %s; want once, verifying, and ready",
					v.runs(), n, pickStage(f, n), pickStage(f, ready))
			}
			if got := pickStoryReads(f, from); got[ready] != 0 || got[1] != 0 {
				t.Errorf("the pass read blocked_by %v; want none of the waiting task's or its story's", got)
			}
			if l := v.leaseOf("1"); l.Issue != n {
				t.Errorf("the run's lease = %+v; want it on #%d", l, n)
			}
		})
	}
}

// A task in a story at in-progress, as on a retry after findings, starts
// no run while its story's round is open, and counts no attempt, the wait
// logged once, with quiet passes. Once a move answers the round, its run
// starts, on attempt 1, from the story branch's tip.
func TestStoryRoundRunWaits(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.Capture).
	f, v, cut := newStoryRoundRig(t)
	task := f.AddIssue("owner", "Refuse an expired quote", "Booking an expired quote returns 410.", "type:task", "priority:p1", "scope:booking")
	f.SetParent(task, 1)
	f.AddLabel(task, app, "stage:in-progress")
	f.AddComment(task, app, "<!-- issuedog:transition from=ready to=in-progress run=rpick -->")
	asker := storyRoundAsk(f, 1, 1)

	stop := logtest.Capture(t, logr.I)
	v.passes(2)
	v.quietPass("the round open")
	v.quietPass("again")
	logs := stop()
	wait := "#" + strconv.Itoa(task) + ": no implementer run: its story #1's round 1, asked for #" + strconv.Itoa(asker) + ", waits for an answer"
	if got := strings.Count(logs, wait); got != 1 {
		t.Errorf("the wait was logged %d times; want once, in\n%s", got, logs)
	}
	if v.runs() != 0 || pickStage(f, task) != "stage:in-progress" {
		t.Errorf("the passes ran claude %d times, and left #%d at %s; want no run, and in-progress", v.runs(), task, pickStage(f, task))
	}
	if l := v.lease(); l.RunID != "" || l.Attempt != 0 {
		t.Errorf("the lease is %+v; want none, and no attempt counted", l)
	}

	storyRoundAnswer(f, 1)
	v.pass()
	if v.runs() != 1 || pickStage(f, task) != "stage:verifying" {
		t.Fatalf("the pass after the answer ran claude %d times, and left #%d at %s; want once, and verifying", v.runs(), task, pickStage(f, task))
	}
	if l := v.leaseOf("1"); l.Issue != task || l.StoryTip != cut || l.Attempt != 1 {
		t.Errorf("the run's lease = %+v; want it on #%d, naming the story tip %s, on attempt 1", l, task, cut)
	}
}

// A review's move of a task in a story at pr-open into in-progress waits
// while its story's round is open: it's kept, with no write to the task,
// as the pass writes only the digest, listing the story's round, and the
// story's assignees (SPEC §9.4, §9.6), and the passes that wait make no
// request but 304s. Once a move answers the round, the next pass makes the
// move. The rig picks nothing (pickOff).
func TestStoryRoundReviewWaits(t *testing.T) {
	t.Parallel()
	f, v, _, _, pr := storyMergeReady(t)
	v.pickOff()
	storyRoundAsk(f, 2, 1)
	f.ReviewPR(pr, wholeRunOwner, github.ReviewChangesRequested, "Rename it.", nil)
	writes := len(f.Writes())
	v.pass()
	if w := f.Writes()[writes:]; pickStage(f, 1) != "stage:pr-open" || len(w) != 2 || w[0].Path != "/issues/3" ||
		!strings.Contains(w[0].Body, `- Round 1, asked by the implementer working on #5: Show when a quote expires, waits for an answer.`) ||
		w[1].Method != "POST" || w[1].Path != "/issues/2/assignees" {
		t.Fatalf("the review's pass left the task at %s, and wrote %+v; want pr-open, and the digest listing the story's round, then the story's assignees", pickStage(f, 1), w)
	}
	// The assignee write moved the story's updated_at, so the next pass reads
	// it again, and writes nothing.
	writes = len(f.Writes())
	v.pass()
	if pickStage(f, 1) != "stage:pr-open" || len(f.Writes()) != writes {
		t.Fatalf("the pass after left the task at %s, and wrote %+v; want pr-open, and nothing", pickStage(f, 1), f.Writes()[writes:])
	}
	v.quietPass("a review waiting on the round")
	v.quietPass("again")
	storyRoundAnswer(f, 2)
	v.pass()
	if moves := storyFailureComments(f, 1, "<!-- issuedog:transition from=pr-open to=in-progress "); len(moves) != 1 || pickStage(f, 1) != "stage:in-progress" {
		t.Fatalf("the pass after the answer left the task at %s, with its moves to in-progress %q; want in-progress, by one", pickStage(f, 1), moves)
	}
	if got := storyMerges(f, 0, pr); len(got) != 0 {
		t.Errorf("the merges = %+v; want none", got)
	}
}
