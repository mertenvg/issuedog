package daemon

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// roundAccount is the account of task is's round of attempts that starts
// at bound (taskRoundBound), from s, the issue is is derived from: one
// Markdown bullet per attempt, from 1 to the highest the verify loop's
// moves above bound (verifyLoopMove) or failures name, in order, escaped
// (SPEC §5.1). Each says what the attempt tried and why it failed:
//   - for one whose head reached verifying, the move in with its attempt=,
//     the PR title its pr-text marker holds (prTextMarker), and the
//     findings of the move back with its attempt=, that comment with its
//     markers left out, cut to its first findingChars characters and
//     fenced, or for the last attempt, last, findings not yet posted, when
//     set, cut and fenced the same;
//   - for a run that failed before it committed, why, failures[k] (the
//     run's Lease.PublicFailure, Runs.accountFailures), fenced as the attempt
//     cap's state error quotes it (publicCauseText), or for
//     publicCauseLogged or none kept, that the daemon's log says why.
//
// A marker at or below bound, of an earlier round, is left out. It reads
// only s and is, so it costs no request.
func roundAccount(s *github.Snapshot, is state.Issue, bound int64, failures map[int]string, last string) string {
	into, back := map[int]int64{}, map[int]int64{}
	highest := 0
	for i, m := range is.Markers {
		id, ok := is.MarkerComment(i)
		k := markerAttempt(m)
		if !ok || id <= bound || !verifyLoopMove(m) || k == 0 {
			continue
		}
		if state.Stage(m.Fields["to"]) == state.Verifying {
			into[k] = id
		} else {
			back[k] = id
		}
		highest = max(highest, k)
	}
	for k := range failures {
		highest = max(highest, k)
	}
	bodies := map[int64]string{}
	for _, c := range s.Comments {
		bodies[c.ID] = c.Body
	}
	var bullets []string
	for k := 1; k <= highest; k++ {
		bullet := "- Attempt " + strconv.Itoa(k) + ": "
		id, reached := into[k]
		switch quote := failures[k]; {
		case reached:
			if title, ok := accountTitle(is, id); ok {
				bullet += "the implementer committed a head titled " + title
			} else {
				bullet += "the implementer committed a head, with no PR title kept"
			}
			findings := ""
			if c, ok := back[k]; ok {
				findings = ivStripMarkers(bodies[c])
			}
			if k == highest && last != "" {
				findings = ivStripMarkers(last)
			}
			if findings == "" {
				bullet += ", and its findings aren't on the issue."
				break
			}
			bullet += ", and verify found:\n\n" + indentItem(ivFenced(firstChars(findings, findingChars)))
		case quote == "" || quote == publicCauseLogged:
			bullet += "the run failed before it committed; see the daemon's log for why."
		default:
			bullet += "the run failed before it committed:\n\n" + indentItem(ivFenced(quote))
		}
		bullets = append(bullets, bullet)
	}
	return github.Escape(strings.Join(bullets, "\n\n"))
}

// renderRoundAccount is body, roundAccount's account of a round, under a
// bold line naming round and how many attempts body lists: its bullets,
// the lines that start with "- ", as every other line of each is indented.
func renderRoundAccount(round int, body string) string {
	attempts := 0
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, "- ") {
			attempts++
		}
	}
	noun := "attempts"
	if attempts == 1 {
		noun = "attempt"
	}
	return fmt.Sprintf("**Round %d, %d %s:**\n\n%s", round, attempts, noun, body)
}

// accountTitle is the PR title of the pr-text marker in comment id of is,
// the implementer's move to verifying, as roundAccount gives it: made
// safe as renderCommits makes it (inline), and false when the comment has
// no pr-text marker that reads back, or more than one.
func accountTitle(is state.Issue, id int64) (string, bool) {
	var found []github.Marker
	for i, m := range is.Markers {
		if c, ok := is.MarkerComment(i); ok && c == id && m.Kind == prTextKind {
			found = append(found, m)
		}
	}
	if len(found) != 1 || found[0].Fields["v"] != prTextVersion {
		return "", false
	}
	var d prTextData
	if err := readMarkerData(found[0].Fields["data"], &d); err != nil || d.Title == nil || !oneLine(d.Title.Type) || !oneLine(d.Title.Sentence) {
		return "", false
	}
	return inline(d.Title.Type) + ": " + inline(d.Title.Sentence), true
}

// indentItem indents text's lines to sit inside a list item's bullet,
// "- ", leaving blank lines blank.
func indentItem(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = "  " + line
		}
	}
	return strings.Join(lines, "\n")
}
