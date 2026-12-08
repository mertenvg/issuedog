package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/state"
)

// storyRoundBot is the App's login on storyRoundFake.
const storyRoundBot = "issuedog[bot]"

// storyRoundQuestion is a direction question, as the implementer asks it.
func storyRoundQuestion(text string) interviewQuestion {
	return interviewQuestion{Kind: kindDirection, Text: text, Blocks: []int{2},
		Recommended: interviewOption{Text: "Refuse", Why: "it has expired"}, Others: []string{"Accept"}}
}

// storyRoundFake is o/r with story 1, whose interviewer asked round 1, of
// two questions, and whose planner asked round 2, of one, then, at stage,
// as the App moved it there, and its task 2 at in-progress. extra are more
// App comments on the story, after its move to planned.
func storyRoundFake(t testing.TB, stage string, extra ...string) *githubtest.Fake {
	t.Helper()
	f := githubtest.New(t, "o/r", "issuedog")
	f.SetPermission("owner", "admin")
	story := f.AddIssue("owner", "Quote expiry", "The story.", "type:story")
	f.AddLabel(story, storyRoundBot, "stage:"+stage)
	for _, body := range append([]string{
		"<!-- issuedog:transition from=intake to=clarifying run=r0 -->",
		"Round 1.\n\n<!-- issuedog:transition from=clarifying to=clarifying round=1 run=r1 questions=2 -->",
		"<!-- issuedog:transition from=spec-review to=planning cmd=r9 -->",
		"Round 2.\n\n<!-- issuedog:transition from=planning to=planning round=2 run=r3 questions=1 -->",
		"<!-- issuedog:transition from=plan-review to=planned run=rp -->",
	}, extra...) {
		f.AddComment(story, storyRoundBot, body)
	}
	task := f.AddIssue("owner", "Refuse an expired quote", "Booking an expired quote returns 410.", "type:task")
	f.SetParent(task, story)
	f.AddLabel(task, storyRoundBot, "stage:in-progress")
	f.AddComment(task, storyRoundBot, "<!-- issuedog:transition from=intake to=in-progress run=rin -->")
	return f
}

// storyRoundDaemon is a daemon over f with notify: [owner], holding the
// snapshots of f's issues as step 1 leaves them.
func storyRoundDaemon(t testing.TB, f *githubtest.Fake) *Daemon {
	t.Helper()
	c := config.Defaults()
	c.Notify = []string{"owner"}
	st := &Step{Applier: &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}, Trust: newDiscCounting()}
	d := &Daemon{Step: st, Clone: repo.New(filepath.Join(t.TempDir(), "none"), filepath.Join(t.TempDir(), "r.git")), Config: c,
		snaps: map[int]*github.Snapshot{}}
	for n := 1; n <= len(f.State().Issues); n++ {
		d.snaps[n] = storyRoundSnap(t, f, n)
	}
	return d
}

