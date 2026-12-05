package daemon_test

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/state"
)

// A trusted 👍 on the latest interviewer or planner round answers it with
// each question's recommended option (SPEC §9.1, §9.2).

// answerRoundText is round r of q questions on issue n, each Q<k>? with
// the options Yes, recommended, and No, as renderQuestions posts it.
func answerRoundText(n, r, q int) string {
	lines := []string{fmt.Sprintf("### Questions for #%d (round %d)", n, r)}
	for i := 1; i <= q; i++ {
		lines = append(lines, "", fmt.Sprintf("**%d. Q%d?** Blocks: #%d", i, i, n), "   a. Yes (recommended): it's simplest", "   b. No")
	}
	return strings.Join(append(lines, "", "Reply in plain words, in one comment, or react 👍 to this comment to take every recommended option."), "\n")
}

// answerAsked posts round r of q questions on issue n at stage, clarifying
// or planning, as its run would, having seen comment seen, with fields
// more, and returns its ID.
func answerAsked(f *githubtest.Fake, n int, stage string, r, q int, seen int64, more string) int64 {
	return f.AddComment(n, app, fmt.Sprintf("%s\n\n<!-- issuedog:transition from=%s to=%s %sround=%d run=q%d questions=%d seen=%d -->",
		answerRoundText(n, r, q), stage, stage, more, r, r, q, seen))
}

// answerEpic files the owner's epic #1, with body, at clarifying, and
// asks round 1 of two questions. It returns the round's comment.
func answerEpic(f *githubtest.Fake, body string) int64 {
	n := f.AddIssue("owner", "Epic", body)
	f.SetType(n, "Epic")
	f.AddLabel(n, app, "stage:clarifying")
	entry := f.AddComment(n, app, "<!-- issuedog:transition from=intake to=clarifying event=5 -->")
	return answerAsked(f, n, "clarifying", 1, 2, entry, "")
}

// answerDaemon is the daemon as main builds it (daemon.New), on f, trusting
// owner and owner2 as code owners, with no digest, assignment or story
// branches, after the pass that loads its trust.
func answerDaemon(t *testing.T, f *githubtest.Fake) *daemon.Daemon {
	t.Helper()
	o := newOrigin(t)
	o.commit(".github/CODEOWNERS", "* @owner @owner2\n")
	a := &daemon.Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: slug}
	d := daemon.New(a, repo.New(o.url, filepath.Join(t.TempDir(), "r.git")), config.Defaults(), nil)
	d.Digest, d.Assign, d.StoryMain = false, false, false
	iterate(t, d)
	return d
}

// answerNewest is issue n's newest comment.
func answerNewest(f *githubtest.Fake, n int) string {
	c := f.State().Issues[n-1].Comments
	return c[len(c)-1].Body
}

// answerQuiet runs a pass and checks it sent only conditional GETs, each
// answered 304, with reads reads of a comment's reactions.
func answerQuiet(t *testing.T, f *githubtest.Fake, d *daemon.Daemon, reads int) {
	t.Helper()
	from := len(f.Requests())
	iterate(t, d)
	got := 0
	for _, r := range f.Requests()[from:] {
		if r.Method != http.MethodGet || !r.Conditional || r.Status != http.StatusNotModified {
			t.Errorf("an unchanged pass sent %+v; want only conditional GETs answered 304", r)
		}
		if strings.HasSuffix(r.Path, "/reactions") {
			got++
		}
	}
	if got != reads {
		t.Errorf("an unchanged pass read %d comments' reactions, want %d", got, reads)
	}
}

