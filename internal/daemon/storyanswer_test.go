package daemon_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// The owner's answer to a task's round on its story (SPEC §7.2, §9.1):
// in plain words or a 👍 on the round, it records the decision on the
// story, moves the story planned → planned, keyed by it, and sends the
// task that asked back to ready in the same visit.

// storyAnswerAsk has task, in story, at clarifying, waiting on round of q
// questions it asked on the story, as the implementer's question leaves
// them, and returns the round's comment.
func storyAnswerAsk(f *githubtest.Fake, story, task, round, q int) int64 {
	r, s, t := strconv.Itoa(round), strconv.Itoa(story), strconv.Itoa(task)
	id := f.AddComment(story, app, answerRoundText(story, round, q)+"\n\n<!-- issuedog:transition from=planned to=planned round="+r+
		" run=rq"+r+" asker=implementer questions="+strconv.Itoa(q)+" task="+t+" -->")
	f.AddComment(task, app, "The implementer's questions are round "+r+" on story #"+s+".\n\n<!-- issuedog:transition from=in-progress to=clarifying round="+r+
		" run=rq"+r+" story="+s+" -->")
	return id
}

// storyAnswerFiles files story 1 at planned and its task 2 at clarifying,
// typed by issue type, whose round 1 of two questions waits on the story.
// It returns the round's comment.
func storyAnswerFiles(f *githubtest.Fake) int64 {
	story := tipStoryAt(f, tipStoryTitle, "planned")
	f.SetType(story, "Story")
	task := f.AddIssue("owner", "Refuse an expired quote", "Booking an expired quote returns 410.")
	f.SetType(task, "Task")
	f.SetParent(task, story)
	f.AddLabel(task, app, "stage:clarifying")
	return storyAnswerAsk(f, story, task, 1, 2)
}

// storyAnswerMoves are issue n's comments that hold a move keyed by key,
// cmd=<key>.
func storyAnswerMoves(f *githubtest.Fake, n int, key string) []string {
	var moves []string
	for _, c := range f.State().Issues[n-1].Comments {
		if strings.Contains(c.Body, "<!-- issuedog:transition ") && strings.Contains(c.Body, " cmd="+key+" ") {
			moves = append(moves, c.Body)
		}
	}
	return moves
}

