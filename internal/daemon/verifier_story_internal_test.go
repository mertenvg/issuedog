package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// verifierStoryHead is the head task 2 is at verifying on, in
// verifierStoryFake.
var verifierStoryHead = strings.Repeat("e", 40)

// verifierStoryFake is storyRoundFake, with its task 2 moved on to
// verifying, on verifierStoryHead, as the implementer's commits leave it.
func verifierStoryFake(t testing.TB, stage string, extra ...string) *githubtest.Fake {
	t.Helper()
	f := storyRoundFake(t, stage, extra...)
	f.AddComment(2, storyRoundBot, "The implementer committed.\n\n<!-- issuedog:transition from=in-progress to=verifying attempt=1 run=rim head="+verifierStoryHead+" -->")
	f.AddLabel(2, storyRoundBot, "stage:verifying")
	f.RemoveLabel(2, storyRoundBot, "stage:in-progress")
	return f
}

// verifierStoryApply applies run1's question verdict, of qs, on task n of
// f, as a pass after step 1 does.
func verifierStoryApply(t testing.TB, f *githubtest.Fake, n int, qs ...interviewQuestion) error {
	t.Helper()
	out, err := json.Marshal(verifierOutput{Verdict: verdictQuestion, Notes: "MY-NOTES", Questions: qs})
	if err != nil {
		t.Fatal(err)
	}
	d := storyRoundDaemon(t, f)
	return (&Verifier{Daemon: d}).Apply(context.Background(), d.Step.Applier, Result{RunID: "run1", S: d.snaps[n], Output: out, Start: verifierStoryHead})
}

// A verifier's question on task 2 is round 3 on its story, after the
// story's interviewer and planner rounds: the story's planned → planned
// keyed by the run, with round=, questions=, task= and asker=verifier, its
// comment the round, the line naming the task and the verifier, and the cc
// line, with none of the notes; then the task's move verifying →
// clarifying, keyed by the same run, with story= and round=, and no
// questions=, its comment linking the round. Applied again, it writes
// nothing (SPEC §5.2, §9.1).
func TestVerifierStoryRound(t *testing.T) {
	t.Parallel()
	f := verifierStoryFake(t, "planned")
	q := storyRoundQuestion("Refuse a quote at its expiry second?")
	if err := verifierStoryApply(t, f, 2, q); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	want := renderStoryRound([]interviewQuestion{q}, 1, 3, 2, verifierAgent, []string{"owner"}) +
		"\n\n<!-- issuedog:transition from=planned to=planned round=3 run=run1 asker=verifier questions=1 task=2 -->"
	if got := storyRoundLast(f, 1); got != want {
		t.Errorf("the story's newest comment =\n%s\nwant\n%s", got, want)
	}
	if !strings.Contains(want, "\n\nAsked by the verifier working on #2; only this story's tasks wait for the answer.\n\ncc @owner\n\n") || strings.Contains(want, "MY-NOTES") {
		t.Errorf("the story's round =\n%s\nwant the line naming the task and the verifier, then the cc line, and no notes", want)
	}
	if got, want := storyRoundLast(f, 2), "The verifier's questions are round 3 on story #1, and this task waits there for the answer.\n\n"+
		"<!-- issuedog:transition from=verifying to=clarifying round=3 run=run1 story=1 -->"; got != want {
		t.Errorf("the task's newest comment =\n%s\nwant\n%s", got, want)
	}
	if labels := f.State().Issues[1].Labels; !slices.Contains(labels, "stage:clarifying") || slices.Contains(labels, "stage:verifying") {
		t.Errorf("the task's labels are %v, want stage:clarifying in place of stage:verifying", labels)
	}
	if labels := f.State().Issues[0].Labels; !slices.Contains(labels, "stage:planned") {
		t.Errorf("the story's labels are %v, want stage:planned still", labels)
	}
	none := func(int64) bool { return false }
	if got := allRounds(storyRoundSnap(t, f, 2), "issuedog", none); len(got) != 0 {
		t.Errorf("the task's rounds are %+v, want none", got)
	}
	if rounds := allRounds(storyRoundSnap(t, f, 1), "issuedog", none); len(rounds) != 3 || rounds[2].Number != 3 || rounds[2].Asker != verifierAgent {
		t.Errorf("the story's rounds are %+v, want the verifier's round 3 last", rounds)
	}

	writes := len(f.Writes())
	if err := verifierStoryApply(t, f, 2, q); err != nil {
		t.Fatalf("Apply again: %v", err)
	}
	if w := f.Writes()[writes:]; len(w) != 0 {
		t.Errorf("Apply again wrote %+v; want nothing", w)
	}
}