// TestAnswerByReactionInterviewerRound: owner's 👍 on round 1 records Q1.1
// and Q1.2 as option a under the body's Decisions heading, and moves the
// epic from clarifying to itself, keyed by the 👍, naming owner. The
// interviewer then runs, with the 👍 as its input and owner among the
// logins a decision may name, though owner posted no comment. A pass reads
// the round's 👍s with one conditional request, and an unchanged pass after
// the move writes nothing, nor does a second 👍, or the first's removal.
func TestAnswerByReactionInterviewerRound(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	round := answerEpic(f, "the idea")
	d := answerDaemon(t, f)
	answerQuiet(t, f, d, 1)

	thumb := f.AddReaction(round, "owner", "+1")
	iterate(t, d)
	body := f.State().Issues[0].Body
	for _, want := range []string{"## Decisions", "- D1. Q1.1 → a. Yes: it's simplest (owner, 👍 on round 1)", "- D2. Q1.2 → a. Yes: it's simplest (owner, 👍 on round 1)"} {
		if !strings.Contains(body, want) {
			t.Errorf("the body has no %q:\n%s", want, body)
		}
	}
	text := "`owner` answered round 1 with a 👍, taking the recommended option of each question: Q1.1 → a. Yes; Q1.2 → a. Yes. The interviewer runs next."
	marker := fmt.Sprintf("<!-- issuedog:transition from=clarifying to=clarifying by=owner cmd=r%d answered=1 seen=", thumb)
	if c := answerNewest(f, 1); !strings.Contains(c, text) || !strings.Contains(c, marker) || strings.Contains(c, "cc @") {
		t.Errorf("the newest comment = %q; want %q and %q, with no cc line", c, text, marker)
	}
	if labels := f.State().Issues[0].Labels; !slices.Equal(labels, []string{"stage:clarifying"}) {
		t.Errorf("labels = %v, want stage:clarifying", labels)
	}

	iterate(t, d) // reads back the App's own writes
	answerQuiet(t, f, d, 0)
	writes := len(f.Writes())
	f.AddReaction(round, "owner2", "+1")
	f.RemoveReaction(round, thumb)
	iterate(t, d)
	if w := f.Writes()[writes:]; len(w) != 0 {
		t.Errorf("a second 👍, and the first's removal, wrote %+v; want nothing", w)
	}

	iv := &daemon.Interviewer{Daemon: d}
	in := ivInput(t, d, 1)
	if !iv.Pending(in) {
		t.Error("the interviewer isn't pending after the 👍")
	}
	files := ivContext(t, d, 1)
	if section := "## owner's 👍 on round 1 took every recommended option\n\n```text\n" + text + "\n```"; !strings.Contains(files["input.md"], section) {
		t.Errorf("input.md has no %q:\n%s", section, files["input.md"])
	}
	if by := "A decision's `by` is one of: owner."; !strings.Contains(files["system.md"], by) {
		t.Errorf("system.md has no %q", by)
	}
	decision := func(q string) map[string]any {
		return map[string]any{"question": q, "answer": "a", "summary": "Yes.", "by": "owner", "round": 1}
	}
	out := ivJSON(t, ivSpec(decision("Q1.1"), decision("Q1.2")))
	if err := iv.Check(context.Background(), daemon.Result{RunID: "run1", S: in.S, Dirt: in.Dirt, Output: out}); err != nil {
		t.Errorf("Check of a spec deciding by owner = %v, want nil", err)
	}

	words := f.AddComment(1, "owner", "Keep it small, too.")
	files = ivContext(t, d, 1)
	if want := fmt.Sprintf("## Comment %d by owner: posted after owner's 👍 answered round 1", words); !strings.Contains(files["input.md"], want) {
		t.Errorf("input.md has no %q:\n%s", want, files["input.md"])
	}
}

