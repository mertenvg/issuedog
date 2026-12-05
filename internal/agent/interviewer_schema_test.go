package agent

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
)

// interviewerOutcomes are the interviewer's outcomes, each with its golden
// sample of the same name.
var interviewerOutcomes = []string{"questions", "spec", "typed", "unchanged", "plan", "task", "human", "settings"}

// interviewerTaskFields are the task template's sections (SPEC §11.2) as
// the task outcome's body has them, and interviewerHumanFields the human
// task template's fields (SPEC §9.3), in the order the schema lists them.
var (
	interviewerTaskFields  = []string{"scope", "context", "change", "acceptance_criteria", "definition_of_done", "test_plan"}
	interviewerHumanFields = []string{"goal", "why_blocks", "steps", "links", "done_when", "estimated_time"}
)

// stageSchemaDoc is the shipped schema of stage, decoded.
func stageSchemaDoc(t *testing.T, stage string) map[string]any {
	t.Helper()
	raw, err := StageSchema(stage)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", stage, err)
	}
	return doc
}

// stringList is the list of strings at path in doc.
func stringList(t *testing.T, doc map[string]any, path ...any) []string {
	t.Helper()
	list, ok := valueAt(t, doc, path...).([]any)
	if !ok {
		t.Fatalf("%v isn't a list", path)
	}
	var got []string
	for _, v := range list {
		s, ok := v.(string)
		if !ok {
			t.Fatalf("%v has %v", path, v)
		}
		got = append(got, s)
	}
	return got
}

// withoutDescription is a copy of the schema s with no description, so
// two fields whose wording differs compare by what they accept.
func withoutDescription(t *testing.T, s any) map[string]any {
	t.Helper()
	m, ok := s.(map[string]any)
	if !ok {
		t.Fatalf("%v isn't a schema object", s)
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k != "description" {
			out[k] = v
		}
	}
	return out
}

// The schema lists the eight outcomes and each one's field, and nothing
// else, as SPEC §12 says it holds.
func TestInterviewerSchemaOutcomes(t *testing.T) {
	t.Parallel()
	doc := stageSchemaDoc(t, "interviewer")
	if got := stringList(t, doc, "properties", "outcome", "enum"); !slices.Equal(got, interviewerOutcomes) {
		t.Errorf("outcome is one of %q, want %q", got, interviewerOutcomes)
	}
	if got, want := stringList(t, doc, "required"), []string{"outcome"}; !slices.Equal(got, want) {
		t.Errorf("required is %q, want %q", got, want)
	}
	props, ok := valueAt(t, doc, "properties").(map[string]any)
	want := []string{"outcome", "type", "message", "questions", "spec", "task", "human", "settings"}
	if !ok || len(props) != len(want) {
		t.Errorf("the top level has properties %v, want exactly %q", props, want)
	}
	for _, k := range want {
		if _, ok := props[k]; !ok {
			t.Errorf("the top level has no %s", k)
		}
	}
}

// The top level has no conditional or union, as the planner's and the
// verifier's have none, since the Messages API is reported to refuse
// unions there (SPEC §16): the daemon's check pairs each outcome with its
// fields. TestSchemasStayFlat checks the levels below.
func TestInterviewerSchemaTopLevelHasNoConditional(t *testing.T) {
	t.Parallel()
	doc := stageSchemaDoc(t, "interviewer")
	for _, k := range []string{"if", "then", "else", "oneOf", "anyOf", "allOf", "not"} {
		if _, ok := doc[k]; ok {
			t.Errorf("the top level uses %s", k)
		}
	}
}

// Each new golden sample is the outcome it's named for, with that outcome's
// field and nothing else, and the task is a bug against earlier work, as
// the prompt says one is written (SPEC §4).
func TestInterviewerGoldenTaskBodies(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"task", "human"} {
		out := golden(t, "interviewer", name)
		if out["outcome"] != name {
			t.Errorf("%s: outcome %v, want %s", name, out["outcome"], name)
		}
		if _, ok := out[name].(map[string]any); !ok || len(out) != 2 {
			t.Errorf("%s: %v, want the outcome and %s alone", name, out, name)
		}
	}
	task := golden(t, "interviewer", "task")
	if context, ok := valueAt(t, task, "task", "context").(string); !ok || !strings.HasPrefix(context, "Follow-up to #98.") {
		t.Errorf("task: context %q, want it to start with Follow-up to #98", context)
	}
	if criteria := stringList(t, task, "task", "acceptance_criteria"); !slices.Contains(criteria, "The original behavior of #98 is unaffected.") {
		t.Errorf("task: criteria %q, want the original behavior of #98 is unaffected", criteria)
	}
}

