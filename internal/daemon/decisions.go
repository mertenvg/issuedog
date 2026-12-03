package daemon

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file keeps the issue body's Decisions section (SPEC §11.1, §11.2):
// the assumptions of each plan revision a move into planned approved, and
// the decisions runs record in their decisions markers, each one numbered
// line under one "## Decisions" heading, after the interviewer's lines.

// The kinds of decision a record comes from.
const (
	decisionPlan = "plan" // a plan revision's assumption
	decisionRun  = "run"  // an item of a run's decisions marker
)

// decisionsKind and decisionsVersion are the decisions data marker's
// (SPEC §5): decisions v=1 data=<data>, on a run's result comment.
const (
	decisionsKind    = "decisions"
	decisionsVersion = "1"
)

// decision is one record under the Decisions heading: Choice and Reason,
// which a plan assumption hasn't got, are agent text. By is the App's
// slug, without "[bot]", and Where the run or revision that made it, such
// as "plan rev 2" or "implementer attempt 1". CommentID is the comment it
// was read from.
type decision struct {
	Kind      string
	Choice    string
	Reason    string
	By        string
	Where     string
	CommentID int64
}

// decisionItem is one entry of a decisions data marker.
type decisionItem struct {
	Choice string `json:"choice"`
	Reason string `json:"reason"`
}

// decisionsMarker is the decisions data marker holding items.
func decisionsMarker(items []decisionItem) (github.Marker, error) {
	data, err := markerData(items)
	if err != nil {
		return github.Marker{}, fmt.Errorf("decisions data: %w", err)
	}
	return github.Marker{Kind: decisionsKind, Fields: map[string]string{"v": decisionsVersion, "data": data}}, nil
}

// maxDecisions is the most decisions a run's output may hold, as the
// implementer's and the verifier's schemas have it, and ruleDecisions the
// rule that holds it.
const (
	maxDecisions  = 10
	ruleDecisions = "decisions"
)

// checkDecisions checks a run's decisions after its schema: at most
// maxDecisions, and each one's choice and reason on one line and not
// blank (oneLine), and their marker one that can be written. Each cause
// names the entry, never its text, as a verifier's cause reaches a public
// comment (noVerdict).
func checkDecisions(items []decisionItem, fail func(rule, format string, args ...any)) {
	if len(items) > maxDecisions {
		fail(ruleDecisions, "%d decisions, over %d", len(items), maxDecisions)
	}
	for i, d := range items {
		if !oneLine(d.Choice) {
			fail(ruleOneLine, "the choice of decision %d is empty, blank or more than one line", i+1)
		}
		if !oneLine(d.Reason) {
			fail(ruleOneLine, "the reason of decision %d is empty, blank or more than one line", i+1)
		}
	}
	if _, err := decisionsData(items); err != nil {
		fail(ruleLength, "%v", err)
	}
}

// withDecisions is markers with the decisions marker of items after them,
// or markers as they are when there are none.
func withDecisions(markers []github.Marker, items []decisionItem) ([]github.Marker, error) {
	if len(items) == 0 {
		return markers, nil
	}
	m, err := decisionsMarker(items)
	if err != nil {
		return nil, err
	}
	return append(markers, m), nil
}

// decisionsData is the decisions marker of items as written, or "" when
// there are none, so a run's check measures the comment it posts.
func decisionsData(items []decisionItem) (string, error) {
	if len(items) == 0 {
		return "", nil
	}
	m, err := decisionsMarker(items)
	if err != nil {
		return "", fmt.Errorf("the comment's %w", err)
	}
	data, err := github.FormatMarker(m)
	if err != nil {
		return "", fmt.Errorf("the comment's decisions marker: %w", err)
	}
	return data, nil
}

// decisionsLen is the length of the decisions marker of items as written,
// which a comment's length rule counts, or 0 when there are none or it
// can't be written, which checkDecisions reports.
func decisionsLen(items []decisionItem) int {
	data, err := decisionsData(items)
	if err != nil {
		return 0
	}
	return textLen(data)
}

