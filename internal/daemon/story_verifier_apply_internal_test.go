package daemon

import (
	"encoding/json"
	"errors"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/issuedog/internal/verify"
)

// The story verifier's apply (SPEC §10.3): its check, the daemon's own
// findings on failed story commands, its comment and its data, each from
// its inputs alone.

// storyTestFinding is a whole finding of the story verifier's, scoped
// scope.
func storyTestFinding(scope string) storyFinding {
	return storyFinding{Title: "Expired quotes book", Criterion: "An expired quote can't be booked", Class: "criterion", Scope: scope, Detail: "`Book` skips the check."}
}

// storyTestCandidate is a whole candidate, scoped scope.
func storyTestCandidate(scope string) verifierFollowUp {
	return verifierFollowUp{Title: "A race at expiry", Scope: scope, Scenario: "A booking at the expiry.", Likelihood: "Rare.", Impact: "One booking."}
}

// storyFailed is a story command that failed with exit status 2, printing
// output.
func storyFailed(command, output string) verify.CommandResult {
	return verify.CommandResult{Command: command, Exit: 2, Output: output}
}

// ruleNames are the rules err's *ruleErrors name, in order.
func ruleNames(err error) []string {
	var rules []string
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) {
		return nil
	}
	for _, e := range joined.Unwrap() {
		var r *ruleError
		if errors.As(e, &r) {
			rules = append(rules, r.Rule)
		}
	}
	return rules
}

func TestCheckStoryVerifier(t *testing.T) {
	t.Parallel()
	tip := strings.Repeat("a", 40)
	scopes := []string{"booking"}
	types := []string{"feat", "fix", "chore"}
	// Notes that don't compress, so their marker is nearly as long as
	// they are: 60% of the limit fits once, but not twice.
	rnd := rand.New(rand.NewPCG(1, 2))
	letters := make([]byte, maxText*6/10)
	for i := range letters {
		letters[i] = byte('a' + rnd.IntN(26))
	}
	long := string(letters)
	for name, c := range map[string]struct {
		out     storyVerifierOutput
		scopes  []string
		results []verify.CommandResult
		rules   []string
	}{
		"a pass":                           {out: storyVerifierOutput{Verdict: "pass", TitleType: "feat", Notes: "n", FollowUps: []verifierFollowUp{storyTestCandidate("booking")}}, scopes: scopes},
		"findings":                         {out: storyVerifierOutput{Verdict: "findings", Notes: "n", Findings: []storyFinding{storyTestFinding("booking")}}, scopes: scopes},
		"a pass with findings":             {out: storyVerifierOutput{Verdict: "pass", TitleType: "feat", Notes: "n", Findings: []storyFinding{storyTestFinding("booking")}}, scopes: scopes, rules: []string{ruleOutcome}},
		"findings with none":               {out: storyVerifierOutput{Verdict: "findings", Notes: "n"}, scopes: scopes, rules: []string{ruleOutcome}},
		"another verdict":                  {out: storyVerifierOutput{Verdict: "question", Notes: "n"}, scopes: scopes, rules: []string{ruleOutcome}},
		"a finding's scope off the list":   {out: storyVerifierOutput{Verdict: "findings", Notes: "n", Findings: []storyFinding{storyTestFinding("api")}}, scopes: scopes, rules: []string{ruleScope}},
		"a candidate's scope off the list": {out: storyVerifierOutput{Verdict: "pass", TitleType: "feat", Notes: "n", FollowUps: []verifierFollowUp{storyTestCandidate("api")}}, scopes: scopes, rules: []string{ruleScope}},
		"none, with no scopes":             {out: storyVerifierOutput{Verdict: "findings", Notes: "n", Findings: []storyFinding{storyTestFinding("none")}}},
		"booking, with no scopes":          {out: storyVerifierOutput{Verdict: "findings", Notes: "n", Findings: []storyFinding{storyTestFinding("booking")}}, rules: []string{ruleScope}},
		"a title on two lines": {out: storyVerifierOutput{Verdict: "findings", Notes: "n",
			Findings: []storyFinding{{Title: "a\nb", Criterion: "c", Class: "criterion", Scope: "booking", Detail: "d"}}}, scopes: scopes, rules: []string{ruleOneLine}},
		"findings' candidates are dropped": {out: storyVerifierOutput{Verdict: "findings", Notes: "n", Findings: []storyFinding{storyTestFinding("booking")},
			FollowUps: []verifierFollowUp{storyTestCandidate("api")}}, scopes: scopes},
		"a failed command drops a pass's candidates": {out: storyVerifierOutput{Verdict: "pass", TitleType: "feat", Notes: "n", FollowUps: []verifierFollowUp{storyTestCandidate("api")}},
			scopes: scopes, results: []verify.CommandResult{storyFailed("e2e", "broke")}},
		"a pass with no title type":                        {out: storyVerifierOutput{Verdict: "pass", Notes: "n"}, scopes: scopes, rules: []string{ruleTitleType}},
		"a title type off the list":                        {out: storyVerifierOutput{Verdict: "pass", TitleType: "Feat", Notes: "n"}, scopes: scopes, rules: []string{ruleTitleType}},
		"findings with a title type":                       {out: storyVerifierOutput{Verdict: "findings", TitleType: "fix", Notes: "n", Findings: []storyFinding{storyTestFinding("booking")}}, scopes: scopes, rules: []string{ruleOutcome}},
		"notes too long":                                   {out: storyVerifierOutput{Verdict: "pass", TitleType: "feat", Notes: long + long}, scopes: scopes, rules: []string{ruleLength}},
		"notes long enough to fit once, but counted twice": {out: storyVerifierOutput{Verdict: "pass", TitleType: "feat", Notes: long}, scopes: scopes, rules: []string{ruleLength}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := checkStoryVerifier(c.out, storyPass{Tip: tip, Branch: "issuedog/1-quotes", Results: c.results}, c.scopes, types)
			if got := ruleNames(err); !slices.Equal(got, c.rules) || (err == nil) != (len(c.rules) == 0) {
				t.Errorf("checkStoryVerifier = %v, rules %q; want %q", err, got, c.rules)
			}
		})
	}
}