// storyRoundSnap is issue n of f, as a fresh read gives it.
func storyRoundSnap(t testing.TB, f *githubtest.Fake, n int) *github.Snapshot {
	t.Helper()
	s, err := f.Client(t).Snapshot(context.Background(), "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// storyRoundApply applies run1's question, of qs, on task 2 of f, as a
// pass after step 1 does.
func storyRoundApply(t testing.TB, f *githubtest.Fake, qs ...interviewQuestion) error {
	t.Helper()
	out, err := json.Marshal(implementerOutput{Outcome: implementerQuestion, Questions: qs})
	if err != nil {
		t.Fatal(err)
	}
	d := storyRoundDaemon(t, f)
	return (&Implementer{Daemon: d}).Apply(context.Background(), d.Step.Applier, Result{RunID: "run1", S: d.snaps[2], Output: out})
}

// storyRoundLast is the body of issue n's newest comment on f.
func storyRoundLast(f *githubtest.Fake, n int) string {
	cs := f.State().Issues[n-1].Comments
	return cs[len(cs)-1].Body
}

// A question on task 2 is round 3 on its story, after the story's
// interviewer and planner rounds: the story's planned → planned keyed by
// the run, with round=, questions=, task= and asker=, its comment the
// round, the line naming the task and the cc line; then the task's move
// to clarifying, keyed by the same run, with story= and round=, and no
// questions=, its comment linking the round. The task's own rounds don't
// count it, and the story's list round 3 as the implementer's. Applied
// again, it writes nothing (SPEC §5.2, §9.1).
func TestStoryRoundApply(t *testing.T) {
	t.Parallel()
	f := storyRoundFake(t, "planned")
	q := storyRoundQuestion("Refuse a quote at its expiry second?")
	if err := storyRoundApply(t, f, q); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	want := renderStoryRound([]interviewQuestion{q}, 1, 3, 2, implementerAgent, []string{"owner"}) +
		"\n\n<!-- issuedog:transition from=planned to=planned round=3 run=run1 asker=implementer questions=1 task=2 -->"
	if got := storyRoundLast(f, 1); got != want {
		t.Errorf("the story's newest comment =\n%s\nwant\n%s", got, want)
	}
	if !strings.Contains(want, "\n\nAsked by the implementer working on #2; only this story's tasks wait for the answer.\n\ncc @owner\n\n") {
		t.Errorf("the story's round =\n%s\nwant the line naming the task, then the cc line", want)
	}
	if got, want := storyRoundLast(f, 2), "The implementer's questions are round 3 on story #1, and this task waits there for the answer.\n\n"+
		"<!-- issuedog:transition from=in-progress to=clarifying round=3 run=run1 story=1 -->"; got != want {
		t.Errorf("the task's newest comment =\n%s\nwant\n%s", got, want)
	}
	if labels := f.State().Issues[1].Labels; !slices.Contains(labels, "stage:clarifying") || slices.Contains(labels, "stage:in-progress") {
		t.Errorf("the task's labels are %v, want stage:clarifying in place of stage:in-progress", labels)
	}
	none := func(int64) bool { return false }
	if got := allRounds(storyRoundSnap(t, f, 2), "issuedog", none); len(got) != 0 {
		t.Errorf("the task's rounds are %+v, want none", got)
	}
	rounds := allRounds(storyRoundSnap(t, f, 1), "issuedog", none)
	if len(rounds) != 3 || rounds[2].Number != 3 || rounds[2].Questions != 1 || rounds[2].Asker != implementerAgent ||
		rounds[0].Asker != interviewerAgent || rounds[1].Asker != plannerAgent {
		t.Errorf("the story's rounds are %+v, want the interviewer's 1, the planner's 2 and the implementer's 3", rounds)
	}

	writes := len(f.Writes())
	if err := storyRoundApply(t, f, q); err != nil {
		t.Fatalf("Apply again: %v", err)
	}
	if w := f.Writes()[writes:]; len(w) != 0 {
		t.Errorf("Apply again wrote %+v; want nothing", w)
	}
}

// A crash at each write of a story round, then a restart, ends with the
// clean run's writes: neither the story's round nor the task's move is
// written twice (SPEC §5.2).
func TestStoryRoundReplay(t *testing.T) {
	t.Parallel()
	q := storyRoundQuestion("Refuse a quote at its expiry second?")
	githubtest.Replay(t, func(tb testing.TB) *githubtest.Fake { return storyRoundFake(tb, "planned") },
		func(f *githubtest.Fake) error { return storyRoundApply(t, f, q) })
}

// A story round already on the story, keyed by the run, as after a crash
// before the task's move, is the round the task's move names, and no
// other round is written on the story.
func TestStoryRoundWritten(t *testing.T) {
	t.Parallel()
	f := storyRoundFake(t, "planned", "Round 4.\n\n<!-- issuedog:transition from=planned to=planned round=4 run=run1 asker=implementer questions=1 task=2 -->")
	stories := len(f.State().Issues[0].Comments)
	if err := storyRoundApply(t, f, storyRoundQuestion("Refuse a quote at its expiry second?")); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := len(f.State().Issues[0].Comments); got != stories {
		t.Errorf("the story has %d comments, want %d: no round written again", got, stories)
	}
	if got := storyRoundLast(f, 2); !strings.HasSuffix(got, "to=clarifying round=4 run=run1 story=1 -->") {
		t.Errorf("the task's newest comment =\n%s\nwant its move naming round 4", got)
	}
}

// While the story isn't at planned, as while it's held, a question's
// apply waits for a later pass (errApplyWaits), uncounted, writing
// nothing, and the task stays at in-progress (SPEC §9.1).
func TestStoryRoundWaitsForPlanned(t *testing.T) {
	t.Parallel()
	f := storyRoundFake(t, "held", "<!-- issuedog:transition from=planned to=held at=planned reason=owner cmd=99 -->")
	writes := len(f.Writes())
	err := storyRoundApply(t, f, storyRoundQuestion("Refuse a quote at its expiry second?"))
	if !errors.Is(err, errApplyWaits) || !applyWaits(err) {
		t.Errorf("Apply = %v; want it to wait for a later pass", err)
	}
	if w := f.Writes()[writes:]; len(w) != 0 {
		t.Errorf("Apply wrote %+v; want nothing", w)
	}
	if labels := f.State().Issues[1].Labels; !slices.Contains(labels, "stage:in-progress") {
		t.Errorf("the task's labels are %v, want it left at in-progress", labels)
	}
}

// A question needs a story (rule question-story) and only direction
// questions (rule question-class), and its length is its round's on the
// story, at the story's next round: a question that fits as round 9 is
// one character over as round 10.
func TestStoryRoundCheck(t *testing.T) {
	t.Parallel()
	story := &github.Snapshot{Number: 1}
	q := storyRoundQuestion("Refuse a quote at its expiry second?")
	check := func(f implementerFacts, qs ...interviewQuestion) error {
		f.Issue, f.MaxQuestions = 2, 7
		return checkImplementer(implementerOutput{Outcome: implementerQuestion, Questions: qs}, f)
	}
	if err := check(implementerFacts{Story: story}, q); err != nil {
		t.Errorf("a direction question on a story: %v, want none", err)
	}
	if err := check(implementerFacts{}, q); err == nil || !strings.Contains(err.Error(), "rule question-story: ") {
		t.Errorf("a question with no story: %v, want rule question-story", err)
	}
	impl := q
	impl.Kind = kindImplementation
	if err := check(implementerFacts{Story: story}, q, impl); err == nil || !strings.Contains(err.Error(), `rule question-class: question 2 is "implementation", not direction`) {
		t.Errorf("an implementation question: %v, want rule question-class naming question 2", err)
	}
	empty := q
	empty.Text = ""
	long := q
	long.Text = strings.Repeat("a", maxText-textRoom-textLen(renderStoryRound([]interviewQuestion{empty}, 1, 9, 2, implementerAgent, nil)))
	eight := []int{1, 1, 1, 1, 1, 1, 1, 1}
	if err := check(implementerFacts{Story: story, StoryRounds: eight}, long); err != nil {
		t.Errorf("a round 9 at the limit: %v, want none", err)
	}
	if err := check(implementerFacts{Story: story, StoryRounds: append(eight, 1)}, long); err == nil || !strings.Contains(err.Error(), "rule length: ") {
		t.Errorf("a round 10 one over the limit: %v, want rule length", err)
	}
}

// A task's round on its story is a round move, asked by the stage its
// asker= names, and open while the story's latest transition, through a
// hold it went back from, is that move.
func TestStoryRoundMove(t *testing.T) {
	t.Parallel()
	round := github.Marker{Kind: "transition", Fields: map[string]string{"from": "planned", "to": "planned", "run": "run1",
		"round": "3", "questions": "1", "task": "2", "asker": "implementer"}}
	noTask := github.Marker{Kind: "transition", Fields: map[string]string{"from": "planned", "to": "planned", "run": "run1"}}
	if !storyRoundMove(round) || !roundMove(round) || roundAsker(round) != implementerAgent {
		t.Errorf("the story round's move: storyRoundMove %t, roundMove %t, asker %q; want true, true, implementer",
			storyRoundMove(round), roundMove(round), roundAsker(round))
	}
	if storyRoundMove(noTask) || roundMove(noTask) {
		t.Errorf("a planned → planned move with no task= is a story round's move")
	}
	open := func(ms ...github.Marker) bool {
		_, ok := storyRoundOpen(state.Issue{Markers: ms})
		return ok
	}
	planned := github.Marker{Kind: "transition", Fields: map[string]string{"from": "plan-review", "to": "planned", "run": "rp"}}
	hold := github.Marker{Kind: "transition", Fields: map[string]string{"from": "planned", "to": "held", "at": "planned", "cmd": "9"}}
	resume := github.Marker{Kind: "transition", Fields: map[string]string{"from": "held", "to": "planned", "cmd": "10", "seen": "5"}}
	if !open(planned, round) || !open(planned, round, hold, resume) {
		t.Errorf("the round isn't open as the latest move, or through a hold it went back from")
	}
	if open(planned) || open(round, planned) {
		t.Errorf("a round is open with none, or with a later move")
	}
}

// storyRoundGone are the ways a story leaves planned for good after step
// 1 read it at planned, each a change to f: closed, as completed or as not
// planned, or held for a PR, as a revision dropped it (droppedHeld).
var storyRoundGone = []struct {
	name   string
	change func(f *githubtest.Fake)
}{
	{"closed", func(f *githubtest.Fake) { f.CloseBy(1, "owner") }},
	{"closed as not planned", func(f *githubtest.Fake) { f.CloseAs(1, "owner", "not_planned") }},
	{"dropped", func(f *githubtest.Fake) {
		f.RemoveLabel(1, storyRoundBot, "stage:planned")
		f.AddLabel(1, storyRoundBot, "stage:held")
		f.AddComment(1, storyRoundBot, "<!-- issuedog:transition from=planned to=held at=planned reason=dropped event=p20 -->")
	}},
}

// A question whose story has left planned for good since step 1 read it,
// closed or dropped, never gets its round, so its apply doesn't wait for
// one, uncounted, as for a held story: it fails rule question-story, a
// failed attempt (checkError), writing nothing, the task still at
// in-progress (SPEC §9.1).
func TestStoryRoundStoryGone(t *testing.T) {
	t.Parallel()
	for _, tt := range storyRoundGone {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := storyRoundFake(t, "planned")
			out, err := json.Marshal(implementerOutput{Outcome: implementerQuestion, Questions: []interviewQuestion{storyRoundQuestion("Refuse a quote at its expiry second?")}})
			if err != nil {
				t.Fatal(err)
			}
			d := storyRoundDaemon(t, f)
			tt.change(f)
			writes := len(f.Writes())
			err = (&Implementer{Daemon: d}).Apply(context.Background(), d.Step.Applier, Result{RunID: "run1", S: d.snaps[2], Output: out})
			var check *checkError
			if applyWaits(err) || !errors.As(err, &check) || !strings.Contains(err.Error(), "rule question-story: the task's story #1 is closed or dropped, so the task asks no question: decide by the simplest sound option, and record it in decisions") {
				t.Errorf("Apply = %v; want a failed attempt on rule question-story, not a wait", err)
			}
			if w := f.Writes()[writes:]; len(w) != 0 {
				t.Errorf("Apply wrote %+v; want nothing", w)
			}
			if labels := f.State().Issues[1].Labels; !slices.Contains(labels, "stage:in-progress") {
				t.Errorf("the task's labels are %v, want it left at in-progress", labels)
			}
		})
	}
}

// A story with the run's round on it already, as after a crash before the
// task's move, then closed, still gets the task's move, naming that round.
func TestStoryRoundWrittenThenClosed(t *testing.T) {
	t.Parallel()
	f := storyRoundFake(t, "planned", "Round 4.\n\n<!-- issuedog:transition from=planned to=planned round=4 run=run1 asker=implementer questions=1 task=2 -->")
	out, err := json.Marshal(implementerOutput{Outcome: implementerQuestion, Questions: []interviewQuestion{storyRoundQuestion("Refuse a quote at its expiry second?")}})
	if err != nil {
		t.Fatal(err)
	}
	d := storyRoundDaemon(t, f)
	f.CloseBy(1, "owner")
	if err := (&Implementer{Daemon: d}).Apply(context.Background(), d.Step.Applier, Result{RunID: "run1", S: d.snaps[2], Output: out}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := storyRoundLast(f, 2); !strings.HasSuffix(got, "from=in-progress to=clarifying round=4 run=run1 story=1 -->") {
		t.Errorf("the task's newest comment =\n%s\nwant its move naming round 4", got)
	}
}
