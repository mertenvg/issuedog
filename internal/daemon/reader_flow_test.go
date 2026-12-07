package daemon_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file is the whole flow of a trusted comment in plain words (SPEC
// §9.2, Plain words), one subtest per criterion of #1296: step 1 lists the
// comment as unread, Runs runs the real Reader on it, the fake claude
// giving the reading, and the reading applies on the daemon's passes.

// flowRig is readerRig with models.allowed as allowed, a YAML list, no
// interviewer run pending, so the fake claude runs only as the reader, and
// it answering with out, a reader output.
func flowRig(t *testing.T, f *githubtest.Fake, allowed string, out map[string]any) *rig {
	t.Helper()
	o := newOrigin(t)
	o.commit(config.Path, "types: labels\nmodels:\n  allowed: "+allowed+"\n")
	g := newRig(t, f, o, t.TempDir())
	g.d.Step = daemon.NewStep(g.d.Step.Applier, trusted{"owner": true}, g.d.CurrentModels)
	g.r.Reader = &daemon.Reader{Daemon: g.d}
	g.stage.pending = func(daemon.Input) bool { return false }
	g.claude(ivResult(t, out), 0)
	return g
}

// flowCommand is a reader output that read line, and found nothing more
// in the comment when more is false.
func flowCommand(line string, more bool) map[string]any {
	return map[string]any{"verdict": "command", "command": line, "more": more, "reason": "it asks for " + line}
}

// flowNone is a reader output that found no command.
var flowNone = map[string]any{"verdict": "none", "reason": "it asks for no command"}

// flowCase is one whole flow, which runs in parallel with the others.
type flowCase struct {
	name string
	run  func(t *testing.T)
}

func flowRun(t *testing.T, cases []flowCase) {
	t.Helper()
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.run(t)
		})
	}
}

// flowRead fails t unless the first comment after id on issue n is the
// Reader's reply, text with the read marker naming id with fields, and
// the comment's reactions are reacts.
func flowRead(t *testing.T, g *rig, n int, id int64, text, fields string, reacts ...string) {
	t.Helper()
	want := readReply(text, id, fields)
	if got := readerComments(g, n, id); len(got) == 0 || got[0] != want {
		t.Errorf("the comments after it = %q; want %q first", got, want)
	}
	if got := reactions(g, n, id); !slices.Equal(got, reacts) {
		t.Errorf("the comment's reactions = %q; want %q", got, reacts)
	}
}

// flowMoved fails t unless issue n's newest comment is a move to stage
// keyed by comment id, and its stage label is stage's.
func flowMoved(t *testing.T, g *rig, n int, id int64, stage state.Stage) {
	t.Helper()
	got := newestComment(g.f, n)
	if !strings.Contains(got, fmt.Sprintf(" to=%s ", stage)) || !strings.Contains(got, fmt.Sprintf(" cmd=%d ", id)) {
		t.Errorf("newest comment %q; want a move to %s keyed cmd=%d", got, stage, id)
	}
	flowLabeled(t, g, n, "stage:"+string(stage))
}

// flowLabeled fails t unless issue n has the label.
func flowLabeled(t *testing.T, g *rig, n int, label string) {
	t.Helper()
	if labels := g.f.State().Issues[n-1].Labels; !slices.Contains(labels, label) {
		t.Errorf("labels = %v; want %s", labels, label)
	}
}

// flowUnlabeled fails t unless issue n has no label with prefix.
func flowUnlabeled(t *testing.T, g *rig, n int, prefix string) {
	t.Helper()
	if labels := g.f.State().Issues[n-1].Labels; slices.ContainsFunc(labels, func(l string) bool { return strings.HasPrefix(l, prefix) }) {
		t.Errorf("labels = %v; want none starting %s", labels, prefix)
	}
}

// flowNothing fails t unless issue n has no comment after id, and id no
// reaction but reacts.
func flowNothing(t *testing.T, g *rig, n int, id int64, reacts ...string) {
	t.Helper()
	if got := readerComments(g, n, id); len(got) != 0 {
		t.Errorf("the comments after it = %q; want none", got)
	}
	if got := reactions(g, n, id); !slices.Equal(got, reacts) {
		t.Errorf("the comment's reactions = %q; want %q", got, reacts)
	}
}

// flowRuns fails t unless the fake claude ran want times.
func flowRuns(t *testing.T, g *rig, want int) {
	t.Helper()
	if g.runs() != want {
		t.Errorf("%d runs; want %d", g.runs(), want)
	}
}

