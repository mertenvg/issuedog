package daemon_test

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// implementerStory files story 1, at planned, whose interviewer asked
// round 1, of two questions, and whose planner asked round 2, of one,
// before the App planned it, then its task 2, at ready.
func implementerStory(f *githubtest.Fake) {
	n := f.AddIssue("owner", tipStoryTitle, "The story.", "priority:p1", "type:story")
	f.AddLabel(n, app, "stage:planned")
	f.AddComment(n, app, "<!-- issuedog:transition from=intake to=clarifying run=r0 -->")
	f.AddComment(n, app, "Round 1.\n\n<!-- issuedog:transition from=clarifying to=clarifying round=1 run=r1 questions=2 -->")
	f.AddComment(n, app, "<!-- issuedog:transition from=spec-review to=planning cmd=r9 -->")
	f.AddComment(n, app, "Round 2.\n\n<!-- issuedog:transition from=planning to=planning round=2 run=r3 questions=1 -->")
	f.AddComment(n, app, "<!-- issuedog:transition from=plan-review to=planned run=rp -->")
	pickStoryTask(f, "Refuse an expired quote")
}

// implementerRound is the App's comment on the move to clarifying of run,
// which asked the golden question output as round round on task n itself,
// with seen, and the cc line for owner, as the implementer's rounds were
// posted before they moved to the task's story.
func implementerRound(n, round int, run string, seen int64) string {
	return fmt.Sprintf("### Questions for #%d (round %d)\n\n", n, round) +
		"**1. Should a quote booked at the exact second it expires be refused or accepted?** Blocks: #126\n" +
		"   a. Refused (recommended): the expiry time is the first moment the quote is no longer valid, as the quote API documents it\n" +
		"   b. Accepted, and refused only after that second\n\n" +
		"Reply in plain words, in one comment.\n\n" +
		"cc @owner\n\n" +
		fmt.Sprintf("<!-- issuedog:transition from=in-progress to=clarifying round=%d run=%s questions=1 seen=%d -->", round, run, seen)
}

// storyRoundText is the App's comment on story 1's move that asks the
// golden question output as round round, for task 2's run run, with the cc
// line for wholeRunOwner.
func storyRoundText(round int, run string) string {
	return fmt.Sprintf("### Questions for #1 (round %d)\n\n", round) +
		"**1. Should a quote booked at the exact second it expires be refused or accepted?** Blocks: #126\n" +
		"   a. Refused (recommended): the expiry time is the first moment the quote is no longer valid, as the quote API documents it\n" +
		"   b. Accepted, and refused only after that second\n\n" +
		"Reply in plain words, in one comment, or react 👍 to this comment to take every recommended option.\n\n" +
		"Asked by the implementer working on #2; only this story's tasks wait for the answer.\n\n" +
		"cc @" + wholeRunOwner + "\n\n" +
		fmt.Sprintf("<!-- issuedog:transition from=planned to=planned round=%d run=%s asker=implementer questions=1 task=2 -->", round, run)
}

// storyQuestionRig is a verdictRig with implementerStory's story and task,
// whose first implementer run returns out, run up to the pass that picks
// the task: the story branch is cut, and its tip checked.
func storyQuestionRig(t *testing.T, out map[string]any) (*githubtest.Fake, *verdictRig) {
	t.Helper()
	f := newFake(t)
	v := newVerdictRig(t, f, 3)
	implementerStory(f)
	v.out(1, ivResult(t, out))
	tip := v.pickStoryCut(tipBranch, 2)
	v.pickStoryChecked(tipBranch, tip, "success", 2)
	return f, v
}

