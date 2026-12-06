package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// setCrashedBody is the App's draft (setDraftBody) as an approval on key
// rewrote it before a crash, with before, earlier Decisions lines, ahead
// of the approval's own line for the planner's model.
func setCrashedBody(t testing.TB, key string, before ...string) string {
	t.Helper()
	line := settingsDecisionLines([]config.Change{{Key: "stages.model.planner", Value: "opus"}}, "owner", githubtest.Start)
	rest := strings.TrimPrefix(setDraftBody(t), "<!-- issuedog:rewrite run=r1 -->\n")
	decided, _ := recordedBody(rest, append(before, line...))
	return "<!-- issuedog:rewrite " + key + " -->\n" + decided
}

// A crash between the body's rewrite and the close of a settings approval
// leaves Decisions lines saying the settings were applied. When the
// approval then won't finish, step 1 takes them out, so neither the
// interviewer nor the next revision gets them: after the owner removes
// the 👍, after a /revise that sends the spec back first, and after a
// replay that main's config sends back as settings-invalid. Other lines
// stay, and with none left the section says "None yet." as the draft did.
// An approval that replays closes the issue with its line kept.
func TestSettingsWithdrawAfterCrash(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const other = "Run the planner on opus → yes: it plans better (owner, 👍 on round 1)"
	rest := strings.TrimPrefix(setDraftBody(t), "<!-- issuedog:rewrite run=r1 -->\n")
	for _, tt := range []struct {
		name string
		main string
		// crash leaves the body an approval rewrote, and returns the
		// rewrite's marker key and the body step 1 should leave.
		crash  func(t *testing.T, f *githubtest.Fake) (string, string)
		stage  string
		closes bool
	}{
		{"the 👍 removed", setMainConfig, func(t *testing.T, f *githubtest.Fake) (string, string) {
			f.EditBody(1, "issuedog[bot]", setCrashedBody(t, "cmd=r5", other))
			want, _ := recordedBody(rest, []string{other})
			return "cmd=r5", "<!-- issuedog:rewrite cmd=r5 -->\n" + want
		}, "stage:spec-review", false},
		{"sent back by /revise", setMainConfig, func(t *testing.T, f *githubtest.Fake) (string, string) {
			key := fmt.Sprintf("cmd=r%d", f.AddReaction(1001, "owner", "+1"))
			f.EditBody(1, "issuedog[bot]", setCrashedBody(t, key))
			f.AddComment(1, "owner", "/revise use sonnet")
			return key, "<!-- issuedog:rewrite " + key + " -->\n" + rest
		}, "stage:clarifying", false},
		{"settings-invalid on the replay", "types: labels\nmodels: {allowed: [sonnet]}\n", func(t *testing.T, f *githubtest.Fake) (string, string) {
			key := fmt.Sprintf("cmd=r%d", f.AddReaction(1001, "owner", "+1"))
			f.EditBody(1, "issuedog[bot]", setCrashedBody(t, key))
			return key, "<!-- issuedog:rewrite " + key + " -->\n" + rest
		}, "stage:clarifying", false},
		{"the approval replays", setMainConfig, func(t *testing.T, f *githubtest.Fake) (string, string) {
			key := fmt.Sprintf("cmd=r%d", f.AddReaction(1001, "owner", "+1"))
			body := setCrashedBody(t, key)
			f.EditBody(1, "issuedog[bot]", body)
			return key, body
		}, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := setDraftedFake(func(testing.TB, *githubtest.Fake) {})(t)
			_, want := tt.crash(t, f)
			var set []config.Override
			a := &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}
			a.settings = &settingsHook{
				overrides: func() []config.Override { return nil },
				parse:     func(o []config.Override) error { _, err := config.ParseWith([]byte(tt.main), o); return err },
				set:       func(o []config.Override) error { set = o; return nil },
			}
			st := &Step{Applier: a, Trust: ownerOnly{}, Reactions: ApproveByReaction(ownerOnly{}),
				Commands: map[string]Handler{"approve": ApproveCommand(), "revise": ReviseCommand()}}
			s, err := a.Client.Snapshot(ctx, "o", "r", 1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Run(ctx, s); err != nil {
				t.Fatal(err)
			}
			is := f.State().Issues[0]
			if is.Body != want || is.BodyEditedBy != "issuedog[bot]" {
				t.Errorf("the body, by %s =\n%s\nwant the App's\n%s", is.BodyEditedBy, is.Body, want)
			}
			if is.Closed != tt.closes || !tt.closes && !strings.Contains(strings.Join(is.Labels, " "), tt.stage) {
				t.Errorf("closed %t, labels %v; want closed %t, or %s", is.Closed, is.Labels, tt.closes, tt.stage)
			}
			if !tt.closes && set != nil {
				t.Errorf("the set put in force = %+v; want none", set)
			}
			if tt.closes {
				return
			}
			// Step 1 again leaves the body as it is, and at spec-review the
			// next revision is of the body without the approval's line.
			if s, err = a.Client.Snapshot(ctx, "o", "r", 1); err != nil {
				t.Fatal(err)
			}
			writes := len(f.Writes())
			if _, err := st.Run(ctx, s); err != nil {
				t.Fatal(err)
			}
			if w := f.Writes()[writes:]; len(w) != 0 {
				t.Errorf("a second step 1 writes %+v; want nothing", w)
			}
			if tt.stage != "stage:spec-review" {
				return
			}
			if err := st.ReviewVisit(ctx, s); err != nil {
				t.Fatal(err)
			}
			is = f.State().Issues[0]
			last := is.Comments[len(is.Comments)-1].Body
			if !strings.Contains(last, "**Revision 2**") || !strings.Contains(last, "body="+state.BodyHash(want)) {
				t.Errorf("the newest comment =\n%s\nwant revision 2 of the body without the approval's line", last)
			}
		})
	}
}

// settingsWithdrawnBody takes only the lines of the draft's changes out,
// a reset's too, and leaves a body that isn't an approval's rewrite, or
// has none of its lines, alone.
func TestSettingsWithdrawnBody(t *testing.T) {
	t.Parallel()
	draft, err := renderSettingsDraft([]interviewSetting{{Key: "stages.model.planner", Value: "opus"}, {Key: "stages.effort.implementer", Reset: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	lines := settingsDecisionLines([]config.Change{{Key: "stages.model.planner", Value: "opus"}, {Key: "stages.effort.implementer", Reset: true}}, "owner", githubtest.Start)
	mixed, _ := recordedBody(draft, []string{lines[0], "Kept (owner, round 1)", lines[1]})
	kept, _ := recordedBody(draft, []string{"Kept (owner, round 1)"})
	for _, tt := range []struct {
		name, body, want string
		ok               bool
	}{
		{"both lines", "<!-- issuedog:rewrite cmd=7 -->\n" + mixed, "<!-- issuedog:rewrite cmd=7 -->\n" + kept, true},
		{"a run's rewrite", "<!-- issuedog:rewrite run=r1 -->\n" + mixed, "", false},
		{"no rewrite", mixed, "", false},
		{"no line", "<!-- issuedog:rewrite cmd=7 -->\n" + kept, "", false},
	} {
		got, ok := settingsWithdrawnBody(tt.body)
		if got != tt.want || ok != tt.ok {
			t.Errorf("%s: settingsWithdrawnBody =\n%s\n%t; want\n%s\n%t", tt.name, got, ok, tt.want, tt.ok)
		}
	}
	if !strings.Contains(kept, "- D1. Kept (owner, round 1)") {
		t.Errorf("the kept body =\n%s\nwant its line as D1", kept)
	}
}