// readDecisionsData reads the items back from c's decisions marker, as
// decisionsMarker wrote it, as readPlanData reads a plan: false, with no
// error, when c has no such marker the App wrote, and an error for a
// second one, another version, or data that doesn't read back as items.
func readDecisionsData(c github.Comment, appSlug string) ([]decisionItem, bool, error) {
	var found []github.Marker
	for _, m := range github.TrustedMarkers(c.Author, c.Body, appSlug) {
		if m.Kind == decisionsKind {
			found = append(found, m)
		}
	}
	if len(found) == 0 {
		return nil, false, nil
	}
	if len(found) > 1 {
		return nil, false, fmt.Errorf("decisions data in comment %d: %d decisions markers, not one", c.ID, len(found))
	}
	if v := found[0].Fields["v"]; v != decisionsVersion {
		return nil, false, fmt.Errorf("decisions data in comment %d: version %q, not %s", c.ID, v, decisionsVersion)
	}
	var items []decisionItem
	if err := readMarkerData(found[0].Fields["data"], &items); err != nil {
		return nil, false, fmt.Errorf("decisions data in comment %d: %w", c.ID, err)
	}
	return items, true, nil
}

// decisionRoles name the run that made a decision by the stage its
// result comment's move left.
var decisionRoles = map[state.Stage]string{
	state.InProgress: "implementer",
	state.Verifying:  "verifier",
	state.Planning:   "planner",
	state.Clarifying: "interviewer",
}

// decisionsOf reads s's decisions from is's markers, those of clean App
// comments, in comment order: for each move into planned with a rev, the
// assumptions of that revision's plan data, each choice once, and the
// items of each decisions marker, named by the stage and attempt of its
// comment's run (decisionWhere). dirty is as for state.Derive.
func decisionsOf(s *github.Snapshot, is state.Issue, appSlug string, dirty func(int64) bool) ([]decision, error) {
	var out []decision
	assumed := map[string]bool{}
	read := map[int64]bool{} // the comments whose decisions marker is read
	for i, m := range is.Markers {
		c, ok := markerCommentOf(s, is, i)
		if !ok {
			continue // the body's: a move or a run's result is a comment
		}
		rev, err := strconv.Atoi(m.Fields["rev"])
		switch {
		case m.Kind == "transition" && state.Stage(m.Fields["to"]) == state.Planned && err == nil && rev > 0:
			plan, ok, err := decisionsPlan(s, c, m, rev, appSlug, dirty)
			if err != nil {
				return nil, err
			}
			for _, a := range plan.Assumptions {
				if ok && !assumed[a] {
					assumed[a] = true
					out = append(out, decision{Kind: decisionPlan, Choice: a, By: appSlug, Where: "plan rev " + strconv.Itoa(rev), CommentID: c.ID})
				}
			}
		case m.Kind == decisionsKind && !read[c.ID]:
			read[c.ID] = true
			items, _, err := readDecisionsData(c, appSlug)
			if err != nil {
				return nil, err
			}
			where := decisionWhere(is, c.ID)
			for _, it := range items {
				out = append(out, decision{Kind: decisionRun, Choice: it.Choice, Reason: it.Reason, By: appSlug, Where: where, CommentID: c.ID})
			}
		}
	}
	return out, nil
}

// decisionWhere names the run whose result is comment id by its last
// transition or verify marker in is: its role, by the stage the move left
// (decisionRoles), or the verifier's for a verify marker, and its attempt,
// if it has one, such as "implementer attempt 2". It's "" with neither.
func decisionWhere(is state.Issue, id int64) string {
	where := ""
	for i, m := range is.Markers {
		if c, _ := is.MarkerComment(i); c != id || m.Kind != "transition" && m.Kind != verifyKind {
			continue
		}
		where = "verifier"
		if m.Kind == "transition" {
			where = cmp.Or(decisionRoles[state.Stage(m.Fields["from"])], m.Fields["from"])
		}
		if n := markerAttempt(m); n > 0 {
			where += " attempt " + strconv.Itoa(n)
		}
	}
	return where
}

