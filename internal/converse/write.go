package converse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/node"
)

// write carries a change out: the links of dropped dependencies removed,
// the sub-issues or a leaf's dependencies linked, then the one comment,
// the assignees, the kind and drop labels, the summary, the other labels,
// and last a close. The summary is
// edited after everything it records, so a crash before it leaves the
// events new and the turn is taken again (docs/turns.md, A turn).
func (p *pass) write(ctx context.Context, n *node.Node, c *change) error {
	rec := &c.sum.Record
	if err := p.unlinks(ctx, c); err != nil {
		return err
	}
	if c.split {
		if err := p.split(ctx, n, c); err != nil {
			return err
		}
	}
	if c.link {
		if err := p.links(ctx, n, c); err != nil {
			return err
		}
	}

	// Who has to act next.
	var want []string
	switch {
	case c.close:
	case rec.Waiting:
		owners, err := p.roles.Owners(ctx)
		if err != nil {
			return err
		}
		want = owners
	case len(c.sum.Agreement.Questions) > 0 || len(c.askees) > 0:
		want = c.askees
		if len(want) == 0 {
			want = rec.Asked
		}
	case c.ask || awaitsApproval(*rec):
		approvers, err := p.roles.Approvers(ctx, c.sum.Agreement.Paths)
		if err != nil {
			return err
		}
		want = approvers
	}
	want = slices.Clone(want)
	if rec.Stalled != "" && !c.close {
		// The loop that stalled the node assigned them, and unassigns them
		// when it goes on.
		for _, l := range rec.Asked {
			if !slices.Contains(want, l) {
				want = append(want, l)
			}
		}
	}
	slices.Sort(want)

	say := slices.Clone(c.say)
	if qs := c.sum.Agreement.Questions; len(qs) > 0 && len(say) > 0 || len(qs) > 0 && !slices.Equal(qs, n.Summary.Agreement.Questions) {
		var b strings.Builder
		b.WriteString("**Open questions**\n")
		for i, q := range qs {
			fmt.Fprintf(&b, "\n%d. %s", i+1, github.Escape(q))
		}
		say = append(say, b.String())
	}
	if c.ask {
		m, err := node.AskMarker(rec.Rev)
		if err != nil {
			return err
		}
		say = append(say, fmt.Sprintf(
			"Revision %d of the plan is in the [summary](#issuecomment-%d). Approve it with a 👍 on this comment or on the summary, or tell me what to change.\n\n%s",
			rec.Rev, n.SummaryID, m))
	}
	if err := p.say(ctx, n, c, strings.Join(say, "\n\n")); err != nil {
		return err
	}
	if c.parentNote != "" && n.Parent != 0 {
		note := fmt.Sprintf("A note from #%d: %s", n.Number, c.parentNote)
		if _, err := p.Forge.Comment(ctx, n.Parent, note); err != nil {
			return fmt.Errorf("note on the parent: %w", err)
		}
	}

	// Only people the daemon assigned are unassigned.
	var add, remove []string
	for _, l := range want {
		if !slices.Contains(n.Assignees, l) {
			add = append(add, l)
		}
	}
	for _, l := range rec.Asked {
		if !slices.Contains(want, l) && slices.Contains(n.Assignees, l) {
			remove = append(remove, l)
		}
	}
	if len(add)+len(remove) > 0 {
		if err := p.Forge.Assign(ctx, n.Number, add, remove); err != nil {
			return fmt.Errorf("assign: %w", err)
		}
	}
	rec.Asked = want

	// The kind label is added on the pass that records the class, and the
	// drop label on the pass that records why the node is dropped, in one
	// call. Neither is touched again (docs/nodes.md, Labels).
	var labels []string
	if l := string(rec.Class); l != "" && n.Summary.Record.Class == "" && !slices.Contains(n.Labels, l) {
		labels = append(labels, l)
	}
	if l := string(rec.ClosedAs); l != "" && n.Summary.Record.ClosedAs == "" && !slices.Contains(n.Labels, l) {
		labels = append(labels, l)
	}
	if len(labels) > 0 {
		if err := p.Forge.Label(ctx, n.Number, labels, nil); err != nil {
			return fmt.Errorf("label: %w", err)
		}
	}

	body, err := c.sum.Render()
	if err != nil {
		return err
	}
	if err := p.Forge.EditComment(ctx, n.SummaryID, body); err != nil {
		return fmt.Errorf("edit the summary: %w", err)
	}
	n.Summary = c.sum

	for _, d := range c.dropped {
		if err := p.dropChild(ctx, n, d); err != nil {
			return err
		}
	}
	if c.close {
		if !c.done {
			if err := p.closeDescendants(ctx, n.Number); err != nil {
				return err
			}
			if err := p.retire(ctx, n); err != nil {
				return err
			}
		}
		n.Closed = true
		if err := p.tidy(ctx, n); err != nil {
			return err
		}
		if err := p.Forge.Close(ctx, n.Number, c.done); err != nil {
			return fmt.Errorf("close: %w", err)
		}
		if c.done {
			p.tag(ctx, n)
		}
		return nil
	}
	return p.tidy(ctx, n)
}

