package daemon_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// readerRig is a rig on f with step 1 as NewStep builds it, every
// command's handler included, owner trusted, models.allowed sonnet alone,
// and the real Reader as Runs.Reader, which the fake claude answers with
// out, a reader output.
func readerRig(t *testing.T, f *githubtest.Fake, out map[string]any) *rig {
	t.Helper()
	o := newOrigin(t)
	o.commit(config.Path, "types: labels\nmodels:\n  allowed: [sonnet]\n")
	g := newRig(t, f, o, t.TempDir())
	g.d.Step = daemon.NewStep(g.d.Step.Applier, trusted{"owner": true}, g.d.CurrentModels)
	g.r.Reader = &daemon.Reader{Daemon: g.d}
	g.claude(ivResult(t, out), 0)
	return g
}

// readerAt files an issue at stage, as the App set it, with more labels,
// and the owner's plain comment body on it, whose ID it returns with the
// issue's number.
func readerAt(f *githubtest.Fake, stage, body string, labels ...string) (int, int64) {
	n := fileAt(f, stage, "the issue", labels...)
	return n, f.AddComment(n, "owner", body)
}

// readMarker is the read marker naming comment id, with these fields.
func readMarker(id int64, fields string) string {
	return fmt.Sprintf("<!-- issuedog:read %s -->", strings.Replace(fields, "comment=ID", fmt.Sprintf("comment=%d", id), 1))
}

// readerComments are the bodies of issue n's comments after comment id.
func readerComments(g *rig, n int, id int64) []string {
	var bodies []string
	for _, c := range g.snapshot(n).Comments {
		if c.ID > id {
			bodies = append(bodies, c.Body)
		}
	}
	return bodies
}

// reactions are the reactions on issue n's comment id, as "<login>
// <content>".
func reactions(g *rig, n int, id int64) []string {
	s := g.snapshot(n)
	i := slices.IndexFunc(s.Comments, func(c github.Comment) bool { return c.ID == id })
	return g.f.State().Issues[n-1].Comments[i].Reactions
}

// A /priority read at ready applies as the posted command would: the
// label, the 👍, and the reply saying what it was read as and how to change
// it, with the read marker. The next pass reads nothing more.
func TestReaderAppliesPriority(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n, id := readerAt(f, "ready", "Please make this a p1.")
	g := readerRig(t, f, map[string]any{"verdict": "command", "command": "/priority p1", "reason": "it asks for p1"})
	g.pass()
	is := f.State().Issues[n-1]
	if !slices.Contains(is.Labels, "priority:p1") {
		t.Errorf("labels = %v; want priority:p1", is.Labels)
	}
	if got := reactions(g, n, id); !slices.Equal(got, []string{app + " +1"}) {
		t.Errorf("the comment's reactions = %v; want the App's 👍", got)
	}
	want := "Read as `/priority p1`. Post another `/priority` to change it.\n\n" + readMarker(id, "as=priority comment=ID line=/priority%20p1 only=true")
	if got := readerComments(g, n, id); !slices.Equal(got, []string{want}) {
		t.Errorf("the comments after it = %q; want %q", got, want)
	}
	writes := len(f.Writes())
	g.pass()
	if g.runs() != 1 || len(f.Writes()) != writes {
		t.Errorf("the next pass: %d runs, writes %v; want 1 run in all, no write", g.runs(), f.Writes()[writes:])
	}
}

// A /model read for a model models.allowed doesn't have gets the App's 👎
// and a rejection naming the reading and the reason, with rejected=true,
// and no label.
func TestReaderRejectsModel(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n, id := readerAt(f, "ready", "Use opus for this one, please, as it's hard.")
	g := readerRig(t, f, map[string]any{"verdict": "command", "command": "/model opus", "more": true, "reason": "it asks for opus"})
	g.pass()
	is := f.State().Issues[n-1]
	if slices.ContainsFunc(is.Labels, func(l string) bool { return strings.HasPrefix(l, "model:") }) {
		t.Errorf("labels = %v; want no model label", is.Labels)
	}
	if got := reactions(g, n, id); !slices.Equal(got, []string{app + " -1"}) {
		t.Errorf("the comment's reactions = %v; want the App's 👎 alone", got)
	}
	got := readerComments(g, n, id)
	if len(got) != 1 || !strings.HasPrefix(got[0], "I read this as `/model opus`, but didn't apply it: ") ||
		!strings.Contains(got[0], "sonnet") ||
		!strings.HasSuffix(got[0], readMarker(id, "as=model comment=ID line=/model%20opus rejected=true")) {
		t.Errorf("the comments after it = %q; want one rejection naming the reading and the allowed models, with the read marker", got)
	}
}

