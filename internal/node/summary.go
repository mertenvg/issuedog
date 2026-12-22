package node

import (
	"errors"
	"fmt"
	"strings"

	"github.com/mertenvg/issuedog/internal/github"
)

// MaxComment is the longest comment GitHub accepts, in characters.
const MaxComment = 65536

// ErrTooLong is wrapped by Render's error for a summary GitHub wouldn't
// accept, so the caller can ask for a shorter agreement.
var ErrTooLong = errors.New("the summary is longer than a comment may be")

// ErrNoRecord is ParseSummary's error for a comment that holds no node
// record: any comment but a summary comment.
var ErrNoRecord = errors.New("no node record")

// Summary is a node's summary comment: the agreement humans read and the
// record the daemon reads (docs/record.md).
type Summary struct {
	Agreement Agreement
	Record    Record
}

// Text is the summary as humans read it, without the hidden markers.
func (s Summary) Text() string {
	var b strings.Builder
	a := s.Agreement
	section(&b, "Outcome", orNone(a.Outcome, "_Not agreed yet._"))
	section(&b, "Done when", list(a.DoneWhen, "_Not agreed yet._"))
	section(&b, "Plan", s.plan())
	section(&b, "Open questions", list(a.Questions, "_None._"))
	b.WriteString("---\n" + s.status() + "\n")
	return b.String()
}

// Render is the summary comment's body. The visible text is written from
// the agreement and the record, which follow it as hidden markers, so the
// two never disagree.
func (s Summary) Render() (string, error) {
	var b strings.Builder
	b.WriteString("## Summary\n\n" + s.Text() + "\n")
	for _, f := range []func() (string, error){s.Agreement.marker, s.Record.Marker} {
		m, err := f()
		if err != nil {
			return "", fmt.Errorf("render summary: %w", err)
		}
		b.WriteString(m + "\n")
	}
	if n := len([]rune(b.String())); n > MaxComment {
		return "", fmt.Errorf("render summary: %d characters: %w", n, ErrTooLong)
	}
	return b.String(), nil
}

func section(b *strings.Builder, title, text string) {
	b.WriteString("### " + title + "\n\n" + text + "\n\n")
}

func orNone(text, none string) string {
	if strings.TrimSpace(text) == "" {
		return none
	}
	return visible(text)
}

func list(items []string, none string) string {
	if len(items) == 0 {
		return none
	}
	var lines []string
	for _, it := range items {
		lines = append(lines, "- "+oneLine(it))
	}
	return strings.Join(lines, "\n")
}

// plan is the Plan section: a parent's sub-issues, or a leaf's approach and
// paths.
func (s Summary) plan() string {
	a := s.Agreement
	var parts []string
	if strings.TrimSpace(a.Approach) != "" {
		parts = append(parts, visible(a.Approach))
	}
	if len(a.Children) > 0 {
		var lines []string
		for i, c := range a.Children {
			line := fmt.Sprintf("%d. ", i+1)
			if c.Repo != "" {
				lines = append(lines, external(line, c))
				continue
			}
			if c.Number != 0 {
				line += fmt.Sprintf("#%d ", c.Number)
			}
			line += "**" + oneLine(c.Title) + "**: " + oneLine(c.Outcome)
			if len(c.After) > 0 {
				line += " _(after " + oneLine(strings.Join(c.After, "; ")) + ")_"
			}
			if len(c.BlockedBy) > 0 {
				line += " _(blocked by " + dependencies(c.BlockedBy) + ")_"
			}
			lines = append(lines, line)
		}
		parts = append(parts, strings.Join(lines, "\n"))
	}
	if a.PRTitle != "" {
		parts = append(parts, "Pull request: `"+code(a.PRTitle)+"`")
	}
	if len(a.BlockedBy) > 0 {
		parts = append(parts, "Blocked by: "+dependencies(a.BlockedBy))
	}
	if len(a.Paths) > 0 {
		var ps []string
		for _, p := range a.Paths {
			ps = append(ps, "`"+code(p)+"`")
		}
		parts = append(parts, "Touches: "+strings.Join(ps, ", "))
	}
	if len(parts) == 0 {
		return "_Not planned yet._"
	}
	return strings.Join(parts, "\n\n")
}

// dependencies are a BlockedBy list as the Plan section shows it: each #N
// as it is, which GitHub links, and each owner/name#N linked to its issue.
func dependencies(refs []string) string {
	var out []string
	for _, ref := range refs {
		switch repo, n, ok := ParseDependency(ref); {
		case !ok:
			out = append(out, "`"+code(ref)+"`")
		case repo == "":
			out = append(out, fmt.Sprintf("#%d", n))
		default:
			out = append(out, "["+visible(ref)+"]("+IssueURL(repo, n)+")")
		}
	}
	return strings.Join(out, ", ")
}