// A trusted answer in words on the story, after the round, moves the
// story planned → planned, keyed by the first answer, with the task, the
// round and seen the newest answer, naming who answered, and records each
// answer under the story's Decisions heading, once. In the same pass the
// task moves clarifying → ready, keyed the same, and the pick takes it,
// so its run starts from the story branch's tip. The pass after writes
// neither move again.
func TestStoryAnswerWords(t *testing.T) {
	t.Parallel()
	f, v, cut := newStoryRoundRig(t)
	task := f.AddIssue("owner", "Refuse an expired quote", "Booking an expired quote returns 410.", "type:task", "priority:p1", "scope:booking")
	f.SetParent(task, 1)
	f.AddLabel(task, app, "stage:clarifying")
	storyAnswerAsk(f, 1, task, 1, 1)
	v.passes(2)
	if v.runs() != 0 || pickStage(f, task) != "stage:clarifying" {
		t.Fatalf("the passes before the answer ran claude %d times, and left #%d at %s; want no run, and clarifying", v.runs(), task, pickStage(f, task))
	}

	first := f.AddComment(1, "owner", "Refuse it")
	newest := f.AddComment(1, wholeRunOwner, "Log the refusal too\n\nas a warning.")
	v.pass()
	key := strconv.FormatInt(first, 10)
	text := fmt.Sprintf("`owner` and `%s` answered round 1, asked for #%d, in words, in comment %d, %d. "+
		"The decision is recorded under the Decisions heading, and #%d goes back to `ready`.", wholeRunOwner, task, first, newest, task)
	marker := fmt.Sprintf("<!-- issuedog:transition from=planned to=planned round=1 cmd=%d seen=%d task=%d -->", first, newest, task)
	if moves := storyAnswerMoves(f, 1, key); len(moves) != 1 || moves[0] != text+"\n\n"+marker {
		t.Errorf("the story's moves keyed by the answer = %q; want one,\n%s", moves, text+"\n\n"+marker)
	}
	taskMove := fmt.Sprintf("Round 1 on story #1 has an answer, so the task goes back to `ready`.\n\n"+
		"<!-- issuedog:transition from=clarifying to=ready round=1 cmd=%d story=1 -->", first)
	if moves := storyAnswerMoves(f, task, key); !slices.Equal(moves, []string{taskMove}) {
		t.Errorf("the task's moves keyed by the answer = %q; want\n%s", moves, taskMove)
	}
	body := f.State().Issues[0].Body
	for _, want := range []string{"## Decisions",
		fmt.Sprintf("- D1. Round 1 for #%d → Refuse it: answered in words in comment %d (owner, answer to round 1)", task, first),
		fmt.Sprintf("- D2. Round 1 for #%d → Log the refusal too: answered in words in comment %d (%s, answer to round 1)", task, newest, wholeRunOwner),
	} {
		if strings.Count(body, want) != 1 {
			t.Errorf("the story's body has %q %d times; want once:\n%s", want, strings.Count(body, want), body)
		}
	}
	if v.runs() != 1 || pickStage(f, task) != "stage:verifying" {
		t.Fatalf("the answer's pass ran claude %d times, and left #%d at %s; want once, and verifying", v.runs(), task, pickStage(f, task))
	}
	if l := v.leaseOf("1"); l.Issue != task || l.StoryTip != cut || l.Attempt != 1 {
		t.Errorf("the run's lease = %+v; want it on #%d, naming the story tip %s, on attempt 1", l, task, cut)
	}

	v.pass()
	if story, own := storyAnswerMoves(f, 1, key), storyAnswerMoves(f, task, key); len(story) != 1 || len(own) != 1 {
		t.Errorf("after the pass after, the moves keyed by the answer are %q on the story and %q on the task; want one each", story, own)
	}
}

// A trusted 👍 on the story's latest round comment records each question's
// recommended option under the story's Decisions heading, naming the
// user, moves the story planned → planned, keyed by the 👍, and sends the
// task back to ready, keyed the same. A waiting pass reads the round's 👍s
// with one conditional request, and the branches error's with another, and once it's answered, a second 👍, and
// the first's removal, write nothing.
func TestStoryAnswerThumb(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	round := storyAnswerFiles(f)
	d := answerDaemon(t, f)
	// The first pass reports the story's missing branch, as its task has
	// been in progress, and a waiting pass reads that error's 👍s too.
	iterate(t, d)
	answerQuiet(t, f, d, 2)

	thumb := f.AddReaction(round, "owner", "+1")
	iterate(t, d)
	body := f.State().Issues[0].Body
	for _, want := range []string{"- D1. Q1.1 → a. Yes: it's simplest (owner, 👍 on round 1)", "- D2. Q1.2 → a. Yes: it's simplest (owner, 👍 on round 1)"} {
		if strings.Count(body, want) != 1 {
			t.Errorf("the story's body has %q %d times; want once:\n%s", want, strings.Count(body, want), body)
		}
	}
	key := "r" + strconv.FormatInt(thumb, 10)
	text := "`owner` answered round 1, asked for #2, with a 👍, taking the recommended option of each question: Q1.1 → a. Yes; Q1.2 → a. Yes. " +
		"The decision is recorded under the Decisions heading, and #2 goes back to `ready`."
	marker := fmt.Sprintf("<!-- issuedog:transition from=planned to=planned round=1 cmd=%s seen=", key)
	if moves := storyAnswerMoves(f, 1, key); len(moves) != 1 || !strings.HasPrefix(moves[0], text+"\n\n"+marker) || strings.Contains(moves[0], "cc @") {
		t.Errorf("the story's moves keyed by the 👍 = %q; want one, %q then %q, with no cc line", moves, text, marker)
	}
	taskMove := "Round 1 on story #1 has an answer, so the task goes back to `ready`.\n\n" +
		"<!-- issuedog:transition from=clarifying to=ready round=1 cmd=" + key + " story=1 -->"
	if moves := storyAnswerMoves(f, 2, key); !slices.Equal(moves, []string{taskMove}) {
		t.Errorf("the task's moves keyed by the 👍 = %q; want\n%s", moves, taskMove)
	}
	if labels := f.State().Issues[1].Labels; !slices.Contains(labels, "stage:ready") || slices.Contains(labels, "stage:clarifying") {
		t.Errorf("the task's labels are %v; want stage:ready in place of stage:clarifying", labels)
	}

	iterate(t, d) // reads back the App's own writes
	writes := len(f.Writes())
	f.AddReaction(round, "owner2", "+1")
	f.RemoveReaction(round, thumb)
	iterate(t, d)
	if w := f.Writes()[writes:]; len(w) != 0 {
		t.Errorf("a second 👍, and the first's removal, wrote %+v; want nothing", w)
	}
}