// A command that would wait, as /approve does while the issue is held,
// gets a reply saying it waits, with the read marker and its line, and
// nothing is applied.
func TestReaderWaitsWhileHeld(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := f.AddIssue("owner", "Issue", "the spec")
	f.AddLabel(n, app, "stage:spec-review")
	f.AddLabel(n, app, "type:story")
	f.AddComment(n, app, revision(1, "the spec"))
	f.AddComment(n, "owner", "/hold")
	g := readerRig(t, f, map[string]any{"verdict": "command", "command": "/approve", "reason": "it approves"})
	g.pass()
	if is := f.State().Issues[n-1]; !slices.Contains(is.Labels, "stage:held") {
		t.Fatalf("labels = %v; want the /hold to hold it", is.Labels)
	}
	id := f.AddComment(n, "owner", "Looks good, approve it.")
	g.pass()
	want := "Read as `/approve`. This issue is held, or a hold command before it waits, so it waits as a posted `/approve` would, " +
		"and applies once that ends.\n\n" + readMarker(id, "as=approve comment=ID line=/approve only=true")
	if got := readerComments(g, n, id); !slices.Equal(got, []string{want}) {
		t.Errorf("the comments after it = %q; want %q", got, want)
	}
	if is := f.State().Issues[n-1]; !slices.Contains(is.Labels, "stage:held") {
		t.Errorf("labels = %v; want it still held", is.Labels)
	}
	if got := reactions(g, n, id); len(got) != 0 {
		t.Errorf("the comment's reactions = %v; want none", got)
	}
}

// An ambiguous reading gets one reply asking which command was meant,
// listing the candidates, and nothing else, then or on a second pass.
func TestReaderAmbiguous(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n, id := readerAt(f, "ready", "Hold on, or maybe not, carry on.")
	g := readerRig(t, f, map[string]any{"verdict": "ambiguous", "candidates": []string{"hold", "resume"}, "reason": "either"})
	g.pass()
	writes := len(f.Writes())
	g.pass()
	want := "This could mean `/hold` or `/resume`, so I applied nothing. Which did you mean? Post the command, or say it in plain words, " +
		"in a new comment.\n\n" + readMarker(id, "as=ambiguous comment=ID")
	if got := readerComments(g, n, id); !slices.Equal(got, []string{want}) {
		t.Errorf("the comments after it = %q; want %q", got, want)
	}
	if got := reactions(g, n, id); len(got) != 0 {
		t.Errorf("the comment's reactions = %v; want none", got)
	}
	if g.runs() != 1 || len(f.Writes()) != writes {
		t.Errorf("the second pass: %d runs, writes %v; want 1 run in all, no write", g.runs(), f.Writes()[writes:])
	}
}

// A none reading of a comment whose first line doesn't open with a
// command's name gets the App's 👀 alone, and isn't read again.
func TestReaderNone(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n, id := readerAt(f, "ready", "thanks")
	g := readerRig(t, f, map[string]any{"verdict": "none", "reason": "thanks"})
	g.pass()
	g.pass()
	if got := reactions(g, n, id); !slices.Equal(got, []string{app + " eyes"}) {
		t.Errorf("the comment's reactions = %v; want the App's 👀", got)
	}
	if got := readerComments(g, n, id); len(got) != 0 {
		t.Errorf("the comments after it = %q; want none", got)
	}
	if g.runs() != 1 {
		t.Errorf("%d runs; want 1", g.runs())
	}
}

// readerApply applies out, a reader output, to comment id on issue n, as
// Runs would, with dirt and trust as given.
func readerApply(t *testing.T, g *rig, n int, id int64, out map[string]any, dirt daemon.Dirt) {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	r := daemon.Result{RunID: "run1", S: g.snapshot(n), Dirt: dirt, Output: raw, Comment: id}
	rd := &daemon.Reader{Daemon: g.d}
	if err := rd.Check(context.Background(), r); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if err := rd.Apply(context.Background(), g.d.Step.Applier, r); err != nil {
		t.Fatalf("Apply: %v", err)
	}
}