// tag tags the base branch after a root parent is closed as done, when the
// loop has a Tagger (docs/tagging.md). A sub-issue's close tags nothing. A
// tag or comment that fails is logged and said on the parent's thread, and
// the close stands.
func (p *pass) tag(ctx context.Context, n *node.Node) {
	if n.Parent != 0 || p.Tagger == nil {
		return
	}
	name, err := p.Tagger.Tag(ctx, n.Number, p.BaseBranch)
	if err == nil {
		if name != "" {
			logr.Infof("tagged %s as %s for #%d", p.BaseBranch, name, n.Number)
		}
		return
	}
	logr.Errorf("conversation pass: #%d: %v", n.Number, err)
	note := fmt.Sprintf("I couldn't tag `%s` with its next version after closing this: %v", p.BaseBranch, err)
	if name != "" {
		note = fmt.Sprintf("I tagged `%s` as `%s` after closing this, but couldn't say so: %v", p.BaseBranch, name, err)
	}
	if _, err := p.Forge.Comment(ctx, n.Number, github.Escape(note)); err != nil {
		logr.Errorf("conversation pass: #%d: say the failed tag: %v", n.Number, err)
	}
}

// say posts the turn's one comment, if it has one. A turn on the pull
// request's events alone answers there, unless it changes the agreement,
// asks a question or asks for approval: those belong on the issue, where
// the summary is, and the pull request then gets a note that links to the
// issue's comment (docs/turns.md, A turn).
func (p *pass) say(ctx context.Context, n *node.Node, c *change, body string) error {
	if body == "" {
		return nil
	}
	rec := c.sum.Record
	pr := rec.PR
	if c.allPR && pr != 0 && rec.Rev == n.Summary.Record.Rev && len(c.sum.Agreement.Questions) == 0 && !c.ask {
		if _, err := p.Forge.Comment(ctx, pr, body); err != nil {
			return fmt.Errorf("comment on pull request #%d: %w", pr, err)
		}
		return nil
	}
	id, err := p.Forge.Comment(ctx, n.Number, body)
	if err != nil {
		return fmt.Errorf("comment: %w", err)
	}
	if !c.anyPR || pr == 0 {
		return nil
	}
	note := fmt.Sprintf("I answered this on #%d, in [this comment](%s). The discussion continues there.", n.Number, p.Forge.CommentURL(n.Number, id))
	if _, err := p.Forge.Comment(ctx, pr, note); err != nil {
		return fmt.Errorf("note on pull request #%d: %w", pr, err)
	}
	return nil
}

// split creates the sub-issues of a parent's plan that don't exist yet,
// files those in other repos there, links the ones that must merge first,
// and writes the numbers and the filed issues into the agreement. A
// sub-issue found by its title under the parent is taken as
// created already, so a split that stopped halfway is finished, not
// repeated (docs/planning.md, Carrying out an approved split).
func (p *pass) split(ctx context.Context, n *node.Node, c *change) error {
	existing, err := p.Forge.Children(ctx, n.Number)
	if err != nil {
		return fmt.Errorf("list sub-issues: %w", err)
	}
	children := slices.Clone(c.sum.Agreement.Children)
	marker, err := node.ChildMarker(node.ScopeParent)
	if err != nil {
		return err
	}
	number := map[string]int{}
	filed := map[string]string{} // the sub-issues in other repos, by title
	for i := range children {
		ch := &children[i]
		title := strings.TrimSpace(ch.Title)
		if ch.Repo != "" {
			if err := p.file(ctx, ch); err != nil {
				return err
			}
			filed[title] = ch.Filed
			continue
		}
		if ch.Number == 0 {
			for _, e := range existing {
				if strings.TrimSpace(e.Title) == title {
					ch.Number = e.Number
				}
			}
		}
		if ch.Number == 0 {
			if ch.Number, err = p.Forge.OpenChild(ctx, n.Number, title, childBody(n.Number, *ch, marker)); err != nil {
				return fmt.Errorf("open sub-issue %q: %w", title, err)
			}
		}
		number[title] = ch.Number
		for _, dep := range ch.After {
			if ref, ok := filed[strings.TrimSpace(dep)]; ok {
				if err := p.blockBy(ctx, n, ch.Number, ref); err != nil {
					return fmt.Errorf("link sub-issue %q: %w", title, err)
				}
				continue
			}
			if err := p.Forge.Block(ctx, ch.Number, number[strings.TrimSpace(dep)]); err != nil {
				return fmt.Errorf("link sub-issue %q: %w", title, err)
			}
		}
		for _, ref := range ch.BlockedBy {
			if err := p.blockBy(ctx, n, ch.Number, ref); err != nil {
				return fmt.Errorf("link sub-issue %q to its dependency %s: %w", title, ref, err)
			}
		}
	}
	c.sum.Agreement.Children = children

	// A sub-issue an earlier revision of the plan created, which this one
	// no longer lists and which is still open, is dropped. One a human
	// added, or a follow-up, was never the plan's, so it stays.
	listed := map[int]bool{}
	for _, ch := range children {
		listed[ch.Number] = true
	}
	for _, e := range existing {
		child, open := p.nodes[e.Number]
		if !open || e.Closed || listed[e.Number] {
			continue
		}
		if scope, born := child.Born(); born && scope == node.ScopeParent {
			c.dropped = append(c.dropped, e.Number)
		}
	}
	return nil
}

