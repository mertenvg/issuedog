package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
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
// the assumptions of each plan revision a move into planned approved, the
// decisions runs record in their decisions markers, and the trusted
// comments that overrule one of them, each one numbered line under one
// "## Decisions" heading, after the interviewer's lines. The interviewer
// and the planner add lines of their own when they decide (RecordDecisions):
// each implementation question a round leaves out, and each question a 👍
// answers, so the section's numbering is one for all of them.

// The kinds of decision a record comes from.
const (
	decisionPlan     = "plan"      // a plan revision's assumption
	decisionRun      = "run"       // an item of a run's decisions marker
	decisionOverrule = "overrule"  // a trusted comment that overrules a decision listed above it
	decisionNotAsked = "not-asked" // an implementation question a round left out, decided by its recommended option
	decisionThumb    = "thumb"     // a question a 👍 answered with its recommended option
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
// was read from. An overrule's Choice is its comment's first non-empty
// line, Text the whole comment, By its author's login, When the day it was
// posted, in UTC, and Overrules the number of the decision it names. A
// 👍's answer (thumbLine) has By the 👍's user's login, defused, and Where
// the round it answered.
type decision struct {
	Kind      string
	Choice    string
	Reason    string
	By        string
	Where     string
	When      string
	Text      string
	Overrules int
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
// comment's run (decisionWhere). With trusted set, it adds the overrules
// of s's comments (overrules), asking it about their authors. dirty is as
// for state.Derive. Data that doesn't read back is an errDecisionsData.
func decisionsOf(s *github.Snapshot, is state.Issue, appSlug string, dirty func(int64) bool, trusted func(login string) (bool, error)) ([]decision, error) {
	out, err := decisionRecords(s, is, appSlug, dirty)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errDecisionsData, err)
	}
	if trusted == nil {
		return out, nil
	}
	return overrules(s, out, dirty, trusted)
}

// errDecisionsData is decisionsOf's error for a plan or decisions marker
// whose data doesn't read back.
var errDecisionsData = errors.New("decisions data")

