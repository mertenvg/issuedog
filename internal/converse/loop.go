// Package converse is the conversation loop (docs/turns.md): it finds the
// nodes with something new, gives Claude one turn on each, checks the
// decision against the roles of the people behind it, and carries it out.
package converse

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/authority"
	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/node"
	"github.com/mertenvg/issuedog/internal/nodelock"
)

// ErrUsageLimit is what an Asker's error wraps when the run hit the usage
// limit. It is not a failure: the pass ends and the next one tries again
// (docs/failures.md, A failing run).
var ErrUsageLimit = errors.New("usage limit")

// Asker runs Claude for one turn, in a read-only checkout of the base
// branch, and returns the run's raw result.
type Asker interface {
	Ask(ctx context.Context, turn interpret.Turn) ([]byte, error)
}

// Roles is what the loop asks about people. *authority.Roster satisfies it.
type Roles interface {
	Role(ctx context.Context, login string) (authority.Role, error)
	Allowed(ctx context.Context, need authority.Need, logins, paths []string) (bool, string, error)
	MayApprove(ctx context.Context, login string, paths []string) (bool, error)
	Owners(ctx context.Context) ([]string, error)
	Approvers(ctx context.Context, paths []string) ([]string, error)
}

// Tagger tags the base branch's tip with its next version and says so on
// the root's thread; release.Tagger is one. It returns the tag's name, or ""
// when the tip needs none, and the name of a tag it created even when the
// comment after it fails.
type Tagger interface {
	Tag(ctx context.Context, root int, baseBranch string) (string, error)
}

// EarlierShown is how many comments before the new events a turn carries
// for context.
const EarlierShown = 6

// Loop is the conversation loop for one repo.
type Loop struct {
	Forge forge.Forge
	Asker Asker
	// Roles reads the roster for a pass: roles are never kept across passes.
	Roles   func(ctx context.Context) (Roles, error)
	AppSlug string
	// MaxAttempts is loop.max_attempts: the failed runs in a row on one
	// node before the owners are assigned.
	MaxAttempts int
	// Repos is the config's repos list as of the pass, owner/name each:
	// an issue the daemon filed from one of them is a node that waits,
	// and one filed from any other repo is left alone.
	Repos []string
	// Others reaches the repos beside this one, where a split files its
	// sub-issues in other repos, and Own is this repo, as owner/name, which
	// the filed marker on each of them names.
	Others forge.Repos
	Own    string
	// Locks are the per-node locks shared with the work loop.
	Locks *nodelock.Locks
	// Tagger tags the base branch when a root parent's outcome check is
	// met, and BaseBranch is the config's base_branch, both as of the
	// pass; a nil Tagger, as when the config has no tags: semver, tags
	// nothing.
	Tagger     Tagger
	BaseBranch string
	// Settle is how far behind the forge's clock a pass stops reading: an
	// event newer than that waits for the next pass. A pass reads a
	// node's thread, reactions and pull request at different moments, and
	// keeps one time up to which it has seen everything; without the
	// margin, an event that one source showed could hide an older one
	// that another source hadn't shown yet.
	Settle time.Duration

	// heldAsked remembers, for a node a build holds, the newest event
	// Claude was already asked about, so a long build costs one run per
	// new event and not one per pass. It is a cache: losing it costs one
	// run.
	heldAsked map[int]string
	// replies counts the reply turns taken in a row, so that after
	// RepliesInARow of them a first turn that waits goes next. It is a
	// cache: losing it lets replies go first a little longer.
	replies int
	// eyes are the IDs of the daemon's 👀 reactions, by the event ID of the
	// comment each is on, until the turn that handles it is written. It is
	// a cache: a 👀 it lost is looked for on the comment.
	eyes map[string]int64
}

// pass is one pass's view of the repo.
type pass struct {
	*Loop
	roles Roles
	nodes map[int]*node.Node
	// upTo is the time the pass reads up to, taken before its first read.
	upTo time.Time
}

// RepliesInARow is how many reply turns the loop takes in a row before a
// first turn that waits goes next (docs/turns.md, Two loops).
const RepliesInARow = 3

