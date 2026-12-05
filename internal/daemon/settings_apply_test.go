package daemon_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file tests a settings request's approval against the fakes (SPEC
// §7.4): the draft applied, recorded and closed, or sent back.

// setMain is main's config for the approval tests: the golden draft's
// model allowed, and the implementer's effort high, as the draft names it.
const setMain = "types: labels\nnotify: [owner]\nmodels: {allowed: [opus, sonnet]}\nstages: {effort: {implementer: high}}\n"

// setApproveRig lets the interviewer draft out on an untyped issue at
// clarifying, then wires the daemon as main does (rig.wireAsMain), so step
// 1 applies an approval to its installation overrides, with no digest,
// assignment or interviewer. Its first pass loads main's config. It returns
// the fake, the rig, the issue and the draft's revision comment.
func setApproveRig(t *testing.T, out map[string]any) (*githubtest.Fake, *rig, int, int64) {
	t.Helper()
	f := newFake(t)
	o := newOrigin(t)
	o.commit(config.Path, setMain)
	n, _ := ivFiled(f, "", false, "from=intake to=clarifying event=5")
	g := newRig(t, f, o, t.TempDir())
	g.interviewer()
	g.d.Config.Stages.Effort.Implementer = "high"
	g.claude(ivResult(t, out), 0)
	if err := g.work(n); err != nil {
		t.Fatal(err)
	}
	rev := specNewest(t, f, n)
	cfg, err := config.Parse([]byte(setMain))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := github.EnsureLabels(context.Background(), f.Client(t), "o", "r", daemon.LabelOptions(cfg)); err != nil {
		t.Fatal(err)
	}
	g.wireAsMain(cfg)
	g.d.Digest, g.d.Assign = false, false
	delete(g.r.Stages, state.Clarifying)
	g.pass()
	return f, g, n, rev
}

// setRecord reads the settings record in issue n's newest comment.
func setRecord(t *testing.T, f *githubtest.Fake, n int) []config.Override {
	t.Helper()
	for _, m := range github.ParseMarkers(newestComment(f, n)) {
		if set, ok := state.SettingsRecordOf(m); ok {
			return set
		}
	}
	t.Fatalf("no settings record in\n%s", newestComment(f, n))
	return nil
}

// setDecisions is the Decisions section of the golden draft as approved by
// login at at.
func setDecisions(login string, at time.Time) string {
	when := at.UTC().Format(time.RFC3339)
	return "## Decisions\n\n" +
		"- D1. Applied `stages.model.planner`=`opus`, approved by " + login + " at " + when + "\n" +
		"- D2. Applied `stages.timeouts.planner`=`30m`, approved by " + login + " at " + when + "\n" +
		"- D3. Returned `stages.effort.implementer` to main's value, approved by " + login + " at " + when + "\n\n"
}

// A 👍 or /approve on the golden draft applies it: the body gets one
// Decisions line per setting, naming the approver and the time, under a
// rewrite marker keyed by the approval; the issue closes as completed with
// a comment listing the settings and carrying the record of the whole set;
// and the set is in force at once, with no file on main changed. The reset
// key, with no override, is in neither.
func TestSettingsApprove(t *testing.T) {
	t.Parallel()
	for name, approve := range map[string]func(f *githubtest.Fake, n int, rev int64) (string, string){
		"by 👍": func(f *githubtest.Fake, _ int, rev int64) (string, string) {
			return fmt.Sprintf("cmd=r%d", f.AddReaction(rev, "owner", "+1")), "owner's 👍"
		},
		"by /approve": func(f *githubtest.Fake, n int, _ int64) (string, string) {
			return fmt.Sprintf("cmd=%d", f.AddComment(n, "owner", "/approve")), "owner's `/approve`"
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, g, n, rev := setApproveRig(t, setOut())
			key, by := approve(f, n, rev)
			g.pass()
			is := f.State().Issues[n-1]
			if !is.Closed {
				t.Fatalf("issue %d is open; want it closed", n)
			}
			got := newestComment(f, n)
			want := "Revision 1 of the settings draft is approved, by " + by + ", and applied:\n\n" +
				"- `stages.model.planner`: `opus`\n- `stages.timeouts.planner`: `30m`\n- `stages.effort.implementer`: back to main's value\n\n"
			if !strings.HasPrefix(got, want) || !strings.Contains(got, "<!-- issuedog:transition from=spec-review to=closed ") ||
				!strings.Contains(got, " reason=completed ") || !strings.Contains(got, key) || !strings.Contains(got, "kind=settings") {
				t.Errorf("the closing comment =\n%s\nwant it to start\n%s\nand close as completed on %s, a settings move", got, want, key)
			}
			set := setRecord(t, f, n)
			if len(set) != 2 || set[0].Key != "stages.model.planner" || set[0].Value != "opus" ||
				set[1].Key != "stages.timeouts.planner" || set[1].Value != "30m" {
				t.Fatalf("the record = %+v; want the planner's model and timeout", set)
			}
			for _, o := range set {
				if o.Issue != n || o.By != "owner" || o.At.IsZero() {
					t.Errorf("record entry %+v; want issue %d, approved by owner, with a time", o, n)
				}
			}
			if !strings.HasPrefix(is.Body, "<!-- issuedog:rewrite "+key+" -->\n") || is.BodyEditedBy != app ||
				!strings.Contains(is.Body, setDecisions("owner", set[0].At)) || strings.Contains(is.Body, "None yet.") {
				t.Errorf("the body =\n%s\nwant the App's rewrite on %s, with\n%s", is.Body, key, setDecisions("owner", set[0].At))
			}
			if got := g.d.Overrides(); !reflect.DeepEqual(got, set) {
				t.Errorf("Overrides() = %+v; want the record's %+v", got, set)
			}
			if g.d.Config.Stages.Model.Planner != "opus" || g.d.Config.Stages.Timeouts.Planner != 30*time.Minute {
				t.Errorf("the config's planner: %q, %v; want opus, 30m", g.d.Config.Stages.Model.Planner, g.d.Config.Stages.Timeouts.Planner)
			}
			for _, c := range is.Comments {
				if strings.Contains(c.Body, "to=planning") {
					t.Errorf("comment %q moves the settings request to planning", c.Body)
				}
			}
		})
	}
}