// Only a trusted answer moves anything: a 👍 on an earlier round, or by
// someone untrusted, a bot or the App, and a command, an untrusted
// comment, the App's and another bot's leave the story's round open and
// the task at clarifying.
func TestStoryAnswerIgnores(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		act  func(f *githubtest.Fake, round int64)
	}{
		{"a 👍 on an earlier round", func(f *githubtest.Fake, round int64) {
			storyAnswerAsk(f, 1, 2, 2, 1)
			f.AddReaction(round, "owner", "+1")
		}},
		{"a 👍 by someone untrusted", func(f *githubtest.Fake, round int64) { f.AddReaction(round, "eve", "+1") }},
		{"a 👍 by a bot", func(f *githubtest.Fake, round int64) { f.AddReaction(round, "helper[bot]", "+1") }},
		{"a 👍 by the App", func(f *githubtest.Fake, round int64) { f.AddReaction(round, app, "+1") }},
		{"a command", func(f *githubtest.Fake, _ int64) { f.AddComment(1, "owner", "/priority p0") }},
		{"an untrusted comment", func(f *githubtest.Fake, _ int64) { f.AddComment(1, "eve", "Refuse it") }},
		{"the App's comment", func(f *githubtest.Fake, _ int64) { f.AddComment(1, app, "Refuse it") }},
		{"another bot's comment", func(f *githubtest.Fake, _ int64) { f.AddComment(1, "helper[bot]", "Refuse it") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			round := storyAnswerFiles(f)
			d := answerDaemon(t, f)
			tc.act(f, round)
			iterate(t, d)
			iterate(t, d)
			for _, n := range []int{1, 2} {
				for _, c := range f.State().Issues[n-1].Comments {
					if strings.Contains(c.Body, " cmd=") && strings.Contains(c.Body, "<!-- issuedog:transition ") {
						t.Errorf("#%d has a move keyed by a command, %q; want none", n, c.Body)
					}
				}
			}
			if labels := f.State().Issues[1].Labels; !slices.Contains(labels, "stage:clarifying") {
				t.Errorf("the task's labels are %v; want stage:clarifying still", labels)
			}
			if body := f.State().Issues[0].Body; strings.Contains(body, "## Decisions") {
				t.Errorf("the story's body = %q; want no decision recorded", body)
			}
		})
	}
}

