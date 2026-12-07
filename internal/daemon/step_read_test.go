package daemon_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file is step 1 with readings (SPEC §9.2, Plain words): the read
// markers here are those the Reader writes, and the rig's tests at the end
// run the real Reader.

// readStep is a pass of step 1 on issue 1 as NewStep builds it, every
// command's handler included, with owners trusted and sonnet allowed, then
// ReviewVisit. *in gets the Inputs.
func readStep(t *testing.T, in *[]string) func(*githubtest.Fake) error {
	return func(f *githubtest.Fake) error {
		a, s, err := applier(t, f)
		if err != nil {
			return err
		}
		st := daemon.NewStep(a, owners, func() config.Models { return config.Models{Allowed: []config.Model{{Name: "sonnet"}}} })
		got, err := st.Run(context.Background(), s)
		if err != nil {
			return err
		}
		*in = nil
		for _, c := range got.Inputs {
			*in = append(*in, c.Body)
		}
		return st.ReviewVisit(context.Background(), s)
	}
}

// readReply is the Reader's reply text, with the read marker naming
// comment id with fields, in which comment=ID stands for it.
func readReply(text string, id int64, fields string) string {
	return text + "\n\n" + readMarker(id, fields)
}

// readLine is the encoded line= of a read marker for line.
func readLine(line string) string { return "line=" + github.EncodeValue(line) }

const (
	readWaiting = "Read as `/approve`. This issue is held, or a hold command before it waits, so it waits as a posted `/approve` would, and applies once that ends."
	readP1      = "Read as `/priority p1`. Post another `/priority` to change it."
	readSonnet  = "Read as `/model sonnet`. Post another `/model` to change it."
	readEither  = "This could mean `/hold` or `/resume`, so I applied nothing. Which did you mean? Post the command, or say it in plain words, in a new comment."
)

// readCase is a step 1 case on issue 1: its setup, what the pass leaves,
// and the Inputs after it.
type readCase struct {
	name   string
	setup  func(testing.TB) *githubtest.Fake
	want   outcome
	inputs []string
}

func readCheck(t *testing.T, cases []readCase) {
	t.Helper()
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var in []string
			check(t, tt.setup, readStep(t, &in), tt.want)
			if !slices.Equal(in, tt.inputs) {
				t.Errorf("inputs = %q, want %q", in, tt.inputs)
			}
		})
	}
}

// At spec-review, a trusted plain comment is a revision request only once
// a reading recorded it, and none when the reading found it only a
// command, or ambiguous. Until then ReviewVisit posts no revision whose
// seen would cover it. A reading of a command that waits is that command:
// it waits while the issue is held, and applies once the hold ends, keyed
// by the comment.
func TestReadReviewRequest(t *testing.T) {
	t.Parallel()
	atReview, held := []string{"stage:spec-review"}, []string{"stage:held"}
	// heldWith is issue 1 held at spec-review by the owner's /hold, 1002,
	// with the owner's comment 1004 read as /approve, which waits.
	heldWith := func(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
		return review(func(t testing.TB, f *githubtest.Fake) {
			post(t, f, 1002, "owner", "/hold")
			post(t, f, 1003, app, moved("On hold by `/hold`, from `spec-review`.", "from=spec-review to=held at=spec-review reason=owner cmd=1002 seen=1001"))
			f.AddLabel(1, app, "stage:held")
			f.RemoveLabel(1, app, "stage:spec-review")
			f.AddReaction(1002, app, "+1")
			post(t, f, 1005, "owner", "Looks good, approve it.")
			post(t, f, 1006, app, readReply(readWaiting, 1005, "as=approve comment=ID "+readLine("/approve")+" only=true"))
			more(t, f)
		})
	}
	readCheck(t, []readCase{
		{"a plain comment waits for its reading",
			review(func(t testing.TB, f *githubtest.Fake) { post(t, f, 1002, "owner", "Approved.") }),
			outcome{labels: atReview}, nil},
		{"and no revision is posted above it",
			review(func(t testing.TB, f *githubtest.Fake) {
				f.EditBody(1, "owner", "body v2")
				post(t, f, 1002, "owner", "Too long.")
			}),
			outcome{labels: atReview}, nil},
		{"a reading that found more than its command sends the spec back, as the notes",
			review(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1002, "owner", "Fix the title, and make it p1.")
				post(t, f, 1003, app, readReply(readP1, 1002, "as=priority comment=ID "+readLine("/priority p1")))
				f.AddLabel(1, app, "priority:p1")
				f.AddReaction(1002, app, "+1")
			}),
			outcome{comments: []string{sentBack("1002")}, labels: []string{"priority:p1", "stage:clarifying"}, acks: []string{"Fix the title, and make it p1."}},
			[]string{"Fix the title, and make it p1."}},
		{"one that found only its command sends nothing back",
			review(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1002, "owner", "Make it p1.")
				post(t, f, 1003, app, readReply(readP1, 1002, "as=priority comment=ID "+readLine("/priority p1")+" only=true"))
				f.AddLabel(1, app, "priority:p1")
				f.AddReaction(1002, app, "+1")
			}),
			outcome{labels: []string{"priority:p1", "stage:spec-review"}, acks: []string{"Make it p1."}}, nil},
		{"an ambiguous one sends nothing back",
			review(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1002, "owner", "Hold it, or resume it.")
				post(t, f, 1003, app, readReply(readEither, 1002, "as=ambiguous comment=ID"))
			}),
			outcome{labels: atReview}, nil},
		{"a reading of /approve waits while the issue is held",
			heldWith(func(testing.TB, *githubtest.Fake) {}),
			outcome{labels: held, acks: []string{"/hold"}}, nil},
		{"and applies once /resume ends the hold, keyed by the comment",
			heldWith(func(t testing.TB, f *githubtest.Fake) { post(t, f, 1007, "owner", "/resume") }),
			outcome{comments: []string{
				moved("Resumed by `/resume`, back to `spec-review`.", "from=held to=spec-review cmd=1007 seen=1001"),
				approvedRev(1, "owner's `/approve`", "1005", "1005"),
			}, labels: []string{"stage:planning"}, acks: []string{"/hold", "Looks good, approve it.", "/resume"}}, nil},
	})
}