// A none reading of a comment whose first line opens with a command's name
// gets one statement that it was read as plain words, with the read
// marker, and no 👎, also when applied again.
func TestReaderNoneStatement(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n, id := readerAt(f, "ready", "/approve, /revise should be included")
	g := readerRig(t, f, nil)
	none := map[string]any{"verdict": "none", "reason": "talk about commands"}
	readerApply(t, g, n, id, none, nil)
	readerApply(t, g, n, id, none, nil)
	want := "I read this as plain words, not as `/approve`, and applied nothing. To run a command, post it alone on the first line, " +
		"such as `/approve`.\n\n" + readMarker(id, "as=none comment=ID")
	if got := readerComments(g, n, id); !slices.Equal(got, []string{want}) {
		t.Errorf("the comments after it = %q; want %q", got, want)
	}
	if got := reactions(g, n, id); len(got) != 0 {
		t.Errorf("the comment's reactions = %v; want none", got)
	}
}

// A crash between the reply and the handler's writes, here a label add
// GitHub fails, replays to one reply and one label, and the 👍.
func TestReaderReplay(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n, id := readerAt(f, "ready", "Make this p1.")
	g := readerRig(t, f, map[string]any{"verdict": "command", "command": "/priority p1", "reason": "it asks for p1"})
	f.AnswerOnce(func(r githubtest.Request) bool {
		return r.Method == http.MethodPost && r.Path == fmt.Sprintf("/issues/%d/labels", n)
	}, http.StatusInternalServerError)
	if err := g.d.Iterate(context.Background()); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("Iterate = %v; want the label add's 500", err)
	}
	if got := readerComments(g, n, id); len(got) != 1 || slices.Contains(f.State().Issues[n-1].Labels, "priority:p1") {
		t.Fatalf("after the failed add: comments %q, labels %v; want the reply, no label", got, f.State().Issues[n-1].Labels)
	}
	g.pass()
	g.pass()
	if got := readerComments(g, n, id); len(got) != 1 {
		t.Errorf("the comments after it = %q; want one reply", got)
	}
	labels := slices.DeleteFunc(slices.Clone(f.State().Issues[n-1].Labels), func(l string) bool { return !strings.HasPrefix(l, "priority:") })
	if !slices.Equal(labels, []string{"priority:p1"}) {
		t.Errorf("priority labels = %v; want priority:p1", labels)
	}
	if got := reactions(g, n, id); !slices.Equal(got, []string{app + " +1"}) {
		t.Errorf("the comment's reactions = %v; want the App's 👍", got)
	}
	if g.runs() != 1 {
		t.Errorf("%d runs; want 1, replayed", g.runs())
	}
}

// A comment dirty at apply time, or whose author isn't trusted now, gets
// no write.
func TestReaderNoWriteUntrustedOrDirty(t *testing.T) {
	t.Parallel()
	out := map[string]any{"verdict": "command", "command": "/priority p1", "reason": "it asks for p1"}
	for _, tt := range []struct {
		name    string
		dirty   bool
		trusted bool
	}{{"dirty", true, true}, {"untrusted", false, false}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			n, id := readerAt(f, "ready", "Make this p1.")
			g := readerRig(t, f, nil)
			var dirt daemon.Dirt
			if tt.dirty {
				dirt = daemon.Dirt{id: "mallory"}
			}
			if !tt.trusted {
				g.d.Step.Trust = trusted{}
			}
			writes := len(f.Writes())
			readerApply(t, g, n, id, out, dirt)
			if w := f.Writes()[writes:]; len(w) != 0 {
				t.Errorf("writes = %v; want none", w)
			}
		})
	}
}

// Check fails an output that isn't a valid reading, so it's a failed
// attempt, and passes a command that doesn't fit the stage.
func TestReaderCheck(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n, id := readerAt(f, "ready", "Approve.")
	g := readerRig(t, f, nil)
	rd := &daemon.Reader{Daemon: g.d}
	for out, ok := range map[string]bool{
		`{"verdict":"command","command":"/approve","reason":"r"}`:     true,
		`{"verdict":"command","command":"/priority p9","reason":"r"}`: false,
		`{"verdict":"ambiguous","candidates":["hold"],"reason":"r"}`:  false,
		`{"verdict":"none","command":"/hold","reason":"r"}`:           false,
	} {
		err := rd.Check(context.Background(), daemon.Result{S: g.snapshot(n), Output: json.RawMessage(out), Comment: id})
		if (err == nil) != ok {
			t.Errorf("Check(%s) = %v; want ok %v", out, err, ok)
		}
	}
}

// RegisterStages gives the reader, which main sets as Runs.Reader.
func TestRegisterStagesReader(t *testing.T) {
	t.Parallel()
	if _, _, rd := daemon.RegisterStages(&daemon.Daemon{}); rd == nil {
		t.Fatal("RegisterStages gives no Reader")
	} else if _, ok := rd.(*daemon.Reader); !ok {
		t.Errorf("RegisterStages gives %T; want *daemon.Reader", rd)
	}
}
