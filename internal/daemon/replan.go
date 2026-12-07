package daemon

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// fieldReplan is the field of a task's move to planning in place of its
// attempt cap's hand-off (SPEC §7.2, §8.3): replan=1.
const fieldReplan = "replan"

// replanMove reports whether m is a task's move to planning on its first
// attempt cap (SPEC §8.3): from in-progress, for the implementer's failed
// runs (capHandoff), or from verifying, for the checks' findings
// (verifyFindings) or the verifier's (applyChanges), with replan=1. The
// interviewer's plan move, clarifying → planning, carries replan=1 too
// (ivReplanField), but it isn't one.
func replanMove(m github.Marker) bool {
	from := state.Stage(m.Fields["from"])
	return m.Kind == "transition" && (from == state.InProgress || from == state.Verifying) &&
		state.Stage(m.Fields["to"]) == state.Planning && m.Fields[fieldReplan] == "1"
}

// replannedMove reports whether m is the planner's move of a task it
// re-planned (SPEC §7.2, §8.3): planning → ready with replan=1.
func replannedMove(m github.Marker) bool {
	return m.Kind == "transition" && state.Stage(m.Fields["from"]) == state.Planning &&
		state.Stage(m.Fields["to"]) == state.Ready && m.Fields[fieldReplan] == "1"
}

// replanAttempts is the count of attempts of the round that task is's
// latest re-plan move (replanMove) ended, as its notice counts them
// (capHandoff, verifyFindings): the attempt= of the round's last verify
// loop move before it, or limit, loop.max_attempts, if more, as a round
// of failed runs records none. With no re-plan move, it's limit. It reads
// only is, so it costs no request.
func replanAttempts(is state.Issue, limit int) int {
	at := -1
	for i, m := range is.Markers {
		if replanMove(m) {
			at = i
		}
	}
	if at < 0 || at > len(is.MarkerComments) {
		return limit
	}
	before := is
	before.Markers, before.MarkerComments = is.Markers[:at], is.MarkerComments[:at]
	return max(limit, roundAttempts(before, taskRoundBound(before)))
}

// renderReplanned is the comment of the planner's move of a task it
// re-planned to ready (SPEC §7.2): that the task was re-planned, in the
// description above, why, reason, escaped, and that it starts a new round
// at ready. It names nobody, as nothing waits on the owner.
func renderReplanned(reason string) string {
	return github.Escape(strings.Join([]string{
		"I've re-planned this task after its round's attempts failed, and rewritten it in the description above.",
		"Why: " + inline(reason),
		"It starts a new round at `ready`.",
	}, "\n\n"))
}

// replannedBefore reports whether task is was re-planned on an attempt cap
// before: whether any of its markers is a replanMove. Then its next cap
// hands it off, as one task is re-planned once. It reads only is, so it
// costs no request.
func replannedBefore(is state.Issue) bool {
	return slices.ContainsFunc(is.Markers, replanMove)
}

// replanFields are the fields of a re-plan's move, beside its key: seen,
// when above 0, and replan=1.
func replanFields(seen int64) map[string]string {
	fields := map[string]string{fieldReplan: "1"}
	if seen > 0 {
		fields[state.FieldSeen] = strconv.FormatInt(seen, 10)
	}
	return fields
}

// renderReplanNotice is the comment of a task's move to planning on its
// first attempt cap (SPEC §8.3), in the App's words: the task's attempts,
// as many as its round used, failed, so before it's handed to the owner,
// it's re-planned once, with a narrower scope or a different approach,
// and a second cap hands it off; then account, the round's account
// (roundAccount), escaped already; then that the rewritten task starts a
// new round at ready. It names nobody, and has no cc line, as nothing
// waits on the owner.
func renderReplanNotice(attempts int, account string) string {
	parts := []string{
		fmt.Sprintf("This task's %d attempts in this round failed. Before I hand it to the owner, I'm re-planning it once, "+
			"with a narrower scope or a different approach. If the re-planned task reaches its attempt cap too, I'll hand it off.", attempts),
	}
	if account != "" {
		parts = append(parts, account)
	}
	parts = append(parts, "The rewritten task starts a new round at `ready`.")
	return strings.Join(parts, "\n\n")
}

// replanText is renderReplanNotice's comment for task is, as Derive read
// it from s, at the cap after attempts attempts, with the round's account
// since taskRoundBound (roundAccount), failures why each failed run
// failed, as kept past the implementer's move to verifying
// (Runs.accountFailures), and last its last attempt's findings, not yet
// posted.
func replanText(s *github.Snapshot, is state.Issue, attempts int, failures map[int]string, last string) string {
	return renderReplanNotice(attempts, roundAccount(s, is, taskRoundBound(is), failures, last))
}

