package converse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/authority"
	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/node"
)

// change is what one turn does to a node, collected first and written last,
// so a turn that fails halfway through its thinking writes nothing.
type change struct {
	sum node.Summary
	// say are the paragraphs of the one comment the turn posts; none posts
	// nothing.
	say []string
	// ask is set when the comment asks for the approval of the revision.
	ask bool
	// askees are the people to assign for open questions.
	askees []string
	// split is set when the node's sub-issues are to be created.
	split bool
	// link is set when a leaf's plan is taken: the issues it depends on
	// are made its blockers.
	link bool
	// unlink are the dependencies a new revision no longer names, whose
	// links are removed.
	unlink []dependency
	// dropped are the open sub-issues an approved plan no longer lists.
	dropped []int
	// close closes the node: done says as completed.
	close, done bool
	// tag is set when a parent's outcome check is met: closing a root then
	// tags the base branch. A node closed as already done shipped nothing
	// of its own, so it isn't (docs/tagging.md).
	tag bool
	// parentNote is posted on the parent.
	parentNote string
	// allPR is set when every event the turn decides on is the node's pull
	// request's, and anyPR when one is.
	allPR, anyPR bool
}

// turn handles one job: the 👍s plain code can read, then Claude's turn on
// the rest, then the writes. The comments Claude is given carry the
// daemon's 👀 from before its run, and its 👍 once the writes are done. It
// reports whether it acted: ran Claude or wrote to the node.
func (p *pass) turn(ctx context.Context, j *job) (bool, error) {
	n := j.n
	held := p.Locks.Building(n.Number)
	c := &change{sum: n.Summary}
	c.allPR, c.anyPR = fromPR(j.unseen)

	var rest []interpret.Said
	for _, e := range j.unseen {
		if e.Kind != node.ThumbsUp {
			rest = append(rest, e)
			continue
		}
		if held {
			continue
		}
		shown, err := p.thumb(ctx, n, c, e)
		if err != nil {
			return false, err
		}
		if shown {
			rest = append(rest, e)
		}
	}

	if held {
		// Only a stop acts on a node that is being built; anything else
		// waits until the pass ends (docs/turns.md, Two loops).
		if len(rest) == 0 || p.heldAsked[n.Number] == rest[len(rest)-1].ID {
			return false, nil
		}
		if p.heldAsked == nil {
			p.heldAsked = map[int]string{}
		}
		p.heldAsked[n.Number] = rest[len(rest)-1].ID
	} else {
		delete(p.heldAsked, n.Number)
	}

	stopHeld := false
	owed := c.sum.Record.Owed || j.task == interpret.CheckOutcome
	if len(rest) > 0 || owed {
		p.eye(ctx, rest)
		d, t, err := p.ask(ctx, j, c, rest)
		switch {
		case errors.Is(err, ErrUsageLimit):
			return false, err
		case err != nil:
			return true, p.failed(ctx, n, err, false)
		}
		if held {
			if d.Decision != interpret.Stop {
				// A revision waits until the build pass ends: nothing is
				// written, so the events are new again next pass.
				return true, nil
			}
			// Authority first: a build is only cancelled for someone who
			// may steer the node.
			logins, _ := behind(t, d)
			ok, _, err := p.roles.Allowed(ctx, d.Decision.Need(), logins, c.sum.Agreement.Paths)
			if err != nil || !ok {
				return true, err
			}
			p.Locks.Cancel(n.Number)
			stopHeld = true
		}
		fresh, err := p.lock(ctx, n)
		if err != nil || !fresh {
			return true, err
		}
		defer p.Locks.Unlock(n.Number)
		if err := p.apply(ctx, j, c, t, d); err != nil {
			return true, p.failed(ctx, n, err, true)
		}
	} else {
		fresh, err := p.lock(ctx, n)
		if err != nil || !fresh {
			return false, err
		}
		defer p.Locks.Unlock(n.Number)
	}

	if !stopHeld {
		// A stop on a node that was being built left its 👍s unread, so
		// the events stay new, and the next pass takes them all.
		c.sum.Record = c.sum.Record.Saw(events(j.unseen))
	}
	c.sum.Record.Fails = 0
	if err := p.write(ctx, n, c); err != nil {
		return true, err
	}
	p.handled(ctx, c.sum.Record, rest)
	return true, nil
}

