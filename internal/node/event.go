package node

import (
	"cmp"
	"slices"
	"strconv"
	"time"
)

// Stamp is a time to the second, in UTC, as GitHub reports times and as a
// record holds them.
type Stamp struct{ t time.Time }

// At is t as a Stamp.
func At(t time.Time) Stamp { return Stamp{t.UTC().Truncate(time.Second)} }

// Time is s as a time.Time.
func (s Stamp) Time() time.Time { return s.t }

// EventKind says what happened on a node's thread.
type EventKind string

const (
	// Opened: the node's own body, as its author wrote or last edited it.
	Opened EventKind = "opened"
	// Commented: a comment on the node, or on its pull request.
	Commented EventKind = "comment"
	// ThumbsUp: a 👍, on what On names.
	ThumbsUp EventKind = "thumbs_up"
	// Reviewed: a review of the node's pull request, in the state State.
	Reviewed EventKind = "review"
	// ReviewCommented: a comment on a line of the node's pull request.
	ReviewCommented EventKind = "review_comment"
	// ChildClosed and ChildReopened: a sub-issue closed or reopened.
	ChildClosed   EventKind = "child_closed"
	ChildReopened EventKind = "child_reopened"
	// PRClosed: the node's pull request closed without merging.
	PRClosed EventKind = "pr_closed"
)

// What a 👍 can be on, besides a comment, which On names by its event ID.
const (
	OnBody    = "body"
	OnSummary = "summary"
	OnAsk     = "ask"
)

// Event is one thing that happened on a node's thread (docs/turns.md,
// Events).
type Event struct {
	// ID names the event for the record's cursor and for a decision's
	// based_on list: a letter for what it is and GitHub's own ID.
	ID   string
	Kind EventKind
	// Author is the login of whoever caused the event.
	Author string
	// Time is when it happened; for an edited comment, when it was edited.
	Time time.Time
	Text string
	// On is what a 👍 is on: OnBody, OnSummary, OnAsk, or a comment's
	// event ID.
	On string
	// State is a review's state: "approved", "changes_requested" or
	// "commented".
	State string
	// PR says the event is the node's pull request's: a review, a comment
	// on it or on one of its lines, or its closing.
	PR bool
}

// Event IDs, each with GitHub's ID of the thing.
func BodyID(issue int) string         { return "b" + strconv.Itoa(issue) }
func CommentID(id int64) string       { return "c" + strconv.FormatInt(id, 10) }
func ReactionID(id int64) string      { return "r" + strconv.FormatInt(id, 10) }
func ReviewID(id int64) string        { return "v" + strconv.FormatInt(id, 10) }
func ReviewCommentID(id int64) string { return "l" + strconv.FormatInt(id, 10) }
func ChildID(issue int, at Stamp) string {
	return "s" + strconv.Itoa(issue) + "." + strconv.FormatInt(at.t.Unix(), 10)
}
func PRID(pr int) string { return "p" + strconv.Itoa(pr) }

// Unseen returns the events r hasn't handled, oldest first: those after
// r.Seen, and those at r.Seen that r.SeenIDs doesn't list (docs/record.md,
// Rules).
func (r Record) Unseen(events []Event) []Event {
	var out []Event
	for _, e := range events {
		t := At(e.Time).t
		if t.After(r.Seen) || (t.Equal(r.Seen) && !slices.Contains(r.SeenIDs, e.ID)) {
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b Event) int {
		return cmp.Or(a.Time.Compare(b.Time), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// Saw returns r with its cursor moved past events, which it has now handled.
func (r Record) Saw(events []Event) Record {
	for _, e := range events {
		t := At(e.Time).t
		switch {
		case t.After(r.Seen):
			r.Seen, r.SeenIDs = t, []string{e.ID}
		case t.Equal(r.Seen) && !slices.Contains(r.SeenIDs, e.ID):
			r.SeenIDs = append(slices.Clone(r.SeenIDs), e.ID)
		}
	}
	slices.Sort(r.SeenIDs)
	return r
}
