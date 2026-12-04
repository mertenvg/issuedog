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
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/issuedog/internal/verify"
)

// The story-verify-data marker keeps a story verdict's findings, as
// verify-data keeps candidates (SPEC §5, §10.3), with the schema's field
// names: <!-- issuedog:story-verify-data v=1 data=<markerData> -->.
const (
	storyVerifyDataKind    = "story-verify-data"
	storyVerifyDataVersion = "1"
	verdictFindings        = "findings" // the story verifier's verdict other than pass
)

// storyVerifierOutput is the story verifier's output
// (schemas/story-verifier.json).
type storyVerifierOutput struct {
	Verdict   string             `json:"verdict"`
	Notes     string             `json:"notes"`
	Findings  []storyFinding     `json:"findings"`
	FollowUps []verifierFollowUp `json:"follow_ups"`
}

// storyFinding is a defect at the blocking bar: the story verifier's, or
// the daemon's own on a failed story command, with no Scope.
type storyFinding struct {
	Title     string `json:"title"`
	Criterion string `json:"criterion"`
	Class     string `json:"class"`
	Scope     string `json:"scope"`
	Detail    string `json:"detail"`
}

// decodeStoryVerifier decodes a run's output, refusing unknown fields.
func decodeStoryVerifier(raw json.RawMessage) (storyVerifierOutput, error) {
	var out storyVerifierOutput
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&out); err != nil {
		return storyVerifierOutput{}, decodeCause("the story verifier's", err)
	}
	return out, nil
}

// storyCommandFindings are the daemon's own findings, one for each of
// results that failed, in order: the start of its command on one line,
// class regression, no scope, and why it failed with its output's end,
// fenced.
func storyCommandFindings(results []verify.CommandResult) []storyFinding {
	var fs []storyFinding
	for _, c := range results {
		if c.Failure() == "" {
			continue
		}
		detail := "It failed: " + c.Failure() + ". It printed nothing."
		if c.Output != "" {
			detail = "It failed: " + c.Failure() + ". Its output ends:\n\n" + ivFenced(lastFindingChars(c.Output))
		}
		fs = append(fs, storyFinding{Title: "Story command fails: " + firstChars(strings.Join(strings.Fields(c.Command), " "), commandChars),
			Criterion: "verify.story_commands pass on the story branch", Class: "regression", Detail: detail})
	}
	return fs
}

// storyVerdict is out as recorded on results: the command findings go
// first, and make a pass findings, which keep no candidates.
func storyVerdict(out storyVerifierOutput, results []verify.CommandResult) storyVerifierOutput {
	if cmds := storyCommandFindings(results); len(cmds) > 0 {
		out.Verdict, out.Findings = verdictFindings, append(cmds, out.Findings...)
	}
	if out.Verdict == verdictFindings {
		out.FollowUps = nil
	}
	return out
}

// checkStoryVerifier checks out, judged on p, past the schema, against
// scopes, or "none" with none, joining a *ruleError for each rule broken:
// pass has no findings and findings has some, each finding's title,
// criterion and scope is on one line and its scope listed, as is each
// candidate a pass keeps (checkFollowUps), and the comment, with the
// longer ending and its markers, is within maxText less textRoom.
func checkStoryVerifier(out storyVerifierOutput, p storyPass, scopes []string) error {
	var errs []error
	fail := func(rule, format string, args ...any) {
		errs = append(errs, &ruleError{Rule: rule, Detail: fmt.Sprintf(format, args...)})
	}
	if len(scopes) == 0 {
		scopes = []string{"none"}
	}
	if (out.Verdict == verdictPass) != (len(out.Findings) == 0) || out.Verdict != verdictPass && out.Verdict != verdictFindings {
		fail(ruleOutcome, "pass has no findings, and findings has some")
	}
	for i, f := range out.Findings {
		if !oneLine(f.Title) || !oneLine(f.Criterion) || !oneLine(f.Scope) {
			fail(ruleOneLine, "the title, criterion or scope of finding %d", i+1)
		}
		if !slices.Contains(scopes, f.Scope) {
			fail(ruleScope, "the scope of finding %d isn't one the repo lists", i+1)
		}
	}
	recorded := storyVerdict(out, p.Results)
	checkFollowUps(recorded.FollowUps, scopes, fail)
	ms, err := storyVerdictMarkers(recorded)
	lines := ""
	if err == nil {
		lines, err = markerLines(ms)
	}
	if n := textLen(renderStoryVerdict(p.Tip, p.Branch, recorded)) + textLen(lines) + 2 + textLen(storyClosedText); err == nil && n > maxText-textRoom {
		err = fmt.Errorf("the comment is %d characters, over %d", n, maxText-textRoom)
	}
	if err != nil {
		fail(ruleLength, "%v", err)
	}
	return errors.Join(errs...)
}