// A reset drops its key from the record and from the overrides in force,
// and keeps the overrides other requests set, as they were recorded.
func TestSettingsApproveReset(t *testing.T) {
	t.Parallel()
	f, g, n, rev := setApproveRig(t, setOut())
	earlier := []config.Override{
		{Key: "stages.effort.implementer", Value: "low", Issue: 90, By: "owner2", At: githubtest.Start},
		{Key: "stages.model.verifier", Value: "sonnet", Issue: 91, By: "owner2", At: githubtest.Start},
	}
	if err := g.d.SetOverrides(earlier); err != nil {
		t.Fatal(err)
	}
	f.AddReaction(rev, "owner", "+1")
	g.pass()
	set := setRecord(t, f, n)
	var keys []string
	for _, o := range set {
		keys = append(keys, o.Key)
	}
	if want := []string{"stages.model.planner", "stages.model.verifier", "stages.timeouts.planner"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("the record's keys = %v; want %v, without the reset key", keys, want)
	}
	if set[1] != earlier[1] {
		t.Errorf("the verifier's override = %+v; want it as #91 recorded it, %+v", set[1], earlier[1])
	}
	if got := g.d.Overrides(); !reflect.DeepEqual(got, set) {
		t.Errorf("Overrides() = %+v; want the record's %+v", got, set)
	}
}

// A draft that main's config doesn't take, a model not in models.allowed,
// goes back to clarifying with the reason, its text escaped, and nothing
// applied: the body, the overrides and the config stay as they were.
func TestSettingsApproveInvalid(t *testing.T) {
	t.Parallel()
	out := map[string]any{"outcome": "settings", "settings": []map[string]any{{"key": "stages.model.planner", "value": "gpt@mallory<!--x"}}}
	f, g, n, rev := setApproveRig(t, out)
	body := f.State().Issues[n-1].Body
	f.AddReaction(rev, "owner", "+1")
	g.pass()
	got := newestComment(f, n)
	if !strings.Contains(got, "but I didn't apply it, because `main`'s config with these settings applied fails: ") ||
		!strings.Contains(got, "gpt@\u200bmallory&lt;!--x") || !strings.Contains(got, "is not in models.allowed") ||
		!strings.Contains(got, "from=spec-review to=clarifying") || !strings.Contains(got, "kind=settings") {
		t.Errorf("the send-back =\n%s\nwant the escaped reason and the move to clarifying", got)
	}
	if strings.Count(got, "<!--") != 1 {
		t.Errorf("the send-back =\n%s\nwant only its marker unescaped", got)
	}
	is := f.State().Issues[n-1]
	if is.Closed || is.Body != body || !strings.Contains(strings.Join(is.Labels, " "), "stage:clarifying") {
		t.Errorf("closed %t, labels %v, body\n%s\nwant it open at clarifying, its body as it was", is.Closed, is.Labels, is.Body)
	}
	if len(g.d.Overrides()) != 0 || g.d.Config.Stages.Model.Planner != "" {
		t.Errorf("Overrides() = %+v, the planner's model %q; want none applied", g.d.Overrides(), g.d.Config.Stages.Model.Planner)
	}
}
