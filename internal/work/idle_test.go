package work

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/node"
)

// idleLines are the idle lines logged so far, once logr wrote what is
// queued.
func idleLines(logs *bytes.Buffer) []string {
	logr.Wait()
	var out []string
	for line := range strings.Lines(logs.String()) {
		if _, rest, ok := strings.Cut(line, "work loop: idle; "); ok {
			out = append(out, strings.TrimSpace(rest))
		}
	}
	return out
}

func TestTheIdleLineIsLoggedOncePerInterval(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	w := newWorld(t)
	w.leaf("Unapproved", 0, func(r *node.Record) { r.Approved = 0 })
	w.leaf("Stopped", 0, func(r *node.Record) { r.Stopped = true })
	var logs bytes.Buffer
	logtest.CaptureTo(t, &logs, logr.I)

	start := w.f.Now()
	for range 30 {
		is.False(t, w.pass())
		w.f.Clock = w.f.Clock.Add(9 * time.Second)
	}
	is.Equal(t, []string{"open nodes: 2, waiting on a person: 2, leaves blocked by an open issue: 0, parents waiting on their sub-issues: 0"},
		idleLines(&logs), "one line for the passes within the interval")

	w.f.Clock = start.Add(idleEvery)
	is.False(t, w.pass())
	is.False(t, w.pass())
	is.Len(t, 2, idleLines(&logs), "one more once the interval has passed")

	// The counts change, so the next idle pass says so at once.
	n := w.leaf("Assigned", 0, nil)
	is.NoErr(t, w.f.Assign(context.Background(), n, []string{"wes"}, nil))
	is.False(t, w.pass())
	lines := idleLines(&logs)
	is.Len(t, 3, lines)
	is.Equal(t, "open nodes: 3, waiting on a person: 3, leaves blocked by an open issue: 0, parents waiting on their sub-issues: 0", lines[2])
}

func TestTheIdleLineCountsWhyNothingIsBuilt(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	w := newWorld(t)
	ctx := context.Background()
	w.leaf("Unapproved", 0, func(r *node.Record) { r.Approved = 0 })
	assigned := w.leaf("Assigned", 0, nil)
	is.NoErr(t, w.f.Assign(ctx, assigned, []string{"wes"}, nil))
	w.leaf("Adopt me", 0, func(r *node.Record) { r.Waiting = true })
	w.leaf("Awaits approval", 0, func(r *node.Record) { r.Step, r.PR = node.Review, 7 })
	w.leaf("Approved", 0, func(r *node.Record) { r.Step, r.PR, r.Covers, r.Passed = node.Review, 8, "abc", "abc" })
	blocked := w.leaf("Blocked", 0, nil)
	is.NoErr(t, w.f.Block(ctx, blocked, w.f.Open("olga", "A new issue", "body")))
	parent := w.leaf("Parent", 0, func(r *node.Record) { r.Kind = node.Parent })
	w.f.OpenUnder(parent, "olga", "A new sub-issue", "body")
	var logs bytes.Buffer
	logtest.CaptureTo(t, &logs, logr.I)

	is.False(t, w.pass())
	is.Equal(t, []string{"open nodes: 7, waiting on a person: 4, leaves blocked by an open issue: 1, parents waiting on their sub-issues: 1"}, idleLines(&logs))
}

func TestAPassThatDoesSomethingLogsNoIdleLine(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	w := newWorld(t)
	w.leaf("Stopped", 0, func(r *node.Record) { r.Stopped = true })
	var logs bytes.Buffer
	logtest.CaptureTo(t, &logs, logr.I)
	is.False(t, w.pass())
	is.Len(t, 1, idleLines(&logs))

	w.unlistedLeaf()
	is.False(t, w.pass())
	is.Len(t, 1, idleLines(&logs), "a pass that stalls a leaf logs no idle line")
	is.False(t, w.pass())
	lines := idleLines(&logs)
	is.Len(t, 2, lines, "the first idle pass after it does")

	n := w.leaf("Ready", 0, nil)
	w.buildsOnce()
	is.True(t, w.pass())
	is.Len(t, 2, idleLines(&logs), "a pass that builds a leaf logs no idle line")

	// The counts are those of the last line again, within the interval.
	w.f.SetClosed(n, true)
	is.False(t, w.pass())
	after := idleLines(&logs)
	is.Len(t, 3, after, "the first idle pass after a build logs")
	is.Equal(t, lines[1], after[2])
}
