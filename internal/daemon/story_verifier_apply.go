package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/issuedog/internal/verify"
)

// The story-verify-data marker keeps a story verifier's findings in its
// verdict's comment (SPEC §5, §10.3), as the verify-data marker keeps a
// pass's candidates:
//
//	<!-- issuedog:story-verify-data v=1 data=<base64url(deflate(JSON))> -->
//
// v is the format's version, and a reader refuses any other. data is the
// findings as a JSON array, the daemon's own first, with the schema's field
// names (markerData). A run's result is scratch, so this is the only copy,
// for the bugs filed from it (readStoryVerifyData). Only the App's markers
// are read.
const (
	storyVerifyDataKind    = "story-verify-data"
	storyVerifyDataVersion = "1"
)

// verdictFindings is the story verifier's verdict for a defect at the
// blocking bar (SPEC §10.3), as its schema names it. Its other is pass.
const verdictFindings = "findings"

// storyCommandCriterion and storyCommandClass are the criterion and the
// class of the daemon's own finding on a failed story command
// (storyCommandFindings).
const (
	storyCommandCriterion = "verify.story_commands pass on the story branch"
	storyCommandClass     = "regression"
)

// storyVerifierOutput is the story verifier's output
// (schemas/story-verifier.json).
type storyVerifierOutput struct {
	Verdict   string             `json:"verdict"`
	Notes     string             `json:"notes"`
	Findings  []storyFinding     `json:"findings"`
	FollowUps []verifierFollowUp `json:"follow_ups"`
}

// storyFinding is one defect at the blocking bar, the story verifier's, or
// the daemon's own on a failed story command, whose Scope is "" (SPEC
// §10.3).
type storyFinding struct {
	Title     string `json:"title"`
	Criterion string `json:"criterion"`
	Class     string `json:"class"`
	Scope     string `json:"scope"`
	Detail    string `json:"detail"`
}

// decodeStoryVerifier decodes a run's output. A field the types don't have
// is an error (decodeCause).
func decodeStoryVerifier(raw json.RawMessage) (storyVerifierOutput, error) {
	var out storyVerifierOutput
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&out); err != nil {
		return storyVerifierOutput{}, decodeCause("the story verifier's", err)
	}
	return out, nil
}

// storyCommandFindings are the daemon's own findings on results, its story
// commands' (SPEC §10.3): one for each that failed, in the order they ran,
// titled with the start of its command, on one line (commandChars), of
// class regression, with no scope, and its detail why it failed
// (verify.CommandResult.Failure) and the end of its output (findingChars),
// fenced. No verdict overrides them.
func storyCommandFindings(results []verify.CommandResult) []storyFinding {
	var fs []storyFinding
	for _, c := range results {
		why := c.Failure()
		if why == "" {
			continue
		}
		detail := "It failed: " + why + "."
		if c.Output == "" {
			detail += " It printed nothing."
		} else {
			detail += " Its output ends:\n\n" + ivFenced(lastFindingChars(c.Output))
		}
		fs = append(fs, storyFinding{Title: "Story command fails: " + firstChars(strings.Join(strings.Fields(c.Command), " "), commandChars),
			Criterion: storyCommandCriterion, Class: storyCommandClass, Detail: detail})
	}
	return fs
}

// storyVerdict is out as the daemon records it on results, its story
// commands': the findings on the commands that failed (storyCommandFindings)
// go first, and turn a pass into findings, whose candidates aren't kept. A
// verdict with no failed command is out's own.
func storyVerdict(out storyVerifierOutput, results []verify.CommandResult) storyVerifierOutput {
	cmds := storyCommandFindings(results)
	if len(cmds) == 0 {
		return out
	}
	out.Verdict, out.Findings = verdictFindings, append(cmds, out.Findings...)
	return out
}

// storyVerifierFacts is what checkStoryVerifier checks an output against,
// and what its comment names: the commit judged, Tip, on Branch, or "" for
// main's commit with no branch, the config's scopes, and the story
// commands' results on Tip.
type storyVerifierFacts struct {
	Tip, Branch string
	Scopes      []string
	Results     []verify.CommandResult
}

// storyScopes are the scopes a story verifier's finding or candidate may
// name: the config's, or with none, "none", as its preamble says
// (storyVerifierPreamble).
func storyScopes(scopes []string) []string {
	if len(scopes) == 0 {
		return []string{"none"}
	}
	return scopes
}