// lock takes the node's lock for the turn's writes and reads the node
// again. It reports false, holding no lock, when the work loop has the node
// or wrote it since the pass read it: the turn is then dropped and taken
// again next pass, on what the node has become. Claude's run takes minutes,
// and a turn must never write over what a build pass recorded meanwhile.
func (p *pass) lock(ctx context.Context, n *node.Node) (bool, error) {
	if !p.Locks.TryLock(n.Number, nil) {
		return false, nil
	}
	now, err := forge.Node(ctx, p.Forge, p.AppSlug, n.Number)
	if err != nil {
		p.Locks.Unlock(n.Number)
		return false, err
	}
	was, err1 := n.Summary.Record.Marker()
	is, err2 := now.Summary.Record.Marker()
	if err := errors.Join(err1, err2); err != nil {
		p.Locks.Unlock(n.Number)
		return false, err
	}
	if was != is || now.Closed {
		p.Locks.Unlock(n.Number)
		return false, nil
	}
	return true, nil
}

// fromPR reports whether every one of the events is the pull request's,
// and whether one is. No events are not all the pull request's.
func fromPR(said []interpret.Said) (all, some bool) {
	all = len(said) > 0
	for _, s := range said {
		all, some = all && s.PR, some || s.PR
	}
	return all, some
}

func events(said []interpret.Said) []node.Event {
	out := make([]node.Event, len(said))
	for i, s := range said {
		out[i] = s.Event
	}
	return out
}

// thumb handles a 👍 that needs no interpreting and reports whether Claude
// should still be shown it: only an adoption of a collaborator's comment is
// (docs/turns.md, Decisions).
func (p *pass) thumb(ctx context.Context, n *node.Node, c *change, e interpret.Said) (bool, error) {
	rec := &c.sum.Record
	switch e.On {
	case node.OnBody:
		if rec.Waiting && e.Role >= authority.Codeowner {
			p.adopt(c, e.Author)
			c.say = append(c.say, fmt.Sprintf("@%s adopted this issue with a 👍, so I'll plan it.", e.Author))
		}
		return false, nil
	case node.OnSummary, node.OnAsk:
		if !awaitsApproval(*rec) {
			return false, nil
		}
		ok, err := p.roles.MayApprove(ctx, e.Author, c.sum.Agreement.Paths)
		if err != nil {
			return false, err
		}
		if ok {
			p.approve(c, e.Author)
			c.say = append(c.say, fmt.Sprintf("Revision %d is approved, by @%s's 👍.", rec.Rev, e.Author))
		}
		return false, nil
	}
	return e.Role >= authority.Codeowner, nil
}

func (p *pass) adopt(c *change, by string) {
	c.sum.Record.Waiting, c.sum.Record.Adopted, c.sum.Record.Owed = false, by, true
}

// approve records the approval of the current revision and moves a node at
// Plan on: a leaf to Build, a parent to its split. A leaf past Plan, as a
// stalled one is, keeps its step and attempt, so the work loop goes on from
// where it stalled (docs/work.md, A leaf its parent's plan doesn't list).
func (p *pass) approve(c *change, by string) {
	r := &c.sum.Record
	r.Approved, r.By = r.Rev, by
	if r.Step == node.Plan {
		p.advance(c)
	}
}

// advance moves a planned node whose plan may go ahead to Build: a parent
// to its split, a leaf to the links to the issues it depends on.
func (p *pass) advance(c *change) {
	r := &c.sum.Record
	r.Step, r.Attempt = node.Build, 0
	if r.Kind == node.Parent {
		c.split = true
	} else {
		c.link = true
	}
}

// ask gives Claude the turn and returns its checked decision.
func (p *pass) ask(ctx context.Context, j *job, c *change, rest []interpret.Said) (interpret.Decision, interpret.Turn, error) {
	n := *j.n
	n.Summary = c.sum
	t := interpret.Turn{Task: j.task, Node: n, AuthorRole: j.authorRole, Events: rest, Now: p.Forge.Now()}
	if c.allPR {
		t.PR = n.Summary.Record.PR
	}
	if n.Parent != 0 {
		if parent, ok := p.nodes[n.Parent]; ok && !parent.IsNew() {
			t.Parent = &interpret.ParentView{Number: parent.Number, Title: parent.Title, Summary: parent.Summary}
		}
	}
	earlier, err := p.earlier(ctx, j.n, rest)
	if err != nil {
		return interpret.Decision{}, t, err
	}
	t.Earlier = earlier
	raw, err := p.Asker.Ask(ctx, t)
	if err != nil {
		return interpret.Decision{}, t, fmt.Errorf("run the turn: %w", err)
	}
	d, err := interpret.Parse(raw)
	if err != nil {
		return interpret.Decision{}, t, err
	}
	if err := d.Check(t.EventIDs(), p.Own); err != nil {
		return interpret.Decision{}, t, err
	}
	return d, t, nil
}

