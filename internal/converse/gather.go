package converse

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/mertenvg/issuedog/internal/authority"
	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/node"
)

// AdoptableShown is how many of a node's newest collaborator comments have
// their reactions read each pass, for an adoption by 👍.
const AdoptableShown = 5

// awaitsApproval reports whether the node's current revision is a plan that
// waits for a human's approval: a plan that needs its own, or a leaf whose
// parent's plan doesn't list it, at whatever step (docs/work.md, A leaf its
// parent's plan doesn't list).
func awaitsApproval(r node.Record) bool {
	if r.Kind == node.Unplanned || r.IsApproved() || r.Waiting {
		return false
	}
	return r.Step == node.Plan && r.Scope == node.ScopeOwn || r.Kind == node.Leaf && r.Stalled == node.StalledUnlisted
}

// gather returns the node's events with their authors' roles: its thread's,
// and the 👍s that can mean something where the node is now. Outsiders'
// are left out (docs/turns.md, Events).
func (p *pass) gather(ctx context.Context, n *node.Node) ([]interpret.Said, error) {
	var out []interpret.Said
	add := func(e node.Event) error {
		role, err := p.roles.Role(ctx, e.Author)
		if err != nil {
			return err
		}
		if role > authority.Outsider {
			out = append(out, interpret.Said{Event: e, Role: role})
		}
		return nil
	}
	thread := n.ThreadEvents()
	for _, e := range thread {
		if err := add(e); err != nil {
			return nil, err
		}
	}
	thumbs := func(rs []github.Reaction, on, text string) error {
		for _, r := range rs {
			if r.Content != "+1" || r.User.Type != "User" {
				continue
			}
			e := node.Event{ID: node.ReactionID(r.ID), Kind: node.ThumbsUp, Author: r.User.Login, Time: r.CreatedAt, On: on, Text: text}
			if err := add(e); err != nil {
				return err
			}
		}
		return nil
	}
	rec := n.Summary.Record
	if rec.Waiting {
		rs, err := p.Forge.BodyReactions(ctx, n.Number)
		if err != nil {
			return nil, fmt.Errorf("read reactions: %w", err)
		}
		if err := thumbs(rs, node.OnBody, ""); err != nil {
			return nil, err
		}
	}
	if awaitsApproval(rec) {
		targets := map[int64]string{n.SummaryID: node.OnSummary}
		if id, ok := n.AskComment(rec.Rev); ok {
			targets[id] = node.OnAsk
		}
		for id, on := range targets {
			rs, err := p.Forge.CommentReactions(ctx, id)
			if err != nil {
				return nil, fmt.Errorf("read reactions: %w", err)
			}
			// A 👍 counts only when it was given after this revision was
			// written (docs/roles.md, Approval).
			var fresh []github.Reaction
			for _, r := range rs {
				if r.CreatedAt.After(rec.Changed) {
					fresh = append(fresh, r)
				}
			}
			if err := thumbs(fresh, on, ""); err != nil {
				return nil, err
			}
		}
	}
	if rec.PR != 0 {
		if err := p.pullRequest(ctx, rec.PR, add, &out); err != nil {
			return nil, err
		}
	}
	// The newest collaborator comments, for an adoption by 👍.
	shown := 0
	for i := len(thread) - 1; i >= 0 && shown < AdoptableShown; i-- {
		e := thread[i]
		if e.Kind != node.Commented {
			continue
		}
		role, err := p.roles.Role(ctx, e.Author)
		if err != nil {
			return nil, err
		}
		if role != authority.Collaborator {
			continue
		}
		shown++
		var id int64
		if _, err := fmt.Sscanf(e.ID, "c%d", &id); err != nil {
			return nil, fmt.Errorf("event %s: %w", e.ID, err)
		}
		rs, err := p.Forge.CommentReactions(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read reactions: %w", err)
		}
		// A 👍 takes on the words it was given to: one from before the
		// comment's last edit doesn't count.
		rs = slices.DeleteFunc(rs, func(r github.Reaction) bool { return !r.CreatedAt.After(e.Time) })
		if err := thumbs(rs, e.ID, e.Text); err != nil {
			return nil, err
		}
	}
	// Everything newer than the pass reads up to waits for the next pass.
	out = slices.DeleteFunc(out, func(e interpret.Said) bool { return e.Time.After(p.upTo) })
	return out, nil
}