// Pass takes one turn, on the node with something new that goes first, and
// reports whether it acted: 1 when the turn ran Claude or wrote to the
// node, 0 when no turn did. A turn that does neither, as on a node a build
// holds whose events Claude was already asked about, is passed over for the
// next one. A pass takes no more than one turn, so the repo is read again
// before each, and a turn whose run failed still acted. An error on one
// node is logged and, when its turn didn't act, the pass goes on to the
// next; the usage limit ends the pass.
func (l *Loop) Pass(ctx context.Context) (int, error) {
	roles, err := l.Roles(ctx)
	if err != nil {
		return 0, fmt.Errorf("conversation pass: %w", err)
	}
	upTo := l.Forge.Now().Add(-l.Settle)
	nodes, numbers, tampered, err := forge.NodesAndTampered(ctx, l.Forge, l.AppSlug)
	if err != nil {
		return 0, fmt.Errorf("conversation pass: %w", err)
	}
	p := &pass{Loop: l, roles: roles, nodes: nodes, upTo: upTo}
	for _, t := range tampered {
		if err := p.stallTampered(ctx, t); err != nil {
			logr.Errorf("conversation pass: #%d: %v", t.Snap.Number, err)
		}
	}
	var replies, firsts []*job
	for _, num := range numbers {
		j, err := p.prepare(ctx, p.nodes[num])
		if err != nil {
			logr.Errorf("conversation pass: prepare #%d: %v", num, err)
			continue
		}
		switch {
		case j == nil:
		case j.first():
			firsts = append(firsts, j)
		default:
			replies = append(replies, j)
		}
	}
	bySince := func(a, b *job) int { return a.since.Compare(b.since) }
	slices.SortStableFunc(replies, bySince)
	slices.SortStableFunc(firsts, bySince)
	if len(replies) == 0 {
		l.replies = 0
	}
	work := slices.Concat(replies, firsts)
	if l.replies >= RepliesInARow && len(firsts) > 0 {
		work = slices.Concat(firsts, replies)
	}
	for _, j := range work {
		if err := ctx.Err(); err != nil {
			return 0, fmt.Errorf("conversation pass: %w", err)
		}
		first := j.first()
		acted, err := p.turn(ctx, j)
		if errors.Is(err, ErrUsageLimit) {
			return 0, fmt.Errorf("conversation pass: #%d: %w", j.n.Number, err)
		}
		switch {
		case acted && first:
			l.replies = 0
		case acted:
			l.replies++
		}
		if err != nil {
			logr.Errorf("conversation pass: #%d: %v", j.n.Number, err)
		}
		if acted {
			return 1, nil
		}
	}
	return 0, nil
}

// job is one node with something to do this pass.
type job struct {
	n *node.Node
	// authorRole is the role of the node's author.
	authorRole authority.Role
	// unseen are the node's new events, oldest first.
	unseen []interpret.Said
	// task is CheckOutcome when the node is a parent whose sub-issues are
	// all closed.
	task interpret.Task
	// since is the time of the oldest thing waiting, for the pass's order.
	since time.Time
}

// first reports whether the job is a first turn: the node owes no turn, is
// no outcome check, and its newest new event is its body, as opened or
// last edited, so nothing was said since. Every other job is a reply turn
// (docs/turns.md, Two loops).
func (j *job) first() bool {
	if j.n.Summary.Record.Owed || j.task == interpret.CheckOutcome || len(j.unseen) == 0 {
		return false
	}
	return j.unseen[len(j.unseen)-1].Kind == node.Opened
}

// start decides whether an issue without a summary comment is a node, and
// how its record starts (docs/nodes.md, Which issues are nodes).
func (p *pass) start(ctx context.Context, n *node.Node) (node.Record, bool, error) {
	now := p.Forge.Now()
	if scope, ok := n.Born(); ok {
		r := node.NewRecord(scope, now)
		r.Waiting, r.Owed = scope == node.ScopeOwn, scope == node.ScopeParent
		return r, true, nil
	}
	r := node.NewRecord(node.ScopeOwn, now)
	if from, ok := n.FiledFrom(); ok {
		// An issue the daemon filed here from another repo gets no trust a
		// stranger's wouldn't unless the config lists that repo.
		if !slices.ContainsFunc(p.Repos, func(r string) bool { return strings.EqualFold(r, from) }) {
			logr.Infof("conversation pass: #%d was filed from %s, which repos doesn't list; it is left alone", n.Number, from)
			return node.Record{}, false, nil
		}
		logr.Infof("conversation pass: #%d was filed from %s; it waits for adoption", n.Number, from)
		r.Waiting = true
		return r, true, nil
	}
	if n.IsApp(n.Author) {
		// A sub-issue of the daemon's, or an issue it filed from another
		// repo, whose body someone edited: its marker isn't trusted any
		// more, so it waits for an owner or codeowner instead of holding
		// its parent up unseen.
		logr.Infof("conversation pass: #%d was opened by the daemon and its body edited since; it waits for adoption", n.Number)
		r.Waiting = true
		return r, true, nil
	}
	role, err := p.roles.Role(ctx, n.Author.Login)
	if err != nil {
		return node.Record{}, false, err
	}
	switch {
	case role >= authority.Codeowner:
		return r, true, nil
	case role == authority.Collaborator:
		r.Waiting = true
		return r, true, nil
	}
	return node.Record{}, false, nil
}