// A story whose answer's move is written, as after a crash just after it,
// gets nothing more, and its task gets its move to ready, keyed the same.
func TestStoryAnswerFinishesTask(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	storyAnswerFiles(f)
	answer := f.AddComment(1, "owner", "Refuse it")
	f.AddComment(1, app, fmt.Sprintf("Answered.\n\n<!-- issuedog:transition from=planned to=planned round=1 cmd=%d seen=%d task=2 -->", answer, answer))
	body := f.State().Issues[0].Body
	iterate(t, answerDaemon(t, f))
	if got, moves := f.State().Issues[0].Body, storyAnswerMoves(f, 1, strconv.FormatInt(answer, 10)); got != body || len(moves) != 1 {
		t.Errorf("the story's body = %q, and its moves keyed by the answer %q; want %q, unchanged, and one", got, moves, body)
	}
	key := strconv.FormatInt(answer, 10)
	if moves := storyAnswerMoves(f, 2, key); len(moves) != 1 || !strings.Contains(moves[0], "from=clarifying to=ready round=1 cmd="+key+" story=1") {
		t.Errorf("the task's moves keyed by the answer = %q; want its move to ready", moves)
	}
}

// The answer's writes, a crash at each of them, then a restart: the replay
// ends with the same writes, the decisions, the story's move and the
// task's move once each (SPEC §5.2), in words and by a 👍.
func TestStoryAnswerReplay(t *testing.T) {
	t.Parallel()
	o := newOrigin(t)
	for _, by := range []string{"words", "👍"} {
		t.Run(by, func(t *testing.T) {
			githubtest.Replay(t, func(tb testing.TB) *githubtest.Fake {
				f := newFake(tb)
				round := storyAnswerFiles(f)
				if by == "words" {
					f.AddComment(1, "owner", "Refuse it")
				} else {
					f.AddReaction(round, "owner", "+1")
				}
				return f
			}, func(f *githubtest.Fake) error {
				return newDaemon(t, f, o, nil).Iterate(t.Context())
			})
		})
	}
}

// A task held at clarifying when the owner answers its round on the story
// gets no move then, as it isn't waiting there, and the story's answer is
// written. Once /resume takes the task back to clarifying, the visit that
// resumes it finds the story's answer and sends it to ready, keyed the
// same, though nothing on the story changed. The pass after writes it
// again nowhere.
func TestStoryAnswerAfterResume(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	storyAnswerFiles(f)
	d := answerDaemon(t, f)
	f.AddComment(2, "owner", "/hold")
	iterate(t, d)
	if labels := f.State().Issues[1].Labels; !slices.Contains(labels, "stage:held") {
		t.Fatalf("the task's labels are %v; want stage:held", labels)
	}

	answer := f.AddComment(1, "owner", "Refuse it")
	iterate(t, d)
	iterate(t, d)
	key := strconv.FormatInt(answer, 10)
	if story, task := storyAnswerMoves(f, 1, key), storyAnswerMoves(f, 2, key); len(story) != 1 || len(task) != 0 {
		t.Fatalf("with the task held, the moves keyed by the answer are %q on the story and %q on the task; want one, and none", story, task)
	}

	f.AddComment(2, "owner", "/resume")
	iterate(t, d)
	want := fmt.Sprintf("Round 1 on story #1 has an answer, so the task goes back to `ready`.\n\n"+
		"<!-- issuedog:transition from=clarifying to=ready round=1 cmd=%d story=1 -->", answer)
	if moves := storyAnswerMoves(f, 2, key); !slices.Equal(moves, []string{want}) {
		t.Errorf("after /resume, the task's moves keyed by the answer = %q; want\n%s", moves, want)
	}
	if labels := f.State().Issues[1].Labels; !slices.Contains(labels, "stage:ready") {
		t.Errorf("after /resume, the task's labels are %v; want stage:ready", labels)
	}
	iterate(t, d)
	if moves := storyAnswerMoves(f, 2, key); len(moves) != 1 {
		t.Errorf("after the pass after, the task's moves keyed by the answer = %q; want one", moves)
	}
}