// flowInputs fails t unless step 1's Inputs on issue n are comment id
// alone.
func flowInputs(t *testing.T, g *rig, n int, id int64) {
	t.Helper()
	in, err := g.d.Step.Run(context.Background(), g.snapshot(n))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(in.Inputs, []int64{id}, func(c github.Comment, id int64) bool { return c.ID == id }) {
		t.Errorf("inputs = %+v; want comment %d alone", in.Inputs, id)
	}
}

// flowHuman files a human task at needs-human, filed from a plan, whose
// Done when is a check that the label needs-design exists, which it does,
// and the owner's comment body on it, whose ID it returns with the issue's
// number.
func flowHuman(f *githubtest.Fake, body string) (int, int64) {
	f.AddRepoLabel("needs-design")
	n := f.AddIssue(app, "Add the label", "Add it.\n\n<!-- issuedog:origin plan=#9 rev=1 item=T2 human=1"+doneLabelCheck+" -->")
	f.SetType(n, "task")
	f.AddLabel(n, app, "stage:needs-human")
	f.AddComment(n, app, "<!-- issuedog:transition from=intake to=needs-human event=p5 -->")
	return n, f.AddComment(n, "owner", body)
}

// flowFlagged files an issue at intake with a triage flag on it, and the
// owner's comment body, whose ID it returns with the issue's number.
func flowFlagged(f *githubtest.Fake, body string) (int, int64) {
	n := f.AddIssue("owner", "Idea", "an idea")
	f.AddComment(n, app, flagText("handle"))
	f.AddLabel(n, app, "triage:ask")
	return n, f.AddComment(n, "owner", body)
}

// TestReaderFlow runs each of #1296's criteria as a subtest, its cases
// nested in it.
func TestReaderFlow(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		cases []flowCase
	}{
		{"each command read applies through its own path, keyed by the comment", flowCommands},
		{"negation, no match, ambiguity, an untrusted author and the usage gate apply nothing", flowNothingCases},
		{"mixed meanings keep the answer or request, a command name with prose is a statement, an edit gets one reply", flowMixed},
		{"a line outside the ten commands, or with a bad argument, is a failed attempt", flowInvalid},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			flowRun(t, c.cases)
		})
	}
}