// file files the issue for a sub-issue in another repo, unless one is
// filed already, and records it on the sub-issue as owner/name#N. An issue
// the App filed in that repo from this one, by the filed marker, with the
// same title is taken as filed already, so a split that stopped halfway
// files nothing twice (docs/planning.md, Carrying out an approved split).
func (p *pass) file(ctx context.Context, ch *node.Child) error {
	if ch.Filed != "" {
		return nil
	}
	title := strings.TrimSpace(ch.Title)
	if p.Others == nil || p.Own == "" {
		return fmt.Errorf("file sub-issue %q in %s: the loop can't reach another repo", title, ch.Repo)
	}
	marker, err := node.FiledMarker(p.Own)
	if err != nil {
		return err
	}
	had, err := p.Others.Filed(ctx, ch.Repo, marker)
	if err != nil {
		return fmt.Errorf("list the issues filed in %s: %w", ch.Repo, err)
	}
	number := 0
	for _, f := range had {
		if strings.TrimSpace(f.Title) == title {
			number = f.Number
			break
		}
	}
	if number == 0 {
		if number, err = p.Others.File(ctx, ch.Repo, title, ch.FiledBody(marker)); err != nil {
			return fmt.Errorf("file sub-issue %q in %s: %w", title, ch.Repo, err)
		}
	}
	ch.Filed = node.FiledRef(ch.Repo, number)
	return nil
}

// blockBy makes the issue number blocked by the issue ref names: #N of this
// repo, or owner/name#N of another, as a filed issue or a dependency. GitHub
// may refuse a link between two repos, and a refusal is logged, not failed:
// the link only shows the order, which the plan says too, and the work
// loop reads the other issue itself (docs/work.md, Which leaf is next).
func (p *pass) blockBy(ctx context.Context, n *node.Node, number int, ref string) error {
	repo, by, ok := node.ParseDependency(ref)
	switch {
	case !ok:
		return fmt.Errorf("%q isn't #N or owner/name#N", ref)
	case repo == "":
		return p.Forge.Block(ctx, number, by)
	case p.Others == nil:
		return fmt.Errorf("link %s: the loop can't reach another repo", ref)
	}
	err := p.Others.BlockBy(ctx, number, repo, by)
	if errors.Is(err, forge.ErrBlockRefused) {
		logr.Warnf("conversation pass: #%d: #%d isn't blocked by %s: %v", n.Number, number, ref, err)
		return nil
	}
	return err
}

// links makes the leaf blocked by each issue its plan depends on, once
// its plan is taken. A link that exists already is no error, so a write
// that stopped halfway is finished, not repeated.
func (p *pass) links(ctx context.Context, n *node.Node, c *change) error {
	for _, ref := range c.sum.Agreement.BlockedBy {
		if err := p.blockBy(ctx, n, n.Number, ref); err != nil {
			return fmt.Errorf("link the dependency %s: %w", ref, err)
		}
	}
	return nil
}

