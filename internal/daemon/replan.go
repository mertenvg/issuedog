package daemon

import (
	"fmt"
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
// since taskRoundBound (roundAccount), last its last attempt's findings,
// not yet posted. At verifying, the implementer's move there ended the
// round's count of failed runs in memory (Runs.apply), so the account
// points to the daemon's log for each.
func replanText(s *github.Snapshot, is state.Issue, attempts int, last string) string {
	return renderReplanNotice(attempts, roundAccount(s, is, taskRoundBound(is), nil, last))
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