// The headings and introduction of the planner's attempts.md on a task
// re-planned at its attempt cap (plannerAttempts).
const (
	replanNoticeLabel    = "the re-plan notice, with the round's account"
	plannerAttemptsIntro = "The round of attempts that reached this task's attempt cap: issuedog's re-plan notice, " +
		"which gives what each attempt tried and why it failed, then the findings of each attempt that reached verify, oldest first, " +
		"with issuedog's markers left out."
)

// plannerAttempts is attempts.md for task is, at planning after its
// re-plan, whose snapshot is s: the comment of its latest re-plan move
// (replanMove), the notice with the round's account, then each findings
// comment of that round, the verify loop's moves back with attempt= above
// the round's start as it was before the move (taskRoundBound), oldest
// first, under a heading naming its attempt (findingsLabel). Each is the
// App's comment with its markers left out, fenced and escaped (ivSection).
// It reads only s and is, so it costs no request.
func plannerAttempts(s *github.Snapshot, is state.Issue) string {
	at := -1
	for i, m := range is.Markers {
		if replanMove(m) {
			at = i
		}
	}
	title := "Attempts on #" + strconv.Itoa(s.Number)
	notice, ok := is.MarkerComment(at)
	if !ok {
		return ivFile(title, plannerAttemptsIntro, nil, "None: issuedog finds no re-plan notice on this task.")
	}
	// A prefix of the markers keeps its comment IDs, so the round's start
	// is the one the re-plan's move ended.
	before := is
	before.Markers, before.MarkerComments = is.Markers[:at], is.MarkerComments[:at]
	bound := taskRoundBound(before)
	findings := map[int64]int{}
	for i, m := range before.Markers {
		id, ok := before.MarkerComment(i)
		if ok && id > bound && verifyLoopMove(m) && state.Stage(m.Fields["to"]) == state.InProgress && markerAttempt(m) > 0 {
			findings[id] = markerAttempt(m)
		}
	}
	var sections []string
	for _, c := range s.Comments {
		if c.ID == notice {
			sections = append(sections, ivSection(replanNoticeLabel, ivStripMarkers(c.Body)))
		}
	}
	for _, c := range s.Comments {
		if k, ok := findings[c.ID]; ok {
			sections = append(sections, ivSection(findingsLabel(k), ivStripMarkers(c.Body)))
		}
	}
	return ivFile(title, plannerAttemptsIntro, sections, "")
}

// The re-plan notice's last paragraph (renderReplanNotice), and the start
// of the Choice of the Decisions bullet a re-planned task's body gets
// (planFacts.replanBody).
const (
	replanNoticeEnd    = "The rewritten task starts a new round at `ready`."
	replanChoicePrefix = "Re-planned after the round's "
)

// replanAccount is what task is, from s, holds of its re-plan (SPEC §8.3):
// round1, round one's account, read from the comment holding its latest
// re-plan move (replanMove), the App's notice with its markers left out,
// from its first attempt's bullet up to its last paragraph; and reason,
// why it was re-planned, read from the comment of the planner's latest
// move to ready (replannedMove), its "Why: " paragraph, or, when that
// comment is gone, from the latest bullet of the body's Decisions section
// that names the re-plan, made safe as inline makes it, as a person may
// have edited the body. Either is "" when not found. It reads only s and
// is, so it costs no request.
func replanAccount(s *github.Snapshot, is state.Issue) (round1, reason string) {
	var notice, replanned int64 = -1, -1
	for i, m := range is.Markers {
		id, ok := is.MarkerComment(i)
		switch {
		case ok && replanMove(m):
			notice = id
		case ok && replannedMove(m):
			replanned = id
		}
	}
	for _, c := range s.Comments {
		body := strings.ReplaceAll(ivStripMarkers(c.Body), "\r\n", "\n")
		switch c.ID {
		case notice:
			if i := strings.Index(body, "\n\n- Attempt "); i >= 0 {
				round1 = strings.TrimSpace(strings.TrimSuffix(body[i+2:], replanNoticeEnd))
			}
		case replanned:
			for part := range strings.SplitSeq(body, "\n\n") {
				if why, ok := strings.CutPrefix(part, "Why: "); ok {
					reason = why
				}
			}
		}
	}
	if reason != "" {
		return round1, reason
	}
	_, lines, _, _ := decisionsSection(s.Body)
	for _, line := range lines {
		choice, rest, ok := strings.Cut(decisionText(line), ": ")
		if i := strings.LastIndex(rest, " ("); ok && i > 0 && strings.HasPrefix(choice, replanChoicePrefix) {
			reason = inline(rest[:i])
		}
	}
	return round1, reason
}