// The task outcome's body has the task template's sections (SPEC §11.2),
// each required, and nothing else. Each is shaped as a plan's task has it:
// the body's sections as the planner's task body, the scope as a plan
// item's, and the criteria as a plan item's, so the daemon checks and
// renders them as it does a plan's task.
func TestInterviewerTaskIsAPlansTask(t *testing.T) {
	t.Parallel()
	doc := stageSchemaDoc(t, "interviewer")
	task := valueAt(t, doc, "properties", "task")
	if got := stringList(t, doc, "properties", "task", "required"); !slices.Equal(got, interviewerTaskFields) {
		t.Errorf("task requires %q, want %q", got, interviewerTaskFields)
	}
	props, ok := valueAt(t, task, "properties").(map[string]any)
	if !ok || len(props) != len(interviewerTaskFields) {
		t.Errorf("task has properties %v, want exactly %q", props, interviewerTaskFields)
	}
	if valueAt(t, task, "additionalProperties") != false {
		t.Errorf("task allows other properties")
	}

	planner := stageSchemaDoc(t, "planner")
	item := []any{"properties", "plan", "properties", "items", "items", "properties"}
	at := func(path ...any) any { return valueAt(t, planner, append(append([]any{}, item...), path...)...) }
	for _, k := range []string{"context", "change", "definition_of_done", "test_plan"} {
		if got, want := valueAt(t, task, "properties", k), at("task", "properties", k); !reflect.DeepEqual(got, want) {
			t.Errorf("task.%s is %v, want the planner's task.%s %v", k, got, want, k)
		}
	}
	for k, want := range map[string]any{"scope": at("scope"), "acceptance_criteria": at("criteria")} {
		if got := withoutDescription(t, valueAt(t, task, "properties", k)); !reflect.DeepEqual(got, withoutDescription(t, want)) {
			t.Errorf("task.%s is %v, want a plan item's %v", k, got, want)
		}
	}
}

// The human outcome's body has every field of SPEC §9.3's template, each
// required, in the implementer's hand-off's order, and nothing else, but
// the hand-off's kind, which the human outcome has none of yet. Each
// accepts what the hand-off's field accepts, so the daemon checks and
// renders it as it does a hand-off.
func TestInterviewerHumanIsTheHandoff(t *testing.T) {
	t.Parallel()
	doc := stageSchemaDoc(t, "interviewer")
	human := valueAt(t, doc, "properties", "human")
	handoff := valueAt(t, stageSchemaDoc(t, "implementer"), "properties", "handoff")
	if got := stringList(t, doc, "properties", "human", "required"); !slices.Equal(got, interviewerHumanFields) {
		t.Errorf("human requires %q, want %q", got, interviewerHumanFields)
	}
	if got, want := stringList(t, stageSchemaDoc(t, "implementer"), "properties", "handoff", "required"), append([]string{"kind"}, interviewerHumanFields...); !slices.Equal(got, want) {
		t.Errorf("the hand-off requires %q, want %q", got, want)
	}
	props, ok := valueAt(t, human, "properties").(map[string]any)
	if !ok || len(props) != len(interviewerHumanFields) {
		t.Errorf("human has properties %v, want exactly %q", props, interviewerHumanFields)
	}
	if valueAt(t, human, "additionalProperties") != false {
		t.Errorf("human allows other properties")
	}
	for _, k := range interviewerHumanFields {
		got := withoutDescription(t, valueAt(t, human, "properties", k))
		if want := withoutDescription(t, valueAt(t, handoff, "properties", k)); !reflect.DeepEqual(got, want) {
			t.Errorf("human.%s is %v, want the hand-off's %v", k, got, want)
		}
	}
}

