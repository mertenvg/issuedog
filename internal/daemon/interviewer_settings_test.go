package daemon_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file tests the interviewer's settings outcome against the fakes
// (SPEC §7.4, §9.1): the draft written and posted as a spec revision, the
// refusal of a protected key, and the draft sent back or held.

// setOut is the interviewer's settings golden
// (testdata/outputs/interviewer/settings.json): two values and a reset.
func setOut() map[string]any {
	return map[string]any{"outcome": "settings",
		"message": "The planner runs on opus with a 30 minute timeout, and the implementer's effort goes back to main's value.",
		"settings": []map[string]any{
			{"key": "stages.model.planner", "value": "opus"},
			{"key": "stages.timeouts.planner", "value": "30m"},
			{"key": "stages.effort.implementer", "reset": true},
		}}
}

// setRig is ivRig on f, with main's stages.effort.implementer high, as
// the golden draft names it, and step 1 wired for approval (specWired).
func setRig(t *testing.T, f *githubtest.Fake, out map[string]any) *rig {
	t.Helper()
	g := ivRig(t, f)
	g.d.Config.Stages.Effort.Implementer = "high"
	specWired(g)
	g.claude(ivResult(t, out), 0)
	return g
}

// setDraft is the body run writes for the golden draft
// (testdata/interview/settings.md).
func setDraft(t testing.TB, run string) string {
	t.Helper()
	golden, err := os.ReadFile("testdata/interview/settings.md")
	if err != nil {
		t.Fatal(err)
	}
	return specBody(run, strings.TrimSuffix(string(golden), "\n"))
}

// setDrafted files an untyped issue at clarifying and lets the interviewer
// draft its settings as revision 1. It returns the rig, the issue and the
// revision comment's ID.
func setDrafted(t *testing.T) (*githubtest.Fake, *rig, int, int64) {
	t.Helper()
	f := newFake(t)
	n, _ := ivFiled(f, "", false, "from=intake to=clarifying event=5")
	g := setRig(t, f, setOut())
	if err := g.work(n); err != nil {
		t.Fatal(err)
	}
	return f, g, n, specNewest(t, f, n)
}

// TestInterviewerSettingsDraft: a settings outcome on an untyped issue
// writes the draft into the body, with main's value of the reset key, adds
// the settings label, and posts revision 1 with the move to spec-review on
// a kind=settings move, which makes the issue a settings request. A second
// pass writes nothing and runs nothing.
func TestInterviewerSettingsDraft(t *testing.T) {
	t.Parallel()
	f, g, n, rev := setDrafted(t)
	body := setDraft(t, "run1")
	if is := f.State().Issues[n-1]; is.Body != body || is.Title != "Idea" || is.BodyEditedBy != app {
		t.Errorf("title %q, body edited by %q:\n%s\nwant the title Idea and the App's body\n%s", is.Title, is.BodyEditedBy, is.Body, body)
	}
	if labels := ivLabels(f, n); !slices.Equal(labels, []string{"settings", "stage:spec-review"}) {
		t.Errorf("labels %v, want settings and stage:spec-review, and no type", labels)
	}
	hash := state.BodyHash(body)
	got := newestComment(f, n)
	want := "The planner runs on opus with a 30 minute timeout, and the implementer's effort goes back to main's value.\n\n" +
		"**Revision 1** of the spec, `" + hash + "`."
	if !strings.HasPrefix(got, want) || !strings.Contains(got, "\n\ncc @owner\n\n") ||
		!strings.Contains(got, "<!-- issuedog:revision rev=1 body="+hash+" -->") {
		t.Errorf("the revision comment =\n%s\nwant it to start\n%s\nwith the cc line and revision 1's marker", got, want)
	}
	ivHoldFields(t, ivHoldMove(t, got), map[string]string{"from": "clarifying", "to": "spec-review", "kind": "settings",
		"rev": "1", "body": hash, "run": "run1", "origin": ""})
	in := ivInput(t, g.d, n)
	if class, err := state.ClassOf(in.Issue.Item); in.Issue.Stage != state.SpecReview || err != nil || class != state.ClassSettings {
		t.Errorf("at %s as class %v (%v), want a settings request at spec-review", in.Issue.Stage, class, err)
	}
	if got := specNewest(t, f, n); got != rev {
		t.Errorf("newest comment %d, want the revision %d", got, rev)
	}
	writes := len(f.Writes())
	if err := g.work(n); err != nil || len(f.Writes()) != writes || g.runs() != 1 {
		t.Errorf("work at spec-review = %v, with %v and %d runs; want no run and no write", err, f.Writes()[writes:], g.runs())
	}
}

// TestInterviewerSettingsReplay: the draft's writes, the label, the body
// and the revision with its move, are safe to replay after a crash at any
// of them, on an untyped issue and on an epic.
func TestInterviewerSettingsReplay(t *testing.T) {
	t.Parallel()
	for name, typ := range map[string]string{"an untyped issue": "", "an epic": "epic"} {
		t.Run(name, func(t *testing.T) {
			replayRuns(t, func(_ testing.TB, f *githubtest.Fake, _ string) {
				ivFiled(f, typ, false, "from=intake to=clarifying event=5")
			}, func(g *rig) {
				g.interviewer()
				g.claude(ivResult(t, setOut()), 0)
			})
		})
	}
}

