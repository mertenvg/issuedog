package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// setDraftBody is the App's draft of one setting, the planner's model,
// written by run r1.
func setDraftBody(t testing.TB) string {
	t.Helper()
	draft, err := renderSettingsDraft([]interviewSetting{{Key: "stages.model.planner", Value: "opus"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return "<!-- issuedog:rewrite run=r1 -->\n" + draft
}

// setDraftedFake files issue 1, the owner's, with the App's draft
// (setDraftBody) at spec-review, comment 1001 its revision 1 on a settings
// move, then runs more.
func setDraftedFake(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return func(t testing.TB) *githubtest.Fake {
		f := githubtest.New(t, "o/r", "issuedog")
		f.SetPermission("owner", "admin")
		n := f.AddIssue("owner", "Run the planner on opus", "Please.")
		body := setDraftBody(t)
		f.EditBody(n, "issuedog[bot]", body)
		f.AddLabel(n, "issuedog[bot]", "settings")
		f.AddLabel(n, "issuedog[bot]", "stage:spec-review")
		h := state.BodyHash(body)
		f.AddComment(n, "issuedog[bot]", "Revision 1.\n\n<!-- issuedog:transition from=clarifying to=spec-review kind=settings rev=1 body="+h+" run=r1 -->\n"+
			"<!-- issuedog:revision rev=1 body="+h+" -->")
		more(t, f)
		return f
	}
}

// setPass runs step 1 on issue 1 with the approval handlers and a hook
// over main, which keeps what it's set to in got.
func setPass(t *testing.T, main string, got *[]config.Override) func(*githubtest.Fake) error {
	return func(f *githubtest.Fake) error {
		ctx := context.Background()
		a := &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}
		a.settings = &settingsHook{
			overrides: func() []config.Override { return nil },
			parse:     func(set []config.Override) error { _, err := config.ParseWith([]byte(main), set); return err },
			set:       func(set []config.Override) error { *got = set; return nil },
		}
		st := &Step{Applier: a, Trust: ownerOnly{}, Commands: map[string]Handler{"approve": ApproveCommand()}, Reactions: ApproveByReaction(ownerOnly{})}
		s, err := a.Client.Snapshot(ctx, "o", "r", 1)
		if err != nil {
			return err
		}
		_, err = st.Run(ctx, s)
		return err
	}
}

const setMainConfig = "types: labels\nmodels: {allowed: [opus, sonnet]}\n"

// The approval of a settings draft is safe to replay after a crash at any
// of its writes, by 👍 and by /approve: a replay after the body's rewrite
// accepts it in place of the hash, so the issue closes with no second
// Decisions line and no second record.
func TestApproveSettingsReplay(t *testing.T) {
	t.Parallel()
	for name, approve := range map[string]func(f *githubtest.Fake){
		"by 👍":        func(f *githubtest.Fake) { f.AddReaction(1001, "owner", "+1") },
		"by /approve": func(f *githubtest.Fake) { f.AddComment(1, "owner", "/approve") },
	} {
		t.Run(name, func(t *testing.T) {
			var got []config.Override
			githubtest.Replay(t, setDraftedFake(func(_ testing.TB, f *githubtest.Fake) { approve(f) }), setPass(t, setMainConfig, &got))
			if len(got) != 1 || got[0].Key != "stages.model.planner" || got[0].Value != "opus" || got[0].By != "owner" {
				t.Errorf("the set put in force = %+v; want the planner on opus, approved by owner", got)
			}
		})
	}
}

// approve on a settings request accepts, in place of the revision's hash,
// a body that the App rewrote on this approval's key, as a crash after the
// body's edit leaves it: it closes the issue with the record, and edits
// the body no more. A body rewritten on another key, or by anyone but the
// App, approves nothing.
func TestApproveSettingsRewriteMarker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tt := range []struct {
		name   string
		key    state.Key
		editor string
		closes bool
	}{
		{"the approval's key", state.ReactionKey(5), "issuedog[bot]", true},
		{"another key", state.ReactionKey(6), "issuedog[bot]", false},
		{"the owner's edit", state.ReactionKey(5), "owner", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := setDraftedFake(func(testing.TB, *githubtest.Fake) {})(t)
			line := settingsDecisionLines([]config.Change{{Key: "stages.model.planner", Value: "opus"}}, "owner", githubtest.Start)
			rest := strings.TrimPrefix(setDraftBody(t), "<!-- issuedog:rewrite run=r1 -->\n")
			decided, _ := recordedBody(rest, line)
			f.EditBody(1, tt.editor, "<!-- issuedog:rewrite cmd=r5 -->\n"+decided)
			var got []config.Override
			a := &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}
			a.settings = &settingsHook{
				overrides: func() []config.Override { return nil },
				parse:     func(set []config.Override) error { _, err := config.ParseWith([]byte(setMainConfig), set); return err },
				set:       func(set []config.Override) error { got = set; return nil },
			}
			s, err := a.Client.Snapshot(ctx, "o", "r", 1)
			if err != nil {
				t.Fatal(err)
			}
			d, err := a.Dirty(ctx, s, ownerOnly{})
			if err != nil {
				t.Fatal(err)
			}
			writes := len(f.Writes())
			if err := a.approve(ctx, s, d, state.SpecReview, tt.key, "owner's 👍", "owner", githubtest.Start); err != nil {
				t.Fatal(err)
			}
			is := f.State().Issues[0]
			if !tt.closes {
				if w := f.Writes()[writes:]; len(w) != 0 || got != nil {
					t.Errorf("writes %+v, set %+v; want none", w, got)
				}
				return
			}
			for _, w := range f.Writes()[writes:] {
				if w.Method == "PATCH" && strings.HasSuffix(w.Path, "/issues/1") && strings.Contains(w.Body, `"body"`) {
					t.Errorf("write %+v edits the body again", w)
				}
			}
			if !is.Closed || strings.Count(is.Body, "Applied `stages.model.planner`") != 1 {
				t.Errorf("closed %t, body\n%s\nwant it closed with one Decisions line", is.Closed, is.Body)
			}
			last := is.Comments[len(is.Comments)-1].Body
			records := 0
			for _, m := range github.ParseMarkers(last) {
				if _, ok := state.SettingsRecordOf(m); ok {
					records++
				}
			}
			if records != 1 || !strings.Contains(last, "body="+state.BodyHash(setDraftBody(t))) || len(got) != 1 {
				t.Errorf("the closing comment =\n%s\nset %+v; want one record, the revision's hash, and the set in force", last, got)
			}
		})
	}
}