// TestAnswerByReactionPlannerRound: owner's 👍 on the planner's round 1 on
// a story with a parent, at planning, records its decisions under a
// Decisions heading created before the story's origin marker, which stays
// the body's last line, and moves it from planning to itself. The planner
// is pending, with the 👍 as its input.
func TestAnswerByReactionPlannerRound(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	parent := f.AddIssue("owner", "Epic", "the epic")
	f.SetType(parent, "Epic")
	origin := fmt.Sprintf("<!-- issuedog:origin plan=#%d rev=1 item=S1 -->", parent)
	n := f.AddIssue(app, "Story S1", "The story.\n\n"+origin)
	f.SetParent(n, parent)
	f.SetType(n, "Story")
	f.AddLabel(n, app, "stage:planning")
	entry := f.AddComment(n, app, "<!-- issuedog:transition from=intake to=planning event=p9 -->")
	round := answerAsked(f, n, "planning", 1, 2, entry, "")
	d := answerDaemon(t, f)

	thumb := f.AddReaction(round, "owner", "+1")
	iterate(t, d)
	body := f.State().Issues[n-1].Body
	h, q1 := strings.Index(body, "## Decisions"), strings.Index(body, "- D1. Q1.1 → a. Yes: it's simplest (owner, 👍 on round 1)")
	if h < 0 || q1 < h || !strings.Contains(body, "- D2. Q1.2 → a. Yes: it's simplest (owner, 👍 on round 1)") || !strings.HasSuffix(body, "\n"+origin) {
		t.Errorf("the body = %q; want the Decisions heading and both lines, then the origin marker last", body)
	}
	text := "`owner` answered round 1 with a 👍, taking the recommended option of each question: Q1.1 → a. Yes; Q1.2 → a. Yes. The planner runs next."
	marker := fmt.Sprintf("<!-- issuedog:transition from=planning to=planning by=owner cmd=r%d answered=1 seen=", thumb)
	if c := answerNewest(f, n); !strings.Contains(c, text) || !strings.Contains(c, marker) {
		t.Errorf("the newest comment = %q; want %q and %q", c, text, marker)
	}

	in := ivInput(t, d, n)
	pl := &daemon.Planner{Daemon: d}
	if !pl.Pending(in) {
		t.Error("the planner isn't pending after the 👍")
	}
	files, err := pl.Context(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if section := "## owner's 👍 on round 1 took every recommended option"; !strings.Contains(string(files["input.md"]), section) {
		t.Errorf("input.md has no %q:\n%s", section, files["input.md"])
	}
}

// TestAnswerByReactionIgnores: a 👍 on a round that isn't the latest
// transition, by someone untrusted, by a bot or by the App writes nothing.
func TestAnswerByReactionIgnores(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(f *githubtest.Fake) int64 // the comment the 👍 is on
		login string
	}{
		{"round 1, once round 2 is latest", func(f *githubtest.Fake) int64 {
			round := answerEpic(f, "the idea")
			answerAsked(f, 1, "clarifying", 2, 1, f.AddComment(1, "owner", "1a 2b"), "")
			return round
		}, "owner"},
		{"the round, once the spec is written", func(f *githubtest.Fake) int64 {
			round := answerEpic(f, "the idea")
			f.AddComment(1, app, "<!-- issuedog:transition from=clarifying to=spec-review run=sp seen=1003 -->")
			f.RemoveLabel(1, app, "stage:clarifying")
			f.AddLabel(1, app, "stage:spec-review")
			return round
		}, "owner"},
		{"someone untrusted", func(f *githubtest.Fake) int64 { return answerEpic(f, "the idea") }, "eve"},
		{"a bot", func(f *githubtest.Fake) int64 { return answerEpic(f, "the idea") }, "helper[bot]"},
		{"the App", func(f *githubtest.Fake) int64 { return answerEpic(f, "the idea") }, app},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.AddReaction(tc.setup(f), tc.login, "+1")
			answerStep(t, f, 0)
		})
	}
}

// answerStep runs step 1 on issue 1 of f with only the round answer's
// trigger, trusting ruleTrust, which trusts the App and helper[bot], so
// only their being bots leaves them out, and checks it wrote want writes.
func answerStep(t *testing.T, f *githubtest.Fake, want int) []githubtest.Write {
	t.Helper()
	writes := len(f.Writes())
	a, s, err := applier(t, f)
	if err != nil {
		t.Fatal(err)
	}
	st := &daemon.Step{Applier: a, Trust: ruleTrust, Commands: map[string]daemon.Handler{}, Reactions: daemon.AnswerByReaction(ruleTrust)}
	if _, err := st.Run(context.Background(), s); err != nil {
		t.Fatalf("step 1: %v", err)
	}
	w := f.Writes()[writes:]
	if len(w) != want {
		t.Errorf("step 1 wrote %+v; want %d writes", w, want)
	}
	return w
}

// TestAnswerByReactionUnreadable: a round whose questions don't read back
// from its comment gets nothing written for its 👍, and a log line.
func TestAnswerByReactionUnreadable(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.Capture).
	f := newFake(t)
	round := answerEpic(f, "the idea")
	f.EditComment(round, app, strings.Replace(answerNewest(f, 1), "**2. Q2?**", "2. Q2?", 1))
	f.AddReaction(round, "owner", "+1")
	stop := logtest.Capture(t, logr.I)
	answerStep(t, f, 0)
	if logs, want := stop(), fmt.Sprintf("o/r#1: ignoring owner's 👍 on round 1: its questions don't read back from comment %d", round); !strings.Contains(logs, want) {
		t.Errorf("the logs =\n%s\nwant %q", logs, want)
	}
}

