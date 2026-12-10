package work

import (
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/node"
)

// idleEvery is how often the work loop logs its idle line while the counts
// on it stay the same (docs/running.md, Startup).
const idleEvery = 5 * time.Minute

// tally counts the open nodes of an idle pass, and why none was built: those
// that wait on a person, the ready leaves an open issue blocks, and the
// parents that wait on their sub-issues.
type tally struct {
	Open, Person, Blocked, Parents int
}

// count adds the open nodes to the tally. A node counts once: one that
// waits on a person isn't counted again as a parent. The blocked leaves are
// counted as the pass asks about them.
func (t *tally) count(nodes map[int]*node.Node, order []int) {
	children := map[int]bool{} // the parents with an open sub-issue
	for _, num := range order {
		children[nodes[num].Parent] = true
	}
	for _, num := range order {
		n := nodes[num]
		if n.IsNew() || n.Closed {
			continue
		}
		t.Open++
		switch {
		case waitsOnPerson(n, nodes):
			t.Person++
		case n.Summary.Record.Kind == node.Parent && children[n.Number]:
			t.Parents++
		}
	}
}

// waitsOnPerson reports whether a node waits on a person: its agreement is
// neither approved nor covered by its parent's plan, people are assigned to
// it, it waits for adoption, it is stopped, or it is a leaf at review whose
// pull request waits on approval.
func waitsOnPerson(n *node.Node, nodes map[int]*node.Node) bool {
	r := n.Summary.Record
	unapproved := !r.IsApproved() && (r.Scope != node.ScopeParent || !covered(n, nodes))
	return unapproved || len(n.Assignees) > 0 || r.Waiting || r.Stopped ||
		r.Kind == node.Leaf && r.Step == node.Review && r.Covers == ""
}

// idleLog writes the work loop's idle line: on the first idle pass after
// one that did something, when the counts change, and otherwise once every
// idleEvery, so a short loop.idle_sleep doesn't flood the log.
type idleLog struct {
	logged bool
	last   tally
	at     time.Time
}

// log writes the idle line for an idle pass, if it is due.
func (g *idleLog) log(now time.Time, t tally) {
	if g.logged && t == g.last && now.Sub(g.at) < idleEvery {
		return
	}
	logr.Infof("work loop: idle; open nodes: %d, waiting on a person: %d, leaves blocked by an open issue: %d, parents waiting on their sub-issues: %d",
		t.Open, t.Person, t.Blocked, t.Parents)
	g.logged, g.last, g.at = true, t, now
}

// forget follows a pass that did something, so the next idle pass logs.
func (g *idleLog) forget() { g.logged = false }