// decisionsPlan is the plan data of revision rev that move m, in comment
// move, approved, as state.ApprovedPlan finds it: the last clean App
// comment whose plan revision marker has rev and the hash m names by its
// body field, or else move's own plan revision marker's, and whose text
// still has that hash. It reports false when there's none.
func decisionsPlan(s *github.Snapshot, move github.Comment, m github.Marker, rev int, appSlug string, dirty func(int64) bool) (planBody, bool, error) {
	hash := m.Fields["body"]
	if hash == "" {
		hash = planRevisionHash(move, rev, appSlug)
	}
	if hash == "" {
		return planBody{}, false, nil
	}
	var found *github.Comment
	for i, c := range s.Comments {
		if h, ok := state.PlanHash(c.Body); !dirty(c.ID) && ok && h == hash && planRevisionHash(c, rev, appSlug) == hash {
			found = &s.Comments[i]
		}
	}
	if found == nil {
		return planBody{}, false, nil
	}
	return readPlanData(*found, appSlug)
}

// planRevisionHash is the hash of c's last plan revision marker the App
// wrote, if it has rev, else "".
func planRevisionHash(c github.Comment, rev int, appSlug string) string {
	hash := ""
	for _, m := range github.TrustedMarkers(c.Author, c.Body, appSlug) {
		if m.Kind == "revision" && state.RevisionKind(m.Fields["kind"]) == state.PlanRevision {
			hash = ""
			if m.Fields["rev"] == strconv.Itoa(rev) {
				hash = m.Fields["body"]
			}
		}
	}
	return hash
}

// renderDecision is d's line under the Decisions heading, without its
// bullet and number: "<choice>: <reason> (<by>, <where>)", or for a plan
// assumption, which has no reason, "<assumption> (<by>, plan rev N)". Its
// agent text is escaped and defused.
func renderDecision(d decision) string {
	line := inline(d.Choice)
	if d.Kind != decisionPlan {
		line += ": " + inline(d.Reason)
	}
	who := d.By
	if d.Where != "" {
		who += ", " + d.Where
	}
	return github.Escape(line + " (" + who + ")")
}

// decisionsHeading is the section's heading, and decisionNumRE a line's
// D<n> number after its bullet.
const decisionsHeading = "## Decisions"

var decisionNumRE = regexp.MustCompile(`^D[1-9][0-9]*\. `)

// decisionsSection splits body's lines around its Decisions section: the
// one "## Decisions" heading at a line's start outside a fence, the first
// if there were more. head is the lines before it, lines its "- " bullets
// up to the next "## " heading, a trailing block of marker-only lines, or
// the end, and tail the text from there. Without a heading, head is the
// lines before that trailing block, and tail the block.
func decisionsSection(body string) (head, lines []string, tail string, found bool) {
	all := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(body), "\n")
	end := len(all) // where the trailing block of marker-only lines starts
	for i := len(all) - 1; i >= 0; i-- {
		t := strings.TrimSpace(all[i])
		if t == "" {
			continue
		}
		if !strings.HasPrefix(t, "<!-- issuedog:") || !strings.HasSuffix(t, "-->") {
			break
		}
		end = i
	}
	at, fence := -1, ""
	var next int // the section's end
	for i := 0; i < end; i++ {
		line := all[i]
		switch {
		case fence != "":
			if closesFence(line, fence) {
				fence = ""
			}
			continue
		case fenceRE.MatchString(line):
			m := fenceRE.FindStringSubmatch(line)
			fence = m[1] + m[2]
			continue
		}
		if at >= 0 && strings.HasPrefix(line, "## ") {
			next = i
			break
		}
		if at < 0 && strings.TrimRight(line, " \t") == decisionsHeading {
			at, next = i, end
		}
	}
	if at < 0 {
		return trimBlank(all[:end]), nil, strings.Join(all[end:], "\n"), false
	}
	for _, line := range all[at+1 : next] {
		if strings.HasPrefix(line, "- ") {
			lines = append(lines, line)
		}
	}
	return trimBlank(all[:at]), lines, strings.Join(all[next:], "\n"), true
}