// A question on a task in a story is the story's round (SPEC §9.1): it
// moves the story planned → planned, keyed by the task's run, as round 3,
// after the story's interviewer round 1 and planner round 2, with task=
// and asker=, its comment the round, the line naming the task, then the cc
// line. Then the task moves in-progress → clarifying, keyed by the same
// run, with story= and round=, and no questions=, its comment linking the
// round, with no cc line. Nothing runs at clarifying, the pass after
// writes only the digest, listing the story's round, which names the task,
// and the story's assignees (SPEC §9.4, §9.6), and the pass after that
// writes nothing.
func TestImplementerQuestionRound(t *testing.T) {
	t.Parallel()
	f, v := storyQuestionRig(t, implementerOutput(t, "question"))

	v.pass()
	if v.runs() != 1 || pickStage(f, 2) != "stage:clarifying" || pickStage(f, 1) != "stage:planned" {
		t.Fatalf("the pick's pass ran claude %d times, leaving #2 at %s and #1 at %s; want once, clarifying and planned", v.runs(), pickStage(f, 2), pickStage(f, 1))
	}
	sys, err := os.ReadFile(v.path("claude", "ctx.1", "system.md"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "- This task is in story #1, so a question round is posted there, as the story's round, and only that story's tasks wait for its answer. " +
		"Return `question` only for direction questions, each with `kind` `direction`: decide anything else by the simplest sound option, and record it in `decisions`. " +
		"Questions so far on story #1: round 1 (Q1.1–1.2), round 2 (Q2.1). A question round now is round 3. At most 7 questions in a round"; !strings.Contains(string(sys), want) {
		t.Errorf("the run's system.md =\n%s\nwant it to say\n%s", sys, want)
	}
	story := implementerComments(t, f, 1)
	if got, want := story[len(story)-1], storyRoundText(3, "run2"); got.Author.Login != app || got.Body != want {
		t.Errorf("the story's newest comment, by %s, =\n%s\nwant the App's\n%s", got.Author.Login, got.Body, want)
	}
	task := implementerComments(t, f, 2)
	last := task[len(task)-1]
	if want := "The implementer's questions are round 3 on story #1, and this task waits there for the answer.\n\n" +
		"<!-- issuedog:transition from=in-progress to=clarifying round=3 run=run2 "; last.Author.Login != app || !strings.HasPrefix(last.Body, want) ||
		!strings.HasSuffix(last.Body, " story=1 -->") || strings.Contains(last.Body, "questions=") || strings.Contains(last.Body, "cc @") {
		t.Errorf("the task's newest comment, by %s, =\n%s\nwant the App's, starting\n%s\nwith story=1 and no questions= or cc line", last.Author.Login, last.Body, want)
	}

	writes := len(f.Writes())
	v.pass()
	if w := f.Writes()[writes:]; len(w) != 2 || w[0].Method != "PATCH" || w[0].Path != "/issues/3" || v.runs() != 1 ||
		!strings.Contains(w[0].Body, `### 1. #1: Quote expiry\n\n**Question round**`) ||
		!strings.Contains(w[0].Body, `- Round 3, asked by the implementer working on #2: Refuse an expired quote, waits for an answer.\n`) ||
		w[1].Method != "POST" || w[1].Path != "/issues/1/assignees" {
		t.Errorf("the pass after wrote %+v, with %d runs in all; want the digest listing the story's round, naming #2, then the story's assignees, and 1", w, v.runs())
	}
	writes = len(f.Writes())
	v.pass()
	if w := f.Writes(); len(w) != writes || v.runs() != 1 {
		t.Errorf("the next pass wrote %+v, with %d runs in all; want nothing, and 1", w[writes:], v.runs())
	}
}

// A story round's move records how many questions it asks (SPEC §9.1): a
// round of two has questions=2, and its comment asks both.
func TestImplementerQuestionRoundCountsQuestions(t *testing.T) {
	t.Parallel()
	out := implementerOutput(t, "question")
	second := maps.Clone(out["questions"].([]any)[0].(map[string]any))
	second["text"] = "Should the refusal name the second the quote expired?"
	out["questions"] = append(out["questions"].([]any), second)
	f, v := storyQuestionRig(t, out)

	v.pass()
	if v.runs() != 1 {
		t.Fatalf("claude ran %d times, want once", v.runs())
	}
	cs := implementerComments(t, f, 1)
	last := cs[len(cs)-1]
	if want := "<!-- issuedog:transition from=planned to=planned round=3 run=run2 asker=implementer questions=2 task=2 -->"; last.Author.Login != app || !strings.HasSuffix(last.Body, want) {
		t.Errorf("the story's newest comment, by %s, =\n%s\nwant the App's, ending %s", last.Author.Login, last.Body, want)
	}
	if !strings.Contains(last.Body, "\n**2. Should the refusal name the second the quote expired?** Blocks: #126\n") {
		t.Errorf("the story's newest comment =\n%s\nwant it to ask question 2", last.Body)
	}
}

// A trusted comment on a task waiting on its story's round, its move to
// clarifying naming the story, isn't an answer (SPEC §9.1): the task stays
// at clarifying, and nothing is written to it but the comment's 👍 at
// most.
func TestImplementerQuestionTaskCommentNoAnswer(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := implementerTask(f)
	f.AddComment(n, app, "The implementer's questions are round 3 on story #9, and this task waits there for the answer.\n\n"+
		"<!-- issuedog:transition from=in-progress to=clarifying round=3 run=run1 seen=2 story=9 -->")
	f.AddLabel(n, app, "stage:clarifying")
	f.RemoveLabel(n, app, "stage:in-progress")
	f.AddComment(n, "owner", "1a")
	d := newDaemon(t, f, newOrigin(t), nil)
	iterate(t, d)
	iterate(t, d)
	is := f.State().Issues[n-1]
	if !slices.Contains(is.Labels, "stage:clarifying") || slices.Contains(is.Labels, "stage:ready") {
		t.Errorf("the task's labels are %v, want it left at clarifying", is.Labels)
	}
	for _, c := range is.Comments {
		if strings.Contains(c.Body, "to=ready") {
			t.Errorf("the task has the comment\n%s\nwant no move to ready", c.Body)
		}
	}
}

// A question result is checked as the interviewer's question round is
// (SPEC §9.1, §12): it has questions, and no title, summary or hand-off,
// each a rule of its own; at most loop.max_questions_per_round of them,
// with options no two the same; and a comment within the length limit.
// It needs a story, which these tasks have none of, and only direction
// questions, each a rule of its own too. The schema holds the rest, such
// as one-line text. Each broken rule is a failed attempt, with nothing
// written, and the lease names it.
func TestImplementerQuestionCheckRules(t *testing.T) {
	t.Parallel()
	commits, handoff := implementerOutput(t, "commits"), implementerOutput(t, "handoff")
	question := func(out map[string]any) map[string]any {
		return out["questions"].([]any)[0].(map[string]any)
	}
	for _, tt := range []struct {
		name   string
		change func(out map[string]any)
		want   string
	}{
		{"no questions", func(out map[string]any) { delete(out, "questions") }, "rule outcome: question has questions"},
		{"a title", func(out map[string]any) { out["title"] = commits["title"] }, "rule outcome: question has no title"},
		{"a summary", func(out map[string]any) { out["summary"] = commits["summary"] }, "rule outcome: question has no summary"},
		{"a hand-off", func(out map[string]any) { out["handoff"] = handoff["handoff"] }, "rule outcome: question has no hand-off"},
		{"over the questions per round", func(out map[string]any) {
			q := out["questions"].([]any)[0]
			out["questions"] = []any{q, q, q, q, q, q, q, q}
		}, "rule question-count: 8 questions, over the limit of 7"},
		{"options that are the same", func(out map[string]any) { question(out)["others"] = []any{" REFUSED "} },
			`rule options: question 1: option b is the same as option a, "Refused"`},
		{"a comment over the limit", func(out map[string]any) { question(out)["text"] = strings.Repeat("a", 64512) },
			"rule length: the question round's comment is "},
		{"a task with no story", func(map[string]any) {}, "rule question-story: the task has no story, so it asks no question"},
		{"an implementation question", func(out map[string]any) { question(out)["kind"] = "implementation" },
			`rule question-class: question 1 is "implementation", not direction`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			implementerTask(f)
			out := implementerOutput(t, "question")
			tt.change(out)
			g := newImplementerRig(t, f, newOrigin(t), t.TempDir(), nil, out)
			main := gitIn(t, g.d.Clone.Dir(), "rev-parse", "main")
			writes := len(f.Writes())
			g.pass()
			if g.runs() != 1 {
				t.Fatalf("claude ran %d times, want once", g.runs())
			}
			if w := f.Writes()[writes:]; len(w) != 0 {
				t.Errorf("the failed run wrote %+v; want nothing", w)
			}
			if l := g.lease(); !l.Failed || l.Attempt != 1 || !strings.Contains(l.PublicFailure, tt.want) {
				t.Errorf("the lease = %+v; want a failed attempt, 1, naming %q", l, tt.want)
			}
			if got := g.bareRefs(); got != wantRefs(main, "") {
				t.Errorf("the bare repo's refs =\n%s\nwant main's only:\n%s", got, wantRefs(main, ""))
			}
		})
	}
}

// A question whose move to clarifying is written, but whose labels a crash
// cut short, only finishes its move when the result is applied again, as
// the question's: a label write that fails names the move to clarifying
// on implementer-question, and once it works, the task is at clarifying.
// The output isn't read again, so even none at all applies (SPEC §8.2,
// Checks).
func TestImplementerQuestionMovedRunFinishes(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := implementerTask(f)
	f.AddComment(n, app, "Round 1.\n\n<!-- issuedog:transition from=in-progress to=clarifying round=1 run=run1 questions=1 -->")
	g := newImplementerRig(t, f, newOrigin(t), t.TempDir(), nil, implementerOutput(t, "question"))
	im := &daemon.Implementer{Daemon: g.d}
	apply := func() error {
		s, err := g.d.Step.Client.Snapshot(t.Context(), "o", "r", n)
		if err != nil {
			t.Fatal(err)
		}
		return im.Apply(t.Context(), g.d.Step.Applier, daemon.Result{RunID: "run1", S: s, Dirt: daemon.Dirt{}})
	}
	f.FailWrite(len(f.Writes()) + 1) // the label
	if err := apply(); err == nil || !strings.Contains(err.Error(), "to clarifying on implementer-question") {
		t.Fatalf("Apply, its label write failing = %v; want the question's move to clarifying named", err)
	}
	f.FailWrite(0)
	if err := apply(); err != nil {
		t.Fatalf("Apply again: %v", err)
	}
	if labels := f.State().Issues[n-1].Labels; !slices.Contains(labels, "stage:clarifying") || slices.Contains(labels, "stage:in-progress") {
		t.Errorf("the task's labels are %v, want stage:clarifying in place of stage:in-progress", labels)
	}
	if cs := implementerComments(t, f, n); len(cs) != 2 {
		t.Errorf("the task has %d comments, want 2: its move to in-progress, and the one round", len(cs))
	}
}

// A whole question round against the fakes, wired as main wires the
// daemon, with the digest and assignment on (SPEC §7.2, §9.1, §9.4, §9.6):
// a task the implementer asked round 1 on itself, as before its rounds
// moved to its story, waits at clarifying. While it waits, the digest
// lists the round, and notify is assigned. The owner's answer moves the
// task back to ready in step 1, keyed by the answer, which ends the item
// and the assignment. The scheduler picks it again (8.1), the next run's
// input.md holds the answer, labelled with its round, its preamble says it
// has no story, and its commits move the task to verifying.
func TestImplementerQuestionWholeRun(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.SetPermission(wholeRunOwner, "admin")
	o := newOrigin(t)
	o.commit(".github/CODEOWNERS", "* @"+wholeRunOwner+"\n")
	o.commit(config.Path, implementerRunConfig)
	o.commit(agent.PromptDir+"/implementer.md", implementerRunPrompt)
	g := newRig(t, f, o, t.TempDir())
	cfg, err := config.Parse([]byte(implementerRunConfig))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.path("claude", "claude"), []byte(implementerRunClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	g.wireAsMain(cfg)
	if err := os.WriteFile(g.path("claude", "out.1"), []byte(ivResult(t, implementerOutput(t, "commits"))), 0o644); err != nil {
		t.Fatal(err)
	}
	n := f.AddIssue(wholeRunOwner, "Refuse an expired quote", "Booking an expired quote returns 410.",
		"type:task", "priority:p1", "scope:booking")
	f.AddLabel(n, app, "stage:clarifying")
	start := f.AddComment(n, app, "<!-- issuedog:transition from=intake to=in-progress run=rin -->")
	f.AddComment(n, app, strings.ReplaceAll(implementerRound(n, 1, "run0", start), "cc @owner", "cc @"+wholeRunOwner))
	w := &wholeRun{rig: g, n: n}

	g.pass()
	g.pass()
	digest := len(f.State().Issues)
	if got, want := digestRunItems(f.State().Issues[digest-1].Body), []string{"#1 Question round p1 1"}; !slices.Equal(got, want) {
		t.Errorf("the digest lists %q; want %q", got, want)
	}
	assignWant(t, f, "round 1 waits", map[int][]string{n: {wholeRunOwner}})
	w.quiet("round 1 waits")
	if g.runs() != 0 {
		t.Fatalf("claude ran %d times while round 1 waits, want none", g.runs())
	}

	answer := f.AddComment(n, wholeRunOwner, "1a")
	answerAt := len(f.State().Issues[n-1].Comments) - 1
	// The answer's move to ready frees the worker, so the same pass's
	// step 4 picks the task again and runs it (8.1).
	g.pass()
	if g.runs() != 1 {
		t.Fatalf("claude ran %d times once the answer moved the task to ready, want once", g.runs())
	}
	var moved, picked bool
	for _, c := range w.comments() {
		if c.ID <= answer || c.Author.Login != app {
			continue
		}
		if want := fmt.Sprintf("Round 1 has an answer, so the task goes back to `ready`. The next run gets it.\n\n"+
			"<!-- issuedog:transition from=clarifying to=ready cmd=%d seen=%d -->", answer, answer); c.Body == want {
			moved = true
		}
		if moved && strings.Contains(c.Body, "<!-- issuedog:transition from=ready to=in-progress ") {
			picked = true
		}
	}
	if !moved || !picked {
		t.Errorf("after the answer, the App's move to ready is there: %v, and its pick after it: %v; want both", moved, picked)
	}
	if r := f.State().Issues[n-1].Comments[answerAt].Reactions; !slices.Equal(r, []string{app + " +1"}) {
		t.Errorf("the answer's reactions = %q, want the App's 👍", r)
	}
	g.pass()
	if got := digestRunItems(f.State().Issues[digest-1].Body); len(got) != 0 {
		t.Errorf("the digest lists %q once the round is answered; want nothing", got)
	}
	assignWant(t, f, "the answer", nil)
	if g.runs() != 1 {
		t.Fatalf("claude ran %d times at verifying, want once in all", g.runs())
	}

	files := w.context(1, state.InProgress)
	if names := slices.Sorted(maps.Keys(files)); !slices.Equal(names, []string{"conversation.md", "input.md", "issue.md", "prompt.md", "system.md"}) {
		t.Errorf("the run's context files are %v; want issue.md, conversation.md, input.md, prompt.md and system.md", names)
	}
	want := "# Input for this run\n\nWhat's new since the implementer last ran, or since the task came to in-progress. Verify's findings on the task's head, if any, come first: fix every one, unless they say there's nothing to fix.\n\n" +
		"## Comment " + strconv.FormatInt(answer, 10) + " by " + wholeRunOwner + ": an answer to round 1\n\n```text\n1a\n```\n"
	if files["input.md"] != want {
		t.Errorf("the run's input.md =\n%s\nwant\n%s", files["input.md"], want)
	}
	if !strings.Contains(files["system.md"], "- This task has no story, so never return `question`") {
		t.Errorf("the run's system.md =\n%s\nwant it to say the task has no story", files["system.md"])
	}
	w.labels("the run", "priority:p1", "scope:booking", "stage:verifying", "type:task")
}

// implementerAnsweredRound adds to task n, at in-progress, round round of
// the implementer's run run, then owner's answer to it, the App's move
// back to ready on it and the App's pick of the task again, as the App
// writes them, and returns the answer's ID.
func implementerAnsweredRound(f *githubtest.Fake, n, round int, run, answer string) int64 {
	asked := f.AddComment(n, app, fmt.Sprintf("Round %d.\n\n<!-- issuedog:transition from=in-progress to=clarifying round=%d run=%s questions=1 -->", round, round, run))
	id := f.AddComment(n, "owner", answer)
	f.AddReaction(id, app, "+1")
	moved := f.AddComment(n, app, fmt.Sprintf("Round %d has an answer.\n\n<!-- issuedog:transition from=clarifying to=ready cmd=%d seen=%d -->", round, id, id))
	f.AddComment(n, app, fmt.Sprintf("<!-- issuedog:transition from=ready to=in-progress event=s%d seen=%d -->", asked, moved))
	return id
}

// The next implementer run's input.md holds the answers to the task's
// latest round alone, each labelled with its own round (SPEC §9.1, §12):
// after round 1's answer, it's that answer to round 1, and after round 2's,
// it's that answer to round 2, and round 1's is gone.
func TestImplementerQuestionAnswersByRound(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := implementerTask(f)
	d := newDaemon(t, f, newOrigin(t), nil)
	d.Step.Trust = ivTrust
	if err := d.Clone.Sync(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	input := func() string {
		t.Helper()
		files, err := (&daemon.Implementer{Daemon: d}).Context(t.Context(), ivInput(t, d, n))
		if err != nil {
			t.Fatalf("Context: %v", err)
		}
		return string(files["input.md"])
	}
	answerWant := func(id int64, round int, text string) string {
		return fmt.Sprintf("# Input for this run\n\nWhat's new since the implementer last ran, or since the task came to in-progress. Verify's findings on the task's head, if any, come first: fix every one, unless they say there's nothing to fix.\n\n"+
			"## Comment %d by owner: an answer to round %d\n\n```text\n%s\n```\n", id, round, text)
	}

	a1 := implementerAnsweredRound(f, n, 1, "run1", "1a")
	if got, want := input(), answerWant(a1, 1, "1a"); got != want {
		t.Errorf("after round 1's answer, input.md =\n%s\nwant\n%s", got, want)
	}
	a2 := implementerAnsweredRound(f, n, 2, "run2", "1b")
	if got, want := input(), answerWant(a2, 2, "1b"); got != want {
		t.Errorf("after round 2's answer, input.md =\n%s\nwant\n%s", got, want)
	}
}