// checkStoryVerifier checks out against f after the schema. Its error joins
// a *ruleError for every rule broken, and is a failed run, with nothing
// written (Checker). A field the verdict leaves empty is as good as left
// out (SPEC §12):
//   - pass has no findings, and findings has at least one.
//   - each finding's title, criterion and scope is on one line, and its
//     scope one of the scopes (storyScopes), as is each candidate's, which
//     is whole (checkFollowUps), unless no pass is recorded, which drops
//     them (storyVerdict).
//   - the comment it posts, its text with the longer of its endings, its
//     verify-notes marker and its data marker (storyVerdictText), the
//     daemon's command findings among them, is within maxText less textRoom.
func checkStoryVerifier(out storyVerifierOutput, f storyVerifierFacts) error {
	var errs []error
	fail := func(rule, format string, args ...any) {
		errs = append(errs, &ruleError{Rule: rule, Detail: fmt.Sprintf(format, args...)})
	}
	switch out.Verdict {
	case verdictPass:
		if len(out.Findings) > 0 {
			fail(ruleOutcome, "pass has no findings")
		}
	case verdictFindings:
		if len(out.Findings) == 0 {
			fail(ruleOutcome, "findings has findings")
		}
	default:
		fail(ruleOutcome, "the verdict isn't one the schema names")
	}
	scopes := storyScopes(f.Scopes)
	checkStoryFindings(out.Findings, scopes, fail)
	recorded := storyVerdict(out, f.Results)
	if recorded.Verdict == verdictPass {
		checkFollowUps(out.FollowUps, scopes, fail)
	}
	text, markers, err := storyVerdictText(f.Tip, f.Branch, recorded)
	if err != nil {
		fail(ruleLength, "%v", err)
	} else {
		n := textLen(text) + 2 + max(textLen(storyClosedText), textLen(storyWaitsText))
		for _, m := range markers {
			n += textLen(m)
		}
		if n > maxText-textRoom {
			fail(ruleLength, "the comment is %d characters, over %d", n, maxText-textRoom)
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("check story verifier output: %w", errors.Join(errs...))
}

// checkStoryFindings checks the story verifier's findings, as
// checkFollowUps checks candidates: each title, criterion and scope on one
// line, and each scope one of scopes, exactly.
func checkStoryFindings(fs []storyFinding, scopes []string, fail func(rule, format string, args ...any)) {
	for i, c := range fs {
		for _, field := range []struct{ name, value string }{{"title", c.Title}, {"criterion", c.Criterion}, {"scope", c.Scope}} {
			if !oneLine(field.value) {
				fail(ruleOneLine, "the %s of finding %d", field.name, i+1)
			}
		}
		if !slices.Contains(scopes, c.Scope) {
			fail(ruleScope, "the scope of finding %d isn't one the repo lists", i+1)
		}
	}
}

// The endings of a story verifier's comment on a pass: the story closes, as
// it has nothing to merge into main, or it waits at planned for its PR.
const (
	storyClosedText = "Every child is closed, story verification passed on this commit, and nothing is left to merge into `main`, so the story is closed as completed."
	storyWaitsText  = "The story branch has commits `main` lacks, so the story stays at planned, for its PR to `main`."
)

// renderStoryVerdict renders the story verifier's verdict, escaped: the
// verdict and tip, the story branch's, or main's commit for a story with
// no branch, which are git's and the App's text, then its notes, the
// agent's text (block), then each finding by number, with its criterion,
// class, scope and detail, or for a pass each candidate, as renderPass
// lists them (candidateSections), their fields the agent's text too, but
// for the daemon's own findings.
func renderStoryVerdict(tip, branch string, out storyVerifierOutput) string {
	on := fmt.Sprintf("`%s`, the tip of the story branch %s", tip, checkCode(branch))
	if branch == "" {
		on = fmt.Sprintf("`%s`, `main`'s commit, as the story has no branch", tip)
	}
	head := "Story verification passed at " + on + "."
	if out.Verdict == verdictFindings {
		head = fmt.Sprintf("Story verification found %d %s at %s.", len(out.Findings), plural(len(out.Findings), "defect", "defects"), on)
	}
	parts := []string{head, block(out.Notes)}
	if out.Verdict != verdictFindings {
		return github.Escape(strings.Join(append(parts, candidateSections(out.FollowUps)...), "\n\n"))
	}
	for i, f := range out.Findings {
		parts = append(parts, fmt.Sprintf("### Finding %d: %s\n\n%s\n\n%s", i+1, inline(f.Title),
			bullets([]string{"Criterion: " + f.Criterion, "Class: " + f.Class, "Scope: " + cmp.Or(f.Scope, "none")}), block(f.Detail)))
	}
	return github.Escape(strings.Join(parts, "\n\n"))
}

// storyVerdictText is what a story verifier's verdict, out as the daemon
// records it (storyVerdict), posts around its story-verify marker, on tip
// and branch: its text, escaped (renderStoryVerdict), and the markers that
// follow the story-verify marker, as written: its verify-notes marker, then
// for findings, its story-verify-data marker, or for a pass with
// candidates, its verify-data marker. checkStoryVerifier measures them, and
// Apply posts them, so the comment checked is the comment written.
func storyVerdictText(tip, branch string, out storyVerifierOutput) (string, []string, error) {
	ms, err := storyVerdictMarkers(out)
	if err != nil {
		return "", nil, err
	}
	written := make([]string, len(ms))
	for i, m := range ms {
		if written[i], err = github.FormatMarker(m); err != nil {
			return "", nil, fmt.Errorf("the story verdict's %s marker: %w", m.Kind, err)
		}
	}
	return renderStoryVerdict(tip, branch, out), written, nil
}

// storyVerdictMarkers are the markers storyVerdictText writes after the
// story-verify marker.
func storyVerdictMarkers(out storyVerifierOutput) ([]github.Marker, error) {
	notes, err := verifyNotesMarker(out.Notes)
	if err != nil {
		return nil, fmt.Errorf("the story verdict's %w", err)
	}
	ms := []github.Marker{notes}
	switch {
	case out.Verdict == verdictFindings:
		data, err := markerData(out.Findings)
		if err != nil {
			return nil, fmt.Errorf("the story verdict's story verify data: %w", err)
		}
		ms = append(ms, github.Marker{Kind: storyVerifyDataKind, Fields: map[string]string{"v": storyVerifyDataVersion, "data": data}})
	case len(out.FollowUps) > 0:
		m, err := verifyDataMarker(out.FollowUps)
		if err != nil {
			return nil, fmt.Errorf("the story verdict's %w", err)
		}
		ms = append(ms, m)
	}
	return ms, nil
}

// storyVerdictRun reports whether is has a story-verify marker of run
// runID's: its verdict is written (SPEC §8.2).
func storyVerdictRun(is state.Issue, runID string) bool {
	return runID != "" && slices.ContainsFunc(is.Markers, func(m github.Marker) bool {
		return m.Kind == storyVerifyKind && m.Fields["run"] == runID
	})
}

// storyVerifierTriggers is the trigger of the story verifier's one move, by
// the stage it moves to (runMoved).
var storyVerifierTriggers = map[state.Stage]state.Trigger{state.Closed: state.TriggerStoryVerified}

// facts are what checkStoryVerifier holds r's output to: the commit the
// run judged, r.Start, with the branch and the results kept for it
// (Daemon.storyPassed), and the config's scopes. It reports false when no
// results are kept for r.Start.
func (v *StoryVerifier) facts(r Result) (storyVerifierFacts, storyPass, bool) {
	p, ok := v.Daemon.storyPassed[r.S.Number]
	if !ok || p.Tip != r.Start {
		return storyVerifierFacts{}, storyPass{}, false
	}
	return storyVerifierFacts{Tip: p.Tip, Branch: p.Branch, Scopes: v.Daemon.Config.Scopes, Results: p.Results}, p, true
}

// Check makes the StoryVerifier a Checker: output that doesn't decode, or
// fails checkStoryVerifier, is a failed run, with nothing written, which
// counts as an attempt (SPEC §8.3). The apply ran it only once
// storyOwnTipMoved found the results kept for the commit judged.
func (v *StoryVerifier) Check(_ context.Context, r Result) error {
	f, _, ok := v.facts(r)
	if !ok {
		return fmt.Errorf("no results of its story commands on %s are kept", r.Start)
	}
	out, err := decodeStoryVerifier(r.Output)
	if err != nil {
		return err
	}
	return checkStoryVerifier(out, f)
}

// Apply writes a story verifier's verdict (SPEC §7.3, §10.3). A move already
// written only has its close finished (runMoved, Transition), and a verdict
// already written is left as it is, as its marker is the record
// (storyVerdictRun), so a replay or a restart, at any write, posts nothing
// more. Check passed the output.
//
// The verdict is one comment on the story, naming the commit judged,
// r.Start, and the verdict, with the notes and the findings, the daemon's
// own on its failed story commands first (storyVerdict), or a pass's
// candidates (storyVerdictText), carrying the story-verify marker: verdict=,
// run=, tip=, children=, the story's sub-issue list its commands ran with,
// and the run's model=, effort= and ran=. The verify-notes marker follows
// it, then the findings' story-verify-data marker, or a pass's candidates'
// verify-data marker. It files nothing: the findings and candidates are on
// GitHub for that.
//
// A pass on a story with no branch, or whose tip is in main's history, has
// nothing left to merge, so it's r.Move's move, keyed by the run, planned →
// closed on story-verified, as completed, with the comment's text, saying
// so, and its markers. Any other pass is the comment alone, saying the
// story waits at planned for its PR, which isn't built yet, and so are
// findings.
func (v *StoryVerifier) Apply(ctx context.Context, a *Applier, r Result) error {
	wrap := func(err error) error {
		return fmt.Errorf("apply story verifier run %s on %s/%s#%d: %w", r.RunID, a.Owner, a.Repo, r.S.Number, err)
	}
	is := state.Derive(r.S, a.AppSlug, r.Dirt.Has)
	if m, moved := runMoved(is, r, storyVerifierTriggers); moved {
		logr.Debugf("%s/%s#%d: run %s's move is written already, so only its close is left", a.Owner, a.Repo, r.S.Number, r.RunID)
		if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
			return wrap(err)
		}
		return nil
	}
	if storyVerdictRun(is, r.RunID) {
		logr.Debugf("%s/%s#%d: run %s's verdict is written already", a.Owner, a.Repo, r.S.Number, r.RunID)
		return nil
	}
	f, p, ok := v.facts(r)
	if !ok {
		return wrap(fmt.Errorf("no results of its story commands on %s are kept", r.Start))
	}
	out, err := decodeStoryVerifier(r.Output)
	if err != nil {
		return wrap(err)
	}
	out = storyVerdict(out, f.Results)
	text, _, err := storyVerdictText(f.Tip, f.Branch, out)
	if err != nil {
		return wrap(err)
	}
	more, err := storyVerdictMarkers(out)
	if err != nil {
		return wrap(err)
	}
	fields := map[string]string{"verdict": out.Verdict, "run": r.RunID, "tip": f.Tip, "children": p.Children}
	maps.Copy(fields, r.fields)
	markers := append([]github.Marker{{Kind: storyVerifyKind, Fields: fields}}, more...)
	closes := false
	if out.Verdict == verdictPass {
		if closes, err = v.nothingToMerge(ctx, f); err != nil {
			return wrap(err)
		}
	}
	if closes {
		m := r.Move(state.Closed, state.TriggerStoryVerified)
		m.StateReason, m.Text, m.Markers = "completed", text+"\n\n"+storyClosedText, markers
		if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
			return wrap(err)
		}
		logr.Infof("%s/%s#%d: run %s passes the story at %s, with nothing left to merge, so it's closed as completed", a.Owner, a.Repo, r.S.Number, r.RunID, f.Tip)
		return nil
	}
	if out.Verdict == verdictPass {
		text += "\n\n" + storyWaitsText
	}
	written := make([]string, len(markers))
	for i, m := range markers {
		if written[i], err = github.FormatMarker(m); err != nil {
			return wrap(fmt.Errorf("the story verdict's %s marker: %w", m.Kind, err))
		}
	}
	if err := a.comment(ctx, r.S, join(text, strings.Join(written, "\n"))); err != nil {
		return wrap(err)
	}
	if out.Verdict == verdictPass {
		logr.Infof("%s/%s#%d: run %s passes the story at %s, whose branch %s has commits main lacks, so it waits at %s for its PR, which isn't built yet",
			a.Owner, a.Repo, r.S.Number, r.RunID, f.Tip, f.Branch, state.Planned)
		return nil
	}
	logr.Infof("%s/%s#%d: run %s finds %s at %s, which wait to be filed", a.Owner, a.Repo, r.S.Number, r.RunID,
		strconv.Itoa(len(out.Findings))+" "+plural(len(out.Findings), "defect", "defects"), f.Tip)
	return nil
}