// The resumed task's move to ready, a crash at each of its writes, then a
// restart: the replay ends with the same writes, the move once (SPEC §5.2).
func TestStoryAnswerAfterResumeReplay(t *testing.T) {
	t.Parallel()
	o := newOrigin(t)
	githubtest.Replay(t, func(tb testing.TB) *githubtest.Fake {
		f := newFake(tb)
		storyAnswerFiles(f)
		f.AddComment(2, "owner", "/hold")
		if err := newDaemon(tb, f, o, nil).Iterate(tb.Context()); err != nil {
			tb.Fatalf("the hold's pass: %v", err)
		}
		f.AddComment(1, "owner", "Refuse it")
		if err := newDaemon(tb, f, o, nil).Iterate(tb.Context()); err != nil {
			tb.Fatalf("the answer's pass: %v", err)
		}
		f.AddComment(2, "owner", "/resume")
		f.ForgetWrites()
		return f
	}, func(f *githubtest.Fake) error {
		return newDaemon(t, f, o, nil).Iterate(t.Context())
	})
}

// storyAnswerTwo files story 1 at planned with two tasks at clarifying,
// each waiting on its own round on the story, asked before either was
// answered: task 2's round 1, of two questions, and task 3's round 2, of
// one. It returns the rounds' comments.
func storyAnswerTwo(f *githubtest.Fake) (int64, int64) {
	first := storyAnswerFiles(f)
	task := f.AddIssue("owner", "Log an expired quote", "Log each refusal.")
	f.SetType(task, "Task")
	f.SetParent(task, 1)
	f.AddLabel(task, app, "stage:clarifying")
	return first, storyAnswerAsk(f, 1, task, 2, 1)
}

// With two tasks' rounds open on one story, a reply in words answers the
// newer round, round 2, and sends its task, #3, to ready, while #2 waits
// on round 1, which is still open. The next reply answers round 1, and
// sends #2 to ready, and neither answer is written twice.
func TestStoryAnswerTwoRoundsWords(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	storyAnswerTwo(f)
	d := answerDaemon(t, f)

	newer := f.AddComment(1, "owner", "Log it")
	iterate(t, d)
	key := strconv.FormatInt(newer, 10)
	if moves := storyAnswerMoves(f, 1, key); len(moves) != 1 || !strings.Contains(moves[0], "round=2 cmd="+key+" seen="+key+" task=3 ") {
		t.Fatalf("the story's moves keyed by the first reply = %q; want one answering round 2 for #3", moves)
	}
	if two, three := f.State().Issues[1].Labels, f.State().Issues[2].Labels; !slices.Contains(two, "stage:clarifying") || !slices.Contains(three, "stage:ready") {
		t.Fatalf("after the first reply, #2's labels are %v and #3's %v; want clarifying and ready", two, three)
	}

	older := f.AddComment(1, "owner", "Refuse it")
	iterate(t, d)
	iterate(t, d)
	key1 := strconv.FormatInt(older, 10)
	if moves := storyAnswerMoves(f, 1, key1); len(moves) != 1 || !strings.Contains(moves[0], "round=1 cmd="+key1+" seen="+key1+" task=2 ") {
		t.Errorf("the story's moves keyed by the second reply = %q; want one answering round 1 for #2", moves)
	}
	if moves := storyAnswerMoves(f, 2, key1); len(moves) != 1 || !strings.Contains(moves[0], "from=clarifying to=ready round=1 cmd="+key1+" story=1") {
		t.Errorf("#2's moves keyed by the second reply = %q; want its move to ready", moves)
	}
	if moves := storyAnswerMoves(f, 1, key); len(moves) != 1 {
		t.Errorf("the story's moves keyed by the first reply = %q; want one still", moves)
	}
	if labels := f.State().Issues[1].Labels; !slices.Contains(labels, "stage:ready") {
		t.Errorf("after the second reply, #2's labels are %v; want stage:ready", labels)
	}
}