// A crash at each write of a verifier's story round, then a restart, ends
// with the clean run's writes: neither the story's round nor the task's
// move is written twice (SPEC §5.2).
func TestVerifierStoryRoundReplay(t *testing.T) {
	t.Parallel()
	q := storyRoundQuestion("Refuse a quote at its expiry second?")
	githubtest.Replay(t, func(tb testing.TB) *githubtest.Fake { return verifierStoryFake(tb, "planned") },
		func(f *githubtest.Fake) error { return verifierStoryApply(t, f, 2, q) })
}

// A story round already on the story, keyed by the run, as after a crash
// before the task's move, is the round the task's move names, and no
// other round is written on the story.
func TestVerifierStoryRoundWritten(t *testing.T) {
	t.Parallel()
	f := verifierStoryFake(t, "planned", "Round 4.\n\n<!-- issuedog:transition from=planned to=planned round=4 run=run1 asker=verifier questions=1 task=2 -->")
	stories := len(f.State().Issues[0].Comments)
	if err := verifierStoryApply(t, f, 2, storyRoundQuestion("Refuse a quote at its expiry second?")); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := len(f.State().Issues[0].Comments); got != stories {
		t.Errorf("the story has %d comments, want %d: no round written again", got, stories)
	}
	if got := storyRoundLast(f, 2); !strings.HasSuffix(got, "from=verifying to=clarifying round=4 run=run1 story=1 -->") {
		t.Errorf("the task's newest comment =\n%s\nwant its move naming round 4", got)
	}
}

// While the story isn't at planned, as while it's held, a verifier's
// question waits for a later pass (errApplyWaits), uncounted, writing
// nothing, and the task stays at verifying (SPEC §9.1).
func TestVerifierStoryRoundWaitsForPlanned(t *testing.T) {
	t.Parallel()
	f := verifierStoryFake(t, "held", "<!-- issuedog:transition from=planned to=held at=planned reason=owner cmd=99 -->")
	writes := len(f.Writes())
	err := verifierStoryApply(t, f, 2, storyRoundQuestion("Refuse a quote at its expiry second?"))
	if !errors.Is(err, errApplyWaits) || !applyWaits(err) {
		t.Errorf("Apply = %v; want it to wait for a later pass", err)
	}
	if w := f.Writes()[writes:]; len(w) != 0 {
		t.Errorf("Apply wrote %+v; want nothing", w)
	}
	if labels := f.State().Issues[1].Labels; !slices.Contains(labels, "stage:verifying") {
		t.Errorf("the task's labels are %v, want it left at verifying", labels)
	}
}

// A question on a task whose story is gone, here a task with no parent,
// fails the check (rule question-story): it's no readable verdict, so the
// task goes back to in-progress on findings, naming the rule, and no round
// is posted anywhere.
func TestVerifierStoryRoundNoStory(t *testing.T) {
	t.Parallel()
	f := verifierStoryFake(t, "planned")
	task := f.AddIssue("owner", "A task with no parent", "No story.", "type:task")
	f.AddLabel(task, storyRoundBot, "stage:verifying")
	f.AddComment(task, storyRoundBot, "<!-- issuedog:transition from=in-progress to=verifying attempt=1 run=rim head="+verifierStoryHead+" -->")
	stories := len(f.State().Issues[0].Comments)
	if err := verifierStoryApply(t, f, task, storyRoundQuestion("Refuse a quote at its expiry second?")); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	got := storyRoundLast(f, task)
	if !strings.Contains(got, "rule question-story: the task has no story, so the verifier asks no question") ||
		!strings.Contains(got, "from=verifying to=in-progress") || strings.Contains(got, "### Questions") {
		t.Errorf("the task's newest comment =\n%s\nwant the move back to in-progress naming rule question-story, and no round", got)
	}
	if n := len(f.State().Issues[0].Comments); n != stories {
		t.Errorf("the story has %d comments, want %d", n, stories)
	}
}