// TestInterviewerSettingsRefused: a settings outcome naming a protected
// key closes the issue as not planned, with a comment naming each such
// key as code, saying they change only through main and nothing is
// applied. The body and labels are left as they were, with no settings
// label, and no run follows.
func TestInterviewerSettingsRefused(t *testing.T) {
	t.Parallel()
	out := setOut()
	out["settings"] = []map[string]any{
		{"key": "stages.model.planner", "value": "opus"},
		{"key": "verify.commands", "value": "[make evil]"},
		{"key": "notify", "reset": true},
	}
	f := newFake(t)
	n, _ := ivFiled(f, "", false, "from=intake to=clarifying event=5")
	g := setRig(t, f, out)
	if err := g.work(n); err != nil {
		t.Fatal(err)
	}
	is := f.State().Issues[n-1]
	if !is.Closed || droppedReason(t, f, n) != "not_planned" || is.Body != "the idea" {
		t.Errorf("closed %t as %q with body %q; want closed as not planned, the body as it was", is.Closed, droppedReason(t, f, n), is.Body)
	}
	if labels := ivLabels(f, n); slices.Contains(labels, "settings") {
		t.Errorf("labels %v, want no settings label", labels)
	}
	got := newestComment(f, n)
	want := "This settings request names settings that change only through `.issuedog/config.yaml` on main, " +
		"so nothing in this request is applied, and I've closed it:\n\n- `verify.commands`\n- `notify`\n\n" +
		"To change other settings, open a new request without these.\n\ncc @owner\n\n<!-- issuedog:transition "
	if !strings.HasPrefix(got, want) || strings.Contains(got, "make evil") || strings.Contains(got, "stages.model.planner") {
		t.Errorf("the refusal =\n%s\nwant it to start\n%s\nnaming only the protected keys", got, want)
	}
	ivHoldFields(t, ivHoldMove(t, got), map[string]string{"from": "clarifying", "to": "closed", "kind": "settings",
		"reason": "not_planned", "run": "run1", "rev": ""})
	writes := len(f.Writes())
	if err := g.work(n); err != nil || len(f.Writes()) != writes || g.runs() != 1 {
		t.Errorf("a second pass = %v, with %v and %d runs; want no run and no write", err, f.Writes()[writes:], g.runs())
	}
}

// TestInterviewerSettingsRefusedReplay: the refusal is safe to replay
// after a crash at any of its writes.
func TestInterviewerSettingsRefusedReplay(t *testing.T) {
	t.Parallel()
	out := setOut()
	out["settings"] = []map[string]any{{"key": "network.allow", "value": "[evil.example]"}}
	replayRuns(t, func(_ testing.TB, f *githubtest.Fake, _ string) {
		ivFiled(f, "", false, "from=intake to=clarifying event=5")
	}, func(g *rig) {
		g.interviewer()
		g.claude(ivResult(t, out), 0)
	})
}

// TestInterviewerSettingsSentBack: a trusted comment at spec-review sends
// the draft back to clarifying, as for a spec, where the interviewer runs
// again on the settings request (Pending) and posts revision 2 of its new
// draft, a settings move again.
func TestInterviewerSettingsSentBack(t *testing.T) {
	t.Parallel()
	f, g, n, _ := setDrafted(t)
	f.AddComment(n, "owner", "Make the planner sonnet instead.")
	out := setOut()
	out["settings"] = []map[string]any{{"key": "stages.model.planner", "value": "sonnet"}}
	out["message"] = "The planner runs on sonnet."
	g.claude(ivResult(t, out), 0)
	// The second run fails, so the issue waits at clarifying, where the
	// interviewer still has work.
	g.claude(ivResult(t, out), 1)
	if err := g.work(n); err != nil {
		t.Fatal(err)
	}
	in := ivInput(t, g.d, n)
	if in.Issue.Stage != state.Clarifying || !in.Issue.Item.Settings || !(&daemon.Interviewer{Daemon: g.d}).Pending(in) {
		t.Fatalf("at %s, a settings request %t; want a settings request at clarifying the interviewer has work on", in.Issue.Stage, in.Issue.Item.Settings)
	}
	g.claude(ivResult(t, out), 0)
	if err := g.work(n); err != nil {
		t.Fatal(err)
	}
	got := newestComment(f, n)
	if !strings.HasPrefix(got, "The planner runs on sonnet.\n\n**Revision 2** of the spec") {
		t.Errorf("newest comment =\n%s\nwant revision 2 of the new draft", got)
	}
	ivHoldFields(t, ivHoldMove(t, got), map[string]string{"from": "clarifying", "to": "spec-review", "kind": "settings", "rev": "2"})
	if body := f.State().Issues[n-1].Body; !strings.Contains(body, "- `stages.model.planner`: `sonnet`") {
		t.Errorf("body =\n%s\nwant the new draft", body)
	}
	if labels := ivLabels(f, n); !slices.Equal(labels, []string{"settings", "stage:spec-review"}) {
		t.Errorf("labels %v, want settings and stage:spec-review", labels)
	}
}

