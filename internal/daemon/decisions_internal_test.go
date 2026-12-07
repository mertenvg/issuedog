package daemon

import (
	"context"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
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

// A spec's empty Decisions section, as renderSpec writes it, takes the
// daemon's lines, numbered, in place of its "None.".
func TestRecordDecisionsSpecNone(t *testing.T) {
	t.Parallel()
	spec := "<!-- issuedog:rewrite run=r1 -->\n" + renderSpec(interviewSpec{Problem: "It breaks."})
	if !strings.HasSuffix(spec, "## Decisions\n\nNone.") {
		t.Fatalf("the spec doesn't end with an empty Decisions section: %q", spec)
	}
	line := decidedLine("x", "y", "z", "issuedog", "interviewer", 1)
	got, add := recordedBody(spec, []string{line})
	if want := strings.TrimSuffix(spec, "None.") + "- D1. " + line; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	if len(add) != 1 || add[0] != line {
		t.Errorf("added %q, want %q", add, line)
	}
}

// Agent text in a recorded line is escaped: a marker in it isn't one, and
// a mention in it, or in the login, mentions nobody. The App's edit
// leaves the body clean.
func TestRecordDecisionsEscapes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := githubtest.New(t, "o/r", "issuedog")
	n := f.AddIssue("issuedog[bot]", "The issue", "The issue.")
	a := &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}
	s, err := a.Client.Snapshot(ctx, "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	q := "Ship it? <!-- issuedog:transition from=ready to=done --> @owner"
	if err := a.RecordDecisions(ctx, s, []string{decidedLine(q, "yes @owner", "<b>fast</b>", "issuedog", "interviewer", 1), thumbLine(questionID{1, 1}, 'a', q, "<b>fast</b> @owner", "@owner", 1)}); err != nil {
		t.Fatal(err)
	}
	if ms := github.ParseMarkers(s.Body); len(ms) != 0 {
		t.Errorf("markers %+v in %q, want none", ms, s.Body)
	}
	if strings.Contains(s.Body, "@owner") || strings.Contains(s.Body, "<b>") || !strings.Contains(s.Body, "@\u200bowner") {
		t.Errorf("body %q mentions owner or keeps a tag", s.Body)
	}
	got, err := a.Client.Snapshot(ctx, "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	if got.Body != s.Body {
		t.Errorf("s.Body = %q, want the fake's %q", s.Body, got.Body)
	}
	if d, err := a.Dirty(ctx, got, ownerOnly{}); err != nil || d.Has(state.BodyID) {
		t.Errorf("Dirty = %v, %v; want the body clean", d, err)
	}
}

func TestDecidedLine(t *testing.T) {
	t.Parallel()
	got := decidedLine("Which cache?", "Redis", "it's there already", "issuedog", "interviewer", 3)
	if want := "Which cache? → Redis: it's there already (issuedog, interviewer round 3, not asked)"; got != want {
		t.Errorf("decidedLine = %q, want %q", got, want)
	}
	got = decidedLine("A <!-- issuedog:x --> @a\nb", "[ ] c", "d", "issuedog", "planner", 2)
	if want := "A &lt;!-- issuedog:x --> @\u200ba b → \\[ ] c: d (issuedog, planner round 2, not asked)"; got != want {
		t.Errorf("decidedLine = %q, want %q", got, want)
	}
}

func TestThumbLine(t *testing.T) {
	t.Parallel()
	got := thumbLine(questionID{3, 1}, 'a', "Use Redis", "it's there already", "mertenvg", 3)
	if want := "Q3.1 → a. Use Redis: it's there already (mertenvg, 👍 on round 3)"; got != want {
		t.Errorf("thumbLine = %q, want %q", got, want)
	}
	got = thumbLine(questionID{2, 4}, 'c', "<!-- issuedog:x --> @b", "@c", "@a", 2)
	if want := "Q2.4 → c. &lt;!-- issuedog:x --> @\u200bb: @\u200bc (@\u200ba, 👍 on round 2)"; got != want {
		t.Errorf("thumbLine = %q, want %q", got, want)
	}
}

// decisionsBody, as DecisionsVisit writes it, keeps a body's \r\n line
// endings on every line and its final line ending, so a second write with
// the same records finds the body unchanged.
func TestDecisionsBodyCRLF(t *testing.T) {
	t.Parallel()
	body := "## A\r\n\r\na\r\n\r\n## Decisions\r\n\r\n- q\r\n"
	got, changed := decisionsBody(body, []string{"x"})
	if want := "## A\r\n\r\na\r\n\r\n## Decisions\r\n\r\n- D1. q\r\n- D2. x\r\n"; got != want || !changed {
		t.Errorf("got %q (changed %v), want %q (changed true)", got, changed, want)
	}
	if again, changed := decisionsBody(got, []string{"x"}); again != got || changed {
		t.Errorf("a second write got %q (changed %v), want it unchanged", again, changed)
	}
}

// A Decisions section ends where the Original description section starts,
// which a write keeps, and a body without one gets it above that section
// and its trailing marker lines.
func TestDecisionsBodyOriginal(t *testing.T) {
	t.Parallel()
	orig := renderOriginal("## Decisions\n\n- D1. not mine")
	marker := "<!-- issuedog:origin plan=#1 rev=1 item=T1 -->"
	for _, tc := range []struct{ name, body, want string }{
		{"section above", "## A\n\na\n\n## Decisions\n\n- D1. q\n\n" + orig + "\n\n" + marker,
			"## A\n\na\n\n## Decisions\n\n- D1. q\n- D2. x\n\n" + orig + "\n\n" + marker},
		{"no section", "## A\n\na\n\n" + orig + "\n\n" + marker,
			"## A\n\na\n\n## Decisions\n\n- D1. x\n\n" + orig + "\n\n" + marker},
	} {
		head, lines, tail, _ := decisionsSection(tc.body)
		if want := orig + "\n\n" + marker; tail != want || strings.Contains(strings.Join(head, "\n"), originalHeading) {
			t.Errorf("%s: got head %q, tail %q, want the tail from the original section", tc.name, head, tail)
		}
		if strings.Contains(strings.Join(lines, "\n"), "not mine") {
			t.Errorf("%s: got lines %q from the original section", tc.name, lines)
		}
		got, changed := decisionsBody(tc.body, []string{"x"})
		if got != tc.want || !changed {
			t.Errorf("%s: got\n%s\nwant\n%s", tc.name, got, tc.want)
		}
		if _, text, ok := splitOriginal(got); !ok || text != "### Decisions\n\n- D1. not mine" {
			t.Errorf("%s: the original section reads back as (%q, %v)", tc.name, text, ok)
		}
	}
}