// The bold line over the re-plan's reason in a re-planned task's cap
// hand-off, and what it says for a part it doesn't find
// (renderReplanHistory).
const (
	replanHeading = "**The re-plan:**"
	noAccount     = "I find no account of it on this task."
	noReason      = "I find no reason for it on this task."
)

// roundHeadingRE is the bold line over a round's account in a re-planned
// task's cap hand-off (renderReplanHistory): renderRoundAccount's, or the
// one for a round not found.
var roundHeadingRE = regexp.MustCompile(`^\*\*Round \d+(?:, \d+ attempts?)?:\*\*$`)

// renderReplanHistory is the account of a task re-planned on its attempt
// cap that each later cap's hand-off gives after its opening (SPEC §8.3):
// round1, round one's account (replanAccount), under a bold line naming
// the round and its attempts (renderRoundAccount), then reason, why the
// planner re-planned it, under a bold line for the re-plan, then rounds,
// the accounts of the rounds since, round two's first and the latest
// last (replanHistory), each under its own, numbered from 2. A part not
// found says so. Each is the App's own text or escaped already, and the
// hand-off escapes it again (renderHandoff).
func renderReplanHistory(round1, reason string, rounds []string) string {
	round := func(k int, account string) string {
		if account == "" {
			return fmt.Sprintf("**Round %d:**\n\n%s", k, noAccount)
		}
		return renderRoundAccount(k, account)
	}
	why := noReason
	if reason != "" {
		why = "Why: " + reason
	}
	parts := []string{round(1, round1), replanHeading + "\n\n" + why}
	for i, account := range rounds {
		parts = append(parts, round(i+2, account))
	}
	return strings.Join(parts, "\n\n")
}

// replanHistory is renderReplanHistory for task is, from s, with the
// accounts of the rounds since its re-plan that reached their cap before
// (cappedRounds), then latest, the latest round's account.
func replanHistory(s *github.Snapshot, is state.Issue, latest string) string {
	round1, reason := replanAccount(s, is)
	return renderReplanHistory(round1, reason, append(cappedRounds(s, is), latest))
}

// cappedRounds are the accounts of task is's rounds since its latest
// re-plan move (replanMove) that reached their cap, oldest first, from s:
// each read from its cap's hand-off, the attempt cap's (capHandoffMove),
// the verify cap's (verifyCapMove) or the verifier's failed runs'
// (verifierCapMove), as the last round the history it gives
// (lastRoundAccount), or "" when its comment holds none. So a round
// whose cap's hand-off /done or a 👍 ended keeps its number and its
// account in each later cap's hand-off. The verifier's hand-off with no
// round's account, as on a person's head, whose round has no attempt,
// ends no numbered round. It reads only s and is, so it costs no request.
func cappedRounds(s *github.Snapshot, is state.Issue) []string {
	var caps []int64
	verifier := map[int64]bool{}
	for i, m := range is.Markers {
		id, ok := is.MarkerComment(i)
		switch {
		case ok && replanMove(m):
			caps = nil
		case ok && (capHandoffMove(m) || verifyCapMove(m) || verifierCapMove(m)) && !slices.Contains(caps, id):
			caps = append(caps, id)
			verifier[id] = verifierCapMove(m)
		}
	}
	bodies := map[int64]string{}
	for _, c := range s.Comments {
		bodies[c.ID] = c.Body
	}
	var rounds []string
	for _, id := range caps {
		account := lastRoundAccount(ivStripMarkers(bodies[id]))
		if account == "" && verifier[id] {
			continue
		}
		rounds = append(rounds, account)
	}
	return rounds
}

// lastRoundAccount is the account of the last round that the history in
// body gives, body a re-planned task's cap hand-off with its markers left
// out (renderReplanHistory): the lines under the last bold round line
// after the re-plan's, its bullets, their indented lines and the blank
// lines between, up to the first other line. It's "" when body has no
// such history, or its last round says none was found.
func lastRoundAccount(body string) string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	i := slices.Index(lines, replanHeading)
	if i < 0 {
		return ""
	}
	var account []string
	for _, line := range lines[i+1:] {
		switch {
		case roundHeadingRE.MatchString(line):
			account = []string{}
		case account == nil && (line == "" || line == noReason || strings.HasPrefix(line, "Why: ")):
			// The re-plan's reason, before the first round.
		case account == nil:
			return ""
		case line == noAccount:
		case line == "" || strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "  "):
			account = append(account, line)
		default:
			return strings.TrimSpace(strings.Join(account, "\n"))
		}
	}
	return strings.TrimSpace(strings.Join(account, "\n"))
}
