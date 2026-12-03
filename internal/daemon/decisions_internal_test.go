package daemon

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
)

const decisionsSlug = "issuedog"

// decisionsComment is a comment by login holding markers.
func decisionsComment(t *testing.T, login string, markers ...github.Marker) github.Comment {
	t.Helper()
	var lines []string
	for _, m := range markers {
		f, err := github.FormatMarker(m)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, f)
	}
	a := github.Author{Login: login}
	if strings.HasSuffix(login, "[bot]") {
		a.Type = "Bot"
	}
	return github.Comment{ID: 5, Author: a, Body: "Done.\n\n" + strings.Join(lines, "\n")}
}

// A decisions marker reads back as written, only from the App; bad data,
// another version and a second marker are errors.
func TestDecisionsDataRoundTrip(t *testing.T) {
	t.Parallel()
	items := []decisionItem{{"Use a map", "It's faster"}, {"Keep Y", ""}}
	m, err := decisionsMarker(items)
	if err != nil {
		t.Fatal(err)
	}
	app := decisionsSlug + "[bot]"
	got, ok, err := readDecisionsData(decisionsComment(t, app, m), decisionsSlug)
	if err != nil || !ok || !reflect.DeepEqual(got, items) {
		t.Errorf("read back %+v, %v, %v, want %+v", got, ok, err, items)
	}
	if got, ok, err := readDecisionsData(decisionsComment(t, "owner", m), decisionsSlug); err != nil || ok || got != nil {
		t.Errorf("the owner's marker read back %+v, %v, %v, want nothing", got, ok, err)
	}
	if _, ok, err := readDecisionsData(decisionsComment(t, app), decisionsSlug); err != nil || ok {
		t.Errorf("no marker read back %v, %v, want nothing", ok, err)
	}
	bad := github.Marker{Kind: decisionsKind, Fields: map[string]string{"v": "1", "data": "not-data"}}
	other := github.Marker{Kind: decisionsKind, Fields: map[string]string{"v": "2", "data": m.Fields["data"]}}
	plan, err := markerData(planBody{})
	if err != nil {
		t.Fatal(err)
	}
	wrong := github.Marker{Kind: decisionsKind, Fields: map[string]string{"v": "1", "data": plan}}
	for name, c := range map[string]github.Comment{
		"bad data":       decisionsComment(t, app, bad),
		"other version":  decisionsComment(t, app, other),
		"two markers":    decisionsComment(t, app, m, m),
		"another's data": decisionsComment(t, app, wrong),
	} {
		if _, _, err := readDecisionsData(c, decisionsSlug); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// renderDecision names the App and where, with a plan assumption's line
// having no reason.
func TestRenderDecision(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		d    decision
		want string
	}{
		{decision{Kind: decisionPlan, Choice: "A1", By: "issuedog", Where: "plan rev 1"}, "A1 (issuedog, plan rev 1)"},
		{decision{Kind: decisionRun, Choice: "Use [ ] a map", Reason: "It's\nfaster", By: "issuedog", Where: "verifier attempt 1"},
			`Use \[ ] a map: It's faster (issuedog, verifier attempt 1)`},
		{decision{Kind: decisionRun, Choice: "<!-- x -->", Reason: "@a", By: "issuedog"}, "&lt;!-- x -->: @\u200ba (issuedog)"},
	} {
		if got := renderDecision(tc.d); got != tc.want {
			t.Errorf("renderDecision(%+v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

// decisionsBody replaces a section in the middle, keeping the section
// after it, ignores a heading in a fence or one block demoted, and keeps
// one heading.
func TestDecisionsBody(t *testing.T) {
	t.Parallel()
	context := block("Context.\n## Decisions\n```\n## Decisions\n```")
	for _, tc := range []struct {
		name, body string
		derived    []string
		want       string
		changed    bool
	}{
		{"middle", "## A\n\na\n\n## Decisions\n\nNone.\n\n## B\n\nb", []string{"x"},
			"## A\n\na\n\n## Decisions\n\n- D1. x\n\n## B\n\nb", true},
		{"numbered already", "## Decisions\n\n- D1. q\n- D2. x\n- D3. y", []string{"x", "y", "x"},
			"## Decisions\n\n- D1. q\n- D2. x\n- D3. y", false},
		{"none derived", "## Decisions\n\n- q", nil, "## Decisions\n\n- q", false},
		{"demoted and fenced", "## Context\n\n" + context + "\n\n<!-- issuedog:origin plan=#1 rev=1 item=T1 -->", []string{"x"},
			"## Context\n\n" + context + "\n\n## Decisions\n\n- D1. x\n\n<!-- issuedog:origin plan=#1 rev=1 item=T1 -->", true},
	} {
		got, changed := decisionsBody(tc.body, tc.derived)
		if got != tc.want || changed != tc.changed {
			t.Errorf("%s: got\n%s\n(changed %v), want\n%s\n(changed %v)", tc.name, got, changed, tc.want, tc.changed)
		}
		if n := len(regexp.MustCompile(`(?m)^## Decisions$`).FindAllString(strings.ReplaceAll(got, "```\n## Decisions\n```", ""), -1)); tc.derived != nil && n != 1 {
			t.Errorf("%s: %d Decisions headings outside the fence, want 1", tc.name, n)
		}
	}
}