// At clarifying, an answer read as a command that says more keeps its 👍
// and is the interviewer's input; one the reading found only the command,
// or ambiguous, isn't.
func TestReadAnswers(t *testing.T) {
	t.Parallel()
	clarifying := []string{"stage:clarifying"}
	answer := func(fields string) func(testing.TB) *githubtest.Fake {
		return at(state.Clarifying, func(t testing.TB, f *githubtest.Fake) {
			post(t, f, 1002, "owner", "Use sonnet, and add X.")
			f.AddReaction(1002, app, "+1") // as an answer, before its reading
			post(t, f, 1004, app, readReply(readSonnet, 1002, fields))
			f.AddLabel(1, app, "model:sonnet")
		})
	}
	readCheck(t, []readCase{
		{"one not read yet is an answer at once",
			at(state.Clarifying, func(t testing.TB, f *githubtest.Fake) { post(t, f, 1002, "owner", "Add X.") }),
			outcome{labels: clarifying, acks: []string{"Add X."}}, []string{"Add X."}},
		{"one read as /model that says more keeps its 👍, and is input",
			answer("as=model comment=ID " + readLine("/model sonnet")),
			outcome{labels: []string{"model:sonnet", "stage:clarifying"}, acks: []string{"Use sonnet, and add X."}}, []string{"Use sonnet, and add X."}},
		{"one read as only /model isn't input",
			answer("as=model comment=ID " + readLine("/model sonnet") + " only=true"),
			outcome{labels: []string{"model:sonnet", "stage:clarifying"}, acks: []string{"Use sonnet, and add X."}}, nil},
		{"nor is an ambiguous one",
			at(state.Clarifying, func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1002, "owner", "Hold it, or resume it.")
				f.AddReaction(1002, app, "+1")
				post(t, f, 1004, app, readReply(readEither, 1002, "as=ambiguous comment=ID"))
			}),
			outcome{labels: clarifying, acks: []string{"Hold it, or resume it."}}, nil},
	})
}

