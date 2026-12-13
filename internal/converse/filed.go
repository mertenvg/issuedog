package converse

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/node"
)

// unfinished is an issue filed in another repo for a sub-issue of a
// parent's plan that was closed without the work: closed as not planned,
// gone, moved, or unreadable, when err says why.
type unfinished struct {
	child node.Child
	state forge.IssueState
	err   error
}

// stallFiled says on a parent at Build, once, that an issue filed in
// another repo for a sub-issue of its plan was closed without the work,
// and assigns the owners; and takes back a parent that stalled so once
// none of its filed issues is in such a state any more. The local
// sub-issues after such an issue stay held by the work loop either way
// (docs/failures.md, A filed issue closed without the work).
func (p *pass) stallFiled(ctx context.Context, n *node.Node) error {
	rec := n.Summary.Record
	if rec.Kind != node.Parent || rec.Step != node.Build || rec.Stopped || rec.Stalled != "" && rec.Stalled != node.StalledFiled {
		return nil
	}
	gone := p.unfinished(ctx, n)
	switch {
	case len(gone) > 0 && rec.Stalled == "":
	case len(gone) == 0 && rec.Stalled == node.StalledFiled:
	default:
		// Said already, or nothing to say: nothing is written and nobody
		// assigned, whoever is assigned by now.
		return nil
	}
	fresh, err := p.lock(ctx, n)
	if err != nil || !fresh {
		return err
	}
	defer p.Locks.Unlock(n.Number)
	if len(gone) > 0 {
		return p.sayFiled(ctx, n, gone)
	}
	return p.unstallFiled(ctx, n)
}

// unfinished reads the state of each issue filed for a sub-issue of n's
// plan and returns those closed without the work. A failed read counts as
// one: the daemon can't tell the work is coming.
func (p *pass) unfinished(ctx context.Context, n *node.Node) []unfinished {
	var out []unfinished
	for _, c := range n.Summary.Agreement.Children {
		if c.Repo == "" || c.Filed == "" {
			continue
		}
		state, err := p.filedState(ctx, c.Filed)
		if err != nil {
			logr.Errorf("conversation pass: #%d: the state of %s can't be read: %v", n.Number, c.Filed, err)
		}
		if err != nil || state == forge.StateNotPlanned || state == forge.StateGone || state == forge.StateMoved {
			out = append(out, unfinished{child: c, state: state, err: err})
		}
	}
	return out
}

// sayFiled assigns the owners who aren't assigned yet, posts the one
// comment, and saves the record with stalled=filed and the owners as
// asked. The summary is saved last, so a stall that fails halfway is tried
// again on the next pass.
func (p *pass) sayFiled(ctx context.Context, n *node.Node, gone []unfinished) error {
	owners, err := p.roles.Owners(ctx)
	if err != nil {
		return err
	}
	owners = slices.Sorted(slices.Values(owners))
	var add []string
	for _, l := range owners {
		if !slices.Contains(n.Assignees, l) {
			add = append(add, l)
		}
	}
	if len(add) > 0 {
		if err := p.Forge.Assign(ctx, n.Number, add, nil); err != nil {
			return fmt.Errorf("assign: %w", err)
		}
		n.Assignees = append(n.Assignees, add...)
	}
	if _, err := p.Forge.Comment(ctx, n.Number, p.filedNote(ctx, gone)); err != nil {
		return fmt.Errorf("comment: %w", err)
	}
	sum := n.Summary
	sum.Record.Stalled, sum.Record.Asked = node.StalledFiled, owners
	return p.save(ctx, n, sum)
}

// unstallFiled takes back a parent none of whose filed issues is closed
// without the work any more, as after one was reopened: it unassigns the
// people the stall assigned, if they still are, and leaves anyone else.
func (p *pass) unstallFiled(ctx context.Context, n *node.Node) error {
	sum := n.Summary
	var remove []string
	for _, l := range sum.Record.Asked {
		if slices.Contains(n.Assignees, l) {
			remove = append(remove, l)
		}
	}
	if len(remove) > 0 {
		if err := p.Forge.Assign(ctx, n.Number, nil, remove); err != nil {
			return fmt.Errorf("unassign: %w", err)
		}
		n.Assignees = slices.DeleteFunc(slices.Clone(n.Assignees), func(l string) bool { return slices.Contains(remove, l) })
	}
	sum.Record.Stalled, sum.Record.Asked = "", nil
	return p.save(ctx, n, sum)
}

// save writes sum as n's summary comment.
func (p *pass) save(ctx context.Context, n *node.Node, sum node.Summary) error {
	body, err := sum.Render()
	if err != nil {
		return err
	}
	if err := p.Forge.EditComment(ctx, n.SummaryID, body); err != nil {
		return fmt.Errorf("edit the summary: %w", err)
	}
	n.Summary = sum
	return nil
}

// filedNote is the comment on a parent whose filed issues in gone were
// closed without the work: what became of each, what stays blocked, and
// the three ways out.
func (p *pass) filedNote(ctx context.Context, gone []unfinished) string {
	var b strings.Builder
	if len(gone) == 1 {
		b.WriteString("The issue filed in another repo for a sub-issue of this plan was closed without the work:\n\n")
	} else {
		b.WriteString("Issues filed in other repos for sub-issues of this plan were closed without the work:\n\n")
	}
	for _, u := range gone {
		ref := "`" + strings.ReplaceAll(u.child.Filed, "`", "'") + "`"
		if repo, number, ok := node.ParseFiled(u.child.Filed); ok {
			ref = "[" + u.child.Filed + "](" + node.IssueURL(repo, number) + ")"
		}
		fmt.Fprintf(&b, "- %s **%s** %s.\n", ref, strings.Join(strings.Fields(u.child.Title), " "), p.became(ctx, u))
	}
	it := "it"
	if len(gone) > 1 {
		it = "them"
	}
	fmt.Fprintf(&b, "\nThe sub-issues here that come after %s stay blocked until the plan changes, and I won't check this issue's outcome until then.\n\n", it)
	b.WriteString("An owner, or a codeowner of what this touches, can put it right by revising the plan in one of three ways:\n\n" +
		"- drop the sub-issue from the plan;\n" +
		"- file it again: keep it in the plan under a new title, or in another repo, and I'll file a new issue for it once the revision is approved;\n" +
		"- do the work here: make it a sub-issue of this repo, with no `repo`.")
	return github.Escape(b.String())
}

// became says what became of an unfinished issue. A moved issue's new repo
// is read for it; one that can't be read is logged, and said as another
// repo.
func (p *pass) became(ctx context.Context, u unfinished) string {
	switch {
	case u.err != nil:
		return "couldn't be read: " + u.err.Error()
	case u.state == forge.StateNotPlanned:
		return "was closed as not planned"
	case u.state == forge.StateGone:
		return "can't be found: it was deleted, or I can't see it any more"
	}
	repo, number, _ := node.ParseFiled(u.child.Filed)
	to, err := p.Others.MovedTo(ctx, repo, number)
	if err != nil || to == "" {
		if err != nil {
			logr.Errorf("conversation pass: where %s was moved to can't be read: %v", u.child.Filed, err)
		}
		return "was moved to another repo"
	}
	return "was moved to `" + strings.ReplaceAll(to, "`", "'") + "`"
}
