package node

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
)

// AskKind is the kind of the marker in a comment in which the daemon asks
// for the approval of a revision: <!-- issuedog:ask rev=3 -->. A 👍 on
// that comment approves that revision (docs/roles.md, Approval).
const AskKind = "ask"

// ChildKind is the kind of the marker in the body of a sub-issue the daemon
// opened: <!-- issuedog:child scope=parent --> for one an approved plan
// lists, and scope=own for a follow-up, which waits for adoption
// (docs/planning.md, docs/failures.md).
const ChildKind = "child"

// ChildMarker is the marker for the body of a sub-issue the daemon opens.
func ChildMarker(scope Scope) (string, error) {
	m, err := github.FormatMarker(github.Marker{Kind: ChildKind, Fields: map[string]string{"scope": string(scope)}})
	if err != nil {
		return "", fmt.Errorf("format child marker: %w", err)
	}
	return m, nil
}

// Born reports how a sub-issue the daemon opened starts: with the scope its
// body's marker names. It is false for an issue anyone else opened.
func (n Node) Born() (Scope, bool) {
	if !n.IsApp(n.BodyBy) {
		return "", false // someone edited the body, so its marker isn't the daemon's word
	}
	for _, m := range github.TrustedMarkers(n.Author, n.Body, n.appSlug) {
		if s := Scope(m.Fields["scope"]); m.Kind == ChildKind && (s == ScopeOwn || s == ScopeParent) {
			return s, true
		}
	}
	return "", false
}

// FiledKind is the kind of the marker at the end of an issue the daemon
// filed in another repo for a plan's sub-issue there:
// <!-- issuedog:filed from=owner/name -->, naming the repo it came from.
// The repo filed into treats it as a node that waits only when its config
// lists that repo (docs/nodes.md, Which issues are nodes).
const FiledKind = "filed"

// FiledMarker is the marker for the body of an issue the daemon files in
// another repo from the repo from, as owner/name.
func FiledMarker(from string) (string, error) {
	m, err := github.FormatMarker(github.Marker{Kind: FiledKind, Fields: map[string]string{"from": from}})
	if err != nil {
		return "", fmt.Errorf("format filed marker: %w", err)
	}
	return m, nil
}

// FiledFrom returns the repo, as owner/name, that the daemon filed the
// issue from, as its body's marker names it. It is false for an issue
// anyone else opened, one whose body someone edited since, and one whose
// marker names no owner/name.
func (n Node) FiledFrom() (string, bool) {
	if !n.IsApp(n.BodyBy) {
		return "", false // someone edited the body, so its marker isn't the daemon's word
	}
	for _, m := range github.TrustedMarkers(n.Author, n.Body, n.appSlug) {
		if from := m.Fields["from"]; m.Kind == FiledKind && isRepo(from) {
			return from, true
		}
	}
	return "", false
}

// isRepo reports whether s is exactly owner/name.
func isRepo(s string) bool {
	owner, name, ok := strings.Cut(s, "/")
	return ok && owner != "" && name != "" && !strings.Contains(name, "/")
}

// Node is one issue as the v2 loops see it.
type Node struct {
	Number    int
	Title     string
	Body      string
	Author    github.Author
	Closed    bool
	Parent    int
	Assignees []string
	Labels    []string
	CreatedAt time.Time
	// BodyAt is when the body was written or last edited, and BodyBy who
	// did that: the author, or the last editor.
	BodyAt time.Time
	BodyBy github.Author
	// SummaryID is the summary comment's ID, or 0 for a node that has none
	// yet: a new node.
	SummaryID int64
	Summary   Summary
	// Thread are the node's other comments, oldest first, the daemon's own
	// included.
	Thread []github.Comment

	appSlug string
}