// TestAnswerByReactionReplay: after a crash between the record and the
// move, the body has the decisions already, so step 1 writes the move
// alone, and once it's written, nothing.
func TestAnswerByReactionReplay(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	round := answerEpic(f, "the idea\n\n## Decisions\n\n- D1. Q1.1 → a. Yes: it's simplest (owner, 👍 on round 1)\n- D2. Q1.2 → a. Yes: it's simplest (owner, 👍 on round 1)")
	thumb := f.AddReaction(round, "owner", "+1")
	w := answerStep(t, f, 1)
	if len(w) == 1 && (w[0].Method != http.MethodPost || !strings.Contains(w[0].Body, fmt.Sprintf("cmd=r%d", thumb))) {
		t.Errorf("step 1 wrote %+v; want the move alone", w[0])
	}
	answerStep(t, f, 0)
}

// TestAnswerByReactionHoldOrigin: at the clarifying after a discussion
// hold from plan-review, the round's move carries origin, and so does its
// answer's, so the issue is still at the clarifying after a hold, and the
// interviewer's preamble still names where it came from.
func TestAnswerByReactionHoldOrigin(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := f.AddIssue("owner", "Epic", "the idea")
	f.SetType(n, "Epic")
	f.AddLabel(n, app, "stage:clarifying")
	back := f.AddComment(n, app, "<!-- issuedog:transition from=held to=clarifying at=plan-review origin=plan-review event=h9 -->")
	round := answerAsked(f, n, "clarifying", 1, 2, back, "origin=plan-review ")
	thumb := f.AddReaction(round, "owner", "+1")
	answerStep(t, f, 2) // the record, then the move
	marker := fmt.Sprintf("<!-- issuedog:transition from=clarifying to=clarifying origin=plan-review by=owner cmd=r%d answered=1 seen=", thumb)
	if c := answerNewest(f, n); !strings.Contains(c, marker) {
		t.Errorf("the newest comment = %q; want %q", c, marker)
	}
	_, s, err := applier(t, f)
	if err != nil {
		t.Fatal(err)
	}
	if is := state.Derive(s, slug, clean); !is.AfterHold() {
		t.Error("the issue isn't at the clarifying after a hold any more")
	}
	d := ivDaemon(t, f, newOrigin(t))
	if want := "Before the hold it was at `plan-review`."; !strings.Contains(ivContext(t, d, n)["system.md"], want) {
		t.Errorf("system.md has no %q", want)
	}
}

// TestAnswerByReactionSeparatorInOption: a recommended option whose text
// holds the separator before its why, escaped as renderQuestions posts it,
// is recorded and named whole, not cut at it (#956).
func TestAnswerByReactionSeparatorInOption(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	round := answerEpic(f, "the idea")
	f.EditComment(round, app, strings.Replace(answerNewest(f, 1), "   a. Yes (recommended)", `   a. Say \(recommended): yes (recommended)`, 1))
	d := answerDaemon(t, f)

	f.AddReaction(round, "owner", "+1")
	iterate(t, d)
	body := f.State().Issues[0].Body
	for _, want := range []string{`- D1. Q1.1 → a. Say \(recommended): yes: it's simplest (owner, 👍 on round 1)`, "- D2. Q1.2 → a. Yes: it's simplest (owner, 👍 on round 1)"} {
		if !strings.Contains(body, want) {
			t.Errorf("the body has no %q:\n%s", want, body)
		}
	}
	if c, want := answerNewest(f, 1), `Q1.1 → a. Say \(recommended): yes; Q1.2 → a. Yes.`; !strings.Contains(c, want) {
		t.Errorf("the newest comment = %q; want %q", c, want)
	}
}

// TestAnswerByReactionCrashReplay: a crash before or after either write
// of an answer by 👍, the decisions' record or the move, then a fresh
// step 1, leaves the issue as one clean pass does (githubtest.Replay).
func TestAnswerByReactionCrashReplay(t *testing.T) {
	t.Parallel()
	setup := func(tb testing.TB) *githubtest.Fake {
		f := newFake(tb)
		f.AddReaction(answerEpic(f, "the idea"), "owner", "+1")
		f.ForgetWrites()
		return f
	}
	githubtest.Replay(t, setup, func(f *githubtest.Fake) error {
		a, s, err := applier(t, f)
		if err != nil {
			return err
		}
		st := &daemon.Step{Applier: a, Trust: ruleTrust, Commands: map[string]daemon.Handler{}, Reactions: daemon.AnswerByReaction(ruleTrust)}
		_, err = st.Run(context.Background(), s)
		return err
	})
}