// specFollowUpRule returns SPEC §4's acceptance criterion for a bug filed
// against earlier work, without its quotes or closing period.
func specFollowUpRule(t *testing.T) string {
	t.Helper()
	spec, err := os.ReadFile(filepath.Join("..", "..", "SPEC.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(spec), "\n## 4. Work item types\n")
	if !ok {
		t.Fatal("SPEC.md has no section 4")
	}
	section, _, _ = strings.Cut(section, "\n## 5. ")
	_, rule, ok := strings.Cut(section, "starts its Context with `Follow-up to #N` and includes the acceptance criterion \"")
	if !ok {
		t.Fatal("SPEC §4 has no Follow-up to #N rule")
	}
	rule, _, ok = strings.Cut(rule, ".\"")
	if !ok {
		t.Fatal("SPEC §4's acceptance criterion for a bug against earlier work doesn't end")
	}
	return rule
}

// The shipped prompt says when each new outcome fits, gives each field of
// both bodies, and keeps SPEC §4's rule for a bug against earlier work,
// its criterion word for word, so the two can't drift.
func TestInterviewerPromptTaskBody(t *testing.T) {
	t.Parallel()
	p := string(shippedPrompt(t, "interviewer"))
	for _, want := range []string{
		// When task fits: a bug or a task with nothing open that blocks it,
		// and after a hold, a task whose body the discussion changes.
		"Return `task` only when the preamble says you may, in two cases:",
		"- A bug or a task with nothing open that blocks it: once no question that blocks the work is left, write its body.",
		"- After a discussion hold, a task whose body the discussion changes: write the whole body again",
		"- It changes a task's body: on a task or a bug, return `task`, with the whole new body; on a human task, return `human`. Only when the preamble says you may.",
		// When human fits: only after a hold, on a human task.
		"Return `human` only after a discussion hold, on a human task whose body the discussion changes, and only when the preamble says you may.",
		"A task that isn't human gets `task`, never `human`.",
		// Their fields, and nothing else with them.
		"- `task`: `task` only, where the preamble allows it.",
		"- `human`: `human` only, and only after a hold, on a human task, where the preamble allows it.",
		// The task template's sections, and the daemon writes the header.
		"in the task template's sections. The daemon writes the header, with the parent, the scope and the priority, and the headings",
		"A scope that isn't on the list is a question, never a guess.",
		`It always includes "Tests added or updated for every changed behavior", "verify.commands pass" and "No new skip markers".`,
		// The human task's fields are all filled.
		"Fill every field. If you can't fill one, such as an exact value you don't know, ask a question instead.",
		`in one line that reads on after "can't proceed until"`,
		// SPEC §4's rule for a bug against earlier work.
		"starts `context` with `Follow-up to #N` and includes the acceptance criterion \"" + specFollowUpRule(t) + "\"",
		"Keep both when you rewrite its body.",
		// Typing comes first, and the run after it writes the task (SPEC
		// §9.1).
		"If you may set a type, the issue has none yet, and it is a bug or a task, return `typed` with that type and nothing else.",
		"Never return `typed` on an issue that is a bug or a task already.",
		"An untyped bug or task always returns `typed` before `task`: you run again at once, and that run writes its task, or asks a round first",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("interviewer.md doesn't contain %q", want)
		}
	}
	// A typed bug or task no longer waits: the daemon writes its task.
	if bad := "It waits for a later stage."; strings.Contains(p, bad) {
		t.Errorf("interviewer.md still says %q", bad)
	}
	doc := stageSchemaDoc(t, "interviewer")
	for name, fields := range map[string][]string{"task": interviewerTaskFields, "human": interviewerHumanFields} {
		for _, k := range fields {
			if want := "- `" + k + "`: "; !strings.Contains(p, want) {
				t.Errorf("interviewer.md doesn't say what %s.%s holds, as %q", name, k, want)
			}
		}
		if props, ok := valueAt(t, doc, "properties", name, "properties").(map[string]any); !ok || len(props) != len(fields) {
			t.Errorf("%s has properties %v, want the %q the prompt gives", name, props, fields)
		}
	}
}

// checkQuestionKind checks that stage's schema requires each question's
// kind, direction or implementation, and takes either (SPEC §9.1).
func checkQuestionKind(t *testing.T, stage string) {
	t.Helper()
	for _, kind := range []string{"direction", "implementation"} {
		out := golden(t, stage, "questions")
		set(t, out, kind, "questions", 0, "kind")
		set(t, out, kind, "questions", 1, "kind")
		if err := validateOutput(t, stage, out); err != nil {
			t.Errorf("%s: every question %s: %v", stage, kind, err)
		}
	}
	checkBad(t, stage, map[string]badOutput{
		"no kind":      {"questions", remove, []any{"questions", 0, "kind"}, "at '/questions/0': missing property 'kind'"},
		"unknown kind": {"questions", "choice", []any{"questions", 1, "kind"}, "at '/questions/1/kind': value must be one of"},
	})
}

func TestInterviewerQuestionKind(t *testing.T) {
	t.Parallel()
	checkQuestionKind(t, "interviewer")
}

// unclassed is the interviewer's question item schema, items, without its
// kind: the implementer's and the verifier's questions aren't classed, as
// only the interviewer's and the planner's rounds hold implementation
// questions (SPEC §9.1).
func unclassed(t *testing.T, items any) map[string]any {
	t.Helper()
	m, ok := items.(map[string]any)
	if !ok {
		t.Fatalf("%v isn't a schema object", items)
	}
	out := maps.Clone(m)
	props := maps.Clone(m["properties"].(map[string]any))
	delete(props, "kind")
	out["properties"] = props
	var req []any
	for _, r := range m["required"].([]any) {
		if r != "kind" {
			req = append(req, r)
		}
	}
	out["required"] = req
	return out
}

// The settings outcome's golden is its entries and a message, each entry a
// key with a value or a reset to main's value, and the schema refuses an
// empty list, an entry with both or neither, a reset of false, a key that
// isn't a dotted key and a value that isn't one line (SPEC §9.1).
func TestInterviewerSettings(t *testing.T) {
	t.Parallel()
	out := golden(t, "interviewer", "settings")
	if out["outcome"] != "settings" || len(out) != 3 {
		t.Errorf("settings: %v, want the outcome, settings and a message", out)
	}
	entries, ok := out["settings"].([]any)
	if !ok || len(entries) != 3 {
		t.Fatalf("settings: entries %v, want 3", out["settings"])
	}
	if reset := entries[2].(map[string]any); reset["reset"] != true || reset["value"] != nil {
		t.Errorf("settings: the last entry is %v, want a reset with no value", reset)
	}
	noMessage := golden(t, "interviewer", "settings")
	delete(noMessage, "message")
	if err := validateOutput(t, "interviewer", noMessage); err != nil {
		t.Errorf("settings with no message: %v", err)
	}
	checkBad(t, "interviewer", map[string]badOutput{
		"no entries":          {"settings", []any{}, []any{"settings"}, "at '/settings': minItems"},
		"value and reset":     {"settings", true, []any{"settings", 0, "reset"}, "at '/settings/0': maxProperties"},
		"neither":             {"settings", remove, []any{"settings", 2, "reset"}, "at '/settings/2': minProperties"},
		"reset false":         {"settings", false, []any{"settings", 2, "reset"}, "at '/settings/2/reset': value must be true"},
		"no key":              {"settings", remove, []any{"settings", 1, "key"}, "at '/settings/1': missing property 'key'"},
		"key not dotted":      {"settings", "stages..model", []any{"settings", 0, "key"}, "at '/settings/0/key'"},
		"key in capitals":     {"settings", "Stages.Model.Planner", []any{"settings", 0, "key"}, "at '/settings/0/key'"},
		"multi-line value":    {"settings", "opus\nsonnet", []any{"settings", 0, "value"}, "at '/settings/0/value'"},
		"blank value":         {"settings", " ", []any{"settings", 1, "value"}, "at '/settings/1/value'"},
		"another entry field": {"settings", "x", []any{"settings", 0, "why"}, "additional properties 'why' not allowed"},
	})
}

// The shipped prompt says when an issue is a settings request, where main's
// values are, which keys can never be changed, each of config's, to list
// the request faithfully even when it names one, and to ask when a key or
// a value is unclear.
func TestInterviewerPromptSettings(t *testing.T) {
	t.Parallel()
	p := string(shippedPrompt(t, "interviewer"))
	_, section, ok := strings.Cut(p, "\n## Changing the installation's settings\n")
	if !ok {
		t.Fatal("interviewer.md has no section on settings")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	for _, want := range []string{
		"A settings request asks to change how issuedog runs on this repo, such as a stage's model, effort, timeout or turn cap. It gets no spec",
		"`key` is the dotted key as it appears in the repo's config on main",
		"Main's values are in `.issuedog/config.yaml` in the checkout, and the overrides in force for this installation, over main's, are in the preamble.",
		"or `reset`, `true`, to return the key to main's value. Never both.",
		"so only a PR to main's config changes them, never a settings request",
		"List what the owner asked for, faithfully, even when it names a key that can't be changed: issuedog refuses the request",
		"When a key or a value is unclear, such as which stage the owner means or how long a timeout should be, ask a round of `direction` questions first.",
		"`message`: what the change does",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("the settings section doesn't contain %q", want)
		}
	}
	for _, k := range config.ProtectedKeys() {
		if !strings.Contains(section, "`"+k+"`") {
			t.Errorf("the settings section doesn't name the protected key %s", k)
		}
	}
	if want := "- `settings`: `settings`, and `message` at most, only on a settings request, where the preamble allows it."; !strings.Contains(p, want) {
		t.Errorf("interviewer.md's Output doesn't contain %q", want)
	}
}