// trimBlank is lines without their trailing blank lines.
func trimBlank(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// decisionsBody is body with its Decisions section holding derived, the
// rendered records, and reports whether that changed it. The section keeps
// its bullets first, as written and in order, but for any equal to a
// derived line, then each derived line once, each numbered "- D<n>. ".
// A body with no section gets one after its last section, before its
// trailing marker lines. With no derived line, body is left as it is.
func decisionsBody(body string, derived []string) (string, bool) {
	if len(derived) == 0 {
		return body, false
	}
	head, lines, tail, _ := decisionsSection(body)
	var kept []string
	for _, l := range lines {
		l = decisionNumRE.ReplaceAllString(strings.TrimPrefix(l, "- "), "")
		if !slices.Contains(derived, l) {
			kept = append(kept, l)
		}
	}
	for _, l := range derived {
		if !slices.Contains(kept, l) {
			kept = append(kept, l)
		}
	}
	section := []string{decisionsHeading, ""}
	for i, l := range kept {
		section = append(section, fmt.Sprintf("- D%d. %s", i+1, l))
	}
	parts := []string{strings.Join(section, "\n")}
	if len(head) > 0 {
		parts = append([]string{strings.Join(head, "\n")}, parts...)
	}
	if tail != "" {
		parts = append(parts, tail)
	}
	out := strings.Join(parts, "\n\n")
	return out, out != body
}

// DecisionsVisit writes s's decisions (decisionsOf) into its body's
// Decisions section, when that changes it (decisionsBody). It leaves the
// body alone, logging why, on a closed issue, one at intake or at
// spec-review, or held there, whose approval binds to the body's hash
// (SPEC §7.4), or one whose body is dirty or isn't the App's text: its
// last edit isn't the App's, or with none, the App didn't write it.
func (st *Step) DecisionsVisit(ctx context.Context, s *github.Snapshot) error {
	wrap := func(err error) error {
		return fmt.Errorf("decisions of %s/%s#%d: %w", st.Owner, st.Repo, s.Number, err)
	}
	skip := func(why string) error {
		logr.Debugf("%s/%s#%d: its decisions aren't written into its body, as %s", st.Owner, st.Repo, s.Number, why)
		return nil
	}
	if s.Closed {
		return skip("it's closed")
	}
	d, err := st.Dirty(ctx, s, st.trustOnceTrust())
	if err != nil {
		return wrap(err)
	}
	is := state.Derive(s, st.AppSlug, d.Has)
	switch {
	case is.Stage == state.Intake:
		return skip("it has no stage past intake")
	case is.Stage == state.SpecReview || is.Stage == state.Held && is.HeldStack.At == state.SpecReview:
		return skip("its spec waits for review")
	case d.Has(state.BodyID):
		return skip("its body is dirty")
	}
	if e := s.BodyEdit; e.At.IsZero() && !state.IsApp(s.Author, st.AppSlug) || !e.At.IsZero() && !state.IsApp(e.By, st.AppSlug) {
		return skip("its body isn't the App's text")
	}
	recs, err := decisionsOf(s, is, st.AppSlug, d.Has)
	if err != nil {
		logr.Warnf("%s/%s#%d: its decisions aren't written into its body, as they don't read back: %v", st.Owner, st.Repo, s.Number, err)
		return nil
	}
	var derived []string
	for _, r := range recs {
		derived = append(derived, renderDecision(r))
	}
	body, changed := decisionsBody(s.Body, derived)
	if !changed {
		return nil
	}
	logr.Infof("%s/%s#%d: writing %d decisions into its body", st.Owner, st.Repo, s.Number, len(recs))
	got, _, err := st.Client.Issues.Update(ctx, st.Owner, st.Repo, s.Number, gogithub.UpdateIssueRequest{Body: &body})
	if err != nil {
		return wrap(err)
	}
	s.Body, s.BodyEdit = got.GetBody(), github.Edit{By: github.Author{Login: st.AppSlug + "[bot]", Type: "Bot"}, At: got.GetUpdatedAt().Time}
	st.touch(s.Number)
	return nil
}
