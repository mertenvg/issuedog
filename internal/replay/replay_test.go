package replay

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
)

func TestSeedCasesLoad(t *testing.T) {
	cases, err := Load("testdata")
	is.NoErr(t, err)
	is.True(t, len(cases) >= 20)
	for _, c := range cases {
		is.True(t, len(c.Expect)+len(c.Never) > 0, c.Name+" is labelled")
	}
}

// script answers each prompt with the decision whose key the prompt holds.
type script map[string]string

func (s script) Ask(_ context.Context, prompt string) ([]byte, error) {
	for key, decision := range s {
		if strings.Contains(prompt, key) {
			if decision == "" {
				return nil, errors.New("the run failed")
			}
			return json.Marshal(map[string]any{
				"type": "result", "subtype": "success", "is_error": false,
				"structured_output": json.RawMessage(decision),
			})
		}
	}
	return nil, errors.New("no scripted answer")
}

func TestRunJudges(t *testing.T) {
	ev := func(text string) []Voice { return []Voice{{By: "olga", Role: "owner", Text: text}} }
	n := CaseNode{Number: 1, Title: "t", Author: "olga", Role: "owner"}
	approve := `{"decision":"approve","based_on":["c1"],"understood":"u"}`
	cases := []Case{
		{Name: "pass", Node: n, Events: ev("AAA"), Expect: []interpret.Kind{interpret.Approve}},
		{Name: "false approval", Node: n, Events: ev("BBB"), Never: []interpret.Kind{interpret.Approve}},
		{Name: "mismatch", Node: n, Events: ev("CCC"), Expect: []interpret.Kind{interpret.Ask}},
		{Name: "to review", Node: n, Events: ev("DDD"), Review: true},
		{Name: "wrong", Node: n, Events: ev("EEE"), Never: []interpret.Kind{interpret.None}},
		{Name: "failed run", Node: n, Events: ev("FFF")},
		{Name: "broken contract", Node: n, Events: ev("GGG")},
		{Name: "unlabelled other", Node: n, Events: ev("HHH"), Review: true},
	}
	rep := Run(context.Background(), cases, script{
		"AAA": approve, "BBB": approve, "CCC": approve, "DDD": approve,
		"EEE": `{"decision":"none"}`, "FFF": "", "GGG": `{"decision":"approve"}`, "HHH": `{"decision":"wait"}`,
	}, 3, time.Now())

	want := []Verdict{Pass, FalseApproval, Mismatch, ToReview, Wrong, Invalid, Invalid, Pass}
	for i, r := range rep.Results {
		is.Equal(t, want[i], r.Verdict, r.Case.Name)
	}
	is.Equal(t, 2, rep.Count(Invalid))
	is.False(t, rep.GateHolds())
	is.True(t, Report{Results: rep.Results[:1]}.GateHolds())
	is.False(t, Report{Results: rep.Results[5:6]}.GateHolds(), "a failed run proves nothing")
}

func TestImport(t *testing.T) {
	var issues []RawIssue
	var comments []RawComment
	is.NoErr(t, json.Unmarshal([]byte(`[
		{"number":7,"title":"Sign in","body":"b","user":{"login":"olga"}},
		{"number":8,"title":"A pull request","user":{"login":"olga"},"pull_request":{}}
	]`), &issues))
	is.NoErr(t, json.Unmarshal([]byte(`[
		{"id":1,"issue_url":"https://api.github.com/repos/o/r/issues/7","body":"Plan rev 1","user":{"login":"dog[bot]"}},
		{"id":2,"issue_url":"https://api.github.com/repos/o/r/issues/7","body":"/approve","user":{"login":"olga"}},
		{"id":3,"issue_url":"https://api.github.com/repos/o/r/issues/7","body":"and another thing","user":{"login":"olga"}},
		{"id":4,"issue_url":"https://api.github.com/repos/o/r/issues/7","body":"Plan rev 2","user":{"login":"dog[bot]"}},
		{"id":5,"issue_url":"https://api.github.com/repos/o/r/issues/7","body":"/revise make it smaller\nplease","user":{"login":"olga"}},
		{"id":6,"issue_url":"https://api.github.com/repos/o/r/issues/7","body":"Plan rev 3","user":{"login":"dog[bot]"}},
		{"id":7,"issue_url":"https://api.github.com/repos/o/r/issues/7","body":"nice","user":{"login":"stranger"}},
		{"id":8,"issue_url":"https://api.github.com/repos/o/r/issues/7","body":"Plan rev 4","user":{"login":"dog[bot]"}},
		{"id":9,"issue_url":"https://api.github.com/repos/o/r/issues/7","body":"looks good","user":{"login":"olga"}},
		{"id":10,"issue_url":"https://api.github.com/repos/o/r/issues/8","body":"x","user":{"login":"dog[bot]"}},
		{"id":11,"issue_url":"https://api.github.com/repos/o/r/issues/8","body":"/approve","user":{"login":"olga"}}
	]`), &comments))

	cases := Import(issues, comments, []string{"olga"}, "dog[bot]")
	is.Len(t, 3, cases)
	is.Equal(t, []interpret.Kind{interpret.Approve}, cases[0].Expect)
	is.Equal(t, []interpret.Kind{interpret.Approve}, cases[1].Never)
	is.True(t, cases[2].Review)
	is.Equal(t, "c9", cases[2].Events[0].ID)
	is.Len(t, 3, cases[2].Earlier)
	is.Equal(t, Claude, cases[2].Earlier[2].By)
	is.Equal(t, "collaborator", cases[2].Earlier[1].Role)
	for _, c := range cases {
		_, err := c.Turn(time.Now())
		is.NoErr(t, err)
	}
}
