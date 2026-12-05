package config

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/repo"
)

// specExample returns SPEC §13's example config.
func specExample(t *testing.T) []byte {
	t.Helper()
	spec, err := os.ReadFile("../../SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	_, s, ok := strings.Cut(string(spec), "## 13. Repo configuration")
	if !ok {
		t.Fatal("SPEC.md has no section 13")
	}
	_, s, ok = strings.Cut(s, "```yaml\n")
	if !ok {
		t.Fatal("SPEC.md section 13 has no yaml block")
	}
	s, _, _ = strings.Cut(s, "```")
	return []byte(s)
}

func repoConfig(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../" + Path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseWithNoOverridesIsParse(t *testing.T) {
	for name, data := range map[string][]byte{"repo": repoConfig(t), "spec": specExample(t)} {
		want, err := Parse(data)
		if err != nil {
			t.Fatalf("%s: Parse: %v", name, err)
		}
		for _, o := range [][]Override{nil, {}} {
			got, err := ParseWith(data, o)
			if err != nil {
				t.Fatalf("%s: ParseWith(%v): %v", name, o, err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s: ParseWith(%v) =\n%+v\nwant\n%+v", name, o, got, want)
			}
		}
	}
}

// override parses SPEC's example with the overrides and returns the result
// and the example's own config.
func override(t *testing.T, o ...Override) (got, main *Config) {
	t.Helper()
	data := specExample(t)
	main, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	got, err = ParseWith(data, o)
	if err != nil {
		t.Fatalf("ParseWith(%v): %v", o, err)
	}
	return got, main
}

func TestOverrideModel(t *testing.T) {
	got, main := override(t, Override{Key: "stages.model.implementer", Value: "opus", Issue: 7, By: "owner"})
	if got.Stages.Model.Implementer != "opus" || main.Stages.Model.Implementer != "sonnet" {
		t.Fatalf("stages.model.implementer = %q, main has %q", got.Stages.Model.Implementer, main.Stages.Model.Implementer)
	}
	got.Stages.Model.Implementer = main.Stages.Model.Implementer
	if !reflect.DeepEqual(got, main) {
		t.Errorf("other keys changed:\n%+v\nwant\n%+v", got, main)
	}
}

func TestOverrideDuration(t *testing.T) {
	got, main := override(t, Override{Key: "verify.command_timeout", Value: "30m"})
	if got.Verify.CommandTimeout != 30*time.Minute {
		t.Fatalf("verify.command_timeout = %v", got.Verify.CommandTimeout)
	}
	got.Verify.CommandTimeout = main.Verify.CommandTimeout
	if !reflect.DeepEqual(got, main) {
		t.Errorf("other keys changed:\n%+v\nwant\n%+v", got, main)
	}
}

func TestOverrideListReplacesWhole(t *testing.T) {
	got, main := override(t, Override{Key: "verify.skip_markers", Value: `["x.Pend(", "@skip"]`})
	if !slices.Equal(got.Verify.SkipMarkers, []string{"x.Pend(", "@skip"}) {
		t.Fatalf("verify.skip_markers = %q", got.Verify.SkipMarkers)
	}
	got.Verify.SkipMarkers = main.Verify.SkipMarkers
	if !reflect.DeepEqual(got, main) {
		t.Errorf("other keys changed:\n%+v\nwant\n%+v", got, main)
	}
	got, _ = override(t, Override{Key: "verify.skip_markers", Value: "[]"})
	if len(got.Verify.SkipMarkers) != 0 {
		t.Errorf("verify.skip_markers = %q, want empty", got.Verify.SkipMarkers)
	}
}

// Overrides apply in order, a later one over an earlier, and may pass
// through an invalid config on the way to a valid one.
func TestOverridesApplyInOrder(t *testing.T) {
	got, _ := override(t,
		Override{Key: "stages.model.planner", Value: "fable"},
		Override{Key: "models.allowed", Value: "[opus, sonnet, fable]"},
		Override{Key: "stages.effort", Value: "{planner: low}"},
		Override{Key: "stages.effort.planner", Value: "max"},
	)
	if got.Stages.Model.Planner != "fable" || len(got.Models.Allowed) != 3 ||
		got.Stages.Effort != (PerStage[string]{Planner: "max", Implementer: "medium", Verifier: "high"}) {
		t.Errorf("stages = %+v, models = %+v", got.Stages, got.Models)
	}
}

func TestOverrideErrorsNameKey(t *testing.T) {
	for _, tc := range []struct {
		o    []Override
		want string
	}{
		{[]Override{{Key: "stages.modle.planner", Value: "opus"}}, "override stages.modle.planner: "},
		{[]Override{{Key: "plan.max_tasks", Value: "1.5"}}, `override plan.max_tasks: line 1: !!float "1.5" is not an integer`},
		{[]Override{{Key: "plan.max_tasks", Value: "'3'"}}, "override plan.max_tasks: "},
		{[]Override{{Key: "verify.command_timeout", Value: "soon"}}, "override verify.command_timeout: "},
		{[]Override{{Key: "verify.skip_markers", Value: "x.Pend("}}, "override verify.skip_markers: "},
		{[]Override{{Key: "stages.model.planner", Value: "fable"}}, `override stages.model.planner: validate: stages.model.planner: "fable" is not in models.allowed`},
		{[]Override{{Key: "stages.effort.verifier", Value: "extreme"}}, "override stages.effort.verifier: validate: stages.effort.verifier"},
		{[]Override{{Key: "loop.max_attempts", Value: "0"}}, "override loop.max_attempts: validate: loop.max_attempts: must be positive"},
		// models.allowed breaks the rule that stages.model.planner checks.
		{[]Override{{Key: "loop.max_attempts", Value: "5"}, {Key: "models.allowed", Value: "[sonnet]"}}, "override models.allowed: validate: stages.model.planner"},
		{[]Override{{Key: "Stages.model", Value: "opus"}}, `override Stages.model: key "Stages.model" is not`},
		{[]Override{{Key: "plan.max_tasks", Value: ""}}, "override plan.max_tasks: value is not one nonempty line"},
		{[]Override{{Key: "plan.max_tasks", Value: "3\n---\n4"}}, "override plan.max_tasks: value is not one nonempty line"},
		{[]Override{{Key: "plan.max_tasks", Value: "[3"}}, "override plan.max_tasks: value: "},
		{[]Override{{Key: "verify.commands", Value: "[make]"}}, "override verify.commands: protected key"},
	} {
		_, err := ParseWith(specExample(t), tc.o)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ParseWith(%v) error = %v, want one containing %q", tc.o, err, tc.want)
		}
	}
}

// A main file that fails stays an error with no override's key in it.
func TestParseWithBadMain(t *testing.T) {
	_, err := ParseWith([]byte("types: jira"), []Override{{Key: "plan.max_tasks", Value: "3"}})
	if err == nil || !strings.HasPrefix(err.Error(), "validate "+Path+": types") {
		t.Errorf("error = %v", err)
	}
}

func TestProtectedKeysRefused(t *testing.T) {
	want := []string{"types", "notify", "verify.commands", "verify.story_commands", "verify.config_paths",
		"verify.binary_allow", "verify.protected_paths", "escalate", "network", "usage_limit", "cross_repo"}
	if got := ProtectedKeys(); !slices.Equal(got, want) {
		t.Fatalf("ProtectedKeys() = %q, want %q", got, want)
	}
	ProtectedKeys()[0] = "changed"
	if ProtectedKeys()[0] != "types" {
		t.Fatal("ProtectedKeys returns its own list")
	}
	var keys []string
	for _, k := range want {
		keys = append(keys, k, k+".child")
	}
	// A key that holds a protected key could set it inside its value.
	keys = append(keys, "verify")
	for _, k := range keys {
		if !Protected(k) {
			t.Errorf("Protected(%q) = false", k)
		}
		_, err := ParseWith(specExample(t), []Override{{Key: k, Value: "x"}})
		if err == nil || !strings.Contains(err.Error(), "override "+k+": protected key") {
			t.Errorf("ParseWith with %s: error = %v, want it refused as protected", k, err)
		}
	}
	for _, k := range []string{"stages.model.planner", "verify.skip_markers", "verify.command", "verify.commands_x", "typesx", "plan", "networks"} {
		if Protected(k) {
			t.Errorf("Protected(%q) = true", k)
		}
	}
	if _, err := ParseWith(specExample(t), []Override{{Key: "verify", Value: "{commands: [rm]}"}}); err == nil {
		t.Error("an override of verify set verify.commands")
	}
}

func TestValidKey(t *testing.T) {
	for _, tc := range []struct {
		key string
		ok  bool
	}{
		{"plan", true},
		{"stages.model.planner", true},
		{"usage_limit.pattern", true},
		{"a1.b_2.c", true},
		{"", false},
		{".plan", false},
		{"plan.", false},
		{"plan..max_tasks", false},
		{"Plan.max_tasks", false},
		{"plan.max-tasks", false},
		{"plan max_tasks", false},
		{"plan.max_tasks[0]", false},
		{"plané", false},
	} {
		if err := ValidKey(tc.key); (err == nil) != tc.ok {
			t.Errorf("ValidKey(%q) = %v, want ok %v", tc.key, err, tc.ok)
		}
	}
}

func TestMerge(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cur := []Override{
		{Key: "loop.max_attempts", Value: "5", Issue: 1, By: "a", At: at},
		{Key: "stages.model.planner", Value: "opus", Issue: 2, By: "b", At: at},
	}
	for _, tc := range []struct {
		name    string
		changes []Change
		want    []Override
	}{
		{"none", nil, cur},
		{"replace", []Change{{Key: "stages.model.planner", Value: "sonnet"}},
			[]Override{cur[0], {Key: "stages.model.planner", Value: "sonnet"}}},
		{"append sorted", []Change{{Key: "plan.max_tasks", Value: "4"}, {Key: "a.b", Value: "x"}},
			[]Override{{Key: "a.b", Value: "x"}, cur[0], {Key: "plan.max_tasks", Value: "4"}, cur[1]}},
		{"reset", []Change{{Key: "loop.max_attempts", Reset: true}}, []Override{cur[1]}},
		{"reset absent", []Change{{Key: "plan.max_tasks", Reset: true}}, cur},
		{"set then reset", []Change{{Key: "plan.max_tasks", Value: "4"}, {Key: "plan.max_tasks", Reset: true}}, cur},
		{"reset then set", []Change{{Key: "loop.max_attempts", Reset: true}, {Key: "loop.max_attempts", Value: "2"}},
			[]Override{{Key: "loop.max_attempts", Value: "2"}, cur[1]}},
	} {
		before := slices.Clone(cur)
		got := Merge(cur, tc.changes)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: Merge = %+v, want %+v", tc.name, got, tc.want)
		}
		if !reflect.DeepEqual(cur, before) {
			t.Errorf("%s: Merge changed current to %+v", tc.name, cur)
		}
	}
	if got := Merge([]Override{{Key: "b"}, {Key: "a"}}, nil); got[0].Key != "a" {
		t.Errorf("Merge left %+v unsorted", got)
	}
}

func TestLoadWith(t *testing.T) {
	const file = "models: {allowed: [opus, sonnet]}\n"
	data, c, err := LoadWith(context.Background(), fakeReader{Path: file}, []Override{{Key: "stages.model.planner", Value: "opus"}})
	if err != nil || string(data) != file || c.Stages.Model.Planner != "opus" {
		t.Errorf("LoadWith = %q, %+v, %v", data, c, err)
	}
	data, c, err = LoadWith(context.Background(), fakeReader{Path: file}, []Override{{Key: "stages.model.planner", Value: "fable"}})
	if err == nil || c != nil || string(data) != file {
		t.Errorf("LoadWith with a bad override = %q, %+v, %v; want the file's bytes and an error", data, c, err)
	}
	if _, _, err := LoadWith(context.Background(), fakeReader{}, nil); !errors.Is(err, repo.ErrNotFound) {
		t.Errorf("LoadWith of missing file: err = %v, want ErrNotFound", err)
	}
}