var flowCommands = []flowCase{
	{"this is high priority, at ready, is /priority p1", func(t *testing.T) {
		f := newFake(t)
		n, id := readerAt(f, "ready", "this is high priority")
		g := flowRig(t, f, "[sonnet]", flowCommand("/priority p1", false))
		g.pass()
		flowRead(t, g, n, id, readP1, "as=priority comment=ID "+readLine("/priority p1")+" only=true", app+" +1")
		if got := readerComments(g, n, id); len(got) != 1 {
			t.Errorf("the comments after it = %q; want the reply alone", got)
		}
		flowLabeled(t, g, n, "priority:p1")
		readerQuiet(t, g, "the next pass", 1)
	}},
	{"use opus, with opus allowed, is /model opus", func(t *testing.T) {
		f := newFake(t)
		n, id := readerAt(f, "ready", "use opus for this one")
		g := flowRig(t, f, "[sonnet, opus]", flowCommand("/model opus", false))
		g.pass()
		flowRead(t, g, n, id, "Read as `/model opus`. Post another `/model` to change it.",
			"as=model comment=ID "+readLine("/model opus")+" only=true", app+" +1")
		flowLabeled(t, g, n, "model:opus")
		readerQuiet(t, g, "the next pass", 1)
	}},
	{"use opus, with opus not allowed, is /model opus, rejected", func(t *testing.T) {
		f := newFake(t)
		n, id := readerAt(f, "ready", "use opus for this one")
		g := flowRig(t, f, "[sonnet]", flowCommand("/model opus", false))
		g.pass()
		got := readerComments(g, n, id)
		if len(got) != 1 || !strings.HasPrefix(got[0], "I read this as `/model opus`, but didn't apply it: ") || !strings.Contains(got[0], "sonnet") ||
			!strings.HasSuffix(got[0], readMarker(id, "as=model comment=ID "+readLine("/model opus")+" only=true rejected=true")) {
			t.Errorf("the comments after it = %q; want one rejection naming the allowed models, with the read marker", got)
		}
		if got := reactions(g, n, id); !slices.Equal(got, []string{app + " -1"}) {
			t.Errorf("the comment's reactions = %q; want the App's 👎", got)
		}
		flowUnlabeled(t, g, n, "model:")
		readerQuiet(t, g, "the next pass", 1)
	}},
	{"use high effort is /effort high", func(t *testing.T) {
		f := newFake(t)
		n, id := readerAt(f, "ready", "use high effort")
		g := flowRig(t, f, "[sonnet]", flowCommand("/effort high", false))
		g.pass()
		flowRead(t, g, n, id, "Read as `/effort high`. Post another `/effort` to change it.",
			"as=effort comment=ID "+readLine("/effort high")+" only=true", app+" +1")
		flowLabeled(t, g, n, "effort:high")
		readerQuiet(t, g, "the next pass", 1)
	}},
	{"pause this for now is /hold", func(t *testing.T) {
		f := newFake(t)
		n, id := readerAt(f, "ready", "pause this for now")
		g := flowRig(t, f, "[sonnet]", flowCommand("/hold", false))
		g.pass()
		flowRead(t, g, n, id, "Read as `/hold`. Post `/resume` to end the hold.", "as=hold comment=ID "+readLine("/hold")+" only=true", app+" +1")
		flowMoved(t, g, n, id, state.Held)
		readerQuiet(t, g, "the next pass", 1)
	}},
	{"go ahead again is /resume", func(t *testing.T) {
		f := newFake(t)
		n := fileAt(f, "ready", "the issue", "type:task")
		f.AddComment(n, "owner", "/hold")
		g := flowRig(t, f, "[sonnet]", flowCommand("/resume", false))
		g.pass()
		flowLabeled(t, g, n, "stage:held")
		id := f.AddComment(n, "owner", "go ahead again")
		g.pass()
		flowRead(t, g, n, id, "Read as `/resume`. Post `/hold` to hold it again.", "as=resume comment=ID "+readLine("/resume")+" only=true", app+" +1")
		flowMoved(t, g, n, id, state.Ready)
		readerQuiet(t, g, "the next pass", 1)
	}},
	{"approved, at spec-review, is /approve", func(t *testing.T) {
		f := newFake(t)
		n, id := readerReview(f, "approved")
		g := flowRig(t, f, "[sonnet]", flowCommand("/approve", false))
		g.pass()
		flowRead(t, g, n, id, "Read as `/approve`. The revision is approved and the issue moves on; at the next review stage `/revise <notes>` sends it back.",
			"as=approve comment=ID "+readLine("/approve")+" only=true", app+" +1")
		flowMoved(t, g, n, id, state.Planning)
		readerQuiet(t, g, "the next pass", 1)
	}},
	{"rework the questions section, at spec-review, is /revise, the comment the notes", func(t *testing.T) {
		f := newFake(t)
		const body = "please rework the questions section"
		n, id := readerReview(f, body)
		g := flowRig(t, f, "[sonnet]", flowCommand("/revise", false))
		g.pass()
		flowRead(t, g, n, id, "Read as `/revise`, with this whole comment as the notes.", "as=revise comment=ID "+readLine("/revise")+" only=true", app+" +1")
		flowMoved(t, g, n, id, state.Clarifying)
		flowInputs(t, g, n, id)
		readerQuiet(t, g, "the next pass", 1)
	}},
	{"this is done, on a human task whose check passes, is /done", func(t *testing.T) {
		f := newFake(t)
		n, id := flowHuman(f, "this is done")
		g := flowRig(t, f, "[sonnet]", flowCommand("/done", false))
		g.pass()
		flowRead(t, g, n, id, "Read as `/done`.", "as=done comment=ID "+readLine("/done")+" only=true", app+" +1")
		if got, want := newestComment(f, n), doneClosed("The label `needs-design` exists.", id); got != want {
			t.Errorf("newest comment %q; want %q", got, want)
		}
		if !f.State().Issues[n-1].Closed {
			t.Error("the task is open; want it closed")
		}
		flowRuns(t, g, 1)
	}},
	{"track this, on a flagged issue at intake, is /track", func(t *testing.T) {
		f := newFake(t)
		n, id := flowFlagged(f, "track this")
		g := flowRig(t, f, "[sonnet]", flowCommand("/track", false))
		g.pass()
		flowRead(t, g, n, id, "Read as `/track`.", "as=track comment=ID "+readLine("/track")+" only=true", app+" +1")
		flowMoved(t, g, n, id, state.Clarifying)
		flowRuns(t, g, 1)
	}},
	{"ignore this issue, on a flagged issue at intake, is /ignore", func(t *testing.T) {
		f := newFake(t)
		n, id := flowFlagged(f, "ignore this issue")
		g := flowRig(t, f, "[sonnet]", flowCommand("/ignore", false))
		g.pass()
		flowRead(t, g, n, id, "Read as `/ignore`. Post `/track` to bring this issue into the pipeline.",
			"as=ignore comment=ID "+readLine("/ignore")+" only=true", app+" +1")
		if got := newestComment(f, n); !strings.Contains(got, fmt.Sprintf("<!-- issuedog:triage verdict=leave cmd=%d -->", id)) {
			t.Errorf("newest comment %q; want the issue left to people, keyed cmd=%d", got, id)
		}
		flowLabeled(t, g, n, "triage:left")
		flowUnlabeled(t, g, n, "stage:")
		readerQuiet(t, g, "the next pass", 1)
	}},
}