// nothingToMerge reports whether a story judged on f has nothing to merge
// into main: it has no branch, or its tip is in main's history, as the bare
// clone holds it.
func (v *StoryVerifier) nothingToMerge(ctx context.Context, f storyVerifierFacts) (bool, error) {
	if f.Branch == "" {
		return true, nil
	}
	clone := v.Daemon.Clone
	main, err := clone.Resolve(ctx, "main")
	if err != nil {
		return false, fmt.Errorf("read main: %w", err)
	}
	merged, err := clone.IsAncestor(ctx, f.Tip, main)
	if err != nil {
		return false, fmt.Errorf("read %s against main: %w", f.Tip, err)
	}
	return merged, nil
}

// readStoryVerifyData reads the findings back from c's story-verify-data
// marker, as storyVerdictMarkers wrote them, whole, as readVerifyData reads
// candidates. It reports false, with no error, when c has no
// story-verify-data marker the App wrote. One that doesn't read back is an
// error: a second one, another version, data that isn't base64url, raw
// DEFLATE, or a JSON array, and an entry of it that's null or isn't a whole
// finding (wholeStoryFinding). It doesn't check whether c is dirty.
func readStoryVerifyData(c github.Comment, appSlug string) ([]storyFinding, bool, error) {
	m, ok, err := oneDataMarker(c, appSlug, storyVerifyDataKind, storyVerifyDataVersion)
	if err != nil {
		return nil, false, fmt.Errorf("story verify data in %w", err)
	}
	if !ok {
		return nil, false, nil
	}
	var raws []json.RawMessage
	if err := readMarkerData(m.Fields["data"], &raws); err != nil {
		return nil, false, fmt.Errorf("story verify data in comment %d: %w", c.ID, err)
	}
	if raws == nil {
		return nil, false, fmt.Errorf("story verify data in comment %d: null, not a list", c.ID)
	}
	fs := make([]storyFinding, 0, len(raws))
	for i, raw := range raws {
		if string(raw) == "null" {
			return nil, false, fmt.Errorf("story verify data in comment %d: finding %d is null", c.ID, i+1)
		}
		f, err := wholeStoryFinding(raw)
		if err != nil {
			return nil, false, fmt.Errorf("story verify data in comment %d: finding %d: %w", c.ID, i+1, err)
		}
		fs = append(fs, f)
	}
	return fs, true, nil
}