// answerReplyChecks checks that issue 1 of f, with reply a trusted answer
// in words to round 1 and a trusted 👍 on that round, has no decisions in
// its body and no answer by 👍, the App's 👍 on reply, and the interviewer
// pending with reply, not the 👍, as its input.
func answerReplyChecks(t *testing.T, f *githubtest.Fake, d *daemon.Daemon, reply int64, text string) {
	t.Helper()
	is := f.State().Issues[0]
	if strings.Contains(is.Body, "Decisions") {
		t.Errorf("the body = %q; want no decisions from the 👍", is.Body)
	}
	for _, c := range is.Comments {
		if strings.Contains(c.Body, "answered=") {
			t.Errorf("comment %q answers the round by 👍; want the reply to answer it", c.Body)
		}
		if c.Body == text && !slices.Contains(c.Reactions, app+" +1") {
			t.Errorf("the reply's reactions = %v; want the App's 👍", c.Reactions)
		}
	}
	if !(&daemon.Interviewer{Daemon: d}).Pending(ivInput(t, d, 1)) {
		t.Error("the interviewer isn't pending on the reply")
	}
	input := ivContext(t, d, 1)["input.md"]
	if want := fmt.Sprintf("## Comment %d by owner", reply); !strings.Contains(input, want) || !strings.Contains(input, text) {
		t.Errorf("input.md has no %q with %q:\n%s", want, text, input)
	}
	if strings.Contains(input, "took every recommended option") {
		t.Errorf("input.md has the 👍's section; want the reply alone:\n%s", input)
	}
}

// TestAnswerByReactionWithReply: a trusted answer in words to the latest
// round, followed by a trusted 👍 on it, read in the same pass or while
// the answer's run is under way, answers the round, and the 👍 writes
// nothing: no decisions, no move. An untrusted comment doesn't stop the 👍
// answering, and an answer in words after the 👍 answered is the next
// run's input, labelled as posted after it, as before.
func TestAnswerByReactionWithReply(t *testing.T) {
	t.Parallel()
	const text = "Take the rest, but b for Q2."
	t.Run("read in the same pass", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		round := answerEpic(f, "the idea")
		d := answerDaemon(t, f)
		reply := f.AddComment(1, "owner", text)
		f.AddReaction(round, "owner", "+1")
		iterate(t, d)
		answerReplyChecks(t, f, d, reply, text)
	})
	t.Run("while the reply's run is under way", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		round := answerEpic(f, "the idea")
		d := answerDaemon(t, f)
		reply := f.AddComment(1, "owner", text)
		iterate(t, d)
		iterate(t, d) // reads back the App's 👍 on the reply
		writes := len(f.Writes())
		f.AddReaction(round, "owner", "+1")
		iterate(t, d)
		if w := f.Writes()[writes:]; len(w) != 0 {
			t.Errorf("a 👍 after the reply wrote %+v; want nothing", w)
		}
		answerReplyChecks(t, f, d, reply, text)
	})
	t.Run("an untrusted comment", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		round := answerEpic(f, "the idea")
		f.AddComment(1, "eve", text)
		f.AddReaction(round, "owner", "+1")
		w := answerStep(t, f, 2)
		if len(w) == 2 && (w[0].Method != http.MethodPatch || w[1].Method != http.MethodPost) {
			t.Errorf("step 1 wrote %+v; want the decisions, then the move", w)
		}
		if body := f.State().Issues[0].Body; !strings.Contains(body, "- D2. Q1.2 → a. Yes: it's simplest (owner, 👍 on round 1)") {
			t.Errorf("the body = %q; want the 👍's decisions", body)
		}
	})
	t.Run("after the 👍 answered", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		round := answerEpic(f, "the idea")
		d := answerDaemon(t, f)
		f.AddReaction(round, "owner", "+1")
		iterate(t, d)
		body := f.State().Issues[0].Body
		reply := f.AddComment(1, "owner", text)
		iterate(t, d)
		if got := f.State().Issues[0].Body; got != body || !strings.Contains(got, "- D2. Q1.2 → a. Yes: it's simplest (owner, 👍 on round 1)") {
			t.Errorf("the body = %q; want %q, with the 👍's decisions", got, body)
		}
		input := ivContext(t, d, 1)["input.md"]
		for _, want := range []string{"## owner's 👍 on round 1 took every recommended option",
			fmt.Sprintf("## Comment %d by owner: posted after owner's 👍 answered round 1", reply), text} {
			if !strings.Contains(input, want) {
				t.Errorf("input.md has no %q:\n%s", want, input)
			}
		}
	})
}