func TestStoryCommandFindings(t *testing.T) {
	t.Parallel()
	if fs := storyCommandFindings([]verify.CommandResult{{Command: "go test ./e2e/...", Output: "ok"}}); len(fs) != 0 {
		t.Errorf("findings on a passing command: %+v; want none", fs)
	}
	command := "go test \\\n  ./e2e/... " + strings.Repeat("x", commandChars)
	output := strings.Repeat("o", findingChars) + "THE-END"
	fs := storyCommandFindings([]verify.CommandResult{
		{Command: "true"},
		storyFailed(command, output),
		{Command: "sleep 99", Exit: -1, TimedOut: true, Timeout: time.Minute},
	})
	if len(fs) != 2 {
		t.Fatalf("findings = %+v; want two, for the failed commands", fs)
	}
	first := fs[0]
	if !oneLine(first.Title) || !strings.HasPrefix(first.Title, "Story command fails: go test \\ ./e2e/... xxx") || !strings.HasSuffix(first.Title, "…") {
		t.Errorf("the title = %q; want the command's start on one line, cut", first.Title)
	}
	if first.Criterion != "verify.story_commands pass on the story branch" || first.Class != "regression" || first.Scope != "" {
		t.Errorf("the finding = %+v; want the story commands' criterion, regression and no scope", first)
	}
	if !strings.HasPrefix(first.Detail, "It failed: exit status 2. Its output ends:\n\n```") || !strings.Contains(first.Detail, "…") ||
		!strings.Contains(first.Detail, "THE-END") || strings.Contains(first.Detail, strings.Repeat("o", findingChars)) {
		t.Errorf("the detail = %q; want why, and the end of the output, cut and fenced", first.Detail)
	}
	if fs[1].Detail != "It failed: timed out after 1m0s. It printed nothing." || fs[1].Title != "Story command fails: sleep 99" {
		t.Errorf("the timeout's finding = %+v", fs[1])
	}
	out := storyVerdict(storyVerifierOutput{Verdict: "findings", Notes: "n", Findings: []storyFinding{storyTestFinding("booking")}},
		[]verify.CommandResult{storyFailed("e2e", "")})
	if out.Verdict != "findings" || len(out.Findings) != 2 || out.Findings[0].Class != "regression" || out.Findings[1].Title != "Expired quotes book" {
		t.Errorf("storyVerdict = %+v; want the command's finding first", out)
	}
	if out := storyVerdict(storyVerifierOutput{Verdict: "pass", Notes: "n", TitleType: "feat"}, nil); out.Verdict != "pass" || out.TitleType != "feat" {
		t.Errorf("storyVerdict with no failed command = %+v; want the pass", out)
	}
	if out := storyVerdict(storyVerifierOutput{Verdict: "pass", Notes: "n", TitleType: "feat"}, []verify.CommandResult{storyFailed("e2e", "")}); out.Verdict != "findings" || out.TitleType != "" {
		t.Errorf("storyVerdict with a failed command = %+v; want findings with no title type", out)
	}
}

