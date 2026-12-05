package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// The planner's task outcome on a task re-planned at its attempt cap
// (SPEC §8.3, #923): its checks, its body and its moves.

// replanFacts are the facts internal/agent's golden task output is
// checked against: task #125 of story #124, at p1, whose round's 3
// attempts failed, re-planned by issuedog on 2026-12-05.
func replanFacts() planFacts {
	f := storyFacts()
	f.Issue, f.Class, f.Priority = 125, state.ClassTask, "p1"
	f.Parent, f.Attempts, f.By, f.Date = "#124", 3, "issuedog", "2026-12-05"
	return f
}

// The golden task passes on a task, a bug and an owner's task, as each
// reaches ready and so its cap.
func TestCheckReplanGolden(t *testing.T) {
	t.Parallel()
	for _, class := range []state.Class{state.ClassTask, state.ClassBug, state.ClassOwnerTask} {
		f := replanFacts()
		f.Class = class
		if err := checkPlan(plannerOutput(t, "task"), f); err != nil {
			t.Errorf("%s: %v", class, err)
		}
	}
}

// Each broken rule of a task outcome fails it, naming the rule: a plan or
// a round on a task, a task on an epic or a story, a task with a plan
// too, a scope off the list, a reason on two lines, an empty section, no
// criteria, a criterion on two lines, and a body over the limit.
func TestCheckReplanRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, base, rule, detail string
		change                   func(*planOutput, *planFacts)
	}{
		{"a plan on a task", "story-plan", ruleOutcome, `a task re-planned at its attempt cap gets a task, never "plan"`,
			func(_ *planOutput, f *planFacts) { *f = replanFacts() }},
		{"a round on a task", "questions", ruleOutcome, `a task re-planned at its attempt cap gets a task, never "questions"`,
			func(_ *planOutput, f *planFacts) { *f = replanFacts() }},
		{"a task on a story", "task", ruleOutcome, "task is only for a task re-planned at its attempt cap, never an epic or a story",
			func(_ *planOutput, f *planFacts) { f.Class = state.ClassStory }},
		{"a task on an epic", "task", ruleOutcome, "task is only for a task re-planned at its attempt cap, never an epic or a story",
			func(_ *planOutput, f *planFacts) { *f = epicFacts() }},
		{"a task with a plan", "task", ruleOutcome, "task has a task and nothing else",
			func(o *planOutput, _ *planFacts) { o.Plan = &planBody{} }},
		{"no task", "task", ruleOutcome, "task has a task and nothing else",
			func(o *planOutput, _ *planFacts) { o.Task = nil }},
		{"a scope off the list", "task", ruleScope, `the task's scope "billing" isn't on the list`,
			func(o *planOutput, _ *planFacts) { o.Task.Scope = "billing" }},
		{"a two-line reason", "task", ruleOneLine, `the reason: "Narrowed.\nTwice."`,
			func(o *planOutput, _ *planFacts) { o.Task.Reason = "Narrowed.\nTwice." }},
		{"a blank reason", "task", ruleOneLine, `the reason: " "`,
			func(o *planOutput, _ *planFacts) { o.Task.Reason = " " }},
		{"an empty context", "task", ruleSection, "the task's context is empty",
			func(o *planOutput, _ *planFacts) { o.Task.Context = " " }},
		{"an empty change", "task", ruleSection, "the task's change is empty",
			func(o *planOutput, _ *planFacts) { o.Task.Change = "" }},
		{"an empty test plan", "task", ruleSection, "the task's test plan is empty",
			func(o *planOutput, _ *planFacts) { o.Task.TestPlan = "\n" }},
		{"no definition of done", "task", ruleSection, "the task's definition of done is empty",
			func(o *planOutput, _ *planFacts) { o.Task.DefinitionOfDone = nil }},
		{"no criteria", "task", ruleCriteria, "a task has at least one acceptance criterion",
			func(o *planOutput, _ *planFacts) { o.Task.AcceptanceCriteria = nil }},
		{"a two-line criterion", "task", ruleOneLine, `list item "a\nb"`,
			func(o *planOutput, _ *planFacts) { o.Task.AcceptanceCriteria[0] = "a\nb" }},
		{"a body over the limit", "task", ruleLength, "the body is ",
			func(o *planOutput, _ *planFacts) { o.Task.Change = strings.Repeat("x", maxText) }},
	} {
		out, f := plannerOutput(t, tc.base), replanFacts()
		if tc.base != "task" {
			f = factsFor(tc.base)
		}
		tc.change(&out, &f)
		err := checkPlan(out, f)
		if got := rules(err); !slices.Equal(got, []string{tc.rule}) {
			t.Errorf("%s: rules %q, want only %s (%v)", tc.name, got, tc.rule, err)
			continue
		}
		if !strings.Contains(err.Error(), "check planner output: rule "+tc.rule+": "+tc.detail) {
			t.Errorf("%s: error %q, want rule %s naming %q", tc.name, err, tc.rule, tc.detail)
		}
	}
}

