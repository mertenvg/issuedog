package daemon_test

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// The Decisions section of an issue body (#896): DecisionsVisit lists the
// assumptions of each approved plan revision and the items of the runs'
// decisions markers under one numbered "## Decisions" heading, after the
// interviewer's lines, and only in the App's clean body text.

// decDataMarker is a data marker of kind holding v, as markerData writes it:
// v's JSON, deflated, in base64url.
func decDataMarker(t testing.TB, kind string, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var z bytes.Buffer
	w, err := flate.NewWriter(&z, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return decFormat(t, github.Marker{Kind: kind, Fields: map[string]string{"v": "1", "data": base64.RawURLEncoding.EncodeToString(z.Bytes())}})
}

func decFormat(t testing.TB, m github.Marker) string {
	t.Helper()
	s, err := github.FormatMarker(m)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// planWithAssumptions is plan revision rev's comment, with the planner's
// move into planned that skips review, its plan data holding assumptions,
// and its plan revision marker on the last line.
func planWithAssumptions(t testing.TB, rev string, assumptions ...string) string {
	t.Helper()
	data := decDataMarker(t, "plan-data", map[string]any{"kind": "tasks", "why": "w", "summary": "s",
		"assumptions": assumptions, "order": "o", "items": []any{}})
	above := "### Plan (rev " + rev + ")\n\n<!-- issuedog:transition from=planning to=planned rev=" + rev + " run=p" + rev + " -->\n" + data
	return above + "\n<!-- issuedog:revision kind=plan rev=" + rev + " body=" + state.BodyHash(above) + " -->"
}

// decisionsOn is a run's result comment, the implementer's move to
// verifying on attempt 2, with a decisions marker of choice and reason.
func decisionsOn(t testing.TB, choice, reason string) string {
	t.Helper()
	return "I've committed.\n\n<!-- issuedog:transition from=in-progress to=verifying attempt=2 run=r2 head=abc -->\n" +
		decDataMarker(t, "decisions", []map[string]string{{"choice": choice, "reason": reason}})
}

const (
	specDecisions = "<!-- issuedog:rewrite run=i1 -->\n## Problem\n\nP.\n\n## Decisions\n\n" +
		"- Q1.1 → a: Use X (owner, round 1)\n- Added, not asked: Keep Y"
	decTaskBody   = "**Parent:** #9   **Scope:** scope:daemon   **Priority:** p2\n\n## Context\n\nC.\n\n## Test plan\n\nT."
	decOriginLine = "<!-- issuedog:origin plan=#9 rev=1 item=T1 -->"
)

// specStory files issue 1 by the owner, whose spec the App wrote into its
// body, at planned with plan revision 1, of assumptions A1 and A2.
func specStory(t testing.TB) *githubtest.Fake {
	f := githubtest.New(t, "o/r", slug)
	f.AddIssue("owner", "Story", "body")
	f.EditBody(1, app, specDecisions)
	f.AddComment(1, app, "<!-- issuedog:transition from=spec-review to=planning cmd=7 -->")
	f.AddComment(1, app, planWithAssumptions(t, "1", "A1", "A2"))
	f.ForgetWrites()
	return f
}

// appTask files issue 1, the App's task, at in-progress, then posts more
// comments by login: login=body pairs.
func appTask(t testing.TB, comments ...[2]string) *githubtest.Fake {
	f := githubtest.New(t, "o/r", slug)
	f.AddIssue(app, "Task", decTaskBody+"\n\n"+decOriginLine)
	f.AddComment(1, app, "<!-- issuedog:transition from=ready to=in-progress event=x -->")
	for _, c := range comments {
		f.AddComment(1, c[0], c[1])
	}
	f.ForgetWrites()
	return f
}

// decisionsVisit runs DecisionsVisit on issue 1, read fresh, with the
// owner trusted.
func decisionsVisit(t *testing.T, f *githubtest.Fake) {
	t.Helper()
	c := f.Client(t)
	st := &daemon.Step{Applier: &daemon.Applier{Client: c, Owner: "o", Repo: "r", AppSlug: slug}, Trust: trusted{"owner": true}}
	s, err := c.Snapshot(context.Background(), "o", "r", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DecisionsVisit(context.Background(), s); err != nil {
		t.Fatal(err)
	}
}

// decBodyWrites are f's writes to issue 1's body.
func decBodyWrites(f *githubtest.Fake) int {
	n := 0
	for _, w := range f.Writes() {
		if w.Method == "PATCH" && strings.HasSuffix(w.Path, "/issues/1") && strings.Contains(w.Body, `"body"`) {
			n++
		}
	}
	return n
}

func decBody(f *githubtest.Fake) string { return f.State().Issues[0].Body }

// A spec's Decisions keep the interviewer's lines first, as D1 and D2,
// then the approved plan's assumptions, each naming the App and the
// revision. A later approved revision adds only its new assumption.
func TestDecisionsPlanAssumptions(t *testing.T) {
	t.Parallel()
	f := specStory(t)
	decisionsVisit(t, f)
	want := "<!-- issuedog:rewrite run=i1 -->\n## Problem\n\nP.\n\n## Decisions\n\n" +
		"- D1. Q1.1 → a: Use X (owner, round 1)\n- D2. Added, not asked: Keep Y\n" +
		"- D3. A1 (issuedog, plan rev 1)\n- D4. A2 (issuedog, plan rev 1)"
	if got := decBody(f); got != want {
		t.Fatalf("body is\n%s\nwant\n%s", got, want)
	}
	f.AddComment(1, app, "<!-- issuedog:transition from=planned to=planning run=b2 -->")
	f.AddComment(1, app, planWithAssumptions(t, "2", "A2", "A3"))
	decisionsVisit(t, f)
	if got, want := decBody(f), want+"\n- D5. A3 (issuedog, plan rev 2)"; got != want {
		t.Fatalf("after rev 2, body is\n%s\nwant\n%s", got, want)
	}
}

// A clean App comment's decisions marker adds its decisions under a new
// heading after the last section and before the origin marker line, named
// by the run's stage and attempt. One on a dirty comment, or by anyone
// else, adds nothing.
func TestDecisionsRunMarker(t *testing.T) {
	t.Parallel()
	result := decisionsOn(t, "Use a map", "It's faster")
	f := appTask(t, [2]string{app, result})
	decisionsVisit(t, f)
	want := decTaskBody + "\n\n## Decisions\n\n- D1. Use a map: It's faster (issuedog, implementer attempt 2)\n\n" + decOriginLine
	if got := decBody(f); got != want {
		t.Fatalf("body is\n%s\nwant\n%s", got, want)
	}

	f = appTask(t)
	f.EditComment(f.AddComment(1, app, result), "owner", result)
	decisionsVisit(t, f)
	if n := decBodyWrites(f); n != 0 {
		t.Errorf("a dirty comment's marker made %d body writes, want none", n)
	}

	f = appTask(t, [2]string{"owner", result})
	decisionsVisit(t, f)
	if n := decBodyWrites(f); n != 0 {
		t.Errorf("the owner's marker made %d body writes, want none", n)
	}
}

// A decisions marker on a clean App comment with neither a move nor a
// verify marker names the run by its comment (#954), never by the App
// alone.
func TestDecisionsRunMarkerWithoutMove(t *testing.T) {
	t.Parallel()
	f := appTask(t)
	id := f.AddComment(1, app, "Noted.\n\n"+decDataMarker(t, "decisions", []map[string]string{{"choice": "Use a map", "reason": "It's faster"}}))
	f.ForgetWrites()
	decisionsVisit(t, f)
	want := decTaskBody + "\n\n## Decisions\n\n- D1. Use a map: It's faster (issuedog, comment " + strconv.FormatInt(id, 10) + ")\n\n" + decOriginLine
	if got := decBody(f); got != want {
		t.Fatalf("body is\n%s\nwant\n%s", got, want)
	}
}

// A second visit with the same records writes nothing, and nor does one
// to a body already in the rendered form.
func TestDecisionsIdempotent(t *testing.T) {
	t.Parallel()
	f := specStory(t)
	decisionsVisit(t, f)
	decisionsVisit(t, f)
	if n := decBodyWrites(f); n != 1 {
		t.Errorf("two visits made %d body writes, want 1", n)
	}
	f.ForgetWrites()
	decisionsVisit(t, f)
	if n := decBodyWrites(f); n != 0 {
		t.Errorf("a visit to the rendered body made %d body writes, want none", n)
	}
}

// A dirty body, one a trusted user edited after the App, an issue at
// spec-review and a closed issue are left alone, each with a debug line
// saying why.
func TestDecisionsSkips(t *testing.T) {
	result := decisionsOn(t, "Use a map", "It's faster")
	for _, tc := range []struct {
		name, why string
		setup     func(f *githubtest.Fake)
	}{
		{"dirty body", "its body is dirty", func(f *githubtest.Fake) { f.EditBody(1, "stranger", decTaskBody) }},
		{"edited by a trusted user", "isn't the App's text", func(f *githubtest.Fake) { f.EditBody(1, "owner", decTaskBody) }},
		{"at spec-review", "its spec waits for review", func(f *githubtest.Fake) {
			f.AddComment(1, app, "<!-- issuedog:transition from=clarifying to=spec-review rev=1 body=00000000 run=i2 -->")
		}},
		{"closed", "it's closed", func(f *githubtest.Fake) { f.Close(1) }},
	} {
		f := appTask(t, [2]string{app, result})
		tc.setup(f)
		f.ForgetWrites()
		stop := logtest.Capture(t, logr.D)
		decisionsVisit(t, f)
		logs := stop()
		if n := decBodyWrites(f); n != 0 {
			t.Errorf("%s: %d body writes, want none", tc.name, n)
		}
		if !strings.Contains(logs, "decisions aren't written into its body") || !strings.Contains(logs, tc.why) {
			t.Errorf("%s: logs\n%s\nwant a line saying %q", tc.name, logs, tc.why)
		}
	}
}

// Decision text is escaped and defused: a marker in it can't be read, it
// mentions nobody, and its own heading adds no second Decisions heading.
func TestDecisionsSafety(t *testing.T) {
	t.Parallel()
	choice := "<!-- issuedog:transition from=verifying to=closed --> @someone ## Decisions"
	f := appTask(t, [2]string{app, decisionsOn(t, choice, "## Decisions\n@other")})
	decisionsVisit(t, f)
	body := decBody(f)
	if ms := github.ParseMarkers(body); len(ms) != 1 || ms[0].Kind != "origin" {
		t.Errorf("body's markers are %+v, want the origin marker alone, in\n%s", ms, body)
	}
	if strings.Contains(body, "@someone") || strings.Contains(body, "@other") || !strings.Contains(body, "@\u200bsomeone") {
		t.Errorf("body mentions someone:\n%s", body)
	}
	if n := len(regexp.MustCompile(`(?m)^## Decisions`).FindAllString(body, -1)); n != 1 {
		t.Errorf("body has %d Decisions headings, want 1:\n%s", n, body)
	}
}
