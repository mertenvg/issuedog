package work

import (
	"context"
	"fmt"
	"slices"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/node"
)

// unlisted reports whether a ready leaf builds on its parent's approval,
// isn't in its parent's plan, and hasn't been said to stall yet.
func unlisted(n *node.Node, nodes map[int]*node.Node) bool {
	return ready(n) && !covered(n, nodes) && n.Summary.Record.Stalled == ""
}

// recovered reports whether a leaf that stalled as unlisted is covered
// again, whoever is assigned to it.
func recovered(n *node.Node, nodes map[int]*node.Node) bool {
	return !n.IsNew() && !n.Closed && n.Summary.Record.Stalled == node.StalledUnlisted && covered(n, nodes)
}

// stalls says so on each leaf that builds on its parent's approval but isn't
// in its parent's plan, once, and takes back each such leaf that is covered
// again, so the pass can build it (docs/work.md, A leaf its parent's plan
// doesn't list). A failure on one leaf is logged and doesn't hold the
// others back. It reports whether it stalled or took back any leaf.
func (l *Loop) stalls(ctx context.Context, nodes map[int]*node.Node, order []int) bool {
	acted := false
	for _, num := range order {
		if n := nodes[num]; !unlisted(n, nodes) && !recovered(n, nodes) {
			continue
		}
		if !l.Locks.TryLock(num, nil) {
			continue
		}
		n, err := l.restall(ctx, num, nodes)
		l.Locks.Unlock(num)
		if err != nil {
			logr.Errorf("work pass: #%d: %v", num, err)
			continue
		}
		if n != nil {
			nodes[num] = n
			acted = true
		}
	}
	return acted
}

// restall reads the leaf again under its lock, since a turn may have
// changed it, and stalls or takes it back. It returns the leaf as it is
// now, or nil when there was nothing to do.
func (l *Loop) restall(ctx context.Context, number int, nodes map[int]*node.Node) (*node.Node, error) {
	n, err := forge.Node(ctx, l.Forge, l.AppSlug, number)
	if err != nil {
		return nil, err
	}
	switch {
	case unlisted(n, nodes):
		return n, l.stall(ctx, n, nodes)
	case recovered(n, nodes):
		return n, l.unstall(ctx, n)
	}
	return nil, nil
}

// stall assigns the owners to an unlisted leaf and says what is wrong and
// how to put it right. The summary is saved last, so a stall that fails
// halfway is tried again on the next pass.
func (l *Loop) stall(ctx context.Context, n *node.Node, nodes map[int]*node.Node) error {
	roles, err := l.Roles(ctx)
	if err != nil {
		return err
	}
	owners, err := roles.Owners(ctx)
	if err != nil {
		return err
	}
	var add []string
	for _, o := range owners {
		if !slices.Contains(n.Assignees, o) {
			add = append(add, o)
		}
	}
	if len(add) > 0 {
		if err := l.Forge.Assign(ctx, n.Number, add, nil); err != nil {
			return fmt.Errorf("assign: %w", err)
		}
		n.Assignees = append(n.Assignees, add...)
	}
	if _, err := l.Forge.Comment(ctx, n.Number, unlistedNote(n, nodes)); err != nil {
		return fmt.Errorf("comment: %w", err)
	}
	rec := &n.Summary.Record
	rec.Stalled = node.StalledUnlisted
	rec.Asked = slices.Sorted(slices.Values(owners))
	return l.save(ctx, n)
}

// unlistedNote is the comment on a leaf that isn't in its parent's plan.
func unlistedNote(n *node.Node, nodes map[int]*node.Node) string {
	var why string
	p, ok := nodes[n.Parent]
	switch {
	case n.Parent == 0:
		why = "but it isn't a sub-issue of any issue now"
	case !ok || p.IsNew():
		why = fmt.Sprintf("but #%d isn't open or has no plan", n.Parent)
	default:
		why = fmt.Sprintf("but revision %d of #%d's plan doesn't list it", p.Summary.Record.Rev, n.Parent)
	}
	return fmt.Sprintf("This builds on its parent's approval, %s, so it has no approval and I won't build it.\n\n"+
		"An owner, or a codeowner of what it touches, can put it right in one of three ways:\n\n"+
		"- approve its plan here, in a comment or with a 👍 on the [summary](#issuecomment-%d);\n"+
		"- move it back under the issue whose plan lists it;\n"+
		"- revise the parent's plan to list it.\n\n"+
		"I'll build it once one of these is done.", why, n.SummaryID)
}

// unstall takes back a leaf that is covered again: it unassigns the people
// the stall assigned, if they still are, and leaves anyone else.
func (l *Loop) unstall(ctx context.Context, n *node.Node) error {
	rec := &n.Summary.Record
	var remove []string
	for _, a := range rec.Asked {
		if slices.Contains(n.Assignees, a) {
			remove = append(remove, a)
		}
	}
	if len(remove) > 0 {
		if err := l.Forge.Assign(ctx, n.Number, nil, remove); err != nil {
			return fmt.Errorf("unassign: %w", err)
		}
		n.Assignees = slices.DeleteFunc(slices.Clone(n.Assignees), func(a string) bool { return slices.Contains(remove, a) })
	}
	rec.Stalled, rec.Asked = "", nil
	return l.save(ctx, n)
}