// unlinks removes the links for the dependencies the new revision no
// longer names. A link that is gone already is no error.
func (p *pass) unlinks(ctx context.Context, c *change) error {
	for _, d := range c.unlink {
		repo, by, ok := node.ParseDependency(d.ref)
		var err error
		switch {
		case !ok:
			continue // never linked
		case repo == "":
			err = p.Forge.Unblock(ctx, d.number, by)
		case p.Others == nil:
			err = errors.New("the loop can't reach another repo")
		default:
			err = p.Others.UnblockBy(ctx, d.number, repo, by)
		}
		if err != nil {
			return fmt.Errorf("unlink #%d from the dropped dependency %s: %w", d.number, d.ref, err)
		}
	}
	return nil
}

// childBody is the body of a sub-issue the daemon opens: what the parent's
// plan says it is for.
func childBody(parent int, ch node.Child, marker string) (body string) {
	var b strings.Builder
	fmt.Fprintf(&b, "Part of #%d.\n\n### Outcome\n\n%s\n", parent, strings.TrimSpace(ch.Outcome))
	defer func() { body = github.Escape(body) + "\n" + marker + "\n" }()
	if len(ch.DoneWhen) > 0 {
		b.WriteString("\n### Done when\n\n")
		for _, d := range ch.DoneWhen {
			b.WriteString("- " + d + "\n")
		}
	}
	if len(ch.Paths) > 0 {
		b.WriteString("\nTouches: `" + strings.Join(ch.Paths, "`, `") + "`\n")
	}
	if len(ch.After) > 0 {
		b.WriteString("\nAfter: " + strings.Join(ch.After, "; ") + "\n")
	}
	return b.String()
}

// dropChild closes a sub-issue the parent's new plan no longer lists, if it
// is still open, with a note that names the revision.
func (p *pass) dropChild(ctx context.Context, n *node.Node, number int) error {
	child, open := p.nodes[number]
	if !open || child.Closed {
		return nil
	}
	// Its build ends first, so it can't open a pull request for an issue
	// that is closed.
	p.Locks.Cancel(number)
	note := fmt.Sprintf("Revision %d of #%d's plan no longer lists this, so I'm closing it as not planned.", n.Summary.Record.Rev, n.Number)
	if _, err := p.Forge.Comment(ctx, number, note); err != nil {
		return fmt.Errorf("note on #%d: %w", number, err)
	}
	if err := p.closeDescendants(ctx, number); err != nil {
		return err
	}
	if err := p.retire(ctx, child); err != nil {
		return err
	}
	if err := p.Forge.Close(ctx, number, false); err != nil {
		return fmt.Errorf("close #%d: %w", number, err)
	}
	child.Closed = true
	return nil
}

// retire closes the open pull request of a node that is being dropped, and
// deletes its branch, so cancelled work can't be merged by mistake. The
// caller has ended the node's build already.
func (p *pass) retire(ctx context.Context, n *node.Node) error {
	if n.IsNew() || n.Summary.Record.PR == 0 {
		return nil
	}
	pr, err := p.Forge.PR(ctx, n.Summary.Record.PR)
	if err != nil {
		return fmt.Errorf("read pull request #%d: %w", n.Summary.Record.PR, err)
	}
	if !pr.Open {
		return nil // merged or closed already; a merged branch is the merge queue's to delete
	}
	note := fmt.Sprintf("#%d was dropped, so I'm closing this without merging it.", n.Number)
	if _, err := p.Forge.Comment(ctx, pr.Number, note); err != nil {
		return fmt.Errorf("comment on pull request #%d: %w", pr.Number, err)
	}
	if err := p.Forge.ClosePR(ctx, pr.Number); err != nil {
		return fmt.Errorf("close pull request #%d: %w", pr.Number, err)
	}
	if err := p.Forge.DeleteBranch(ctx, pr.Head); err != nil {
		return fmt.Errorf("delete %s: %w", pr.Head, err)
	}
	return nil
}

// closeDescendants closes every open sub-issue under a dropped node as not
// planned, deepest first.
func (p *pass) closeDescendants(ctx context.Context, number int) error {
	children, err := p.Forge.Children(ctx, number)
	if err != nil {
		return fmt.Errorf("list sub-issues of #%d: %w", number, err)
	}
	for _, c := range children {
		if c.Closed {
			continue
		}
		if err := p.closeDescendants(ctx, c.Number); err != nil {
			return err
		}
		// A build of the sub-issue ends first, so it can't open a pull
		// request for an issue that is closed. Cancel returns once the
		// build pass has let go of the node.
		p.Locks.Cancel(c.Number)
		child, known := p.nodes[c.Number]
		if known {
			if err := p.retire(ctx, child); err != nil {
				return err
			}
		}
		if err := p.Forge.Close(ctx, c.Number, false); err != nil {
			return fmt.Errorf("close #%d: %w", c.Number, err)
		}
		if known {
			child.Closed = true
		}
	}
	return nil
}