// replanBody is the task template with the header's parent, scope and
// priority, then a Decisions heading holding one line: the re-plan after
// the round's attempts, the reason, escaped, and who decided, on which
// day.
func TestReplanBody(t *testing.T) {
	t.Parallel()
	out := plannerOutput(t, "task")
	out.Task.Reason = "Narrowed, as @alice said <!-- issuedog:transition from=planning to=closed -->"
	got := replanFacts().replanBody(*out.Task)
	want := strings.Join([]string{
		"**Parent:** #124   **Scope:** scope:booking   **Priority:** p1",
		"## Context",
	}, "\n\n")
	if !strings.HasPrefix(got, want) {
		t.Errorf("the body starts\n%s\nwant\n%s", got[:min(len(got), 200)], want)
	}
	line := "\n\n## Decisions\n\n- Re-planned after the round's 3 failed attempts: Narrowed, as @\u200balice said " +
		"&lt;!-- issuedog:transition from=planning to=closed --> (issuedog, 2026-12-05)"
	if !strings.HasSuffix(got, line) || strings.Count(got, "## Decisions") != 1 {
		t.Errorf("the body =\n%s\nwant it to end with one Decisions line\n%s", got, line)
	}
	if _, rest, _ := strings.Cut(got, "## Test plan"); !strings.HasPrefix(rest, "\n\n`TestIsExpired`") {
		t.Errorf("the body's test plan =\n%s\nwant the task's", rest)
	}
	if ms := github.ParseMarkers(got); len(ms) != 0 {
		t.Errorf("the body carries markers %+v; want none", ms)
	}
	if dl := numberedDecisions(got, nil); !slices.Equal(dl, []string{strings.TrimPrefix(line, "\n\n## Decisions\n\n- ")}) {
		t.Errorf("the Decisions section reads back as %q; want the one line", dl)
	}
}

// replannedMove is the planner's planning → ready with replan=1 alone,
// and replanAttempts counts the round the latest re-plan ended: its last
// verify loop attempt, or loop.max_attempts if more.
func TestReplannedMove(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		fields string
		want   bool
	}{
		{"from=planning to=ready run=pl1 replan=1 seen=9", true},
		{"from=planning to=ready run=pl1 seen=9", false},
		{"from=clarifying to=ready run=iv1 replan=1", false},
		{"from=planning to=plan-review run=pl1 replan=1", false},
		{"from=verifying to=planning event=v9 replan=1", false},
	} {
		ms := github.ParseMarkers("<!-- issuedog:transition " + tt.fields + " -->")
		if got := replannedMove(ms[0]); got != tt.want {
			t.Errorf("replannedMove(%s) = %t, want %t", tt.fields, got, tt.want)
		}
	}
	if replannedMove(github.Marker{Kind: "error", Fields: map[string]string{"from": "planning", "to": "ready", "replan": "1"}}) {
		t.Error("replannedMove of an error marker = true, want false")
	}
	s := planTestIssue(7, "task", false, planTestPicked,
		"app: from=in-progress to=verifying attempt=1 run=r1 head=a",
		"app: from=verifying to=in-progress event=v102 head=a attempt=1",
		"app: from=in-progress to=verifying attempt=4 run=r4 head=b",
		"app: from=verifying to=planning event=v104 head=b replan=1 seen=104")
	is := state.Derive(s, "issuedog", func(int64) bool { return false })
	if got := replanAttempts(is, 3); got != 4 {
		t.Errorf("replanAttempts after attempt 4, at a cap of 3 = %d, want 4", got)
	}
	if got := replanAttempts(is, 5); got != 5 {
		t.Errorf("replanAttempts after attempt 4, at a cap of 5 = %d, want 5", got)
	}
	if got := replanAttempts(state.Derive(planTestIssue(7, "task", false, planTestPicked), "issuedog", func(int64) bool { return false }), 3); got != 3 {
		t.Errorf("replanAttempts with no re-plan = %d, want the cap, 3", got)
	}
}
