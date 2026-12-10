package converse

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/forge/shadow"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/node"
)

// edits is a forge that records which comments EditComment reached.
type edits struct {
	forge.Forge
	ids []int64
}

func (e *edits) EditComment(ctx context.Context, comment int64, body string) error {
	e.ids = append(e.ids, comment)
	return e.Forge.EditComment(ctx, comment, body)
}

// tampered sets up carl's node with a summary comment wes edited to claim
// olga's approval, and returns it, the summary comment's ID and its body.
func tampered(t *testing.T, w *world) (int, int64, string) {
	t.Helper()
	n := w.f.Open("carl", "Sign in", "Please add sign-in.")
	w.script(n, interpret.Decision{Decision: interpret.None})
	w.pass()
	nd := w.node(n)
	nd.Summary.Record.Approved, nd.Summary.Record.By = nd.Summary.Record.Rev, "olga"
	forged, err := nd.Summary.Render()
	is.NoErr(t, err)
	w.f.Rewrite(nd.SummaryID, "wes", forged)
	return n, nd.SummaryID, forged
}

func stalledComments(w *world, n int) []string {
	var out []string
	for _, c := range w.f.AppComments(n) {
		if strings.Contains(c, "issuedog:stalled") {
			out = append(out, c)
		}
	}
	return out
}

// A summary comment someone else edited: the daemon says so once and
// assigns the owners, and starts the node over once the comment is gone.
func TestATamperedSummaryIsSaidOnceAndStartsOverWhenDeleted(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	spy := &edits{Forge: w.f}
	w.loop.Forge = spy
	n, sum, forged := tampered(t, w)
	is.NoErr(t, w.f.Assign(ctx, n, []string{"carl"}, nil)) // by hand
	w.f.Log, spy.ids = nil, nil

	is.Equal(t, 0, w.pass(), "no turn on a tampered node")
	is.Equal(t, []string{fmt.Sprintf("assign #%d +[olga] -[]", n), fmt.Sprintf("comment #%d", n)}, w.f.Log)
	is.Equal(t, []string{"carl", "olga"}, w.f.Issue(n).Assignees)
	said := w.last(n)
	is.Contains(t, said, "I've stopped working on this issue")
	is.Contains(t, said, fmt.Sprintf("[summary comment](#issuecomment-%d)", sum))
	is.Contains(t, said, "edited by @wes")
	is.Contains(t, said, "can't trust the record")
	is.Contains(t, said, "delete that comment")
	is.Contains(t, said, "start this issue over from Discuss")
	is.Contains(t, said, fmt.Sprintf("<!-- issuedog:stalled asked=olga comment=%d on=tampered -->", sum))

	// Later passes say nothing more and assign nobody, though olga took
	// herself off.
	is.NoErr(t, w.f.Assign(ctx, n, nil, []string{"olga"}))
	w.f.Log = nil
	is.Equal(t, 0, w.pass())
	is.Equal(t, 0, w.pass())
	is.Len(t, 0, w.f.Log)
	is.Len(t, 1, stalledComments(w, n), "one comment in three passes")
	is.Equal(t, []string{"carl"}, w.f.Issue(n).Assignees)

	// The tampered comment is never edited.
	is.Len(t, 0, spy.ids)
	for _, c := range w.f.Issue(n).Comments {
		if c.ID == sum {
			is.Equal(t, forged, c.Body)
		}
	}

	// Deleting it starts the node over: a new summary, a turn that reads
	// the thread again, and olga, whom the marker names, unassigned.
	is.NoErr(t, w.f.Assign(ctx, n, []string{"olga"}, nil))
	w.f.Delete(sum)
	w.f.Log = nil
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Len(t, 1, turn.Events)
		is.Equal(t, "Sign in\n\nPlease add sign-in.", turn.Events[0].Text)
		return interpret.Decision{Decision: interpret.None}
	})
	is.Equal(t, 1, w.pass())
	is.Equal(t, fmt.Sprintf("assign #%d +[] -[olga]", n), w.f.Log[0])
	is.Equal(t, fmt.Sprintf("comment #%d", n), w.f.Log[1])
	is.Equal(t, []string{"carl"}, w.f.Issue(n).Assignees, "carl, whom the daemon didn't assign, stays")
	nd := w.node(n)
	is.True(t, nd.SummaryID != sum)
	is.Equal(t, node.Discuss, nd.Summary.Record.Step)
	is.False(t, nd.Summary.Record.IsApproved())
	is.Len(t, 1, stalledComments(w, n))
	is.NotContains(t, strings.Join(w.f.Log, "\n"), "+[olga]", "nobody is assigned again")
	for _, id := range spy.ids {
		is.True(t, id != sum, "no edit reaches the tampered comment")
	}
	is.Equal(t, 0, w.pass())
}

// A tampered node in a shadow run: the loop logs what it would say and
// writes nothing.
func TestAShadowRunSaysWhatItWouldOnATamperedNode(t *testing.T) {
	w := newWorld(t)
	n, _, _ := tampered(t, w)
	w.f.Log = nil
	w.loop.Forge = &shadow.Forge{Real: w.f, AppSlug: slug}

	var logs bytes.Buffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	is.Equal(t, 0, w.pass())
	is.Equal(t, 0, w.pass())
	stop()
	is.Equal(t, 1, strings.Count(logs.String(), fmt.Sprintf("shadow: would comment on #%d", n)), logs.String())
	is.Equal(t, 1, strings.Count(logs.String(), fmt.Sprintf("shadow: would add the assignees olga to #%d", n)), logs.String())
	is.Len(t, 0, w.f.Log, "nothing was written to the repo")
	is.Len(t, 0, stalledComments(w, n))
}