func TestRenderStoryVerdict(t *testing.T) {
	t.Parallel()
	tip := strings.Repeat("b", 40)
	pass := renderStoryVerdict(tip, "issuedog/1-quotes", storyVerifierOutput{Verdict: "pass", Notes: "All good. <!-- issuedog:story-verify run=x -->",
		FollowUps: []verifierFollowUp{storyTestCandidate("booking")}})
	for _, want := range []string{
		"Story verification passed at `" + tip + "`, the tip of the story branch `issuedog/1-quotes`.",
		"All good.", "**Follow-up candidates, not filed yet:**", "**F1. A race at expiry** · scope:booking", "- Scenario: A booking at the expiry.",
	} {
		if !strings.Contains(pass, want) {
			t.Errorf("the pass lacks %q:\n%s", want, pass)
		}
	}
	if len(github.ParseMarkers(pass)) != 0 {
		t.Errorf("the pass's notes left a marker:\n%s", pass)
	}
	if got := renderStoryVerdict(tip, "", storyVerifierOutput{Verdict: "pass", Notes: "n"}); !strings.HasPrefix(got, "Story verification passed at `"+tip+"`, `main`'s commit, as the story has no branch.\n\nn") {
		t.Errorf("a pass with no branch = %q", got)
	}
	out := storyVerdict(storyVerifierOutput{Verdict: "findings", Notes: "Two wrong.", Findings: []storyFinding{storyTestFinding("booking")},
		FollowUps: []verifierFollowUp{storyTestCandidate("booking")}}, []verify.CommandResult{storyFailed("e2e", "E2E-BROKE")})
	findings := renderStoryVerdict(tip, "issuedog/1-quotes", out)
	for _, want := range []string{
		"Story verification found 2 defects at `" + tip + "`, the tip of the story branch `issuedog/1-quotes`.\n\nTwo wrong.",
		"### Finding 1: Story command fails: e2e\n\n- Criterion: verify.story_commands pass on the story branch\n- Class: regression\n- Scope: none\n\nIt failed: exit status 2.",
		"E2E-BROKE",
		"### Finding 2: Expired quotes book\n\n- Criterion: An expired quote can't be booked\n- Class: criterion\n- Scope: booking\n\n`Book` skips the check.",
	} {
		if !strings.Contains(findings, want) {
			t.Errorf("the findings lack %q:\n%s", want, findings)
		}
	}
	if strings.Contains(findings, "A race at expiry") {
		t.Errorf("the findings list a candidate:\n%s", findings)
	}
}