// decisionRecords are decisionsOf's records of is's markers, without the
// overrules.
func decisionRecords(s *github.Snapshot, is state.Issue, appSlug string, dirty func(int64) bool) ([]decision, error) {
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
// if it has one, such as "implementer attempt 2". With neither, it names
// the comment, such as "comment 123", so the line still says which run's
// result it came from.
func decisionWhere(is state.Issue, id int64) string {
	where := "comment " + strconv.FormatInt(id, 10)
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

// overruleRE is the word overrule, in any form and case, and decisionIDRE
// a decision's ID, such as D3.
var (
	overruleRE   = regexp.MustCompile(`(?i)\boverrul(?:e|es|ed|ing)\b`)
	decisionIDRE = regexp.MustCompile(`\bD([1-9][0-9]*)\b`)
)

// overruleOf is the decisions c overrules, in the order it names them,
// each once: c isn't a command or a bot's, has the word overrule
// (overruleRE), and names decisions by ID, of which it keeps those in
// 1..listed, the ones listed above it. It reports false when none is
// kept. The caller asks whether c is clean and its author trusted.
func overruleOf(c github.Comment, listed int) (ids []int, ok bool) {
	if _, cmd := state.ParseCommand(c.Body); cmd || c.Author.Type == "Bot" || !overruleRE.MatchString(c.Body) {
		return nil, false
	}
	for _, m := range decisionIDRE.FindAllStringSubmatch(c.Body, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n <= listed && !slices.Contains(ids, n) {
			ids = append(ids, n)
		}
	}
	return ids, len(ids) > 0
}

// overruleRecord is c's record overruling decision id.
func overruleRecord(c github.Comment, id int) decision {
	first := ""
	for _, l := range strings.Split(strings.ReplaceAll(c.Body, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			first = l
			break
		}
	}
	return decision{Kind: decisionOverrule, Choice: first, Text: c.Body, By: c.Author.Login,
		When: c.CreatedAt.UTC().Format("2006-01-02"), Overrules: id, CommentID: c.ID}
}

// overrules is recs, s's records of markers in comment order, with the
// overrules of s's clean comments by trusted users, each after the records
// of the comments before it, one record for each decision it names
// (overruleOf). A comment names one listed above it: one of the Decisions
// section's own lines, which decisionsBody keeps first, or a record
// before it. trusted is asked only about the authors of comments that
// name one.
func overrules(s *github.Snapshot, recs []decision, dirty func(int64) bool, trusted func(login string) (bool, error)) ([]decision, error) {
	var found []github.Comment
	derived := map[string]bool{}
	for _, r := range recs {
		derived[renderDecision(r)] = true
	}
	for _, c := range s.Comments {
		ids, ok := overruleOf(c, math.MaxInt)
		if !ok || dirty(c.ID) {
			continue
		}
		t, err := trusted(c.Author.Login)
		if err != nil {
			return nil, fmt.Errorf("overrules: trust %s: %w", c.Author.Login, err)
		}
		if !t {
			continue
		}
		found = append(found, c)
		for _, id := range ids {
			derived[renderDecision(overruleRecord(c, id))] = true
		}
	}
	if len(found) == 0 {
		return recs, nil
	}
	_, lines, _, _ := decisionsSection(s.Body)
	listed := 0
	for _, l := range lines {
		if !derived[decisionText(l)] {
			listed++
		}
	}
	var out []decision
	seen := map[string]bool{}
	add := func(d decision) {
		out = append(out, d)
		if l := renderDecision(d); !seen[l] {
			seen[l] = true
			listed++
		}
	}
	i := 0
	for _, c := range found {
		for ; i < len(recs) && recs[i].CommentID < c.ID; i++ {
			add(recs[i])
		}
		ids, _ := overruleOf(c, listed)
		for _, id := range ids {
			add(overruleRecord(c, id))
		}
	}
	for ; i < len(recs); i++ {
		add(recs[i])
	}
	return out, nil
}

// renderDecision is d's line under the Decisions heading, without its
// bullet and number: "<choice>: <reason> (<by>, <where>)", or for a plan
// assumption, which has no reason, "<assumption> (<by>, plan rev N)", or
// for an overrule "Overruled D3 (<login>, <date>): <its first line>". An
// interviewer's or a planner's own line (decidedLine, thumbLine) reads as
// a run's does. Its text the App didn't write is escaped and defused.
func renderDecision(d decision) string {
	if d.Kind == decisionOverrule {
		return github.Escape(fmt.Sprintf("Overruled D%d (%s, %s): %s", d.Overrules, inline(d.By), d.When, inline(d.Choice)))
	}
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

// decisionText is a line of the Decisions section without its bullet and
// D<n> number.
func decisionText(line string) string {
	return decisionNumRE.ReplaceAllString(strings.TrimPrefix(line, "- "), "")
}

// numberedDecisions are the lines of body's Decisions section with derived
// in it, as decisionsBody numbers them, without bullet or number: its own
// lines first, as written and in order, but for any equal to a derived
// line, then each derived line once. Decision D<n> is the nth.
func numberedDecisions(body string, derived []string) []string {
	_, lines, _, _ := decisionsSection(body)
	var kept []string
	for _, l := range lines {
		if l = decisionText(l); !slices.Contains(derived, l) {
			kept = append(kept, l)
		}
	}
	for _, l := range derived {
		if !slices.Contains(kept, l) {
			kept = append(kept, l)
		}
	}
	return kept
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
	out := sectionBody(body, numberedDecisions(body, derived))
	return out, out != body
}

// sectionBody is body with its Decisions section (decisionsSection) made
// of lines, each numbered "- D<n>. " in order, the one writer of the
// section, for decisionsBody and recordedBody: the section keeps only its
// bullets, so a lone "None." goes. A body with no section gets one after
// its last section, before its trailing marker lines. A body with any
// \r\n line ending, as a human's edit may leave, comes back with \r\n
// ending every line, the section's too, so its endings aren't mixed
// (#951), and one that ends in a line ending still does.
func sectionBody(body string, lines []string) string {
	head, _, tail, _ := decisionsSection(body)
	section := []string{decisionsHeading, ""}
	for i, l := range lines {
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
	if tail == "" && strings.HasSuffix(body, "\n") {
		out += "\n"
	}
	if strings.Contains(body, "\r\n") {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out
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
	if !appBodyText(s, st.AppSlug) {
		return skip("its body isn't the App's text")
	}
	trust := st.trustOnceTrust()
	recs, err := decisionsOf(s, is, st.AppSlug, d.Has, func(login string) (bool, error) { return trust.Trusted(ctx, login) })
	if err != nil && !errors.Is(err, errDecisionsData) {
		return wrap(err)
	}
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

// appBodyText reports whether s's body is the App's text: its last edit is
// the App's, or with none, the App wrote it.
func appBodyText(s *github.Snapshot, appSlug string) bool {
	if e := s.BodyEdit; !e.At.IsZero() {
		return state.IsApp(e.By, appSlug)
	}
	return state.IsApp(s.Author, appSlug)
}

// decisionCount is how many decisions s's Decisions section lists with its
// records of markers in it (numberedDecisions), the IDs an overrule can
// name (overruleOf). Marker data that doesn't read back adds none, with a
// warning.
func decisionCount(s *github.Snapshot, is state.Issue, appSlug string, dirty func(int64) bool) int {
	recs, err := decisionsOf(s, is, appSlug, dirty, nil)
	if err != nil {
		logr.Warnf("#%d: its decisions don't read back, so an overrule is counted against the section's lines without them: %v", s.Number, err)
	}
	var derived []string
	for _, r := range recs {
		derived = append(derived, renderDecision(r))
	}
	return len(numberedDecisions(s.Body, derived))
}

// overrulesFor are the lines of the Overruled decisions section of issue
// s, at is, with dirty content d (contextOverrules, SPEC §12): the
// overrules on s, then those on its parent, when it has one in this repo
// that isn't the digest (SPEC §5.1, #527), each newer than is.Round, the
// latest move's bound, marked new. The parent is the snapshot the daemon
// holds of it, which this pass's poll read again if anything on it
// changed, or else one read now, with its edits read as Dirty does, which
// costs no request when nothing on it was edited, or none for a parent
// gone since s was read. A caller that read the parent already, as the
// planner does for a story's parent.md, passes that read as read, with its
// edits readDirt, which is then the parent, at no request (#960); others
// pass nil. Trust is asked through tc.
func overrulesFor(ctx context.Context, dm *Daemon, s *github.Snapshot, is state.Issue, d Dirt, tc trustCache,
	read *github.Snapshot, readDirt Dirt) ([]string, error) {
	a := dm.Step.Applier
	trusted := func(login string) (bool, error) { return tc.trusted(ctx, github.Author{Login: login}) }
	lines, err := overruleLines(a, s, is, d.Has, trusted, is.Round)
	if err != nil || s.Parent == 0 || s.ParentRepo != "" || dm.digest.has(s.Parent) {
		return lines, err
	}
	ps, pd := read, readDirt
	if ps == nil || ps.Number != s.Parent {
		ps = dm.snaps[s.Parent]
		if ps == nil || dm.stale[s.Parent] {
			switch ps, err = a.Client.Snapshot(ctx, a.Owner, a.Repo, s.Parent); {
			case gone(err):
				logr.Infof("%s/%s#%d: its parent #%d is gone, so its overrules aren't read: %v", a.Owner, a.Repo, s.Number, s.Parent, err)
				return lines, nil
			case err != nil:
				return nil, fmt.Errorf("overrules on its parent: %w", err)
			}
		}
		if pd, err = a.Dirty(ctx, ps, dm.Step.Trust); err != nil {
			return nil, fmt.Errorf("overrules on its parent: read its edits: %w", err)
		}
	}
	more, err := overruleLines(a, ps, state.Derive(ps, a.AppSlug, pd.Has), pd.Has, trusted, is.Round)
	return append(lines, more...), err
}

// overruleLines are the lines of the overrules on s, at is, for
// overrulesFor: "D3 on #N, <decision>, overruled by <login> on <date>:
// <comment>", the decision as numberedDecisions lists it and the
// comment's text on one line, escaped and defused, then " (new since this
// issue's latest move)" for a comment above round. Marker data that
// doesn't read back only leaves its records out, with a warning.
func overruleLines(a *Applier, s *github.Snapshot, is state.Issue, dirty func(int64) bool, trusted func(string) (bool, error), round int64) ([]string, error) {
	recs, err := decisionsOf(s, is, a.AppSlug, dirty, nil)
	if err != nil {
		logr.Warnf("%s/%s#%d: its decisions don't read back, so its overrules are numbered without them: %v", a.Owner, a.Repo, s.Number, err)
	}
	if recs, err = overrules(s, recs, dirty, trusted); err != nil {
		return nil, err
	}
	var derived []string
	for _, r := range recs {
		derived = append(derived, renderDecision(r))
	}
	listed := numberedDecisions(s.Body, derived)
	var lines []string
	for _, r := range recs {
		if r.Kind != decisionOverrule || r.Overrules > len(listed) {
			continue
		}
		line := github.Escape(fmt.Sprintf("D%d on #%d, %s, overruled by %s on %s: %s",
			r.Overrules, s.Number, listed[r.Overrules-1], ivLogin(r.By), r.When, inline(r.Text)))
		if r.CommentID > round {
			line += " (new since this issue's latest move)"
		}
		lines = append(lines, line)
	}
	return lines, nil
}

// contextOverrules is the Overruled decisions section of a run's context
// for lines (overrulesFor), each a bullet, fenced, or "" with none.
func contextOverrules(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return "## Overruled decisions\n\n" + overrulesIntro + "\n\n" + ivFenced("- "+strings.Join(lines, "\n- "))
}

// overrulesIntro introduces the Overruled decisions section.
const overrulesIntro = "Decisions under the Decisions heading of this issue or its parent that a trusted person overruled, " +
	"each with the decision, who overruled it and when, and their comment. The overrule is the owner's direction for this run."

// overrulesRule is the preamble's rule on the Overruled decisions section
// in file.
func overrulesRule(file string) string {
	return "- An `## Overruled decisions` section in " + file + ", when there is one, lists decisions that a trusted person overruled " +
		"on this issue or its parent. Each overrule is the owner's direction for this run: follow it over the decision it names."
}

// RecordDecisions records lines, each one decision as renderDecision
// makes it (decidedLine, thumbLine), under s's body's Decisions heading
// (SPEC §11.1), in one edit of the body, as the section's own lines: after
// the lines it has, numbered next (recordedBody), which a later
// DecisionsVisit keeps with the own lines, before its records
// (numberedDecisions). The interviewer and the planner record this way
// when they decide, before the round or the move that waits on it, on any
// body, the owner's at clarifying too, where DecisionsVisit writes
// nothing. A line the section already has, by its text after the number,
// is skipped, as is one passed twice, and with none left nothing is sent.
// lines are escaped already, as renderDecision makes them. The App's edit
// is sanctioned (state.Sanctioned), so it leaves the body clean.
func (a *Applier) RecordDecisions(ctx context.Context, s *github.Snapshot, lines []string) error {
	body, add := recordedBody(s.Body, lines)
	if len(add) == 0 {
		logr.Debugf("%s/%s#%d: the body has those decisions already", a.Owner, a.Repo, s.Number)
		return nil
	}
	is, _, err := a.Client.Issues.Update(ctx, a.Owner, a.Repo, s.Number, gogithub.UpdateIssueRequest{Body: &body})
	if err != nil {
		return fmt.Errorf("record decisions in the body of %s/%s#%d: %w", a.Owner, a.Repo, s.Number, err)
	}
	s.Body, s.BodyEdit = is.GetBody(), github.Edit{By: github.Author{Login: a.AppSlug + "[bot]", Type: "Bot"}, At: is.GetUpdatedAt().Time}
	logr.Infof("%s/%s#%d: recorded %d decisions in the body: %s", a.Owner, a.Repo, s.Number, len(add), strings.Join(add, "; "))
	return nil
}

// recordedBody is body with lines after its Decisions section's own
// lines, as RecordDecisions places them (sectionBody), and the lines it
// added: each of lines whose text the section hasn't got (decisionText),
// once. With none to add, it's body as it is.
func recordedBody(body string, lines []string) (string, []string) {
	_, have, _, _ := decisionsSection(body)
	var texts, add []string
	for _, l := range have {
		texts = append(texts, decisionText(l))
	}
	for _, l := range lines {
		if !slices.Contains(texts, l) && !slices.Contains(add, l) {
			add = append(add, l)
		}
	}
	if len(add) == 0 {
		return body, nil
	}
	return sectionBody(body, append(texts, add...)), add
}

// decidedLine is a decision the daemon made without asking (SPEC §11.1),
// for RecordDecisions: question, the option it took and why, agent text
// all, by the App appSlug, in the round of role, "interviewer" or
// "planner", that left it out, escaped as renderDecision escapes it:
// "<question> → <option>: <why> (<app>, <role> round <n>, not asked)".
func decidedLine(question, option, why, appSlug, role string, round int) string {
	return renderDecision(decision{Kind: decisionNotAsked, Choice: inline(question) + " → " + inline(option), Reason: why,
		By: appSlug, Where: fmt.Sprintf("%s round %d, not asked", role, round)})
}

// thumbLine is question q's answer taken from login's 👍 on option letter
// in round (SPEC §11.1), for RecordDecisions: "Q<r>.<n> → <letter>.
// <option>: <why> (<login>, 👍 on round <r>)", with why the option's,
// which the 👍 took with it. option and why, agent text, are escaped as
// renderDecision escapes them, and login is defused, so it mentions
// nobody.
func thumbLine(q questionID, letter byte, option, why, login string, round int) string {
	return renderDecision(decision{Kind: decisionThumb, Choice: fmt.Sprintf("%s → %c. %s", q, letter, inline(option)), Reason: why,
		By: defuse(login), Where: fmt.Sprintf("👍 on round %d", round)})
}

// recordImplementation records each of qs's implementation questions
// under s's body's Decisions heading (RecordDecisions), decided by its
// recommended option, for its why, and not asked (SPEC §9.1), before the
// round of role that leaves them out is posted as round.
func (a *Applier) recordImplementation(ctx context.Context, s *github.Snapshot, qs []interviewQuestion, role string, round int) error {
	var lines []string
	for _, q := range qs {
		if q.Kind == kindImplementation {
			lines = append(lines, decidedLine(q.Text, q.Recommended.Text, q.Recommended.Why, a.AppSlug, role, round))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return a.RecordDecisions(ctx, s, lines)
}