// An edit after a reading that replied, as one that applied, rejected or
// found the comment ambiguous, gets one edited reply, 👍'd or not. An edit
// after a silent reading, the App's 👀, gets today's handling: nothing,
// for a plain comment at ready. A 👎'd comment whose reading's rejection
// stands gets no reply again.
func TestReadEdits(t *testing.T) {
	t.Parallel()
	ready := []string{"stage:ready"}
	rejection := "I read this as `/model opus`, but didn't apply it: the model isn't allowed. Post a new comment to try again."
	rejected := func(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
		return atReady(func(t testing.TB, f *githubtest.Fake) {
			post(t, f, 1002, "owner", "Use opus.")
			f.AddReaction(1002, app, "-1")
			post(t, f, 1004, app, readReply(rejection, 1002, "as=model comment=ID "+readLine("/model opus")+" rejected=true"))
			more(t, f)
		})
	}
	readCheck(t, []readCase{
		{"an edit after a Read as reply gets one edited reply",
			atReady(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1002, "owner", "Make it p1.")
				post(t, f, 1003, app, readReply(readP1, 1002, "as=priority comment=ID "+readLine("/priority p1")+" only=true"))
				f.AddLabel(1, app, "priority:p1")
				f.AddReaction(1002, app, "+1")
				f.EditComment(1002, "owner", "Make it p0.")
			}),
			outcome{comments: []string{edited("Make it p0.", "1002")}, labels: []string{"priority:p1", "stage:ready"}, acks: []string{"Make it p0."}}, nil},
		{"so does one after an ambiguous reading, with no 👍",
			atReady(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1002, "owner", "Hold it, or resume it.")
				post(t, f, 1003, app, readReply(readEither, 1002, "as=ambiguous comment=ID"))
				f.EditComment(1002, "owner", "Hold it.")
			}),
			outcome{comments: []string{edited("Hold it.", "1002")}, labels: ready}, nil},
		{"and one after a rejection",
			rejected(func(t testing.TB, f *githubtest.Fake) { f.EditComment(1002, "owner", "Use sonnet.") }),
			outcome{comments: []string{edited("Use sonnet.", "1002")}, labels: ready, downs: []string{"Use sonnet."}}, nil},
		{"a rejection that stands isn't replied to again",
			rejected(func(testing.TB, *githubtest.Fake) {}),
			outcome{labels: ready, downs: []string{"Use opus."}}, nil},
		{"nor is one at clarifying, an answer 👍'd before its reading",
			at(state.Clarifying, func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1002, "owner", "Use opus, and add X.")
				f.AddReaction(1002, app, "+1")
				f.AddReaction(1002, app, "-1")
				post(t, f, 1005, app, readReply(rejection, 1002, "as=model comment=ID "+readLine("/model opus")+" rejected=true"))
			}),
			outcome{labels: []string{"stage:clarifying"}, acks: []string{"Use opus, and add X."}, downs: []string{"Use opus, and add X."}},
			[]string{"Use opus, and add X."}},
		{"an edit after a 👀 reading gets nothing",
			atReady(func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1002, "owner", "Thanks.")
				readNone(f, 1002)
				f.EditComment(1002, "owner", "Thanks!")
			}),
			outcome{labels: ready}, nil},
	})
}

// A /hold read on a descendant waits for a /hold posted before it on an
// ancestor, as a posted one does (#243), and then is handled as the posted
// one is, on the issue the ancestor's /hold held: the App's 👍.
func TestReadHoldOrder(t *testing.T) {
	t.Parallel()
	const body = "Hold this one too, please."
	reacted := func(f *githubtest.Fake, n int) []string {
		cs := f.State().Issues[n-1].Comments
		return cs[slices.IndexFunc(cs, func(c githubtest.CommentState) bool { return c.Body == body })].Reactions
	}
	f, a, j, k, _ := raceFamily(t, [3]int{2, 1, 3}, false) // J, #1, is visited before A, #2
	f.AddComment(a, "owner", "/hold")
	id := f.AddComment(j, "owner", body)
	f.AddComment(j, app, readReply("Read as `/hold`. This issue is held, or a hold command before it waits, so it waits as a posted `/hold` would, and applies once that ends.",
		id, "as=hold comment=ID "+readLine("/hold")+" only=true"))
	resolveSteps(t, f, j)
	if got := reacted(f, j); got != nil {
		t.Errorf("after J's pass: the comment's reactions = %q; want none, as it waits for A's /hold", got)
	}
	raceStages(t, f, "after J's pass", map[int]string{a: "ready", j: "ready", k: "ready"})
	resolveSettle(t, f, 1, 2, 3)
	raceStages(t, f, "after both", map[int]string{a: "held", j: "held", k: "held"})
	if got := reacted(f, j); !slices.Equal(got, []string{app + " +1"}) {
		t.Errorf("after both: the comment's reactions = %q; want the App's 👍, as a posted /hold gets", got)
	}
}

// readerReview files a story at spec-review, as the App set it, with
// revision 1 of its body, and the owner's plain comment body on it, whose
// ID it returns with the issue's number.
func readerReview(f *githubtest.Fake, body string) (int, int64) {
	n := f.AddIssue("owner", "Issue", "the spec")
	f.AddLabel(n, app, "stage:spec-review")
	f.AddLabel(n, app, "type:story")
	f.AddComment(n, app, revision(1, "the spec"))
	return n, f.AddComment(n, "owner", body)
}

