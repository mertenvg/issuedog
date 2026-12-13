package converse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mertenvg/logr/v2"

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
		if err := p.pullRequest(ctx, n, rec.PR, add, &out); err != nil {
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
// hold the parent up (docs/failures.md, Follow-ups). One in another repo is
// done only once its filed issue is closed as completed; a read of its state
// that fails is logged and holds the check for the pass.
func (p *pass) childrenDone(ctx context.Context, n *node.Node) (bool, error) {
	var external []node.Child
	for _, c := range n.Summary.Agreement.Children {
		switch {
		case c.Repo != "":
			external = append(external, c)
		case c.Number == 0:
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
	for _, c := range external {
		if c.Filed == "" {
			return false, nil
		}
		state, err := p.filedState(ctx, c.Filed)
		if err != nil {
			logr.Errorf("conversation pass: #%d: its outcome check waits on %s, whose state can't be read: %v", n.Number, c.Filed, err)
			return false, nil
		}
		if state != forge.StateCompleted {
			return false, nil
		}
	}
	return closed > 0 || len(external) > 0, nil
}

// filedState reads the state of the issue filed in another repo as ref.
func (p *pass) filedState(ctx context.Context, ref string) (forge.IssueState, error) {
	repo, number, ok := node.ParseFiled(ref)
	switch {
	case !ok:
		return "", fmt.Errorf("%q isn't owner/name#N", ref)
	case p.Others == nil:
		return "", errors.New("the loop can't reach another repo")
	}
	return p.Others.State(ctx, repo, number)
}

// pullRequest adds what happened on a leaf's pull request: each review that
// says something or asks for changes, each comment, and its closing without
// a merge. A bare approval is the merge queue's to read, not Claude's
// (docs/merging.md, Approval).
func (p *pass) pullRequest(ctx context.Context, n *node.Node, number int, add func(node.Event) error, out *[]interpret.Said) error {
	pr, err := p.Forge.PR(ctx, number)
	if err != nil {
		return fmt.Errorf("read pull request #%d: %w", number, err)
	}
	words, err := p.prWords(ctx, n, number)
	if err != nil {
		return err
	}
	for _, w := range words {
		if w.by.Type != "User" {
			continue
		}
		if err := add(w.Event); err != nil {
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

// prWord is a review or comment of a pull request, as an event in its last
// editor's name.
type prWord struct {
	node.Event
	// by is whose words they are: the last editor's.
	by github.Author
	// mine says the daemon wrote them and nobody else edited them since.
	mine bool
}

// prWords are a pull request's reviews that say something or ask for
// changes, then its comments, a line comment's prefixed with its path.
// Everyone's are listed, the daemon's own and other bots' too.
func (p *pass) prWords(ctx context.Context, n *node.Node, number int) ([]prWord, error) {
	reviews, err := p.Forge.Reviews(ctx, number)
	if err != nil {
		return nil, fmt.Errorf("read the reviews of #%d: %w", number, err)
	}
	var out []prWord
	for _, r := range reviews {
		if strings.TrimSpace(r.Body) == "" && r.State != forge.ChangesRequested {
			continue
		}
		by := lastEditor(r.Author, r.Edit)
		out = append(out, prWord{
			Event: node.Event{ID: node.ReviewID(r.ID), Kind: node.Reviewed, Author: by.Login, Time: r.At, Text: r.Body, State: r.State, PR: true},
			by:    by, mine: n.AppWrote(github.Comment{Author: r.Author, Edit: r.Edit}),
		})
	}
	comments, err := p.Forge.PRComments(ctx, number)
	if err != nil {
		return nil, fmt.Errorf("read the comments of #%d: %w", number, err)
	}
	for _, c := range comments {
		by := lastEditor(c.Author, c.Edit)
		e := node.Event{ID: node.CommentID(c.ID), Kind: node.Commented, Author: by.Login, Time: c.At, Text: c.Body, PR: true}
		if c.Path != "" {
			e.ID, e.Kind, e.Text = node.ReviewCommentID(c.ID), node.ReviewCommented, "On `"+c.Path+"`: "+c.Body
		}
		out = append(out, prWord{Event: e, by: by, mine: n.AppWrote(github.Comment{Author: c.Author, Edit: c.Edit})})
	}
	return out, nil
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