// FromSnapshot reads a node from an issue's snapshot. The first comment by
// the App that holds a record is the summary comment. A summary comment the
// daemon can't read is an error rather than a new node, so a second one is
// never written over it.
func FromSnapshot(s *github.Snapshot, appSlug string) (Node, error) {
	n := Node{
		Number:    s.Number,
		Title:     s.Title,
		Body:      s.Body,
		Author:    s.Author,
		Closed:    s.Closed,
		Parent:    s.Parent,
		Assignees: s.Assignees,
		Labels:    s.Labels,
		CreatedAt: s.CreatedAt,
		BodyAt:    s.CreatedAt,
		BodyBy:    s.Author,
		appSlug:   appSlug,
	}
	if s.BodyEdit.At.After(n.BodyAt) {
		n.BodyAt = s.BodyEdit.At
	}
	if !s.BodyEdit.At.IsZero() {
		n.BodyBy = s.BodyEdit.By // nobody, when GitHub doesn't name the editor
	}
	for _, c := range s.Comments {
		if n.SummaryID == 0 {
			sum, err := ParseSummary(c.Author, c.Body, appSlug)
			switch {
			case err == nil && !c.Edit.At.IsZero() && !n.IsApp(c.Edit.By):
				// Anyone with write access can edit a comment. A record
				// someone else touched is not the daemon's any more, and
				// may claim an approval nobody gave.
				return Node{}, &TamperedError{Issue: s.Number, Comment: c.ID, Editor: c.Edit.By.Login, At: c.Edit.At}
			case err == nil:
				n.SummaryID, n.Summary = c.ID, sum
				continue
			case !errors.Is(err, ErrNoRecord):
				return Node{}, fmt.Errorf("read node #%d: comment %d: %w", s.Number, c.ID, err)
			}
		}
		n.Thread = append(n.Thread, c)
	}
	return n, nil
}

// ErrTampered is the error for a summary comment someone other than the
// daemon edited last. The node is left alone until the comment is deleted,
// which makes the issue a new node (docs/failures.md, Stalled nodes).
var ErrTampered = errors.New("the state record can't be trusted")

// TamperedError is FromSnapshot's error for a summary comment someone other
// than the daemon edited last: which comment, and who edited it when. It
// matches ErrTampered.
type TamperedError struct {
	Issue   int
	Comment int64
	// Editor is the last editor's login, empty when GitHub doesn't name
	// them.
	Editor string
	At     time.Time
}

func (e *TamperedError) Error() string {
	return fmt.Sprintf("read node #%d: its summary comment %d was last edited by %s at %s, not by the daemon: %v",
		e.Issue, e.Comment, e.By(), stamp(e.At), ErrTampered)
}

// Is makes the error match ErrTampered.
func (e *TamperedError) Is(target error) bool { return target == ErrTampered }

// By names the editor for a comment: their @login, or words for an editor
// GitHub doesn't name.
func (e *TamperedError) By() string {
	if e.Editor == "" {
		return "someone GitHub doesn't name"
	}
	return "@" + e.Editor
}

// AppWrote reports whether the comment is the daemon's own words: written
// by the App, and edited by nobody else since. An edit whose editor GitHub
// doesn't name, as for a deleted account, is somebody else's.
func (n Node) AppWrote(c github.Comment) bool {
	return n.IsApp(c.Author) && (c.Edit.At.IsZero() || n.IsApp(c.Edit.By))
}

// IsApp reports whether a is the daemon's own App account.
func (n Node) IsApp(a github.Author) bool {
	return n.appSlug != "" && a.Type == "Bot" && a.Login == n.appSlug+"[bot]"
}

// IsNew reports whether the node has had no turn yet.
func (n Node) IsNew() bool { return n.SummaryID == 0 }

