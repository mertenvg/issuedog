package daemon_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// dirtyEditorForged is a body under a dirty note that eve, its untrusted
// author, typed herself, naming owner, a valid login, as its editor. Nobody
// edited it, so it's dirty by whoever its note names (Applier.Dirty), but
// nothing confirms that's owner (#602).
const dirtyEditorForged = "<!-- issuedog:dirty by=owner -->\n> ⚠️ issuedog ignores this issue description: " +
	"**owner** edited it without approval.\n\nbody"

// dirtyEditorFiled files issue 1 by eve, with dirtyEditorForged as its
// body, then runs more.
func dirtyEditorFiled(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return func(t testing.TB) *githubtest.Fake {
		f := githubtest.New(t, "o/r", slug)
		f.AddIssue("eve", "Title", dirtyEditorForged)
		more(t, f)
		return f
	}
}

// dirtyEditorPlanned is dirtyEditorFiled's issue at planned, as
// planAtPlanned's: an epic, at planning by label event 9001, with revision
// 1 of its spec, comment 1001, its approval, 1002, and plan revision 1,
// 1003, posted with the planner's move to planned. Then it runs more.
func dirtyEditorPlanned(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return dirtyEditorFiled(func(t testing.TB, f *githubtest.Fake) {
		f.SetType(1, "Epic")
		labelEvent(t, f.AddLabel(1, app, "stage:planning"), 9001)
		post(t, f, 1001, app, revision(1, "body"))
		post(t, f, 1002, app, approvedRev(1, "owner's 👍", "r9", "1001"))
		moveOn(t, f, 1, daemon.Move{To: state.Planned, Trigger: state.TriggerPlanValid, Key: state.Key{Field: "run", ID: "p1"},
			PlanRev: 1, Text: planText(1, 1)}, 1003)
		more(t, f)
		f.ForgetWrites()
	})
}

// A dirty note eve typed on her own body, naming owner, doesn't make the
// App's reply to /approve name owner: at spec-review, nothing in the
// snapshot confirms owner edited it, as neither owner nor the App made its
// last edit, so the reply says "someone" made the edit (#602). At planned,
// where no plan is approved, the reply names only the stage /approve
// applies at, spec-review, not the edit. A crash at any write writes
// nothing twice.
func TestApproveDirtyEditorForged(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		setup func(testing.TB) *githubtest.Fake
		reply string
		label string
	}{
		{"at spec-review", dirtyEditorFiled(func(t testing.TB, f *githubtest.Fake) {
			f.SetType(1, "Story")
			labelEvent(t, f.AddLabel(1, app, "stage:spec-review"), 9001)
			post(t, f, 1001, app, revision(1, dirtyEditorForged))
			post(t, f, 1002, "owner", "/approve")
		}), ivWordingApproveFinal("the issue description has an edit by someone that wasn't approved, so I can't approve it, "+
			"and I won't post a revision of it. To get a new spec, which replaces the edit, post `/revise <notes>`, or any other comment", "1002"),
			"stage:spec-review"},
		{"at planned", dirtyEditorPlanned(func(t testing.TB, f *githubtest.Fake) {
			post(t, f, 1004, "owner", "/approve")
		}), rejected("/approve", planWrongStage(state.Planned), "1004"), "stage:planned"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			check(t, tt.setup, approvePass(t), outcome{comments: []string{tt.reply}, labels: []string{tt.label}, downs: []string{"/approve"}})
			cs := run(t, tt.setup, approvePass(t)).State().Issues[0].Comments
			if reply := cs[len(cs)-1].Body; strings.Contains(reply, "owner") {
				t.Errorf("the reply names owner, whom only eve's own note names:\n%s", reply)
			}
		})
	}
}

// Through the loop, an epic at spec-review whose body has eve's own note
// naming owner gets the reply to /approve naming someone, not owner
// (#602), and stays at spec-review. The next pass writes nothing, and the
// one after, unchanged, sends only conditional GETs that GitHub answers
// 304: naming the editor costs no request.
func TestDirtyEditorQuiet(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.AddIssue("eve", "Title", dirtyEditorForged)
	f.SetType(1, "Epic")
	f.AddLabel(1, app, "stage:spec-review")
	f.AddComment(1, app, revision(1, dirtyEditorForged))
	post(t, f, 1002, "owner", "/approve")
	d := digestDaemon(t, f, newOrigin(t), nil)
	d.Work = func(context.Context, []daemon.Ready) error { return nil }
	// Wired as main wires it.
	d.Step.Commands["approve"] = daemon.ApproveCommand()
	iterate(t, d)
	issues := f.State().Issues
	var reply string
	for _, c := range issues[0].Comments {
		if strings.HasPrefix(c.Body, "> /approve") {
			reply = c.Body
		}
	}
	if !strings.Contains(reply, "the issue description has an edit by someone that wasn't approved") || strings.Contains(reply, "owner") {
		t.Errorf("the reply to /approve is\n%s\nwant it to name someone, not owner", reply)
	}
	if got := issues[0].Labels; !slices.Contains(got, "stage:spec-review") {
		t.Errorf("the epic is labelled %v; want stage:spec-review", got)
	}
	n := len(f.Writes())
	iterate(t, d)
	if w := f.Writes(); len(w) != n {
		t.Errorf("the pass after wrote %+v, want nothing", w[n:])
	}
	from, notModified := len(f.Requests()), f.NotModified()
	iterate(t, d)
	for _, r := range f.Requests()[from:] {
		if r.Method != http.MethodGet || !r.Conditional || r.Status != http.StatusNotModified {
			t.Errorf("an unchanged pass sent %+v; want only conditional GETs answered 304", r)
		}
	}
	if f.NotModified() == notModified {
		t.Error("an unchanged pass got no 304")
	}
}