var flowNothingCases = []flowCase{
	{"do not approve, at spec-review, is none: the 👀 alone", func(t *testing.T) {
		f := newFake(t)
		n, id := readerReview(f, "do not approve")
		g := flowRig(t, f, "[sonnet]", flowNone)
		g.pass()
		flowNothing(t, g, n, id, app+" eyes")
		flowLabeled(t, g, n, "stage:spec-review")
		flowRuns(t, g, 1)
	}},
	{"thanks is none", func(t *testing.T) {
		f := newFake(t)
		n, id := readerAt(f, "ready", "thanks")
		g := flowRig(t, f, "[sonnet]", flowNone)
		g.pass()
		flowNothing(t, g, n, id, app+" eyes")
		readerQuiet(t, g, "the next pass", 1)
	}},
	{"approve part but change other parts is ambiguous: one question", func(t *testing.T) {
		f := newFake(t)
		n, id := readerReview(f, "approve part of the story but change other parts")
		g := flowRig(t, f, "[sonnet]", map[string]any{"verdict": "ambiguous", "candidates": []string{"approve", "revise"}, "reason": "either"})
		g.pass()
		flowRead(t, g, n, id, "This could mean `/approve` or `/revise`, so I applied nothing. Which did you mean? "+
			"Post the command, or say it in plain words, in a new comment.", "as=ambiguous comment=ID")
		if got := readerComments(g, n, id); len(got) != 1 {
			t.Errorf("the comments after it = %q; want the question alone", got)
		}
		readerQuiet(t, g, "the next pass", 1)
		flowLabeled(t, g, n, "stage:spec-review")
	}},
	{"a write collaborator's approved starts no run, and approves nothing", func(t *testing.T) {
		f := newFake(t)
		n := f.AddIssue("owner", "Issue", "the spec")
		f.AddLabel(n, app, "stage:spec-review")
		f.AddLabel(n, app, "type:story")
		f.AddComment(n, app, revision(1, "the spec"))
		id := f.AddComment(n, "mallory", "approved")
		g := flowRig(t, f, "[sonnet]", flowCommand("/approve", false))
		g.pass()
		// A comment by a write collaborator who isn't trusted holds the
		// issue for discussion, as without the reader (SPEC §6.4): that
		// hold is the one write.
		got := readerComments(g, n, id)
		if len(got) != 1 || !strings.Contains(got[0], fmt.Sprintf("reason=discussion event=c%d ", id)) || anyComment(f, n, "issuedog:read ") {
			t.Errorf("the comments after it = %q; want the discussion hold alone, and no reading", got)
		}
		if got := reactions(g, n, id); len(got) != 0 {
			t.Errorf("the comment's reactions = %q; want none", got)
		}
		flowUnlabeled(t, g, n, "stage:planning")
		readerQuiet(t, g, "the next pass", 0)
	}},
	{"a comment while a usage limit shuts the gate is read once it opens", func(t *testing.T) {
		f := newFake(t)
		n, id := readerAt(f, "ready", "this is high priority")
		g := flowRig(t, f, "[sonnet]", nil)
		reset := g.now.Add(time.Hour)
		g.claude(limitOut("error_during_execution", reset), 1)
		g.pass()
		flowNothing(t, g, n, id)
		flowUnlabeled(t, g, n, "priority:")
		readerQuiet(t, g, "with the gate shut", 1)
		g.now = reset
		g.claude(ivResult(t, flowCommand("/priority p1", false)), 0)
		g.pass()
		flowRead(t, g, n, id, readP1, "as=priority comment=ID "+readLine("/priority p1")+" only=true", app+" +1")
		flowLabeled(t, g, n, "priority:p1")
		if l := g.runLease(2); g.runs() != 2 || l.Comment != id || l.Attempt != 1 {
			t.Errorf("%d runs, the second's lease %+v; want comment %d read as attempt 1, the limit uncounted", g.runs(), l, id)
		}
	}},
}