// With two tasks' rounds open on one story, a 👍 on the older round
// answers it, though a newer round is open, and sends its task to ready;
// the newer round stays open, and a reply then answers it.
func TestStoryAnswerTwoRoundsThumb(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	older, _ := storyAnswerTwo(f)
	d := answerDaemon(t, f)

	thumb := f.AddReaction(older, "owner", "+1")
	iterate(t, d)
	key := "r" + strconv.FormatInt(thumb, 10)
	if moves := storyAnswerMoves(f, 1, key); len(moves) != 1 || !strings.Contains(moves[0], "round=1 cmd="+key+" seen=") {
		t.Fatalf("the story's moves keyed by the 👍 = %q; want one answering round 1", moves)
	}
	if two, three := f.State().Issues[1].Labels, f.State().Issues[2].Labels; !slices.Contains(two, "stage:ready") || !slices.Contains(three, "stage:clarifying") {
		t.Fatalf("after the 👍, #2's labels are %v and #3's %v; want ready and clarifying", two, three)
	}

	reply := f.AddComment(1, "owner", "Log it")
	iterate(t, d)
	key = strconv.FormatInt(reply, 10)
	if moves := storyAnswerMoves(f, 1, key); len(moves) != 1 || !strings.Contains(moves[0], "round=2 cmd="+key+" seen="+key+" task=3 ") {
		t.Errorf("the story's moves keyed by the reply = %q; want one answering round 2 for #3", moves)
	}
	if labels := f.State().Issues[2].Labels; !slices.Contains(labels, "stage:ready") {
		t.Errorf("after the reply, #3's labels are %v; want stage:ready", labels)
	}
}

// A reply posted under task 2's round 1 before task 3's round 2 is asked,
// both read in one pass, answers round 1, though it's below the latest
// bound, and sends #2 to ready, with seen that bound, so the bound never
// goes back; round 2 stays open, and the next reply answers it (#1238).
func TestStoryAnswerUnderOlderRound(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	storyAnswerFiles(f)
	under := f.AddComment(1, "owner", "Refuse it")
	task := f.AddIssue("owner", "Log an expired quote", "Log each refusal.")
	f.SetType(task, "Task")
	f.SetParent(task, 1)
	f.AddLabel(task, app, "stage:clarifying")
	newer := storyAnswerAsk(f, 1, task, 2, 1)
	d := answerDaemon(t, f)

	iterate(t, d)
	key := strconv.FormatInt(under, 10)
	if moves := storyAnswerMoves(f, 1, key); len(moves) != 1 || !strings.Contains(moves[0], fmt.Sprintf("round=1 cmd=%s seen=%d task=2 ", key, newer)) {
		t.Fatalf("the story's moves keyed by the reply under round 1 = %q; want one answering round 1 for #2, seen=%d", moves, newer)
	}
	if two, three := f.State().Issues[1].Labels, f.State().Issues[2].Labels; !slices.Contains(two, "stage:ready") || !slices.Contains(three, "stage:clarifying") {
		t.Fatalf("after the reply under round 1, #2's labels are %v and #3's %v; want ready and clarifying", two, three)
	}

	reply := f.AddComment(1, "owner", "Log it")
	iterate(t, d)
	key2 := strconv.FormatInt(reply, 10)
	if moves := storyAnswerMoves(f, 1, key2); len(moves) != 1 || !strings.Contains(moves[0], "round=2 cmd="+key2+" seen="+key2+" task=3 ") {
		t.Errorf("the story's moves keyed by the next reply = %q; want one answering round 2 for #3", moves)
	}
	if labels := f.State().Issues[2].Labels; !slices.Contains(labels, "stage:ready") {
		t.Errorf("after the next reply, #3's labels are %v; want stage:ready", labels)
	}
	if moves := storyAnswerMoves(f, 1, key); len(moves) != 1 {
		t.Errorf("the story's moves keyed by the reply under round 1 = %q; want one still", moves)
	}
}