// The endings of a pass's comment: the story closes, the longer, or waits.
const (
	storyClosedText = "Every child is closed, story verification passed on this commit, and nothing is left to merge into `main`, so the story is closed as completed."
	storyWaitsText  = "The story branch has commits `main` lacks, so the story stays at planned, for its PR to `main`."
)

// renderStoryVerdict is the verdict's text, escaped: the verdict on tip,
// branch's, or main's with no branch, the notes, then each finding by
// number, or a pass's candidates as renderPass lists them.
func renderStoryVerdict(tip, branch string, out storyVerifierOutput) string {
	on := fmt.Sprintf("`%s`, the tip of the story branch %s", tip, checkCode(branch))
	if branch == "" {
		on = fmt.Sprintf("`%s`, `main`'s commit, as the story has no branch", tip)
	}
	parts := []string{"Story verification passed at " + on + ".", block(out.Notes)}
	if out.Verdict == verdictFindings {
		parts[0] = fmt.Sprintf("Story verification found %d %s at %s.", len(out.Findings), plural(len(out.Findings), "defect", "defects"), on)
	}
	for i, f := range out.Findings {
		parts = append(parts, fmt.Sprintf("### Finding %d: %s\n\n%s\n\n%s", i+1, inline(f.Title),
			bullets([]string{"Criterion: " + f.Criterion, "Class: " + f.Class, "Scope: " + cmp.Or(f.Scope, "none")}), block(f.Detail)))
	}
	return github.Escape(strings.Join(append(parts, candidateSections(out.FollowUps)...), "\n\n"))
}

// storyVerdictMarkers are the verdict's markers after its story-verify
// one: verify-notes, then story-verify-data for findings, or verify-data
// for a pass's candidates.
func storyVerdictMarkers(out storyVerifierOutput) ([]github.Marker, error) {
	notes, err := verifyNotesMarker(out.Notes)
	switch {
	case err != nil:
		return nil, err
	case out.Verdict == verdictFindings:
		data, err := markerData(out.Findings)
		return []github.Marker{notes, {Kind: storyVerifyDataKind, Fields: map[string]string{"v": storyVerifyDataVersion, "data": data}}}, err
	case len(out.FollowUps) > 0:
		data, err := verifyDataMarker(out.FollowUps)
		return []github.Marker{notes, data}, err
	}
	return []github.Marker{notes}, nil
}

// markerLines is ms as written, a line each.
func markerLines(ms []github.Marker) (string, error) {
	lines := make([]string, len(ms))
	for i, m := range ms {
		var err error
		if lines[i], err = github.FormatMarker(m); err != nil {
			return "", fmt.Errorf("the %s marker: %w", m.Kind, err)
		}
	}
	return strings.Join(lines, "\n"), nil
}

// storyVerdictRun reports whether is has run runID's story-verify marker.
func storyVerdictRun(is state.Issue, runID string) bool {
	return slices.ContainsFunc(is.Markers, func(m github.Marker) bool {
		return m.Kind == storyVerifyKind && runID != "" && m.Fields["run"] == runID
	})
}

// kept is the story commands' results kept for r.Start, the commit judged.
func (v *StoryVerifier) kept(r Result) (storyPass, error) {
	if p, ok := v.Daemon.storyPassed[r.S.Number]; ok && p.Tip == r.Start {
		return p, nil
	}
	return storyPass{}, fmt.Errorf("no results of its story commands on %s are kept", r.Start)
}

// Check makes output that doesn't decode, or fails checkStoryVerifier, a
// failed run, with nothing written (Checker).
func (v *StoryVerifier) Check(_ context.Context, r Result) error {
	out, err := decodeStoryVerifier(r.Output)
	p, perr := v.kept(r)
	if err = errors.Join(err, perr); err != nil {
		return err
	}
	return checkStoryVerifier(out, p, v.Daemon.Config.Scopes)
}