// ThreadEvents are the events the node's own thread holds: its body and
// each comment a human wrote. A comment's time is its last edit's, so an
// edit is a new event. The daemon's own comments and other bots' are no
// events (docs/roles.md, Who is who).
func (n Node) ThreadEvents() []Event {
	var events []Event
	if human(n.BodyBy) {
		events = append(events, Event{
			ID: BodyID(n.Number), Kind: Opened, Author: n.BodyBy.Login, Time: n.BodyAt,
			Text: n.Title + "\n\n" + n.Body,
		})
	}
	for _, c := range n.Thread {
		// The words are their last editor's: anyone with write access can
		// edit another's comment, and must not borrow its author's role.
		by := c.Author
		if !c.Edit.At.IsZero() {
			by = c.Edit.By // nobody, when GitHub doesn't name the editor
		}
		if !human(c.Author) || !human(by) {
			continue
		}
		at := c.CreatedAt
		if c.UpdatedAt.After(at) {
			at = c.UpdatedAt
		}
		if c.Edit.At.After(at) {
			at = c.Edit.At
		}
		events = append(events, Event{
			ID: CommentID(c.ID), Kind: Commented, Author: by.Login, Time: at, Text: c.Body,
		})
	}
	return events
}

// AskComment returns the ID of the newest comment in which the daemon asked
// for the approval of revision rev, or false.
func (n Node) AskComment(rev int) (int64, bool) {
	for i := len(n.Thread) - 1; i >= 0; i-- {
		c := n.Thread[i]
		if !n.AppWrote(c) {
			continue
		}
		for _, m := range github.TrustedMarkers(c.Author, c.Body, n.appSlug) {
			if m.Kind == AskKind && m.Fields["rev"] == strconv.Itoa(rev) {
				return c.ID, true
			}
		}
	}
	return 0, false
}

// AskMarker is the marker for a comment that asks for the approval of
// revision rev.
func AskMarker(rev int) (string, error) {
	m, err := github.FormatMarker(github.Marker{Kind: AskKind, Fields: map[string]string{"rev": strconv.Itoa(rev)}})
	if err != nil {
		return "", fmt.Errorf("format ask marker: %w", err)
	}
	return m, nil
}

// StepLabels returns the labels to add to and remove from the node so that
// it carries exactly its step's label, the urgent label when it is urgent,
// and the subtask label when it is a sub-issue (docs/nodes.md, Labels). The
// subtask label rests on the issue's parent and not on the record, so a new
// node gets it too. A closed node carries none. The labels the daemon set
// before their rename are removed from any node. A kind or drop label is
// left as it is, whatever the record's class and closed_as say.
func (n Node) StepLabels() (add, remove []string) {
	want := map[string]bool{}
	if !n.Closed && !n.IsNew() {
		want[n.Summary.Record.Step.Label()] = true
		if n.Summary.Record.Urgent {
			want[UrgentLabel] = true
		}
	}
	if !n.Closed && n.Parent != 0 {
		want[SubtaskLabel] = true
	}
	have := map[string]bool{}
	for _, l := range n.Labels {
		have[l] = true
	}
	for _, s := range Steps {
		if l := s.Label(); have[l] && !want[l] {
			remove = append(remove, l)
		}
	}
	if have[UrgentLabel] && !want[UrgentLabel] {
		remove = append(remove, UrgentLabel)
	}
	if have[SubtaskLabel] && !want[SubtaskLabel] {
		remove = append(remove, SubtaskLabel)
	}
	for _, s := range Steps {
		if l := OldLabelPrefix + string(s); have[l] {
			remove = append(remove, l)
		}
	}
	if l := OldLabelPrefix + "urgent"; have[l] {
		remove = append(remove, l)
	}
	for _, s := range Steps {
		if l := s.Label(); want[l] && !have[l] {
			add = append(add, l)
		}
	}
	if want[UrgentLabel] && !have[UrgentLabel] {
		add = append(add, UrgentLabel)
	}
	if want[SubtaskLabel] && !have[SubtaskLabel] {
		add = append(add, SubtaskLabel)
	}
	return add, remove
}

func human(a github.Author) bool { return a.Type == "User" && a.Login != "" }
