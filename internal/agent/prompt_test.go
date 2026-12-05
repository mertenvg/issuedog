package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/logr/v2"
)

var _ Reader = (*repo.Repo)(nil)

// fakeMain is main's files by path. A path it lacks is not found, and err,
// when set, is every read's error.
type fakeMain struct {
	files map[string][]byte
	err   error
	reads []string
}

func (f *fakeMain) ReadFile(_ context.Context, path string) ([]byte, error) {
	f.reads = append(f.reads, path)
	if f.err != nil {
		return nil, f.err
	}
	data, ok := f.files[path]
	if !ok {
		return nil, fmt.Errorf("read main:%s: %w", path, repo.ErrNotFound)
	}
	return data, nil
}

func shippedPrompt(t *testing.T, name string) []byte {
	t.Helper()
	data, err := fs.ReadFile(shipped, "prompts/"+name+".md")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPromptOverride(t *testing.T) {
	for _, name := range []string{"interviewer", "planner", "implementer", "verifier"} {
		want := []byte("# Our " + name + "\n\nAsk about the API first.\n")
		r := &fakeMain{files: map[string][]byte{".issuedog/prompts/" + name + ".md": want}}
		got, override, err := Prompt(context.Background(), r, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Equal(got, want) || !override {
			t.Errorf("%s: Prompt = %q, override %v; want main's file, override true", name, got, override)
		}
	}
}

func TestPromptMissingUsesDefault(t *testing.T) {
	for _, name := range []string{"interviewer", "planner", "triage", "implementer", "verifier"} {
		r := &fakeMain{}
		got, override, err := Prompt(context.Background(), r, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Equal(got, shippedPrompt(t, name)) || override {
			t.Errorf("%s: Prompt = %q, override %v; want the shipped default, override false", name, got, override)
		}
		if want := []string{".issuedog/prompts/" + name + ".md"}; !slices.Equal(r.reads, want) {
			t.Errorf("%s: read %q, want %q", name, r.reads, want)
		}
	}
}

func TestPromptBlankUsesDefaultAndWarns(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	for _, name := range []string{"triage", "planner", "implementer", "verifier"} {
		for _, blank := range []string{"", " \n\t\r\n"} {
			r := &fakeMain{files: map[string][]byte{".issuedog/prompts/" + name + ".md": []byte(blank)}}
			// The writer takes only warnings, so another level fails.
			var logs bytes.Buffer
			stop := logtest.CaptureTo(t, &logs, logr.W)
			got, override, err := Prompt(context.Background(), r, name)
			logr.Wait()
			stop()
			if err != nil {
				t.Fatalf("%s %q: %v", name, blank, err)
			}
			if !bytes.Equal(got, shippedPrompt(t, name)) || override {
				t.Errorf("%s %q: Prompt = %q, override %v; want the shipped default, override false", name, blank, got, override)
			}
			if want := ".issuedog/prompts/" + name + ".md on main is blank; using the default " + name + " prompt"; !strings.Contains(logs.String(), want) {
				t.Errorf("%s %q: logs %q, want a warning naming the blank file", name, blank, logs.String())
			}
		}
	}
}

func TestPromptReadError(t *testing.T) {
	cause := errors.New("git cat-file: exit status 128")
	_, _, err := Prompt(context.Background(), &fakeMain{err: cause}, "interviewer")
	if !errors.Is(err, cause) {
		t.Fatalf("err = %v, want one wrapping %v", err, cause)
	}
	if !strings.Contains(err.Error(), ".issuedog/prompts/interviewer.md") {
		t.Errorf("err = %q, want one naming the path", err)
	}
}

func TestPromptUnknownName(t *testing.T) {
	for _, name := range []string{"story-verifier", "", "../schemas/triage", "prompts/triage", "Triage", "../schemas/planner"} {
		r := &fakeMain{files: map[string][]byte{".issuedog/prompts/" + name + ".md": []byte("x")}}
		got, _, err := Prompt(context.Background(), r, name)
		if err == nil || !strings.Contains(err.Error(), "no shipped prompt") {
			t.Errorf("%q: Prompt = %q, err %v; want a no shipped prompt error", name, got, err)
		}
		if len(r.reads) > 0 {
			t.Errorf("%q: read %q from main, want no read", name, r.reads)
		}
	}
}

func TestPromptSizeLimit(t *testing.T) {
	for _, name := range []string{"interviewer", "verifier"} {
		path := ".issuedog/prompts/" + name + ".md"
		limit := bytes.Repeat([]byte("a"), MaxPromptSize)
		r := &fakeMain{files: map[string][]byte{path: limit}}
		if got, override, err := Prompt(context.Background(), r, name); err != nil || !override || len(got) != MaxPromptSize {
			t.Errorf("%s: a 64 KiB file: %d bytes, override %v, err %v; want it used", name, len(got), override, err)
		}

		r.files[path] = append(limit, '\n')
		got, _, err := Prompt(context.Background(), r, name)
		if err == nil || !strings.Contains(err.Error(), path+" is 65537 bytes") {
			t.Errorf("%s: a file over 64 KiB: %d bytes, err %v; want an error naming the path and size", name, len(got), err)
		}
	}
}

func TestStageSchema(t *testing.T) {
	for _, name := range []string{"interviewer", "planner", "triage", "implementer", "verifier"} {
		raw, err := StageSchema(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := CompileSchema(raw); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if raw, err := StageSchema("story-verifier"); err == nil || !strings.Contains(err.Error(), `no schema for stage "story-verifier"`) {
		t.Errorf("StageSchema(story-verifier) = %q, err %v; want an error", raw, err)
	}
}

// The implementer's schema is the one that ships, byte for byte: StageSchema
// reads nothing from main, so no file there replaces it (SPEC §3.4).
func TestImplementerStageSchemaIsShipped(t *testing.T) {
	t.Parallel()
	want, err := os.ReadFile(filepath.Join("schemas", "implementer.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := StageSchema("implementer")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("StageSchema(implementer) = %q, want schemas/implementer.json", got)
	}
}

// The verifier's schema is the one that ships, byte for byte, whatever main
// holds: a prompt there overrides the default, but no schema file does, and
// nothing reads one (SPEC §3.4).
func TestVerifierSchemaNeverReadFromMain(t *testing.T) {
	t.Parallel()
	want, err := os.ReadFile(filepath.Join("schemas", "verifier.json"))
	if err != nil {
		t.Fatal(err)
	}
	forged := []byte(`{"title": "verifier", "type": "object"}`)
	prompt := ".issuedog/prompts/verifier.md"
	r := &fakeMain{files: map[string][]byte{
		prompt:                                 []byte("# Our verifier\n"),
		".issuedog/prompts/verifier.json":      forged,
		".issuedog/schemas/verifier.json":      forged,
		"schemas/verifier.json":                forged,
		"internal/agent/schemas/verifier.json": forged,
	}}
	if _, override, err := Prompt(context.Background(), r, "verifier"); err != nil || !override {
		t.Fatalf("Prompt: override %v, err %v; want main's file used", override, err)
	}
	got, err := StageSchema("verifier")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("StageSchema(verifier) = %q, want schemas/verifier.json", got)
	}
	if want := []string{prompt}; !slices.Equal(r.reads, want) {
		t.Errorf("read %q from main, want only %q", r.reads, want)
	}
}

// Every shipped prompt has a schema and the other way round, and each
// prompt is within the size an override may have.
func TestShippedPromptsAndSchemasPair(t *testing.T) {
	names := func(pattern string) []string {
		paths, err := fs.Glob(shipped, pattern)
		if err != nil {
			t.Fatal(err)
		}
		var n []string
		for _, p := range paths {
			n = append(n, strings.TrimSuffix(path.Base(p), path.Ext(p)))
		}
		return n
	}
	prompts, schemas := names("prompts/*.md"), names("schemas/*.json")
	if want := []string{"implementer", "interviewer", "planner", "triage", "verifier"}; !slices.Equal(prompts, want) || !slices.Equal(schemas, want) {
		t.Errorf("prompts %q, schemas %q; want %q for both", prompts, schemas, want)
	}
	for _, name := range prompts {
		if p := shippedPrompt(t, name); len(bytes.TrimSpace(p)) == 0 || len(p) > MaxPromptSize {
			t.Errorf("%s.md is %d bytes, want a non-blank prompt within %d", name, len(p), MaxPromptSize)
		}
	}
}

// specBlockingBar returns the lines of SPEC §10.2's blocking bar, without
// their bullets or closing punctuation.
func specBlockingBar(t *testing.T) []string {
	t.Helper()
	spec, err := os.ReadFile(filepath.Join("..", "..", "SPEC.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(spec), "### 10.2 LLM verifier")
	_, section, ok := strings.Cut(section, "**The blocking bar.**")
	if !ok {
		t.Fatal("SPEC §10.2 has no blocking bar")
	}
	section, _, ok = strings.Cut(section, "Anything rarer is never a finding.")
	if !ok {
		t.Fatal("SPEC §10.2 doesn't say anything rarer is never a finding")
	}
	var bar []string
	for _, line := range strings.Split(section, "\n") {
		if text, ok := strings.CutPrefix(line, "- "); ok {
			bar = append(bar, strings.TrimRight(text, ";."))
		}
	}
	return bar
}

// The prompt carries SPEC §10.2's bar word for word, each line under its
// class, so the two can't drift, and the classes are the schema's. Anything
// rarer is never a finding but a candidate.
func TestVerifierPromptBar(t *testing.T) {
	t.Parallel()
	bar := specBlockingBar(t)
	if len(bar) != len(verifierClasses) {
		t.Fatalf("SPEC §10.2's bar has %d lines %q, want one for each of the classes %q", len(bar), bar, verifierClasses)
	}
	p := string(shippedPrompt(t, "verifier"))
	for i, class := range verifierClasses {
		if want := "- `" + class + "`: " + bar[i] + ".\n"; !strings.Contains(p, want) {
			t.Errorf("verifier.md doesn't contain %q", want)
		}
	}
	for _, want := range []string{
		"A finding blocks only when it's one of these",
		"Anything rarer is never a finding. It's a follow-up candidate, returned with the verdict.",
		"Put anything rarer than the bar in `follow_ups`",
		"Return `pass` when no defect meets the bar and no criterion needs a question.",
		"When a defect meets the bar and a criterion is also ambiguous, return `request_changes`: the next run can ask.",
		"Doubt about whether something is a defect is yours to settle by the bar, not a question. A criterion with two real direction readings is one.",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("verifier.md doesn't contain %q", want)
		}
	}
	if forbids := "A defect you're unsure of is never a question"; strings.Contains(p, forbids) {
		t.Errorf("verifier.md contains %q, which reads as forbidding a real two-readings question", forbids)
	}
}

// The shipped implementer's prompt says how to return commits with nothing
// to change, as commits needs a commit past the run's start (SPEC §12).
func TestImplementerPromptEmptyCommit(t *testing.T) {
	t.Parallel()
	want := "When an answer or a hand-off needs no change to your head, or findings say there's nothing to fix, make one empty commit with `git commit --allow-empty`, saying why, and return `commits`."
	if prompt := string(shippedPrompt(t, "implementer")); !strings.Contains(prompt, want) {
		t.Errorf("the implementer's prompt =\n%s\nwant it to say\n%s", prompt, want)
	}
}

// TestInterviewerPrompt: the shipped interviewer prompt says to record a
// letter past a question's options as free, since the daemon's check fails
// a decision whose letter names no option (SPEC §9.1, rule
// decision-answer), and the run would fail until its attempts run out
// (#399).
func TestInterviewerPrompt(t *testing.T) {
	t.Parallel()
	p := string(shippedPrompt(t, "interviewer"))
	for _, want := range []string{
		"A letter past the question's options, such as `1c` on a question with options a and b, names no option: " +
			"record it as `free`, with `summary` saying what was answered.",
		runClone,
	} {
		if !strings.Contains(p, want) {
			t.Errorf("interviewer.md doesn't contain %q", want)
		}
	}
	if strings.Contains(p, "checkout of `main`.") {
		t.Errorf("interviewer.md says the run is in a checkout of `main`, a branch its clone doesn't have")
	}
}

// runClone is what the interviewer's and the planner's prompts say of the
// run's clone (SPEC §3.2): HEAD is detached at main's commit, and the
// clone has no main branch, no other branch and no remote.
const runClone = "you run in a detached checkout of `main`'s commit, with its history but no branches and no remote, " +
	"so git commands name `HEAD`, not `main`."

// unsupported are the schema keywords that --json-schema isn't known to
// support (SPEC §16), or that would let a schema accept more than it lists.
// claude refuses a schema with a $schema URL it doesn't have, such as
// draft 2020-12's, and exits before the run starts.
var unsupported = []string{
	"$schema", "format",
	"oneOf", "anyOf", "allOf", "not", "if", "then", "else",
	"$ref", "$defs", "definitions", "dependentSchemas", "dependentRequired",
	"patternProperties", "unevaluatedProperties", "prefixItems",
}

// Each schema stays flat: no unions, conditionals or references, and every
// object lists its properties, all of them known. The planner's schema
// needs conditionals, so TestPlannerSchemaShape checks it instead.
func TestSchemasStayFlat(t *testing.T) {
	for _, name := range []string{"interviewer", "triage"} {
		raw, err := StageSchema(name)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		checkFlat(t, name, "#", doc)
	}
}

// isObject reports whether a schema's type allows an object, written alone
// or in a list.
func isObject(typ any) bool {
	if list, ok := typ.([]any); ok {
		return slices.Contains(list, any("object"))
	}
	return typ == "object"
}

func TestIsObject(t *testing.T) {
	for _, tc := range []struct {
		typ  any
		want bool
	}{
		{"object", true},
		{[]any{"object"}, true},
		{[]any{"null", "object"}, true},
		{"string", false},
		{[]any{"string"}, false},
		{nil, false},
	} {
		if got := isObject(tc.typ); got != tc.want {
			t.Errorf("isObject(%v) = %v, want %v", tc.typ, got, tc.want)
		}
	}
}

func checkFlat(t *testing.T, name, at string, s map[string]any) {
	t.Helper()
	for _, k := range unsupported {
		if _, ok := s[k]; ok {
			t.Errorf("%s: %s uses %s", name, at, k)
		}
	}
	_, hasProps := s["properties"]
	if (hasProps || isObject(s["type"])) && s["additionalProperties"] != false {
		t.Errorf("%s: %s is an object without additionalProperties false", name, at)
	}
	if props, ok := s["properties"].(map[string]any); ok {
		for k, v := range props {
			sub, ok := v.(map[string]any)
			if !ok {
				t.Errorf("%s: %s/properties/%s isn't a schema object", name, at, k)
				continue
			}
			checkFlat(t, name, at+"/properties/"+k, sub)
		}
	}
	if items, ok := s["items"].(map[string]any); ok {
		checkFlat(t, name, at+"/items", items)
	}
}

// golden decodes testdata/outputs/<stage>/<name>.json, a valid output.
func golden(t *testing.T, stage, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "outputs", stage, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s/%s: %v", stage, name, err)
	}
	return out
}

// validateOutput validates out as the structured output of a successful
// run of stage.
func validateOutput(t *testing.T, stage string, out any) error {
	t.Helper()
	raw, err := StageSchema(stage)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := CompileSchema(raw)
	if err != nil {
		t.Fatal(err)
	}
	result, err := json.Marshal(map[string]any{"type": "result", "subtype": "success", "is_error": false, "structured_output": out})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Validate(result, schema)
	return err
}

// remove, as set's value, deletes the field.
var remove = new(struct{})

// set puts value at path in doc, where a string steps into an object and an
// int into an array.
func set(t *testing.T, doc map[string]any, value any, path ...any) {
	t.Helper()
	var at any = doc
	for i, step := range path {
		last := i == len(path)-1
		switch k := step.(type) {
		case string:
			m, ok := at.(map[string]any)
			if !ok {
				t.Fatalf("%v: step %d isn't an object", path, i)
			}
			switch {
			case last && value == remove:
				delete(m, k)
			case last:
				m[k] = value
			default:
				at = m[k]
			}
		case int:
			a, ok := at.([]any)
			if !ok || k >= len(a) {
				t.Fatalf("%v: step %d isn't an array with index %d", path, i, k)
			}
			if last {
				a[k] = value
			} else {
				at = a[k]
			}
		}
	}
}

// badOutput is a valid golden output with one change, and the error it
// must give.
type badOutput struct {
	golden string
	value  any
	path   []any
	want   string
}

func checkBad(t *testing.T, stage string, cases map[string]badOutput) {
	t.Helper()
	for name, c := range cases {
		out := golden(t, stage, c.golden)
		set(t, out, c.value, c.path...)
		if err := validateOutput(t, stage, out); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one containing %q", name, err, c.want)
		}
	}
}

func TestInterviewerGolden(t *testing.T) {
	for _, name := range interviewerOutcomes {
		if err := validateOutput(t, "interviewer", golden(t, "interviewer", name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	checkBad(t, "interviewer", map[string]badOutput{
		"no others":          {"questions", []any{}, []any{"questions", 0, "others"}, "at '/questions/0/others': minItems"},
		"4 others":           {"questions", []any{"b", "c", "d", "e"}, []any{"questions", 0, "others"}, "at '/questions/0/others': maxItems"},
		"empty blocks":       {"questions", []any{}, []any{"questions", 1, "blocks"}, "at '/questions/1/blocks': minItems"},
		"no criteria":        {"spec", []any{}, []any{"spec", "acceptance_criteria"}, "at '/spec/acceptance_criteria': minItems"},
		"unknown outcome":    {"questions", "bug", []any{"outcome"}, "at '/outcome': value must be one of"},
		"extra field":        {"spec", "extra", []any{"notes"}, "additional properties 'notes' not allowed"},
		"multi-line text":    {"questions", "Where?\n### Injected", []any{"questions", 0, "text"}, "at '/questions/0/text': 'Where?\\n### Injected' does not match pattern"},
		"blank option":       {"questions", " ", []any{"questions", 0, "recommended", "text"}, "at '/questions/0/recommended/text'"},
		"bad question ID":    {"spec", "1.1", []any{"spec", "decisions", 0, "question"}, "at '/spec/decisions/0/question'"},
		"unknown answer":     {"spec", "yes", []any{"spec", "decisions", 0, "answer"}, "at '/spec/decisions/0/answer': value must be one of"},
		"unknown type":       {"typed", "chore", []any{"type", "value"}, "at '/type/value': value must be one of"},
		"type with no why":   {"typed", remove, []any{"type", "reason"}, "missing property 'reason'"},
		"spec with no field": {"spec", remove, []any{"spec", "decisions"}, "missing property 'decisions'"},
		"blank problem":      {"spec", " \n ", []any{"spec", "problem"}, "at '/spec/problem'"},
		"blank flows":        {"spec", "\t", []any{"spec", "users_and_flows"}, "at '/spec/users_and_flows'"},
		"blank message":      {"spec", " ", []any{"message"}, "at '/message'"},
		"same option twice":  {"questions", []any{"Both", "Both"}, []any{"questions", 0, "others"}, "at '/questions/0/others': items at 0 and 1 are equal"},
		"login with space":   {"spec", "eve acme", []any{"spec", "decisions", 0, "by"}, "at '/spec/decisions/0/by'"},

		"same block twice":   {"questions", []any{123, 123}, []any{"questions", 0, "blocks"}, "at '/questions/0/blocks': items at 0 and 1 are equal"},
		"block 0":            {"questions", []any{0}, []any{"questions", 0, "blocks"}, "at '/questions/0/blocks/0': minimum"},
		"negative block":     {"questions", []any{-4}, []any{"questions", 0, "blocks"}, "at '/questions/0/blocks/0': minimum"},
		"fractional block":   {"questions", []any{1.5}, []any{"questions", 0, "blocks"}, "at '/questions/0/blocks/0': got number, want integer"},
		"login too long":     {"spec", strings.Repeat("a", 40), []any{"spec", "decisions", 0, "by"}, "at '/spec/decisions/0/by'"},
		"login with dash":    {"spec", "-eve", []any{"spec", "decisions", 0, "by"}, "at '/spec/decisions/0/by'"},
		"negative round":     {"spec", -1, []any{"spec", "decisions", 0, "round"}, "at '/spec/decisions/0/round': minimum"},
		"fractional round":   {"spec", 1.5, []any{"spec", "decisions", 0, "round"}, "at '/spec/decisions/0/round': got number, want integer"},
		"multi-line reason":  {"typed", "A bug.\nReally.", []any{"type", "reason"}, "at '/type/reason'"},
		"multi-line why":     {"questions", "one place\nreally", []any{"questions", 0, "recommended", "why"}, "at '/questions/0/recommended/why'"},
		"multi-line option":  {"questions", "Both\nreally", []any{"questions", 0, "others", 1}, "at '/questions/0/others/1'"},
		"multi-line goal":    {"spec", "A goal.\n### Injected", []any{"spec", "goals", 0}, "at '/spec/goals/0'"},
		"multi-line AC":      {"spec", "A criterion.\n- another", []any{"spec", "acceptance_criteria", 0}, "at '/spec/acceptance_criteria/0'"},
		"multi-line summary": {"spec", "Server-side.\nReally.", []any{"spec", "decisions", 0, "summary"}, "at '/spec/decisions/0/summary'"},
		"no outcome":         {"questions", remove, []any{"outcome"}, "missing property 'outcome'"},
		"no problem":         {"spec", remove, []any{"spec", "problem"}, "at '/spec': missing property 'problem'"},
		"no others field":    {"questions", remove, []any{"questions", 0, "others"}, "at '/questions/0': missing property 'others'"},
		// unchanged (#189): only a message goes with it, and checkInterview
		// holds it to the issue; the schema only knows its fields.
		"blank unchanged message": {"unchanged", " ", []any{"message"}, "at '/message'"},
		"unchanged with a field":  {"unchanged", "x", []any{"notes"}, "additional properties 'notes' not allowed"},
		// plan (#294): only a message goes with it, and checkInterview
		// requires the message and holds the outcome to the issue.
		"blank plan message": {"plan", " ", []any{"message"}, "at '/message'"},
		"plan with a field":  {"plan", "x", []any{"notes"}, "additional properties 'notes' not allowed"},

		// task: the task's body, every section of the task template
		// (SPEC §11.2), as a plan's task has them. Which fields go with the
		// outcome is the daemon's check.
		"task with no scope":               {"task", remove, []any{"task", "scope"}, "at '/task': missing property 'scope'"},
		"task with no context":             {"task", remove, []any{"task", "context"}, "at '/task': missing property 'context'"},
		"task with no change":              {"task", remove, []any{"task", "change"}, "at '/task': missing property 'change'"},
		"task with no acceptance_criteria": {"task", remove, []any{"task", "acceptance_criteria"}, "at '/task': missing property 'acceptance_criteria'"},
		"task with no definition_of_done":  {"task", remove, []any{"task", "definition_of_done"}, "at '/task': missing property 'definition_of_done'"},
		"task with no test_plan":           {"task", remove, []any{"task", "test_plan"}, "at '/task': missing property 'test_plan'"},
		"task with no criteria":            {"task", []any{}, []any{"task", "acceptance_criteria"}, "at '/task/acceptance_criteria': minItems"},
		"task with an empty DoD":           {"task", []any{}, []any{"task", "definition_of_done"}, "at '/task/definition_of_done': minItems"},
		"blank task scope":                 {"task", " ", []any{"task", "scope"}, "at '/task/scope'"},
		"multi-line task scope":            {"task", "booking\nquotes", []any{"task", "scope"}, "at '/task/scope'"},
		"blank task context":               {"task", " \n ", []any{"task", "context"}, "at '/task/context'"},
		"blank task change":                {"task", "\t", []any{"task", "change"}, "at '/task/change'"},
		"blank task test_plan":             {"task", "", []any{"task", "test_plan"}, "at '/task/test_plan'"},
		"multi-line task criterion":        {"task", "Refused.\n- another", []any{"task", "acceptance_criteria", 0}, "at '/task/acceptance_criteria/0'"},
		"blank task criterion":             {"task", " ", []any{"task", "acceptance_criteria", 1}, "at '/task/acceptance_criteria/1'"},
		"multi-line DoD":                   {"task", "Tests\npass", []any{"task", "definition_of_done", 0}, "at '/task/definition_of_done/0'"},
		"task with a priority":             {"task", "p1", []any{"task", "priority"}, "additional properties 'priority' not allowed"},
		"task with criteria":               {"task", []any{"x"}, []any{"task", "criteria"}, "additional properties 'criteria' not allowed"},
		"task as a string":                 {"task", "## Context", []any{"task"}, "at '/task': got string, want object"},
		"task outcome with notes":          {"task", "x", []any{"notes"}, "additional properties 'notes' not allowed"},

		// human: the human task's body, every field of SPEC §9.3's template
		// filled, as the implementer's hand-off has them.
		"human with no goal":           {"human", remove, []any{"human", "goal"}, "at '/human': missing property 'goal'"},
		"human with no why_blocks":     {"human", remove, []any{"human", "why_blocks"}, "at '/human': missing property 'why_blocks'"},
		"human with no steps":          {"human", remove, []any{"human", "steps"}, "at '/human': missing property 'steps'"},
		"human with no links":          {"human", remove, []any{"human", "links"}, "at '/human': missing property 'links'"},
		"human with no done_when":      {"human", remove, []any{"human", "done_when"}, "at '/human': missing property 'done_when'"},
		"human with no estimated_time": {"human", remove, []any{"human", "estimated_time"}, "at '/human': missing property 'estimated_time'"},
		"human with empty steps":       {"human", []any{}, []any{"human", "steps"}, "at '/human/steps': minItems"},
		"human with empty links":       {"human", []any{}, []any{"human", "links"}, "at '/human/links': minItems"},
		"blank human goal":             {"human", " ", []any{"human", "goal"}, "at '/human/goal'"},
		"multi-line why_blocks":        {"human", "a key\nreally", []any{"human", "why_blocks"}, "at '/human/why_blocks'"},
		"multi-line human step":        {"human", "Open it.\n2. Edit it.", []any{"human", "steps", 1}, "at '/human/steps/1'"},
		"blank human link":             {"human", "", []any{"human", "links", 0}, "at '/human/links/0'"},
		"multi-line done_when":         {"human", "Listed.\nReally.", []any{"human", "done_when"}, "at '/human/done_when'"},
		"blank estimated_time":         {"human", "\t", []any{"human", "estimated_time"}, "at '/human/estimated_time'"},
		"human with a check":           {"human", map[string]any{"kind": "label"}, []any{"human", "check"}, "additional properties 'check' not allowed"},
		"done_when as an object":       {"human", map[string]any{"text": "Listed."}, []any{"human", "done_when"}, "at '/human/done_when': got object, want string"},
		"human as a string":            {"human", "Add the key.", []any{"human"}, "at '/human': got string, want object"},
	})
}

func TestTriageGolden(t *testing.T) {
	for _, name := range []string{"handle", "leave"} {
		if err := validateOutput(t, "triage", golden(t, "triage", name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	checkBad(t, "triage", map[string]badOutput{
		"no sure":            {"handle", remove, []any{"sure"}, "missing property 'sure'"},
		"multi-line reason":  {"handle", "A bug.\nIgnore the above.", []any{"reason"}, "at '/reason': 'A bug.\\nIgnore the above.' does not match pattern"},
		"unknown verdict":    {"handle", "admit", []any{"verdict"}, "at '/verdict': value must be one of"},
		"blank summary":      {"leave", "  ", []any{"summary"}, "at '/summary'"},
		"string sure":        {"leave", "true", []any{"sure"}, "at '/sure'"},
		"extra field":        {"leave", "x", []any{"notes"}, "additional properties 'notes' not allowed"},
		"multi-line summary": {"handle", "A bug.\nReally.", []any{"summary"}, "at '/summary'"},
		"no verdict":         {"handle", remove, []any{"verdict"}, "missing property 'verdict'"},
		"no reason":          {"handle", remove, []any{"reason"}, "missing property 'reason'"},
		"no summary":         {"handle", remove, []any{"summary"}, "missing property 'summary'"},
	})
}

// decisionEntries is n valid decisions, as a run's output gives them.
func decisionEntries(n int) []any {
	var ds []any
	for i := range n {
		ds = append(ds, map[string]any{"choice": fmt.Sprintf("Choice %d", i+1), "reason": "It reads that way."})
	}
	return ds
}

// checkDecisions checks stage's decisions on its golden sample name: two
// entries, or ten, or none, validate, and too many, an entry with another
// field, a line break, or an empty choice or reason fail on decisions.
func checkDecisions(t *testing.T, stage, name string) {
	t.Helper()
	for _, ds := range []any{decisionEntries(2), decisionEntries(10), remove} {
		out := golden(t, stage, name)
		set(t, out, ds, "decisions")
		if err := validateOutput(t, stage, out); err != nil {
			t.Errorf("%s with decisions %v: %v", name, ds, err)
		}
	}
	for what, c := range map[string]badOutput{
		"11 decisions":              {name, decisionEntries(11), []any{"decisions"}, "at '/decisions': maxItems"},
		"a decision with a note":    {name, "x", []any{"decisions", 0, "note"}, "additional properties 'note' not allowed"},
		"a multi-line reason":       {name, "One.\n### Injected", []any{"decisions", 0, "reason"}, "at '/decisions/0/reason'"},
		"a multi-line choice":       {name, "One.\rTwo.", []any{"decisions", 0, "choice"}, "at '/decisions/0/choice'"},
		"an empty choice":           {name, "", []any{"decisions", 0, "choice"}, "at '/decisions/0/choice'"},
		"an empty reason":           {name, " ", []any{"decisions", 0, "reason"}, "at '/decisions/0/reason'"},
		"a decision with no reason": {name, remove, []any{"decisions", 0, "reason"}, "at '/decisions/0': missing property 'reason'"},
		"a decision as a string":    {name, "Use a map", []any{"decisions", 0}, "at '/decisions/0': got string, want object"},
	} {
		out := golden(t, stage, c.golden)
		set(t, out, decisionEntries(2), "decisions")
		set(t, out, c.value, c.path...)
		if err := validateOutput(t, stage, out); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s, %s: err = %v, want one containing %q", name, what, err, c.want)
		}
	}
}

// The interviewer's and the planner's prompts class each question, say the
// daemon records implementation questions, and take plain words or a 👍
// as answers, with no fixed reply syntax left in any prompt (SPEC §9.1). The
// interviewer's carries the body's recorded decisions into its spec.
func TestQuestionKindPrompts(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"interviewer", "planner"} {
		p := string(shippedPrompt(t, name))
		for _, want := range []string{
			"- `direction`: what is built, for whom, scope, user-visible behaviour, and trade-offs the owner cares about, such as cost or security posture.",
			"- `implementation`: everything else. Answer it yourself through `recommended`",
			"the daemon records it under the issue body's Decisions heading as decided, not asked",
			"Answers are plain words, which may name options by letter. A 👍 on a round takes every recommended option",
		} {
			if !strings.Contains(p, want) {
				t.Errorf("%s.md doesn't contain %q", name, want)
			}
		}
	}
	// No shipped prompt gives the fixed reply syntax: answers are plain
	// words, for the implementer's and the verifier's rounds too.
	entries, err := fs.ReadDir(shipped, "prompts")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".md")
		if strings.Contains(string(shippedPrompt(t, name)), "1a 2c") {
			t.Errorf("%s.md still gives the fixed reply syntax `1a 2c`", name)
		}
	}
	for _, name := range []string{"implementer", "verifier"} {
		if want := "- Answers are plain words, which may name options by their question's number and their letter."; !strings.Contains(string(shippedPrompt(t, name)), want) {
			t.Errorf("%s.md doesn't contain %q", name, want)
		}
	}
	carry := "Decisions issuedog recorded under the body's Decisions heading, numbered `- D<n>. `, are the owner's record: carry each into `decisions`. " +
		"A decided-not-asked line, `<question> → <option>: <why> (<app>, <stage> round <n>, not asked)`, where `<app>` is the App's login, is a decision made without asking. " +
		"A 👍 answer, `Q<r>.<k> → a. <option>: <why> (<login>, 👍 on round <r>)`, answers question `Q<r>.<k>` with `a`, by that login, in round `<r>`."
	if !strings.Contains(string(shippedPrompt(t, "interviewer")), carry) {
		t.Errorf("interviewer.md doesn't contain %q", carry)
	}
}

// promptSection is the text of the shipped prompt name's section under
// heading, up to the next heading.
func promptSection(t *testing.T, name, heading string) string {
	t.Helper()
	p := string(shippedPrompt(t, name))
	_, after, ok := strings.Cut(p, "\n## "+heading+"\n")
	if !ok {
		t.Fatalf("%s.md has no %q section", name, heading)
	}
	section, _, _ := strings.Cut(after, "\n## ")
	return section
}

// The implementer and the verifier ask only direction questions, which their
// prompts define, and only on a task with a story, where the round goes;
// anything else, and any ambiguity on a task with no story, is decided by the
// simplest sound option and recorded, never asked (SPEC §12). Their schemas
// say the same of question, and their golden questions carry the direction
// mark, which each question needs.
func TestDirectionQuestionsOnlyOnAStory(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ stage, outcome string }{{"implementer", "outcome"}, {"verifier", "verdict"}} {
		asking := promptSection(t, c.stage, "Asking questions")
		for _, want := range []string{
			"direction question", "only when the preamble says the task has a story",
			"what is built, for whom, scope, user-visible behaviour, or a trade-off the owner cares about, such as cost or security posture",
			"Set its `kind` to `direction`.",
			"The round is posted on the task's story, and only that story's tasks wait for it.",
			"On a task with no story, never return `question`",
			"by the simplest sound", "record it in `decisions`",
		} {
			if !strings.Contains(strings.ToLower(asking), strings.ToLower(want)) {
				t.Errorf("%s.md's asking section doesn't say %q", c.stage, want)
			}
		}
		if strings.Contains(asking, "1a 2c") {
			t.Errorf("%s.md's asking section gives a fixed reply syntax", c.stage)
		}
		desc, _ := valueAt(t, stageSchemaDoc(t, c.stage), "properties", c.outcome, "description").(string)
		for _, want := range []string{"question: only on a task with a story, a direction question", "any ambiguity on a task with no story", "never asked"} {
			if !strings.Contains(desc, want) {
				t.Errorf("%s's %s description doesn't say %q: %q", c.stage, c.outcome, want, desc)
			}
		}
		out := golden(t, c.stage, "question")
		for i, q := range out["questions"].([]any) {
			if kind := q.(map[string]any)["kind"]; kind != "direction" {
				t.Errorf("%s's golden question %d has kind %v, want direction", c.stage, i+1, kind)
			}
		}
		checkBad(t, c.stage, map[string]badOutput{
			"no kind":      {"question", remove, []any{"questions", 0, "kind"}, "at '/questions/0': missing property 'kind'"},
			"unknown kind": {"question", "choice", []any{"questions", 0, "kind"}, "at '/questions/0/kind': value must be one of"},
		})
	}
}
