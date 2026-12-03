package daemon

import (
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The checks of a run's decisions (#897): at most ten, each a one-line
// choice and a one-line reason, each cause naming the entry, never its
// text, and their marker counted in the comment's length.

// checkedDecisions is the errors checkDecisions gives items, if any.
func checkedDecisions(items []decisionItem) []string {
	var got []string
	checkDecisions(items, func(rule, format string, args ...any) {
		got = append(got, (&ruleError{Rule: rule, Detail: fmt.Sprintf(format, args...)}).Error())
	})
	return got
}

// someDecisions is n decisions, each whole.
func someDecisions(n int) []decisionItem {
	var items []decisionItem
	for i := range n {
		items = append(items, decisionItem{Choice: "Choice " + strconv.Itoa(i+1), Reason: "It reads that way."})
	}
	return items
}

func TestCheckDecisions(t *testing.T) {
	t.Parallel()
	const hostile = "/work/run1 @alice"
	for _, tt := range []struct {
		name  string
		items []decisionItem
		want  []string
	}{
		{"none", nil, nil},
		{"two", someDecisions(2), nil},
		{"ten", someDecisions(10), nil},
		{"eleven", someDecisions(11), []string{"rule decisions: 11 decisions, over 10"}},
		{"an empty choice", []decisionItem{{Choice: "", Reason: hostile}}, []string{"rule one-line: the choice of decision 1 is empty, blank or more than one line"}},
		{"a blank reason", []decisionItem{{Choice: hostile, Reason: "x"}, {Choice: hostile, Reason: " "}},
			[]string{"rule one-line: the reason of decision 2 is empty, blank or more than one line"}},
		{"a multi-line reason", []decisionItem{{Choice: hostile, Reason: "One.\n### " + hostile}},
			[]string{"rule one-line: the reason of decision 1 is empty, blank or more than one line"}},
		{"a multi-line choice", []decisionItem{{Choice: "One.\rTwo.", Reason: hostile}},
			[]string{"rule one-line: the choice of decision 1 is empty, blank or more than one line"}},
	} {
		got := checkedDecisions(tt.items)
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: errors %q, want %q", tt.name, got, tt.want)
		}
		for _, e := range got {
			if strings.Contains(e, hostile) {
				t.Errorf("%s: error %q quotes the run's text", tt.name, e)
			}
		}
	}
}

// Both stages' checks refuse an output with bad decisions, whatever its
// outcome or verdict, as invalid output naming the entry.
func TestDecisionsRefuseOutput(t *testing.T) {
	t.Parallel()
	bad := []decisionItem{{Choice: "c", Reason: "One.\nTwo."}}
	want := "rule one-line: the reason of decision 1"
	for name, err := range map[string]error{
		"commits":         checkImplementer(decisionsCommits("w", bad), implementerFacts{TitleTypes: []string{"feat"}, Head: "abc"}),
		"question":        checkImplementer(implementerOutput{Outcome: implementerQuestion, Questions: []interviewQuestion{decisionsQuestion("q")}, Decisions: bad}, implementerFacts{MaxQuestions: 2}),
		"handoff":         checkImplementer(implementerOutput{Outcome: implementerHandoff, Handoff: decisionsHandoff("g"), Decisions: bad}, implementerFacts{Issue: 1}),
		"pass":            checkVerifier(verifierOutput{Verdict: verdictPass, Notes: "n", Decisions: bad}, decisionsVerifierFacts()),
		"request_changes": checkVerifier(decisionsChanges("d", bad), decisionsVerifierFacts()),
		"question verdict": checkVerifier(verifierOutput{Verdict: verdictQuestion, Notes: "n", Questions: []interviewQuestion{decisionsQuestion("q")}, Decisions: someDecisions(11)},
			decisionsVerifierFacts()),
	} {
		w := want
		if name == "question verdict" {
			w = "rule decisions: 11 decisions, over 10"
		}
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Errorf("%s: err = %v, want one naming %q", name, err, w)
		}
	}
	if err := checkImplementer(decisionsCommits("w", someDecisions(10)), implementerFacts{TitleTypes: []string{"feat"}, Head: "abc"}); err != nil {
		t.Errorf("commits with ten decisions: %v", err)
	}
	if err := checkVerifier(decisionsChanges("d", someDecisions(10)), decisionsVerifierFacts()); err != nil {
		t.Errorf("request_changes with ten decisions: %v", err)
	}
}