// TestInterviewerSettingsStaleThumb: a 👍 on a draft revision whose body
// changed since, or one a dirty comment of the App's may hide, approves
// nothing: the issue stays at spec-review, with no approval.
func TestInterviewerSettingsStaleThumb(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(f *githubtest.Fake, n int, rev int64){
		"the body changed": func(f *githubtest.Fake, n int, _ int64) {
			f.EditBody(n, app, f.State().Issues[n-1].Body+"\n\nMore.")
		},
		"a hidden revision": func(f *githubtest.Fake, n int, _ int64) {
			c := f.AddComment(n, app, "Later.")
			f.EditComment(c, "mallory", "Edited.")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, g, n, rev := setDrafted(t)
			change(f, n, rev)
			f.AddReaction(rev, "owner", "+1")
			if err := g.work(n); err != nil {
				t.Fatal(err)
			}
			if st := ivStage(t, g.d, n); st != state.SpecReview {
				t.Errorf("at %s, want spec-review", st)
			}
			for _, c := range f.State().Issues[n-1].Comments {
				if strings.Contains(c.Body, "is approved") || strings.Contains(c.Body, "from=spec-review") {
					t.Errorf("comment %q approves or moves the draft", c.Body)
				}
			}
		})
	}
}

// TestInterviewerSettingsHold: after a discussion hold at spec-review, a
// settings request goes back to the interviewer, which may leave the draft
// unchanged, back to spec-review, or redraft it as the next revision, a
// settings move from the hold.
func TestInterviewerSettingsHold(t *testing.T) {
	t.Parallel()
	redraft := setOut()
	redraft["settings"] = []map[string]any{{"key": "stages.model.planner", "value": "sonnet"}}
	for name, tt := range map[string]struct {
		out    map[string]any
		fields map[string]string
	}{
		"unchanged": {map[string]any{"outcome": "unchanged"},
			map[string]string{"from": "clarifying", "to": "spec-review", "origin": "spec-review", "rev": "", "kind": ""}},
		"redrafted": {redraft,
			map[string]string{"from": "clarifying", "to": "spec-review", "origin": "spec-review", "rev": "2", "kind": "settings"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			entry := strings.Replace(revision(1, "body"), "run=r1", "run=r1 kind=settings", 1)
			m := ivHoldHeld(t, f, "epic", "spec-review", entry)
			f.AddReaction(m, "owner", "+1")
			f.ForgetWrites()
			g := ivHoldNew(t, f, tt.out)
			if err := g.work(1); err != nil {
				t.Fatal(err)
			}
			if g.runs() != 1 {
				t.Fatalf("%d runs, want the interviewer's after the hold", g.runs())
			}
			got := newestComment(f, 1)
			ivHoldFields(t, ivHoldMove(t, got), tt.fields)
			if in := ivInput(t, g.d, 1); in.Issue.Stage != state.SpecReview || !in.Issue.Item.Settings {
				t.Errorf("at %s, a settings request %t; want a settings request at spec-review", in.Issue.Stage, in.Issue.Item.Settings)
			}
		})
	}
}

// TestInterviewerSettingsApprove: with no installation settings wired into
// step 1, /approve on a settings draft that could be approved is rejected,
// saying so, and the issue stays at spec-review; on a stale draft it gets
// the stale reason, as for a spec. A 👍 on the draft approves nothing
// either.
func TestInterviewerSettingsApprove(t *testing.T) {
	t.Parallel()
	f, g, n, rev := setDrafted(t)
	f.AddComment(n, "owner", "/approve")
	f.AddReaction(rev, "owner", "+1")
	if err := g.work(n); err != nil {
		t.Fatal(err)
	}
	if got := newestComment(f, n); !strings.Contains(got, "no installation settings to apply a settings draft to") || strings.Contains(got, "planning") {
		t.Errorf("the reply to /approve =\n%s\nwant it to say there are no installation settings to apply it to", got)
	}
	if st := ivStage(t, g.d, n); st != state.SpecReview {
		t.Errorf("at %s, want spec-review", st)
	}
	f.EditBody(n, app, f.State().Issues[n-1].Body+"\n\nMore.")
	f.AddComment(n, "owner", "/approve")
	if err := g.work(n); err != nil {
		t.Fatal(err)
	}
	if got := newestComment(f, n); !strings.Contains(got, "the issue description changed after revision 1") || strings.Contains(got, "no installation settings") {
		t.Errorf("the reply to a stale /approve =\n%s\nwant the stale reason", got)
	}
	if st := ivStage(t, g.d, n); st != state.SpecReview {
		t.Errorf("at %s, want spec-review", st)
	}
}