// earlier are the comments just before the first new event, without
// outsiders' or other bots': the issue's, and when a new event is the pull
// request's, the pull request's reviews and comments too, the newest
// EarlierShown of each, merged oldest first (docs/turns.md, A turn).
func (p *pass) earlier(ctx context.Context, n *node.Node, rest []interpret.Said) ([]interpret.Remark, error) {
	isNew := map[string]bool{}
	for _, e := range rest {
		isNew[e.ID] = true
	}
	var out []interpret.Remark
	for _, c := range n.Thread {
		if isNew[node.CommentID(c.ID)] {
			continue
		}
		// An edited comment is its last editor's words.
		by := c.Author
		if !c.Edit.At.IsZero() {
			by = c.Edit.By
		}
		r, ok, err := p.remark(ctx, n, by, n.AppWrote(c))
		if err != nil {
			return nil, err
		}
		if ok {
			r.Time, r.Text = c.CreatedAt, c.Body
			out = append(out, r)
		}
	}
	out = newest(out)

	pr := n.Summary.Record.PR
	if _, some := fromPR(rest); !some || pr == 0 {
		return out, nil
	}
	words, err := p.prWords(ctx, n, pr)
	if err != nil {
		return nil, err
	}
	var onPR []interpret.Remark
	for _, w := range words {
		// One newer than the pass reads up to is a new event next pass.
		if isNew[w.ID] || w.Time.After(p.upTo) {
			continue
		}
		r, ok, err := p.remark(ctx, n, w.by, w.mine)
		if err != nil {
			return nil, err
		}
		if ok {
			r.Time, r.Text, r.PR = w.Time, w.Text, pr
			onPR = append(onPR, r)
		}
	}
	slices.SortStableFunc(onPR, func(a, b interpret.Remark) int { return a.Time.Compare(b.Time) })
	out = append(out, newest(onPR)...)
	slices.SortStableFunc(out, func(a, b interpret.Remark) int { return a.Time.Compare(b.Time) })
	return out, nil
}

// remark is an earlier comment's author, by whose words it is: the daemon
// when mine, or a human's with their role. It reports false for an
// outsider's or a bot's.
func (p *pass) remark(ctx context.Context, n *node.Node, by github.Author, mine bool) (interpret.Remark, bool, error) {
	if mine {
		return interpret.Remark{Author: by.Login, ByClaude: true}, true, nil
	}
	if n.IsApp(by) || by.Type != "User" {
		return interpret.Remark{}, false, nil
	}
	role, err := p.roles.Role(ctx, by.Login)
	if err != nil || role == authority.Outsider {
		return interpret.Remark{}, false, err
	}
	return interpret.Remark{Author: by.Login, Role: role}, true, nil
}

// newest are the last EarlierShown of the remarks.
func newest(rs []interpret.Remark) []interpret.Remark {
	if len(rs) > EarlierShown {
		return rs[len(rs)-EarlierShown:]
	}
	return rs
}

// behind are the authors of the events a decision rests on.
func behind(t interpret.Turn, d interpret.Decision) (logins []string, collaborator bool) {
	for _, e := range t.Events {
		if !slices.Contains(d.BasedOn, e.ID) {
			continue
		}
		if !slices.Contains(logins, e.Author) {
			logins = append(logins, e.Author)
		}
		if e.Role == authority.Collaborator {
			collaborator = true
		}
	}
	return logins, collaborator
}

// failed counts a run that failed on the node, and at MaxAttempts in a row
// says so and assigns the owners (docs/failures.md, A failing run).
// Nothing else of the turn is written, so its events are new again. locked
// says the caller holds the node's lock already.
func (p *pass) failed(ctx context.Context, n *node.Node, cause error, locked bool) error {
	if !locked {
		fresh, err := p.lock(ctx, n)
		if err != nil {
			return errors.Join(cause, err)
		}
		if !fresh {
			return cause
		}
		defer p.Locks.Unlock(n.Number)
	}
	c := &change{sum: n.Summary}
	c.sum.Record.Fails++
	if c.sum.Record.Fails >= p.MaxAttempts {
		// Past the limit a turn is only tried after a new comment, so
		// this is said once for each such try, and the owners stay
		// assigned.
		owners, err := p.roles.Owners(ctx)
		if err != nil {
			return errors.Join(cause, err)
		}
		c.askees = owners
		c.say = append(c.say, fmt.Sprintf(
			"I failed %d times in a row to take my turn here, so I've stopped trying: %s.\n\nI'll try again when someone comments.",
			p.MaxAttempts, public(cause)))
	}
	if err := p.write(ctx, n, c); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// public is what a failure's cause may say on the thread: claude's own
// output is never quoted there, as it may hold anything.
func public(err error) string {
	var pc *agent.PublicCauseError
	if errors.As(err, &pc) {
		return pc.Text
	}
	if s := err.Error(); strings.HasPrefix(s, "decision ") {
		return "my decision didn't hold together (" + s + ")"
	}
	return "the run failed or returned something I couldn't read"
}