// Each comment's length rule counts its decisions marker: the length it
// reports with decisions is the one without, plus the marker's.
func TestDecisionsCountTowardLength(t *testing.T) {
	t.Parallel()
	items := someDecisions(2)
	long := strings.Repeat("a", maxText)
	f := implementerFacts{TitleTypes: []string{"feat"}, Head: "abc", MaxQuestions: 2, Issue: 1}
	for _, tt := range []struct {
		name  string
		check func(ds []decisionItem) error
	}{
		{"commits", func(ds []decisionItem) error { return checkImplementer(decisionsCommits(long, ds), f) }},
		{"question", func(ds []decisionItem) error {
			return checkImplementer(implementerOutput{Outcome: implementerQuestion, Questions: []interviewQuestion{decisionsQuestion(long)}, Decisions: ds}, f)
		}},
		{"handoff", func(ds []decisionItem) error {
			return checkImplementer(implementerOutput{Outcome: implementerHandoff, Handoff: decisionsHandoff(long), Decisions: ds}, f)
		}},
		{"pass", func(ds []decisionItem) error {
			return checkVerifier(verifierOutput{Verdict: verdictPass, Notes: long, Decisions: ds}, decisionsVerifierFacts())
		}},
		{"request_changes", func(ds []decisionItem) error {
			return checkVerifier(decisionsChanges(long, ds), decisionsVerifierFacts())
		}},
	} {
		without, with := commentLen(t, tt.check(nil)), commentLen(t, tt.check(items))
		if want := without + decisionsLen(items); with != want || decisionsLen(items) == 0 {
			t.Errorf("%s: the comment is %d characters with decisions, want %d: %d without, and %d of marker", tt.name, with, want, without, decisionsLen(items))
		}
	}
}

// The decisions marker withDecisions adds reads back as the items, and
// with none, it adds nothing.
func TestWithDecisions(t *testing.T) {
	t.Parallel()
	items := someDecisions(2)
	markers, err := withDecisions(nil, items)
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := readDecisionsData(decisionsComment(t, decisionsSlug+"[bot]", markers...), decisionsSlug)
	if err != nil || !ok || !reflect.DeepEqual(got, items) {
		t.Errorf("read back %+v, %v, %v, want %+v", got, ok, err, items)
	}
	if markers, err := withDecisions(nil, nil); err != nil || markers != nil {
		t.Errorf("with no decisions: %+v, %v; want no marker", markers, err)
	}
	if data, err := decisionsData(nil); err != nil || data != "" {
		t.Errorf("the data of no decisions is %q, %v; want none", data, err)
	}
}

var commentLenRE = regexp.MustCompile(`comment is ([0-9]+) characters`)

// commentLen is the length err's length rule reports.
func commentLen(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		t.Fatal("no error, want a comment over the limit")
	}
	m := commentLenRE.FindStringSubmatch(err.Error())
	if m == nil {
		t.Fatalf("err = %v, want a comment's length", err)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// decisionsCommits is a commits output whose why is why, with ds.
func decisionsCommits(why string, ds []decisionItem) implementerOutput {
	return implementerOutput{Outcome: implementerCommits, Title: &implementerTitle{Type: "feat", Sentence: "s"},
		Summary: &implementerSummary{WhatChanged: "w", Why: why}, Decisions: ds}
}

// decisionsQuestion is a whole question whose text is text.
func decisionsQuestion(text string) interviewQuestion {
	return interviewQuestion{Text: text, Blocks: []int{1}, Recommended: interviewOption{Text: "a", Why: "w"}, Others: []string{"b"}}
}

// decisionsHandoff is a whole hand-off whose goal is goal.
func decisionsHandoff(goal string) *implementerHandoffFields {
	return &implementerHandoffFields{Goal: goal, WhyBlocks: "w", Steps: []string{"s"}, Links: []string{"l"}, DoneWhen: "d", EstimatedTime: "5 min"}
}

// decisionsChanges is a request_changes whose one finding's detail is
// detail, with ds.
func decisionsChanges(detail string, ds []decisionItem) verifierOutput {
	return verifierOutput{Verdict: verdictRequestChanges, Notes: "n", Findings: []verifierFinding{{Criterion: "c", Class: "criterion", Detail: detail}}, Decisions: ds}
}

// decisionsVerifierFacts are a verifier's facts below its cap.
func decisionsVerifierFacts() verifierFacts {
	return verifierFacts{Head: "abc", Attempt: 1, Limit: 3, Issue: 1, MaxQuestions: 2, Round: 1}
}