// With a reply under task 2's round 1 and another after task 3's round 2,
// the later reply answers round 2 first, and the next pass's visit answers
// round 1 with the reply under it, each once (#1238).
func TestStoryAnswerUnderOlderRoundAndAfter(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	storyAnswerFiles(f)
	under := f.AddComment(1, "owner", "Refuse it")
	task := f.AddIssue("owner", "Log an expired quote", "Log each refusal.")
	f.SetType(task, "Task")
	f.SetParent(task, 1)
	f.AddLabel(task, app, "stage:clarifying")
	storyAnswerAsk(f, 1, task, 2, 1)
	after := f.AddComment(1, "owner", "Log it")
	d := answerDaemon(t, f)

	iterate(t, d)
	iterate(t, d)
	key, key2 := strconv.FormatInt(under, 10), strconv.FormatInt(after, 10)
	if moves := storyAnswerMoves(f, 1, key2); len(moves) != 1 || !strings.Contains(moves[0], "round=2 cmd="+key2+" seen="+key2+" task=3 ") {
		t.Errorf("the story's moves keyed by the reply after round 2 = %q; want one answering round 2 for #3", moves)
	}
	if moves := storyAnswerMoves(f, 1, key); len(moves) != 1 || !strings.Contains(moves[0], "round=1 cmd="+key+" seen="+key2+" task=2 ") {
		t.Errorf("the story's moves keyed by the reply under round 1 = %q; want one answering round 1 for #2, seen=%s", moves, key2)
	}
	if two, three := f.State().Issues[1].Labels, f.State().Issues[2].Labels; !slices.Contains(two, "stage:ready") || !slices.Contains(three, "stage:ready") {
		t.Errorf("after both replies, #2's labels are %v and #3's %v; want both ready", two, three)
	}
}

// With a reply under task 2's round 1, and task 3's round 2 asked and
// answered by a later reply, one more reply to round 1, posted above the
// bound before round 1 is answered, answers it with the reply under it:
// round 1's move names both, with seen the newer, and records both under
// the Decisions heading, and round 2's reply in neither (#1270).
func TestStoryAnswerUnderOlderRoundAndAboveBound(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	storyAnswerFiles(f)
	under := f.AddComment(1, "owner", "Refuse it")
	task := f.AddIssue("owner", "Log an expired quote", "Log each refusal.")
	f.SetType(task, "Task")
	f.SetParent(task, 1)
	f.AddLabel(task, app, "stage:clarifying")
	storyAnswerAsk(f, 1, task, 2, 1)
	after := f.AddComment(1, "owner", "Log it")
	key, key2 := strconv.FormatInt(under, 10), strconv.FormatInt(after, 10)
	// Round 2's answer, as a pass before the next reply writes it.
	f.AddComment(1, app, "`owner` answered round 2, asked for #3, in words, in comment "+key2+
		".\n\n<!-- issuedog:transition from=planned to=planned round=2 cmd="+key2+" seen="+key2+" task=3 -->")
	above := f.AddComment(1, "owner", "Refuse it with a 410")
	d := answerDaemon(t, f)

	iterate(t, d)
	key3 := strconv.FormatInt(above, 10)
	if moves := storyAnswerMoves(f, 1, key2); len(moves) != 1 {
		t.Errorf("the story's moves keyed by the reply after round 2 = %q; want round 2's answer alone", moves)
	}
	if moves := storyAnswerMoves(f, 1, key); len(moves) != 1 || !strings.Contains(moves[0], "round=1 cmd="+key+" seen="+key3+" task=2 ") ||
		!strings.Contains(moves[0], fmt.Sprintf("in comment %d, %d.", under, above)) {
		t.Errorf("the story's moves keyed by the reply under round 1 = %q; want one answering round 1 for #2 in comments %d and %d, seen=%s", moves, under, above, key3)
	}
	body := f.State().Issues[0].Body
	for _, want := range []string{"Round 1 for #2 → Refuse it: answered in words in comment " + key, "Round 1 for #2 → Refuse it with a 410: answered in words in comment " + key3} {
		if !strings.Contains(body, want) {
			t.Errorf("the story's body has no decision %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Round 1 for #2 → Log it") {
		t.Errorf("the story's body records round 2's reply for round 1:\n%s", body)
	}
	if two := f.State().Issues[1].Labels; !slices.Contains(two, "stage:ready") {
		t.Errorf("after both replies to round 1, #2's labels are %v; want stage:ready", two)
	}
}