// readerQuiet runs a pass on g, and fails t unless it writes nothing and
// starts no run, with runs runs in all.
func readerQuiet(t *testing.T, g *rig, when string, runs int) {
	t.Helper()
	writes := len(g.f.Writes())
	g.pass()
	if g.runs() != runs || len(g.f.Writes()) != writes {
		t.Errorf("%s: %d runs, writes %v; want %d runs in all, no write", when, g.runs(), g.f.Writes()[writes:], runs)
	}
}

// With the real Reader at spec-review, a comment read as /approve alone
// approves the spec and sends nothing back; one read as /priority with
// more sets the label, and the next pass sends the spec back with the
// comment as the notes; an ambiguous one sends nothing back.
func TestReaderReviewRequest(t *testing.T) {
	t.Parallel()
	t.Run("only /approve", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		n, id := readerReview(f, "Approved.")
		g := readerRig(t, f, map[string]any{"verdict": "command", "command": "/approve", "reason": "it approves"})
		g.pass()
		if is := f.State().Issues[n-1]; !slices.Contains(is.Labels, "stage:planning") {
			t.Errorf("labels = %v; want stage:planning", is.Labels)
		}
		if anyComment(f, n, "to=clarifying") || !anyComment(f, n, fmt.Sprintf("to=planning rev=1 body=%s cmd=%d ", state.BodyHash("the spec"), id)) {
			t.Errorf("newest comment %q; want the approval keyed by comment %d, and nothing sent back", newestComment(f, n), id)
		}
		readerQuiet(t, g, "the next pass", 1)
	})
	t.Run("/priority with more", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		n, id := readerReview(f, "Fix the title, and make it p1.")
		g := readerRig(t, f, map[string]any{"verdict": "command", "command": "/priority p1", "more": true, "reason": "it asks for p1"})
		g.pass()
		if is := f.State().Issues[n-1]; !slices.Contains(is.Labels, "priority:p1") || !slices.Contains(is.Labels, "stage:spec-review") {
			t.Errorf("after the reading: labels = %v; want priority:p1 at spec-review", is.Labels)
		}
		g.pass()
		if is := f.State().Issues[n-1]; !slices.Contains(is.Labels, "stage:clarifying") {
			t.Errorf("after the next pass: labels = %v; want stage:clarifying", is.Labels)
		}
		if want := fmt.Sprintf("from=spec-review to=clarifying cmd=%d seen=%[1]d", id); !strings.Contains(newestComment(f, n), want) {
			t.Errorf("newest comment %q; want the spec sent back, %s", newestComment(f, n), want)
		}
		in, err := g.d.Step.Run(context.Background(), g.snapshot(n))
		if err != nil {
			t.Fatal(err)
		}
		if len(in.Inputs) != 1 || in.Inputs[0].ID != id {
			t.Errorf("inputs = %+v; want comment %d alone, as the notes", in.Inputs, id)
		}
		if g.runs() != 1 {
			t.Errorf("%d runs; want the reading alone", g.runs())
		}
	})
	t.Run("ambiguous", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		n, _ := readerReview(f, "Hold it, or resume it.")
		g := readerRig(t, f, map[string]any{"verdict": "ambiguous", "candidates": []string{"hold", "resume"}, "reason": "either"})
		g.pass()
		readerQuiet(t, g, "the next pass", 1)
		if is := f.State().Issues[n-1]; !slices.Contains(is.Labels, "stage:spec-review") || anyComment(f, n, "to=clarifying") {
			t.Errorf("labels = %v, newest comment %q; want spec-review, nothing sent back", is.Labels, newestComment(f, n))
		}
	})
}

// With the real Reader at clarifying, an answer, 👍'd by step 1 before its
// reading, is read as /model sonnet: the label is set, it keeps its 👍,
// and it's the interviewer's input unless the reading found it only the
// command.
func TestReaderAnswer(t *testing.T) {
	t.Parallel()
	for _, more := range []bool{true, false} {
		t.Run(fmt.Sprintf("more %v", more), func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			n, id := readerAt(f, "clarifying", "Use sonnet, and add X.")
			g := readerRig(t, f, map[string]any{"verdict": "command", "command": "/model sonnet", "more": more, "reason": "it asks for sonnet"})
			g.stage.pending = func(daemon.Input) bool { return false }
			g.pass()
			if is := f.State().Issues[n-1]; !slices.Contains(is.Labels, "model:sonnet") {
				t.Errorf("labels = %v; want model:sonnet", is.Labels)
			}
			if got := reactions(g, n, id); !slices.Equal(got, []string{app + " +1"}) {
				t.Errorf("the comment's reactions = %v; want the App's 👍", got)
			}
			if !strings.HasPrefix(newestComment(f, n), readSonnet) {
				t.Errorf("newest comment %q; want the reading's reply", newestComment(f, n))
			}
			in, err := g.d.Step.Run(context.Background(), g.snapshot(n))
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.ContainsFunc(in.Inputs, func(c github.Comment) bool { return c.ID == id }); got != more {
				t.Errorf("inputs = %+v; want comment %d in them: %v", in.Inputs, id, more)
			}
			readerQuiet(t, g, "the next pass", 1)
		})
	}
}

