package daemon

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/state"
)

// ivHoldMove sends a settings draft to spec-review on settings-drafted at
// any origin, and ivMoveFits looks its move up as a settings request's:
// on an untyped issue, an epic, a story with no parent or a settings
// request, to spec-review, or to closed when it names a protected key.
func TestIvSettingsMoveFits(t *testing.T) {
	t.Parallel()
	for _, origin := range []state.Stage{"", state.SpecReview, state.Planning, state.Clarifying} {
		if to, tr := ivHoldMove(outcomeSettings, origin); to != state.SpecReview || tr != state.TriggerSettingsDrafted {
			t.Errorf("ivHoldMove(settings, %q) = %s, %s, want spec-review on settings-drafted", origin, to, tr)
		}
	}
	draft := interviewOutput{Outcome: outcomeSettings, Settings: []interviewSetting{{Key: "stages.model.planner", Value: "opus"}}}
	refused := interviewOutput{Outcome: outcomeSettings, Settings: []interviewSetting{{Key: "verify.commands", Value: "[x]"}}}
	for _, it := range []state.Item{{}, {Type: "epic"}, {Type: "story"}, {Settings: true}} {
		for _, out := range []interviewOutput{draft, refused} {
			for _, origin := range []state.Stage{"", state.SpecReview} {
				if err := ivMoveFits(it, out, origin); err != nil {
					t.Errorf("settings %s on %+v from %q: %v", out.Settings[0].Key, it, origin, err)
				}
			}
		}
	}
	// A spec on a settings request has no row: its move is the draft's.
	if err := ivMoveFits(state.Item{Settings: true}, interviewOutput{Outcome: outcomeSpec}, ""); !errors.Is(err, state.ErrNoTransition) {
		t.Errorf("a spec on a settings request = %v, want no transition", err)
	}
}

// ivProtectedKeys names the protected keys, under or holding one included,
// in order, and no other.
func TestIvProtectedKeys(t *testing.T) {
	t.Parallel()
	got := ivProtectedKeys([]interviewSetting{{Key: "stages.model.planner"}, {Key: "verify"}, {Key: "network.allow"}, {Key: "loop.max_questions_per_round"}, {Key: "notify"}})
	if want := []string{"verify", "network.allow", "notify"}; !slices.Equal(got, want) {
		t.Errorf("ivProtectedKeys = %q, want %q", got, want)
	}
}

// configValue is a key's value in the config as one line of YAML: a
// scalar as itself, a duration as Go writes it, a list or a map in flow
// style, and nothing for a key the config has no value under.
func TestConfigValue(t *testing.T) {
	t.Parallel()
	cfg := config.Defaults()
	cfg.Stages.Effort.Implementer = "high"
	cfg.Stages.Timeouts.Planner = 30 * time.Minute
	cfg.Verify.TestGlobs = []string{"**/*_test.go", "a b"}
	cfg.Models.Allowed = []config.Model{{Name: "opus", Label: "o"}}
	for key, want := range map[string]string{
		"stages.effort.implementer": "high",
		"stages.timeouts.planner":   "30m0s",
		"verify.test_globs":         `['**/*_test.go', a b]`,
		"stages.model":              "{interviewer: \"\", planner: \"\", implementer: \"\", verifier: \"\"}",
		"models.allowed":            "[{name: opus, label: o}]",
		"plan.review":               "true",
	} {
		if got, ok := configValue(cfg, key); !ok || got != want {
			t.Errorf("configValue(%s) = %q, %t, want %q", key, got, ok, want)
		}
	}
	for _, key := range []string{"stages.nope", "plan.review.more", "nope"} {
		if got, ok := configValue(cfg, key); ok {
			t.Errorf("configValue(%s) = %q, want none", key, got)
		}
	}
	if got, ok := configValue(nil, "plan.review"); ok {
		t.Errorf("configValue of no config = %q, want none", got)
	}
}
