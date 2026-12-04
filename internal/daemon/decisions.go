package daemon

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
)

// decisionsHeading is the one heading a body's decisions go under (SPEC
// §11.1).
const decisionsHeading = "## Decisions"

// trailerRE is a body line that is only App markers, as a child's origin
// marker is (SPEC §11.6).
var trailerRE = regexp.MustCompile(`^(?:[ \t]*<!--\s*issuedog:[^<>]*-->)+[ \t]*$`)

// RecordDecisions records lines, each one decision's text without its
// leading "- ", as bullets under s's body's Decisions heading (SPEC §11.1),
// in one edit of the body. The first line that is exactly the heading
// holds them: they go after its section's last bullet, or in place of a
// lone "None.". With no such heading, the heading and the bullets go after
// the body's content, before any trailing lines that are only App markers,
// so an origin marker stays the body's last line. A line the body already
// has, verbatim, is skipped, and with none left nothing is sent. lines are
// escaped already, as decidedLine and thumbLine make them. The App's edit
// is sanctioned (state.Sanctioned), so it leaves the body clean.
func (a *Applier) RecordDecisions(ctx context.Context, s *github.Snapshot, lines []string) error {
	have := strings.Split(s.Body, "\n")
	for i, l := range have {
		have[i] = strings.TrimRight(l, "\r")
	}
	var add []string
	for _, l := range lines {
		if b := "- " + l; !slices.Contains(have, b) && !slices.Contains(add, b) {
			add = append(add, b)
		}
	}
	if len(add) == 0 {
		logr.Debugf("%s/%s#%d: the body has those decisions already", a.Owner, a.Repo, s.Number)
		return nil
	}
	body := withDecisions(s.Body, add)
	is, _, err := a.Client.Issues.Update(ctx, a.Owner, a.Repo, s.Number, gogithub.UpdateIssueRequest{Body: &body})
	if err != nil {
		return fmt.Errorf("record decisions in the body of %s/%s#%d: %w", a.Owner, a.Repo, s.Number, err)
	}
	s.Body, s.BodyEdit = is.GetBody(), github.Edit{By: github.Author{Login: a.AppSlug + "[bot]", Type: "Bot"}, At: is.GetUpdatedAt().Time}
	logr.Infof("%s/%s#%d: recorded %d decisions in the body: %s", a.Owner, a.Repo, s.Number, len(add), strings.Join(add, "; "))
	return nil
}

// withDecisions is body with the bullets add under its Decisions heading,
// as RecordDecisions places them. A body with any \r\n line ending, as a
// human's edit may leave, comes back with \r\n ending every line, the
// added ones too, so its endings aren't mixed.
func withDecisions(body string, add []string) string {
	eol := "\n"
	if strings.Contains(body, "\r\n") {
		eol = "\r\n"
	}
	return strings.ReplaceAll(placeDecisions(strings.ReplaceAll(body, "\r\n", "\n"), add), "\n", eol)
}

// placeDecisions is withDecisions of a body whose lines end in \n.
func placeDecisions(body string, add []string) string {
	lines := strings.Split(body, "\n")
	blank := func(i int) bool { return strings.TrimSpace(lines[i]) == "" }
	// end is where the trailing markers, and the blank lines before them,
	// start. A first line that is a marker, as a rewrite's, stays first.
	first := 0
	if trailerRE.MatchString(lines[0]) {
		first = 1
	}
	end := len(lines)
	for end > first && (blank(end-1) || trailerRE.MatchString(lines[end-1])) {
		end--
	}
	h := slices.Index(lines[:end], decisionsHeading)
	if h < 0 {
		return splice(lines, end, append([]string{decisionsHeading, ""}, add...), true)
	}
	stop := end
	if j := slices.IndexFunc(lines[h+1:end], func(l string) bool { return strings.HasPrefix(l, "## ") }); j >= 0 {
		stop = h + 1 + j
	}
	var text []int
	for j := h + 1; j < stop; j++ {
		if !blank(j) {
			text = append(text, j)
		}
	}
	if len(text) == 1 && strings.TrimSpace(lines[text[0]]) == "None." {
		return strings.Join(slices.Concat(lines[:text[0]], add, lines[text[0]+1:]), "\n")
	}
	// at is just after the section's last bullet and its continuation
	// lines, or after its last other text, which a blank line separates.
	at, sep, bullet := h+1, true, false
	for _, j := range text {
		l := lines[j]
		switch {
		case strings.HasPrefix(l, "- "):
			at, sep, bullet = j+1, false, true
		case bullet && (l[0] == ' ' || l[0] == '\t'):
			at = j + 1
		default:
			at, sep, bullet = j+1, true, false
		}
	}
	return splice(lines, at, add, sep)
}

// splice is lines, joined, with add inserted before index at: after a
// blank line when sep is set and the line before isn't one, and before a
// blank line when the line after isn't one.
func splice(lines []string, at int, add []string, sep bool) string {
	var mid []string
	if sep && at > 0 && strings.TrimSpace(lines[at-1]) != "" {
		mid = append(mid, "")
	}
	mid = append(mid, add...)
	if at < len(lines) && strings.TrimSpace(lines[at]) != "" {
		mid = append(mid, "")
	}
	return strings.Join(slices.Concat(lines[:at], mid, lines[at:]), "\n")
}

// decidedLine is a decision the daemon made without asking (SPEC §11.1),
// for RecordDecisions: question, the option it took and why, agent text
// all, escaped.
func decidedLine(question, option, why string) string {
	return github.Escape(fmt.Sprintf("Decided, not asked: %s → %s, because %s (issuedog)", inline(question), inline(option), inline(why)))
}

// thumbLine is question q's answer taken from login's 👍 on option letter
// in round (SPEC §11.1), for RecordDecisions: option, agent text, is
// escaped, and login is defused, so it mentions nobody.
func thumbLine(q questionID, letter byte, option, login string, round int) string {
	return github.Escape(fmt.Sprintf("%s → %c: %s (%s's 👍, round %d)", q, letter, inline(option), defuse(login), round))
}

// recordImplementation records each of qs's implementation questions
// under s's body's Decisions heading (RecordDecisions), decided by its
// recommended option, for its why, and not asked (SPEC §9.1), before the
// round that leaves them out is posted.
func (a *Applier) recordImplementation(ctx context.Context, s *github.Snapshot, qs []interviewQuestion) error {
	var lines []string
	for _, q := range qs {
		if q.Kind == kindImplementation {
			lines = append(lines, decidedLine(q.Text, q.Recommended.Text, q.Recommended.Why))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return a.RecordDecisions(ctx, s, lines)
}