// Apply writes the verdict Check passed (SPEC §7.3, §10.3): one comment on
// the story, the daemon's command findings first (storyVerdict), with its
// story-verify marker naming the verdict, the run, the commit judged and
// the sub-issue list its commands ran with, and the run's model=, effort=
// and ran=. A pass with nothing to merge (nothingToMerge) is r.Move's move
// planned → closed on story-verified, as completed, with that comment,
// saying so; anything else is the comment alone. A move written only has
// its close finished, and a verdict written is left, so a replay writes
// nothing more.
func (v *StoryVerifier) Apply(ctx context.Context, a *Applier, r Result) error {
	wrap := func(err error) error {
		if err == nil {
			return nil
		}
		return fmt.Errorf("apply story verifier run %s on %s/%s#%d: %w", r.RunID, a.Owner, a.Repo, r.S.Number, err)
	}
	is := state.Derive(r.S, a.AppSlug, r.Dirt.Has)
	if m, moved := runMoved(is, r, map[state.Stage]state.Trigger{state.Closed: state.TriggerStoryVerified}); moved {
		m.StateReason = "completed"
		return wrap(a.Transition(ctx, r.S, r.Dirt.Has, m))
	}
	if storyVerdictRun(is, r.RunID) {
		return nil
	}
	out, err := decodeStoryVerifier(r.Output)
	p, perr := v.kept(r)
	out = storyVerdict(out, p.Results)
	more, merr := storyVerdictMarkers(out)
	closes, cerr := v.nothingToMerge(ctx, p, out)
	if err = errors.Join(err, perr, merr, cerr); err != nil {
		return wrap(err)
	}
	fields := map[string]string{"verdict": out.Verdict, "run": r.RunID, "tip": p.Tip, "children": p.Children}
	maps.Copy(fields, r.fields)
	markers := append([]github.Marker{{Kind: storyVerifyKind, Fields: fields}}, more...)
	text := renderStoryVerdict(p.Tip, p.Branch, out)
	if closes {
		m := r.Move(state.Closed, state.TriggerStoryVerified)
		m.StateReason, m.Text, m.Markers = "completed", text+"\n\n"+storyClosedText, markers
		if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
			return wrap(err)
		}
		logr.Infof("%s/%s#%d: run %s passes the story at %s, with nothing to merge, so it's closed", a.Owner, a.Repo, r.S.Number, r.RunID, p.Tip)
		return nil
	}
	if out.Verdict == verdictPass {
		text += "\n\n" + storyWaitsText
		logr.Infof("%s/%s#%d: run %s passes the story at %s, which waits for its PR, not built yet", a.Owner, a.Repo, r.S.Number, r.RunID, p.Tip)
	}
	lines, err := markerLines(markers)
	if err == nil {
		err = a.comment(ctx, r.S, join(text, lines))
	}
	return wrap(err)
}

// nothingToMerge reports whether out is a pass on p, a story with no
// branch, or whose tip is in main's history.
func (v *StoryVerifier) nothingToMerge(ctx context.Context, p storyPass, out storyVerifierOutput) (bool, error) {
	if out.Verdict != verdictPass || p.Branch == "" {
		return out.Verdict == verdictPass, nil
	}
	main, err := v.Daemon.Clone.Resolve(ctx, "main")
	if err != nil {
		return false, err
	}
	return v.Daemon.Clone.IsAncestor(ctx, p.Tip, main)
}

// readStoryVerifyData reads the findings back from c's story-verify-data
// marker, whole, as readVerifyData reads candidates, or false with none
// the App wrote. Data that doesn't read back is an error, as is a finding
// with a field missing, null or another, a title, criterion or class not
// on one line, a scope on more than one, or a blank detail. It doesn't
// check whether c is dirty.
func readStoryVerifyData(c github.Comment, appSlug string) ([]storyFinding, bool, error) {
	m, ok, err := oneDataMarker(c, appSlug, storyVerifyDataKind, storyVerifyDataVersion)
	if err != nil || !ok {
		return nil, false, err
	}
	var raws []map[string]*string
	if err := readMarkerData(m.Fields["data"], &raws); err != nil || raws == nil {
		return nil, false, fmt.Errorf("story verify data in comment %d: %w", c.ID, cmp.Or(err, errors.New("null, not a list")))
	}
	fs := make([]storyFinding, len(raws))
	for i, raw := range raws {
		var f [5]string
		for j, name := range []string{"title", "criterion", "class", "scope", "detail"} {
			if raw[name] != nil {
				f[j] = *raw[name]
			}
		}
		fs[i] = storyFinding{Title: f[0], Criterion: f[1], Class: f[2], Scope: f[3], Detail: f[4]}
		whole := len(raw) == 5 && !slices.Contains(slices.Collect(maps.Values(raw)), nil) && raw["scope"] != nil && raw["detail"] != nil
		if !whole || !oneLine(f[0]) || !oneLine(f[1]) || !oneLine(f[2]) || f[3] != "" && !oneLine(f[3]) || strings.TrimSpace(f[4]) == "" {
			return nil, false, fmt.Errorf("story verify data in comment %d: finding %d isn't whole", c.ID, i+1)
		}
	}
	return fs, true, nil
}