// With the real Reader, a comment read as /approve while the issue is held
// waits, and applies once /resume ends the hold, keyed by the comment.
func TestReaderWaitingApplies(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n, hold := readerReview(f, "/hold")
	g := readerRig(t, f, map[string]any{"verdict": "command", "command": "/approve", "reason": "it approves"})
	g.pass()
	id := f.AddComment(n, "owner", "Looks good, approve it.")
	g.pass()
	if is := f.State().Issues[n-1]; !slices.Contains(is.Labels, "stage:held") || !strings.HasPrefix(newestComment(f, n), "Read as `/approve`. This issue is held") {
		t.Fatalf("labels %v, newest comment %q; want the reading's waiting reply on the held issue", is.Labels, newestComment(f, n))
	}
	f.AddComment(n, "owner", "/resume")
	g.pass()
	if is := f.State().Issues[n-1]; !slices.Contains(is.Labels, "stage:planning") {
		t.Errorf("labels = %v; want stage:planning", is.Labels)
	}
	if want := fmt.Sprintf("from=spec-review to=planning rev=1 body=%s cmd=%d ", state.BodyHash("the spec"), id); !strings.Contains(newestComment(f, n), want) {
		t.Errorf("newest comment %q; want the approval, %s", newestComment(f, n), want)
	}
	if got := reactions(g, n, id); !slices.Equal(got, []string{app + " +1"}) {
		t.Errorf("the comment's reactions = %v; want the App's 👍", got)
	}
	if g.runs() != 1 || hold == 0 {
		t.Errorf("%d runs; want the reading alone", g.runs())
	}
	readerQuiet(t, g, "the next pass", 1)
}

// With the real Reader, an edit after a reading that replied gets one
// edited reply, and the comment isn't read again; an edit after a 👀
// reading gets nothing, and isn't read again either. A 👎'd comment with
// the reading's rejection, an answer at clarifying, gets no lost reply.
func TestReaderAfterReading(t *testing.T) {
	t.Parallel()
	t.Run("an edit after Read as", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		n, id := readerAt(f, "ready", "Please make this a p1.")
		g := readerRig(t, f, map[string]any{"verdict": "command", "command": "/priority p1", "reason": "it asks for p1"})
		g.pass()
		f.EditComment(id, "owner", "Please make this a p0.")
		g.pass()
		if want := edited("Please make this a p0.", fmt.Sprint(id)); newestComment(f, n) != want || g.runs() != 1 {
			t.Errorf("newest comment %q after %d runs; want one run, and %q", newestComment(f, n), g.runs(), want)
		}
		readerQuiet(t, g, "the next pass", 1)
	})
	t.Run("an edit after 👀", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		_, id := readerAt(f, "ready", "Thanks.")
		g := readerRig(t, f, map[string]any{"verdict": "none", "reason": "thanks"})
		g.pass()
		f.EditComment(id, "owner", "Thanks!")
		readerQuiet(t, g, "the edit's pass", 1)
	})
	t.Run("a rejection of an answer", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		n, id := readerAt(f, "clarifying", "Use opus, and add X.")
		g := readerRig(t, f, map[string]any{"verdict": "command", "command": "/model opus", "more": true, "reason": "it asks for opus"})
		g.stage.pending = func(daemon.Input) bool { return false }
		g.pass()
		if got := reactions(g, n, id); !slices.Equal(got, []string{app + " +1", app + " -1"}) {
			t.Errorf("the comment's reactions = %v; want the answer's 👍 and the rejection's 👎", got)
		}
		if !strings.HasPrefix(newestComment(f, n), "I read this as `/model opus`, but didn't apply it: ") {
			t.Errorf("newest comment %q; want the reading's rejection", newestComment(f, n))
		}
		readerQuiet(t, g, "the next pass", 1)
	})
}