// external is the Plan section's entry for a sub-issue in another repo,
// numbered by prefix. Until it is filed, the entry shows the repo, the
// title, and the outcome and done-when list word for word as FiledBody
// files them, so an approval covers that text; once filed, it links to
// the issue.
func external(prefix string, c Child) string {
	after := ""
	if len(c.After) > 0 {
		after = " _(after " + oneLine(strings.Join(c.After, "; ")) + ")_"
	}
	if c.Filed != "" {
		ref := "`" + code(c.Filed) + "`"
		if repo, n, ok := ParseFiled(c.Filed); ok {
			ref = "[" + visible(c.Filed) + "](" + IssueURL(repo, n) + ")"
		}
		return prefix + ref + " **" + oneLine(c.Title) + "**: " + oneLine(c.Outcome) + after
	}
	indent := strings.Repeat(" ", len(prefix))
	var b strings.Builder
	b.WriteString(prefix + "In `" + code(c.Repo) + "`, to be filed: **" + oneLine(c.Title) + "**" + after + "\n")
	for l := range strings.Lines(c.outcome()) {
		b.WriteString("\n")
		if l = strings.TrimRight(l, "\n"); strings.TrimSpace(l) != "" {
			b.WriteString(indent + l)
		}
	}
	if len(c.DoneWhen) > 0 {
		b.WriteString("\n\n" + indent + "Done when:\n")
		for _, d := range c.doneWhen() {
			b.WriteString("\n" + indent + "- " + d)
		}
	}
	return b.String()
}

// FiledBody is the body of the issue filed in another repo for c: its
// outcome, its done-when list and marker, and nothing else. The summary's
// Plan section shows the same outcome and list before it is filed.
func (c Child) FiledBody(marker string) string {
	var b strings.Builder
	b.WriteString(c.outcome() + "\n")
	if len(c.DoneWhen) > 0 {
		b.WriteString("\n### Done when\n\n")
		for _, d := range c.doneWhen() {
			b.WriteString("- " + d + "\n")
		}
	}
	return b.String() + "\n" + marker + "\n"
}

// outcome and doneWhen are c's outcome and done-when items as an issue
// filed for it says them: escaped, so no marker in them is ever read, and
// not collapsed onto one line.
func (c Child) outcome() string { return visible(c.Outcome) }

func (c Child) doneWhen() []string {
	var out []string
	for _, d := range c.DoneWhen {
		out = append(out, visible(d))
	}
	return out
}

// status is the one line that says where the node is.
func (s Summary) status() string {
	r := s.Record
	parts := []string{"Step: **" + string(r.Step) + "**"}
	if r.Kind != Unplanned {
		parts = append(parts, string(r.Kind))
	}
	parts = append(parts, fmt.Sprintf("revision %d", r.Rev))
	switch {
	case r.IsApproved() && r.By != "":
		parts = append(parts, "approved by @"+r.By)
	case r.IsApproved():
		parts = append(parts, "approved")
	case r.Scope == ScopeParent:
		parts = append(parts, "covered by the parent's approval")
	default:
		parts = append(parts, "not approved yet")
	}
	if len(r.Asked) > 0 {
		parts = append(parts, "waiting on @"+strings.Join(r.Asked, ", @"))
	}
	if r.Waiting {
		parts = append(parts, "waiting for an owner's or codeowner's 👍 on the issue")
	}
	if r.Stopped {
		parts = append(parts, "stopped")
	}
	if r.Stalled != "" {
		parts = append(parts, "stalled: "+r.Stalled)
	}
	if r.Urgent {
		parts = append(parts, "urgent")
	}
	if r.PR != 0 {
		parts = append(parts, fmt.Sprintf("pull request #%d", r.PR))
	}
	return strings.Join(parts, " · ")
}

// visible is text as the summary shows it: no marker in it is ever read.
func visible(text string) string { return github.Escape(strings.TrimSpace(text)) }

// oneLine is text on one line, for a list item.
func oneLine(text string) string { return visible(strings.Join(strings.Fields(text), " ")) }

// code is text for a code span: backticks would end the span.
func code(text string) string { return strings.ReplaceAll(oneLine(text), "`", "'") }

// ParseSummary reads a summary back from a comment. Only the App's own
// comment counts: a record anyone else wrote is ignored (docs/record.md,
// Rules). A comment without a record gives ErrNoRecord.
func ParseSummary(author github.Author, body, appSlug string) (Summary, error) {
	var (
		s         Summary
		rec, agre bool
	)
	for _, m := range github.TrustedMarkers(author, body, appSlug) {
		switch m.Kind {
		case RecordKind:
			r, err := ParseRecord(m)
			if err != nil {
				return Summary{}, fmt.Errorf("parse summary: %w", err)
			}
			s.Record, rec = r, true
		case AgreementKind:
			a, err := parseAgreement(m)
			if err != nil {
				return Summary{}, fmt.Errorf("parse summary: %w", err)
			}
			s.Agreement, agre = a, true
		}
	}
	if !rec {
		return Summary{}, ErrNoRecord
	}
	if !agre {
		return Summary{}, fmt.Errorf("parse summary: a record without an agreement")
	}
	return s, nil
}

// Revise returns s with the agreement a. When a changes the terms, the
// revision goes up by one, the approval is cleared and the attempt count
// starts again; a change to the open questions alone keeps the revision
// (docs/record.md, Rules).
func (s Summary) Revise(a Agreement, now Stamp) Summary {
	if !s.Agreement.SameTerms(a) {
		s.Record.Rev++
		s.Record.Changed = now.Time()
		s.Record.Approved, s.Record.By = 0, ""
		s.Record.Attempt = 0
	}
	s.Agreement = a
	return s
}