// The verifier's preamble names the task's story, its rounds so far and
// the next round's number, and that only a direction question may be
// asked, there; with none yet, round 1; and with no story, that it never
// returns question, and gives no round.
func TestVerifierPreambleStory(t *testing.T) {
	t.Parallel()
	c := config.Defaults()
	c.Loop.MaxQuestionsPerRound = 4
	rounds := []interviewerRound{{Number: 1, Questions: 2}, {Number: 2, Questions: 1}}
	want := "\n\n- This task is in story #879, so a question round is posted there, as the story's round, and only that story's tasks wait for its answer. " +
		"Return `question` only for direction questions, each with `kind` `direction`: judge anything else by the simplest sound reading, and record it in `decisions`. " +
		"Questions so far on story #879: round 1 (Q1.1–1.2), round 2 (Q2.1). A question round now is round 3. " +
		"At most 4 questions in a round, each with 2 to 4 options.\n\n"
	if got := verifierPreamble(c, 879, rounds, "abc"); !strings.Contains(got, want) {
		t.Errorf("the preamble =\n%s\nwant it to say\n%s", got, want)
	}
	if first := verifierPreamble(c, 879, nil, "abc"); !strings.Contains(first, "- This task is in story #879, ") ||
		!strings.Contains(first, "No questions have been asked on story #879 yet, so a question round now is round 1. At most 4 questions in a round") {
		t.Errorf("the preamble with a story and no rounds =\n%s\nwant story #879 named, and round 1 next", first)
	}
	none := verifierPreamble(c, 0, nil, "abc")
	if want := "\n\n- This task has no story, so never return `question`: judge every ambiguous criterion by the simplest sound reading, " +
		"say so in `notes`, and record it in `decisions`.\n\n"; !strings.Contains(none, want) || strings.Contains(none, "round 1") || strings.Contains(none, "questions in a round") {
		t.Errorf("the preamble with no story =\n%s\nwant it to say\n%s\nand to give no round", none, want)
	}
}

// A dirty round on the story doesn't count, so the verifier's question
// takes its number (SPEC §9.1): the round is cancelled, and its number is
// reused.
func TestVerifierStoryRoundReusesADirtyRound(t *testing.T) {
	t.Parallel()
	asked := "Round 3.\n\n<!-- issuedog:transition from=planned to=planned round=3 run=r5 asker=implementer questions=1 task=2 -->"
	f := verifierStoryFake(t, "planned", asked)
	cs := storyRoundSnap(t, f, 1).Comments
	f.EditComment(cs[len(cs)-1].ID, "eve", asked+"\n\nEdited.")
	if err := verifierStoryApply(t, f, 2, storyRoundQuestion("Refuse a quote at its expiry second?")); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := storyRoundLast(f, 1); !strings.HasSuffix(got, "<!-- issuedog:transition from=planned to=planned round=3 run=run1 asker=verifier questions=1 task=2 -->") {
		t.Errorf("the story's newest comment =\n%s\nwant the verifier's round 3, the dirty round's number", got)
	}
	if got := storyRoundLast(f, 2); !strings.HasSuffix(got, "from=verifying to=clarifying round=3 run=run1 story=1 -->") {
		t.Errorf("the task's newest comment =\n%s\nwant its move naming round 3", got)
	}
}

// A verifier's question whose story has left planned for good since step 1
// read it, closed or dropped, doesn't wait for a later pass: it fails rule
// question-story, which is no readable verdict, so the task goes back to
// in-progress on findings, naming the rule, and nothing is posted on the
// story.
func TestVerifierStoryRoundStoryGone(t *testing.T) {
	t.Parallel()
	for _, tt := range storyRoundGone {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := verifierStoryFake(t, "planned")
			out, err := json.Marshal(verifierOutput{Verdict: verdictQuestion, Questions: []interviewQuestion{storyRoundQuestion("Refuse a quote at its expiry second?")}})
			if err != nil {
				t.Fatal(err)
			}
			d := storyRoundDaemon(t, f)
			tt.change(f)
			stories := len(f.State().Issues[0].Comments)
			if err := (&Verifier{Daemon: d}).Apply(context.Background(), d.Step.Applier, Result{RunID: "run1", S: d.snaps[2], Output: out, Start: verifierStoryHead}); err != nil {
				t.Fatalf("Apply = %v; want the question applied as no readable verdict, not a wait", err)
			}
			got := storyRoundLast(f, 2)
			if !strings.Contains(got, "rule question-story: the task's story #1 is closed or dropped, so the task asks no question") ||
				!strings.Contains(got, "from=verifying to=in-progress") || strings.Contains(got, "### Questions") || strings.Contains(got, "simplest sound option") {
				t.Errorf("the task's newest comment =\n%s\nwant the move back to in-progress naming rule question-story, and no round", got)
			}
			if n := len(f.State().Issues[0].Comments); n != stories {
				t.Errorf("the story has %d comments, want %d", n, stories)
			}
		})
	}
}
