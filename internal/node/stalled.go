package node

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/issuedog/internal/github"
)

// StalledKind is the kind of the marker in a comment in which the daemon
// says it can't go on with a node, and why:
// <!-- issuedog:stalled on=tampered comment=42 asked=olga -->. on names the
// cause, comment the comment it is about, and asked the people the daemon
// assigned for it (docs/failures.md, Stalled nodes).
const StalledKind = "stalled"

// OnTampered is a stalled marker's cause for a summary comment someone other
// than the daemon edited last.
const OnTampered = "tampered"

// StalledMarker is the marker for a comment that says the daemon can't go on
// with a node, for the cause on, about comment, having assigned asked.
func StalledMarker(on string, comment int64, asked []string) (string, error) {
	f := map[string]string{"on": on, "comment": strconv.FormatInt(comment, 10)}
	if len(asked) > 0 {
		f["asked"] = strings.Join(asked, ",")
	}
	m, err := github.FormatMarker(github.Marker{Kind: StalledKind, Fields: f})
	if err != nil {
		return "", fmt.Errorf("format stalled marker: %w", err)
	}
	return m, nil
}

// Stalled finds, among comments, the daemon's own comment whose stalled
// marker names the cause on and comment, and returns the people that marker
// says were assigned. It is false when the daemon hasn't said so yet.
func Stalled(comments []github.Comment, appSlug, on string, comment int64) ([]string, bool) {
	n := Node{appSlug: appSlug}
	id := strconv.FormatInt(comment, 10)
	for _, c := range comments {
		if !n.AppWrote(c) {
			continue
		}
		for _, m := range github.TrustedMarkers(c.Author, c.Body, appSlug) {
			if m.Kind == StalledKind && m.Fields["on"] == on && m.Fields["comment"] == id {
				return askedOf(m), true
			}
		}
	}
	return nil, false
}

// TamperedAsked are the people the daemon assigned, by its stalled comments
// in the thread, because a summary comment of the node's had been edited by
// someone else: the people it unassigns when the node starts over.
func (n Node) TamperedAsked() []string {
	var asked []string
	for _, c := range n.Thread {
		if !n.AppWrote(c) {
			continue
		}
		for _, m := range github.TrustedMarkers(c.Author, c.Body, n.appSlug) {
			if m.Kind != StalledKind || m.Fields["on"] != OnTampered {
				continue
			}
			for _, l := range askedOf(m) {
				if !slices.Contains(asked, l) {
					asked = append(asked, l)
				}
			}
		}
	}
	return asked
}

func askedOf(m github.Marker) []string {
	if m.Fields["asked"] == "" {
		return nil
	}
	return strings.Split(m.Fields["asked"], ",")
}