// storyFindingFields are a finding's fields, as its JSON names them.
var storyFindingFields = []string{"title", "criterion", "class", "scope", "detail"}

// wholeStoryFinding reads raw, one entry of a story-verify-data marker's
// array, as a whole finding: an object with exactly storyFindingFields as
// its keys, in their case, each a string; title, criterion and class on one
// line that isn't blank, scope on one line or empty, for the daemon's own,
// and detail not blank. Anything else is an error, naming the field and
// not its text.
func wholeStoryFinding(raw json.RawMessage) (storyFinding, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return storyFinding{}, fmt.Errorf("not an object: %w", err)
	}
	for key := range fields {
		if !slices.Contains(storyFindingFields, key) {
			return storyFinding{}, fmt.Errorf("the key %q isn't a finding's field", key)
		}
	}
	values := make(map[string]string, len(storyFindingFields))
	for _, name := range storyFindingFields {
		v, ok := fields[name]
		if !ok {
			return storyFinding{}, fmt.Errorf("no %s", name)
		}
		if string(v) == "null" {
			return storyFinding{}, fmt.Errorf("the %s is null, not a string", name)
		}
		var text string
		if err := json.Unmarshal(v, &text); err != nil {
			return storyFinding{}, fmt.Errorf("the %s: %w", name, err)
		}
		switch {
		case name == "scope" && text != "" && !oneLine(text):
			return storyFinding{}, errors.New("the scope is more than one line")
		case name == "detail" && strings.TrimSpace(text) == "":
			return storyFinding{}, errors.New("the detail is blank")
		case name != "scope" && name != "detail" && !oneLine(text):
			return storyFinding{}, fmt.Errorf("the %s is empty, blank or more than one line", name)
		}
		values[name] = text
	}
	return storyFinding{Title: values["title"], Criterion: values["criterion"], Class: values["class"], Scope: values["scope"], Detail: values["detail"]}, nil
}
