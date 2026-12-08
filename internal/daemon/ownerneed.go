package daemon

import (
	"regexp"
	"strconv"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file counts an issue's owner interventions over its life: each time
// the pipeline waited on the owner, by reason, as the App's markers record
// it. The reasons map onto the digest's waits (waitKind).

// ownerReason is why the pipeline needed the owner.
type ownerReason int

const (
	ownerDirection ownerReason = iota
	ownerGoAhead
	ownerPRReview
	ownerHandoff
	ownerHold
	ownerOverrule
	ownerStateError
	ownerOther
)

// String is r's name for the owner.
func (r ownerReason) String() string {
	switch r {
	case ownerDirection:
		return "direction round"
	case ownerGoAhead:
		return "go-ahead"
	case ownerPRReview:
		return "PR review"
	case ownerHandoff:
		return "hand-off"
	case ownerHold:
		return "hold"
	case ownerOverrule:
		return "overrule"
	case ownerStateError:
		return "state error"
	}
	return "other"
}

// withinTarget reports whether r is a need the pipeline is meant to have:
// a direction round, a go-ahead or a PR review. Every other reason is one
// it should do without.
func (r ownerReason) withinTarget() bool {
	return r == ownerDirection || r == ownerGoAhead || r == ownerPRReview
}

// ownerNeed is one time the pipeline needed the owner: its reason, and a
// key that names it, so a marker recorded again counts once.
type ownerNeed struct {
	Reason ownerReason
	Key    string
}

// ownerCount is the number of needs of each reason.
type ownerCount map[ownerReason]int

// total is the number of needs of every reason.
func (c ownerCount) total() int {
	n := 0
	for _, k := range c {
		n += k
	}
	return n
}

// ownerCountOf counts needs by reason.
func ownerCountOf(needs []ownerNeed) ownerCount {
	c := ownerCount{}
	for _, n := range needs {
		c[n.Reason]++
	}
	return c
}

// ownerNeedsOf returns the owner's needs on s over its life, oldest first,
// from the clean App markers state.Derive reads, open or closed alike:
//   - a question round's move (roundMove) with a round and a question
//     count above 0 is a direction round, keyed q-<round>, whichever stage
//     asked it;
//   - a move into spec-review is a go-ahead, keyed rev-<rev>, or with no
//     rev rev-c<comment id>;
//   - a move into pr-open is a PR review, keyed pr-c<comment id>;
//   - a move into needs-human is a hand-off, keyed handoff-c<comment id>,
//     but for the interviewer's unchanged after a discussion hold from
//     needs-human (handbackThrough), whose hand-off counted already;
//   - a move into held with a reason is a hold, keyed hold-<its cmd, run or
//     event>, or with none hold-c<comment id>, and a notice of a further
//     trigger, but for one on a hold's own comment, one that holds a move
//     into held, is a hold too, keyed notice-<key>;
//   - a posted state error is one, keyed err-<kind>-<key>, and an ack adds
//     nothing;
//   - a move into plan-review, keyed plan-<rev> or plan-c<comment id>, a
//     triage flag, keyed flag-<comment id>, and a follow-up's approval from
//     intake to ready, keyed followup-<cmd>, are other needs;
//   - then each record of an overrule under the body's Decisions heading
//     (ownerOverrules) is an overrule, keyed overrule-<its line>.
//
// A move out of held, into any stage but held, counts nothing, nor does a
// move with by=, a stage set by hand. Of needs with the same key, the first
// counts. It reads only s, so it costs no request.
func ownerNeedsOf(s *github.Snapshot, appSlug string, dirty func(int64) bool) []ownerNeed {
	is := state.Derive(s, appSlug, dirty)
	holds := map[int64]bool{}
	for i, m := range is.Markers {
		if id, ok := is.MarkerComment(i); ok && m.Kind == "transition" && state.Stage(m.Fields["to"]) == state.Held {
			holds[id] = true
		}
	}
	var needs []ownerNeed
	seen := map[string]bool{}
	add := func(r ownerReason, key string) {
		if !seen[key] {
			seen[key] = true
			needs = append(needs, ownerNeed{Reason: r, Key: key})
		}
	}
	for i, m := range is.Markers {
		id, _ := is.MarkerComment(i)
		c := strconv.FormatInt(id, 10)
		switch m.Kind {
		case "error":
			if kind, key := m.Fields["kind"], m.Fields["key"]; kind != "" && key != "" && m.Fields["ack"] == "" {
				add(ownerStateError, "err-"+kind+"-"+key)
			}
		case "triage":
			if m.Fields["verdict"] == triageAsk && id != state.BodyID {
				add(ownerOther, "flag-"+c)
			}
		case "notice":
			if key := m.Fields["key"]; key != "" && !holds[id] {
				add(ownerHold, "notice-"+key)
			}
		case "transition":
			if r, key, ok := ownerMove(is, m, c); ok {
				add(r, key)
			}
		}
	}
	for _, l := range ownerOverrules(s, appSlug, dirty) {
		add(ownerOverrule, "overrule-"+l)
	}
	return needs
}

// ownerOverruleRE is an overrule's record as renderDecision writes it,
// without its bullet and number: "Overruled D3 (<login>, <date>): ...".
var ownerOverruleRE = regexp.MustCompile(`^Overruled D[1-9][0-9]* \(.+, [0-9]{4}-[0-9]{2}-[0-9]{2}\): `)

// ownerOverrules are the records of overrules in s's body's Decisions
// section, in order, each its line as DecisionsVisit writes it, without
// its bullet and number, so a line renumbered keeps its text. The body
// write is an overrule's only record (SPEC §11.1), so they're read only
// from a body that's clean and the App's text (appBodyText): one someone
// else edited or wrote records none.
func ownerOverrules(s *github.Snapshot, appSlug string, dirty func(int64) bool) []string {
	if dirty(state.BodyID) || !appBodyText(s, appSlug) {
		return nil
	}
	_, lines, _, _ := decisionsSection(s.Body)
	var out []string
	for _, l := range lines {
		if t := decisionText(l); ownerOverruleRE.MatchString(t) {
			out = append(out, t)
		}
	}
	return out
}

// ownerMove returns the need that transition m on is, in comment c, records,
// with its key, or false if it records none (ownerNeedsOf).
func ownerMove(is state.Issue, m github.Marker, c string) (ownerReason, string, bool) {
	from, to := state.Stage(m.Fields["from"]), state.Stage(m.Fields["to"])
	if m.Fields["by"] != "" || from == state.Held && to != state.Held {
		return 0, "", false
	}
	if roundMove(m) {
		round, rerr := strconv.Atoi(m.Fields["round"])
		n, nerr := strconv.Atoi(m.Fields["questions"])
		if rerr == nil && nerr == nil && round > 0 && n > 0 {
			return ownerDirection, "q-" + strconv.Itoa(round), true
		}
		return 0, "", false
	}
	switch {
	case to == state.SpecReview:
		return ownerGoAhead, ownerRevKey("rev", m, c), true
	case to == state.PlanReview:
		return ownerOther, ownerRevKey("plan", m, c), true
	case to == state.PROpen:
		return ownerPRReview, "pr-c" + c, true
	case to == state.NeedsHuman && !handbackThrough(m):
		return ownerHandoff, "handoff-c" + c, true
	case to == state.Held && m.Fields["reason"] != "":
		for _, f := range []string{"cmd", "run", "event"} {
			if k := m.Fields[f]; k != "" {
				return ownerHold, "hold-" + k, true
			}
		}
		return ownerHold, "hold-c" + c, true
	case from == state.Intake && to == state.Ready && is.Origin.Verify > 0 && m.Fields["cmd"] != "":
		return ownerOther, "followup-" + m.Fields["cmd"], true
	}
	return 0, "", false
}

// ownerRevKey keys a move that posts a revision: <prefix>-<rev> by its rev,
// a number above 0, or else <prefix>-c<comment id>.
func ownerRevKey(prefix string, m github.Marker, c string) string {
	if rev, err := strconv.Atoi(m.Fields["rev"]); err == nil && rev > 0 {
		return prefix + "-" + strconv.Itoa(rev)
	}
	return prefix + "-c" + c
}