func TestReadStoryVerifyData(t *testing.T) {
	t.Parallel()
	out := storyVerdict(storyVerifierOutput{Verdict: "findings", Notes: "n", Findings: []storyFinding{storyTestFinding("booking")}},
		[]verify.CommandResult{storyFailed("e2e", "```\nbroke\n```")})
	text := renderStoryVerdict(strings.Repeat("c", 40), "", out)
	ms, err := storyVerdictMarkers(out)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := markerLines(ms)
	if err != nil {
		t.Fatal(err)
	}
	body := text + "\n\n" + lines
	bot := github.Author{Login: "issuedog[bot]", Type: "Bot"}
	got, ok, err := readStoryVerifyData(github.Comment{ID: 7, Author: bot, Body: body}, "issuedog")
	if err != nil || !ok || !slices.Equal(got, out.Findings) {
		t.Errorf("readStoryVerifyData = %+v, %v, %v; want %+v", got, ok, err, out.Findings)
	}
	if _, ok, err := readStoryVerifyData(github.Comment{ID: 7, Author: github.Author{Login: "mallory", Type: "User"}, Body: body}, "issuedog"); ok || err != nil {
		t.Errorf("someone else's marker reads as %v, %v; want none", ok, err)
	}
	if _, ok, err := readStoryVerifyData(github.Comment{ID: 7, Author: bot, Body: text}, "issuedog"); ok || err != nil {
		t.Errorf("no marker reads as %v, %v; want none", ok, err)
	}
	marker := func(t *testing.T, version string, v any) string {
		t.Helper()
		data, err := markerData(v)
		if err != nil {
			t.Fatal(err)
		}
		m, err := github.FormatMarker(github.Marker{Kind: storyVerifyDataKind, Fields: map[string]string{"v": version, "data": data}})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	whole := map[string]any{"title": "t", "criterion": "c", "class": "criterion", "scope": "", "detail": "d"}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for key, val := range whole {
			m[key] = val
		}
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	if got, ok, err := readStoryVerifyData(github.Comment{ID: 7, Author: bot, Body: marker(t, "1", []any{whole})}, "issuedog"); err != nil || !ok || len(got) != 1 || got[0].Scope != "" {
		t.Errorf("a finding with no scope reads as %+v, %v, %v; want it", got, ok, err)
	}
	for name, body := range map[string]string{
		"two markers":         marker(t, "1", []any{whole}) + "\n" + marker(t, "1", []any{whole}),
		"another version":     marker(t, "2", []any{whole}),
		"null":                marker(t, "1", nil),
		"a null finding":      marker(t, "1", []any{nil}),
		"another key":         marker(t, "1", []any{with("severity", "high")}),
		"no detail":           marker(t, "1", []any{with("detail", nil)}),
		"a blank detail":      marker(t, "1", []any{with("detail", " \n")}),
		"a title on 2 lines":  marker(t, "1", []any{with("title", "a\nb")}),
		"a scope on 2 lines":  marker(t, "1", []any{with("scope", "a\nb")}),
		"a class that's null": marker(t, "1", []any{map[string]any{"title": "t", "criterion": "c", "class": nil, "scope": "", "detail": "d"}}),
		"not a list":          marker(t, "1", whole),
	} {
		if got, ok, err := readStoryVerifyData(github.Comment{ID: 7, Author: bot, Body: body}, "issuedog"); err == nil {
			t.Errorf("%s reads as %+v, %v; want an error", name, got, ok)
		}
	}
	// The data holds the JSON field names the schema has.
	raw, err := json.Marshal(storyTestFinding("booking"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"title":"Expired quotes book","criterion":"An expired quote can't be booked","class":"criterion","scope":"booking","detail":"`+"`Book` skips the check."+`"}` {
		t.Errorf("a finding marshals as %s", raw)
	}
}

func TestStoryVerdictEnding(t *testing.T) {
	t.Parallel()
	pass, findings := storyVerifierOutput{Verdict: "pass"}, storyVerifierOutput{Verdict: "findings"}
	if got := storyVerdictEnding(pass, true); got != storyClosedText {
		t.Errorf("a pass that closes ends %q; want the close's", got)
	}
	if got := storyVerdictEnding(pass, false); got != storyWaitsText {
		t.Errorf("a pass that waits ends %q; want the wait's", got)
	}
	if got := storyVerdictEnding(findings, true); got != "" {
		t.Errorf("findings end %q; want nothing", got)
	}
	if len(storyClosedText) < len(storyWaitsText) {
		t.Errorf("the close's ending is shorter than the wait's, so checkStoryVerifier counts the wrong one")
	}
}

func TestStoryVerifyMarker(t *testing.T) {
	t.Parallel()
	p := storyPass{Tip: strings.Repeat("d", 40), Children: "2,3"}
	run := map[string]string{"model": "fable", "effort": "medium", "ran": "2026-12-04T10:00:00Z", "run": "theirs", "tip": "theirs"}
	m := storyVerifyMarker(storyVerifierOutput{Verdict: "findings"}, "r1", p, run)
	want := map[string]string{"verdict": "findings", "run": "r1", "tip": p.Tip, "children": "2,3", "model": "fable", "effort": "medium", "ran": "2026-12-04T10:00:00Z"}
	if m.Kind != storyVerifyKind || !maps.Equal(m.Fields, want) {
		t.Errorf("storyVerifyMarker = %+v; want story-verify with %v", m, want)
	}
	if run["run"] != "theirs" {
		t.Errorf("storyVerifyMarker changed the run's fields: %v", run)
	}
	line, err := github.FormatMarker(m)
	if err != nil {
		t.Fatal(err)
	}
	is := state.Issue{Markers: github.ParseMarkers(line)}
	if !storyVerified(is, p.Tip, "2,3") || storyVerified(is, p.Tip, "2,3,4") {
		t.Errorf("the marker %s doesn't name just its tip and list", line)
	}
	if got := storyVerifyMarker(storyVerifierOutput{Verdict: "pass"}, "r2", p, nil); len(got.Fields) != 4 || got.Fields["verdict"] != "pass" {
		t.Errorf("a marker with no run fields = %+v", got)
	}
	if storyTitleTypeLatest(is) != "" {
		t.Errorf("findings' marker %s names a title type", line)
	}
}

// A pass's story-verify marker keeps the title type the verifier named,
// so it reads back from the story's latest clean marker, a type with a
// space or "%" whole; findings, or a pass after them, keep their own.
func TestStoryVerifyMarkerTitleType(t *testing.T) {
	t.Parallel()
	p := storyPass{Tip: strings.Repeat("e", 40), Children: "2,3"}
	format := func(out storyVerifierOutput, runID string) github.Marker {
		t.Helper()
		line, err := github.FormatMarker(storyVerifyMarker(out, runID, p, map[string]string{"title_type": "theirs"}))
		if err != nil {
			t.Fatal(err)
		}
		ms := github.ParseMarkers(line)
		if len(ms) != 1 {
			t.Fatalf("%s reads back as %d markers", line, len(ms))
		}
		return ms[0]
	}
	for _, typ := range []string{"feat", "fix", "big feat", "50%"} {
		m := format(storyVerifierOutput{Verdict: "pass", TitleType: typ}, "r1")
		if got := storyTitleTypeLatest(state.Issue{Markers: []github.Marker{m}}); got != typ {
			t.Errorf("a pass with title type %q reads back %q from %+v", typ, got, m)
		}
	}
	pass := format(storyVerifierOutput{Verdict: "pass", TitleType: "feat"}, "r1")
	findings := format(storyVerifierOutput{Verdict: "findings", TitleType: "feat"}, "r2")
	if _, ok := findings.Fields["title_type"]; ok {
		t.Errorf("findings' marker keeps a title type: %+v", findings)
	}
	if got := storyTitleTypeLatest(state.Issue{Markers: []github.Marker{pass, findings}}); got != "" {
		t.Errorf("findings after a pass read back title type %q", got)
	}
	later := format(storyVerifierOutput{Verdict: "pass", TitleType: "chore"}, "r3")
	other := github.Marker{Kind: "verify-notes", Fields: map[string]string{"v": "1"}}
	if got := storyTitleTypeLatest(state.Issue{Markers: []github.Marker{pass, findings, later, other}}); got != "chore" {
		t.Errorf("the latest pass reads back title type %q; want chore", got)
	}
	if got := storyTitleTypeLatest(state.Issue{}); got != "" {
		t.Errorf("no marker reads back title type %q", got)
	}
	bad := github.Marker{Kind: storyVerifyKind, Fields: map[string]string{"verdict": "pass", "title_type": "a%zz"}}
	if got := storyTitleTypeLatest(state.Issue{Markers: []github.Marker{bad}}); got != "" {
		t.Errorf("a title type that doesn't decode reads back %q", got)
	}
}

// decodeStoryVerifier reads the shipped golden outputs, and refuses a
// field the schema doesn't have, or output that isn't an object.
func TestDecodeStoryVerifier(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"pass": "pass", "findings": "findings"} {
		raw, err := os.ReadFile(filepath.Join("..", "agent", "testdata", "outputs", "story-verifier", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		out, err := decodeStoryVerifier(raw)
		if err != nil || out.Verdict != want || out.Notes == "" {
			t.Errorf("the golden %s decodes as %+v, %v", name, out, err)
		}
		if err := checkStoryVerifier(out, storyPass{Tip: strings.Repeat("e", 40)}, []string{"api", "booking", "quotes"}, []string{"feat"}); err != nil {
			t.Errorf("the golden %s fails its check: %v", name, err)
		}
	}
	for name, raw := range map[string]string{
		"another field":  `{"verdict":"pass","notes":"n","findings":[],"follow_ups":[],"severity":"high"}`,
		"a finding's":    `{"verdict":"findings","notes":"n","findings":[{"title":"t","criterion":"c","class":"criterion","scope":"api","detail":"d","fix":"f"}]}`,
		"not an object":  `["pass"]`,
		"a number field": `{"verdict":1}`,
	} {
		if out, err := decodeStoryVerifier([]byte(raw)); err == nil || publicCause(err) == "" {
			t.Errorf("%s decodes as %+v, %v; want an error a comment may quote", name, out, err)
		}
	}
}