// childrenDone reports whether a parent's sub-issues are all closed, so its
// outcome can be checked. A sub-issue that still waits for adoption doesn't
// hold the parent up (docs/failures.md, Follow-ups).
func (p *pass) childrenDone(ctx context.Context, n *node.Node) (bool, error) {
	for _, c := range n.Summary.Agreement.Children {
		if c.Number == 0 {
			return false, nil
		}
	}
	children, err := p.Forge.Children(ctx, n.Number)
	if err != nil {
		return false, fmt.Errorf("list sub-issues: %w", err)
	}
	closed := 0
	for _, c := range children {
		if c.Closed {
			closed++
			continue
		}
		if child, ok := p.nodes[c.Number]; ok && !child.IsNew() && child.Summary.Record.Waiting {
			continue
		}
		return false, nil
	}
	return closed > 0, nil
}

// pullRequest adds what happened on a leaf's pull request: each review that
// says something or asks for changes, each comment, and its closing without
// a merge. A bare approval is the merge queue's to read, not Claude's
// (docs/merging.md, Approval).
func (p *pass) pullRequest(ctx context.Context, number int, add func(node.Event) error, out *[]interpret.Said) error {
	pr, err := p.Forge.PR(ctx, number)
	if err != nil {
		return fmt.Errorf("read pull request #%d: %w", number, err)
	}
	reviews, err := p.Forge.Reviews(ctx, number)
	if err != nil {
		return fmt.Errorf("read the reviews of #%d: %w", number, err)
	}
	for _, r := range reviews {
		by := lastEditor(r.Author, r.Edit)
		if by.Type != "User" || (strings.TrimSpace(r.Body) == "" && r.State != forge.ChangesRequested) {
			continue
		}
		e := node.Event{ID: node.ReviewID(r.ID), Kind: node.Reviewed, Author: by.Login, Time: r.At, Text: r.Body, State: r.State, PR: true}
		if err := add(e); err != nil {
			return err
		}
	}
	comments, err := p.Forge.PRComments(ctx, number)
	if err != nil {
		return fmt.Errorf("read the comments of #%d: %w", number, err)
	}
	for _, c := range comments {
		by := lastEditor(c.Author, c.Edit)
		if by.Type != "User" {
			continue
		}
		e := node.Event{ID: node.CommentID(c.ID), Kind: node.Commented, Author: by.Login, Time: c.At, Text: c.Body, PR: true}
		if c.Path != "" {
			e.ID, e.Kind, e.Text = node.ReviewCommentID(c.ID), node.ReviewCommented, "On `"+c.Path+"`: "+c.Body
		}
		if err := add(e); err != nil {
			return err
		}
	}
	if !pr.Open && !pr.Merged {
		// GitHub doesn't say here who closed it, and it needs no authority:
		// Claude is only told, and asks what to do.
		*out = append(*out, interpret.Said{Role: authority.Collaborator, Event: node.Event{
			ID: node.PRID(number), Kind: node.PRClosed, Author: "someone", Time: pr.ClosedAt,
			Text: fmt.Sprintf("Pull request #%d was closed without being merged.", number), PR: true,
		}})
	}
	return nil
}

// lastEditor is whose words a pull request's review or comment are: its last
// editor's, as in a thread (node.ThreadEvents), since anyone with write
// access can edit another's and must not borrow their role. An editor GitHub
// doesn't name is nobody, so those words are no event.
func lastEditor(author github.Author, edit github.Edit) github.Author {
	if !edit.At.IsZero() {
		return edit.By
	}
	return author
}