var flowMixed = []flowCase{
	{"an answer at clarifying that asks for p1 keeps its 👍, and is input", func(t *testing.T) {
		f := newFake(t)
		n, id := readerAt(f, "clarifying", "Add X, and make this p1.")
		g := flowRig(t, f, "[sonnet]", flowCommand("/priority p1", true))
		g.pass()
		flowRead(t, g, n, id, readP1, "as=priority comment=ID "+readLine("/priority p1"), app+" +1")
		flowLabeled(t, g, n, "priority:p1")
		flowLabeled(t, g, n, "stage:clarifying")
		flowInputs(t, g, n, id)
		readerQuiet(t, g, "the next pass", 1)
	}},
	{"review notes that ask for p1 send the spec back, as the notes", func(t *testing.T) {
		f := newFake(t)
		n, id := readerReview(f, "The questions section is too long. Make this p1.")
		g := flowRig(t, f, "[sonnet]", flowCommand("/priority p1", true))
		g.pass()
		flowRead(t, g, n, id, readP1, "as=priority comment=ID "+readLine("/priority p1"), app+" +1")
		flowLabeled(t, g, n, "priority:p1")
		g.pass()
		if got, want := newestComment(f, n), sentBack(fmt.Sprint(id)); got != want {
			t.Errorf("newest comment %q; want %q", got, want)
		}
		flowLabeled(t, g, n, "stage:clarifying")
		flowInputs(t, g, n, id)
		flowRuns(t, g, 1)
	}},
	{"a command's name followed by prose is a statement, not a rejection", func(t *testing.T) {
		f := newFake(t)
		n, id := readerReview(f, "/approve, /revise, … should be included")
		g := flowRig(t, f, "[sonnet]", flowNone)
		g.pass()
		flowRead(t, g, n, id, "I read this as plain words, not as `/approve`, and applied nothing. "+
			"To run a command, post it alone on the first line, such as `/approve`.", "as=none comment=ID")
		if got := readerComments(g, n, id); len(got) != 1 || anyComment(f, n, "reason=rejected") {
			t.Errorf("the comments after it = %q; want the statement alone, and no rejection", got)
		}
		flowLabeled(t, g, n, "stage:spec-review")
		flowRuns(t, g, 1)
	}},
	{"an edit after the Read as reply gets one edited reply, and no second reading", func(t *testing.T) {
		f := newFake(t)
		n, id := readerAt(f, "ready", "this is high priority")
		g := flowRig(t, f, "[sonnet]", flowCommand("/priority p1", false))
		g.pass()
		f.EditComment(id, "owner", "this is top priority")
		g.pass()
		want := []string{readReply(readP1, id, "as=priority comment=ID "+readLine("/priority p1")+" only=true"), edited("this is top priority", fmt.Sprint(id))}
		if got := readerComments(g, n, id); !slices.Equal(got, want) {
			t.Errorf("the comments after it = %q; want %q", got, want)
		}
		flowLabeled(t, g, n, "priority:p1")
		readerQuiet(t, g, "the next pass", 1)
	}},
}

var flowInvalid = []flowCase{flowBadLine("/priority p9"), flowBadLine("/frobnicate")}

// flowBadLine is the case of a fake reading of line, which isn't one of
// the ten commands with a valid argument: it writes nothing, and is a
// failed attempt on the comment.
func flowBadLine(line string) flowCase {
	return flowCase{"the fake reading " + line, func(t *testing.T) {
		f := newFake(t)
		n, id := readerAt(f, "ready", "this is high priority")
		g := flowRig(t, f, "[sonnet]", flowCommand(line, false))
		g.pass()
		flowNothing(t, g, n, id)
		flowUnlabeled(t, g, n, "priority:")
		if l := g.lease(); g.runs() != 1 || !l.Failed || l.Attempt != 1 || l.Comment != id {
			t.Errorf("%d runs, lease %+v; want one run, a failed attempt on comment %d", g.runs(), l, id)
		}
	}}
}