// prepare returns the job for a node, or nil when it has nothing to do. A
// new node gets its summary comment here, so every turn works on a node
// that has one.
func (p *pass) prepare(ctx context.Context, n *node.Node) (*job, error) {
	if n.IsNew() {
		rec, ok, err := p.start(ctx, n)
		if err != nil || !ok {
			return nil, err
		}
		var add, remove []string
		if rec.Waiting {
			// A node that waits needs an owner, and gets no turn of its
			// own to say so.
			owners, err := p.roles.Owners(ctx)
			if err != nil {
				return nil, err
			}
			add = owners
		}
		// A node that starts over because its tampered summary comment was
		// deleted lets go of the people the daemon assigned for that.
		for _, l := range n.TamperedAsked() {
			if slices.Contains(n.Assignees, l) && !slices.Contains(add, l) {
				remove = append(remove, l)
			}
		}
		if len(add)+len(remove) > 0 {
			if err := p.Forge.Assign(ctx, n.Number, add, remove); err != nil {
				return nil, fmt.Errorf("assign: %w", err)
			}
			n.Assignees = slices.DeleteFunc(n.Assignees, func(l string) bool { return slices.Contains(remove, l) })
			n.Assignees = append(n.Assignees, add...)
		}
		rec.Asked = add
		n.Summary = node.Summary{Record: rec}
		body, err := n.Summary.Render()
		if err != nil {
			return nil, err
		}
		if n.SummaryID, err = p.Forge.Comment(ctx, n.Number, body); err != nil {
			return nil, fmt.Errorf("write the summary: %w", err)
		}
	}
	role, err := p.roles.Role(ctx, n.Author.Login)
	if err != nil {
		return nil, err
	}
	j := &job{n: n, authorRole: role, task: interpret.Converse}
	events, err := p.gather(ctx, n)
	if err != nil {
		return nil, err
	}
	// A failed stall is tried again next pass; the node's turn goes on.
	if err := p.stallFiled(ctx, n); err != nil {
		logr.Errorf("conversation pass: #%d: %v", n.Number, err)
	}
	rec := n.Summary.Record
	for _, e := range events {
		if len(rec.Unseen([]node.Event{e.Event})) == 1 {
			j.unseen = append(j.unseen, e)
		}
	}
	slices.SortStableFunc(j.unseen, func(a, b interpret.Said) int {
		return cmp.Or(a.Time.Compare(b.Time), cmp.Compare(a.ID, b.ID))
	})
	if rec.Kind == node.Parent && rec.Step == node.Build && !rec.Stopped && len(n.Summary.Agreement.Questions) == 0 && len(rec.Asked) == 0 {
		done, err := p.childrenDone(ctx, n)
		if err != nil {
			return nil, err
		}
		if done {
			j.task = interpret.CheckOutcome
		}
	}
	switch {
	case len(j.unseen) > 0:
		j.since = j.unseen[0].Time
	case rec.Owed || j.task == interpret.CheckOutcome:
		j.since = rec.Changed
	default:
		return nil, p.tidy(ctx, n)
	}
	if rec.Fails >= p.MaxAttempts && !p.newSinceLastWord(n, j.unseen) {
		return nil, nil
	}
	return j, nil
}

// newSinceLastWord reports whether an event is newer than the daemon's own
// newest comment: a node that failed out is tried again only then.
func (p *pass) newSinceLastWord(n *node.Node, unseen []interpret.Said) bool {
	var last time.Time
	for _, c := range n.Thread {
		if n.IsApp(c.Author) && c.CreatedAt.After(last) {
			last = c.CreatedAt
		}
	}
	for _, e := range unseen {
		if e.Time.After(last) {
			return true
		}
	}
	return false
}

// tidy puts a quiet node's labels right (docs/nodes.md, Labels).
func (p *pass) tidy(ctx context.Context, n *node.Node) error {
	add, remove := n.StepLabels()
	if len(add)+len(remove) == 0 {
		return nil
	}
	if err := p.Forge.Label(ctx, n.Number, add, remove); err != nil {
		return fmt.Errorf("label: %w", err)
	}
	return nil
}

// stallTampered says on an issue whose summary comment someone else edited
// last that the daemon has stopped working on it, and assigns the owners:
// once per tampered comment, which the comment's marker names. Nothing else
// is done to the issue, and the tampered comment is never edited
// (docs/failures.md, Stalled nodes).
func (p *pass) stallTampered(ctx context.Context, t forge.Tampered) error {
	if _, ok := node.Stalled(t.Snap.Comments, p.AppSlug, node.OnTampered, t.Err.Comment); ok {
		return nil
	}
	owners, err := p.roles.Owners(ctx)
	if err != nil {
		return err
	}
	owners = slices.Sorted(slices.Values(owners))
	var add []string
	for _, l := range owners {
		if !slices.Contains(t.Snap.Assignees, l) {
			add = append(add, l)
		}
	}
	if len(add) > 0 {
		if err := p.Forge.Assign(ctx, t.Snap.Number, add, nil); err != nil {
			return fmt.Errorf("assign: %w", err)
		}
	}
	m, err := node.StalledMarker(node.OnTampered, t.Err.Comment, owners)
	if err != nil {
		return err
	}
	body := fmt.Sprintf("I've stopped working on this issue. My [summary comment](#issuecomment-%d) was last edited by %s on %s, not by me, so I can't trust the record it holds.\n\n"+
		"To put it right, delete that comment. I'll then write a new summary and start this issue over from Discuss, reading the whole thread again.\n\n%s",
		t.Err.Comment, t.Err.By(), t.Err.At.UTC().Format("2006-01-02 15:04 UTC"), m)
	if _, err := p.Forge.Comment(ctx, t.Snap.Number, body); err != nil {
		return fmt.Errorf("comment: %w", err)
	}
	return nil
}
