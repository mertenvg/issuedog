package converse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/issuedog/internal/authority"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/node"
)

// apply checks a decision against the people behind it and works out what
// it does to the node (docs/turns.md, A turn, steps 3 to 5). An error
// means the decision can't stand where the node is, which counts as a
// failed run.
func (p *pass) apply(ctx context.Context, j *job, c *change, t interpret.Turn, d interpret.Decision) error {
	rec := &c.sum.Record
	rec.Owed = false
	if rec.Class == "" {
		// The kind of work is Claude's own call, so nobody need be behind
		// it, and it is made once: a human changes the label by hand
		// (docs/nodes.md, Labels).
		rec.Class = d.Class
	}
	if j.task == interpret.CheckOutcome && d.Decision != interpret.Met && d.Decision != interpret.Split && d.Decision != interpret.Ask {
		return fmt.Errorf("decision %s: an outcome check ends in met, split or ask", d.Decision)
	}
	logins, collaborator := behind(t, d)
	paths := c.sum.Agreement.Paths

	ok, by, err := p.roles.Allowed(ctx, d.Decision.Need(), logins, paths)
	if err != nil {
		return err
	}
	if !ok {
		// An approval from someone who may not give it becomes input.
		c.say = append(c.say, fmt.Sprintf(
			"I read @%s's comment as asking me to %s, but only an owner or a codeowner of what this touches can decide that. It stays as it is until one of them says so.",
			strings.Join(logins, ", @"), want(d.Decision)))
		return nil
	}
	if d.Urgent != nil {
		if steer, _, err := p.roles.Allowed(ctx, authority.NeedSteer, logins, paths); err != nil {
			return err
		} else if steer {
			rec.Urgent = *d.Urgent
		}
	}
	if d.Decision.Need() != authority.NeedNothing {
		c.say = append(c.say, github.Escape(strings.TrimSpace(d.Understood)))
	}
	// Claude's words may quote a human's, so no marker in them is ever
	// read as the daemon's own.
	if reply := strings.TrimSpace(d.Reply); reply != "" {
		c.say = append(c.say, github.Escape(reply))
	}
	c.parentNote = github.Escape(strings.TrimSpace(d.ParentNote))

	if !d.Decision.Proposes() {
		// Any decision carries the full list of open questions.
		c.sum.Agreement.Questions = d.Questions
	}
	if len(d.Questions) > 0 {
		if err := p.askees(ctx, j, c, t); err != nil {
			return err
		}
	}

	switch d.Decision {
	case interpret.Approve:
		if !awaitsApproval(*rec) {
			c.say = append(c.say, "There is no plan waiting for approval here, so nothing changes.")
			return nil
		}
		if !sinceRevision(t, d, by, *rec) {
			// The approval was written before this revision was, so it
			// was given to other words (docs/roles.md, Approval).
			c.say = append(c.say, fmt.Sprintf(
				"@%s, the plan changed after you wrote that, so I haven't taken it as approval of revision %d. Please look at the summary as it is now.", by, rec.Rev))
			return nil
		}
		p.approve(c, by)

	case interpret.Revise, interpret.Split, interpret.Build:
		return p.propose(ctx, j, c, t, d, collaborator)

	case interpret.Ask, interpret.Wait, interpret.None:

	case interpret.Adopt:
		if rec.Waiting {
			p.adopt(c, by)
		}

	case interpret.Stop:
		rec.Stopped = true

	case interpret.Resume:
		rec.Stopped = false

	case interpret.Drop:
		c.close, c.done = true, false
		if rec.ClosedAs == "" {
			// Like the class, it is recorded once, so the drop label is
			// added once (docs/nodes.md, Labels).
			rec.ClosedAs = d.ClosedAs
		}

	case interpret.Met:
		if j.task == interpret.CheckOutcome {
			rec.Step = node.Review
			c.close, c.done, c.tag = true, true, true
			c.say = append([]string{"All sub-issues are closed, and I checked on the base branch that every done-when item holds. Closing this as done."}, c.say...)
			return nil
		}
		return p.alreadyDone(c, d)
	}
	return nil
}

// alreadyDone closes a node at Discuss or Plan whose done-when items all
// hold on the base branch as completed, its step left where it is. A node
// with no agreed done-when list gets the one the met carries recorded
// first. It makes no tag, as the node shipped nothing of its own
// (docs/turns.md, Decisions).
func (p *pass) alreadyDone(c *change, d interpret.Decision) error {
	rec := &c.sum.Record
	agreed := len(c.sum.Agreement.DoneWhen) > 0
	switch {
	case rec.Step != node.Discuss && rec.Step != node.Plan:
		return fmt.Errorf("decision met: the node is at %s, and only an outcome check or a node at discuss or plan ends in met", rec.Step)
	case rec.Stopped:
		return fmt.Errorf("decision met: the node is stopped")
	case rec.Waiting:
		return fmt.Errorf("decision met: the node waits for adoption")
	case agreed && d.Agreement != nil:
		return fmt.Errorf("decision met: the node's done-when list is agreed already, so the met carries no agreement")
	case !agreed && d.Agreement == nil:
		return fmt.Errorf("decision met: the node has no done-when list yet, so the met carries the one that was checked")
	}
	if d.Agreement != nil {
		a := *d.Agreement
		a.Questions = d.Questions
		c.sum = c.sum.Revise(a, node.At(p.Forge.Now()))
	}
	c.close, c.done = true, true
	c.say = append([]string{"I checked on the base branch that every done-when item holds, so there is nothing left to build. Closing this as done."}, c.say...)
	return nil
}

// sinceRevision reports whether one of the events behind d that by wrote
// is newer than the revision awaiting approval.
func sinceRevision(t interpret.Turn, d interpret.Decision, by string, rec node.Record) bool {
	for _, e := range t.Events {
		if slices.Contains(d.BasedOn, e.ID) && strings.EqualFold(e.Author, by) && e.Time.After(rec.Changed) {
			return true
		}
	}
	return false
}

// want names a decision as what its author asked for.
func want(k interpret.Kind) string {
	switch k {
	case interpret.Approve:
		return "approve this"
	case interpret.Drop:
		return "drop this"
	case interpret.Adopt:
		return "take this on"
	case interpret.Stop:
		return "stop work on this"
	case interpret.Resume:
		return "go on with this"
	}
	return string(k)
}

// propose takes a new agreement: a revision, or a plan, and decides whether
// it needs approval (docs/turns.md, What a revision needs).
func (p *pass) propose(ctx context.Context, j *job, c *change, t interpret.Turn, d interpret.Decision, collaborator bool) error {
	rec := &c.sum.Record
	if rec.Waiting && d.Decision != interpret.Revise {
		return fmt.Errorf("decision %s: the node waits for adoption, so it can't be planned", d.Decision)
	}
	old := c.sum.Agreement
	a := *d.Agreement
	a.Questions = d.Questions
	a.Children = carry(old.Children, a.Children)
	refusal, err := p.refuse(ctx, j.n, a)
	if err != nil {
		return err
	}
	if refusal != "" {
		// The plan isn't taken, and a person has to change it or the
		// config, as they would answer a question.
		c.say = append(c.say, refusal)
		return p.askees(ctx, j, c, t)
	}
	// A sub-issue in another repo is filed there in the words of the plan,
	// so a person always reads them first (docs/turns.md, What a revision
	// needs). A dependency in another repo files nothing there, so it
	// needs no one.
	external := slices.ContainsFunc(d.Agreement.Children, func(ch node.Child) bool { return ch.Repo != "" })
	c.unlink = p.dropped(j.n, old, a)
	approved, by := rec.IsApproved(), rec.By
	before := *rec
	c.sum = c.sum.Revise(a, node.At(p.Forge.Now()))
	rec = &c.sum.Record
	if j.task == interpret.CheckOutcome && approved && !d.ScopeChange && !collaborator && !external {
		// A sub-issue for what an outcome check found missing adds no
		// scope, so the approval carries over (docs/failures.md).
		rec.Approved, rec.By = rec.Rev, by
	}
	if before.Stalled == node.StalledUnlisted && rec.Rev != before.Rev && !rec.IsApproved() {
		// The stall's comment names a revision that is gone now. Each
		// revision is proposed in one turn, so this is said once per
		// revision (docs/work.md, A leaf its parent's plan doesn't list).
		c.say = append(c.say, unlistedRevision(rec.Rev, j.n.SummaryID))
	}
	if before.Stalled == node.StalledFiled && rec.Rev != before.Rev {
		// The stall was about the plan before this one: the write lets go
		// of the people it assigned, unless this revision wants them, and
		// the next pass reads the filed issues again against this plan
		// (docs/failures.md, A filed issue closed without the work).
		rec.Stalled = ""
	}

	if rec.Scope == node.ScopeParent && (d.ScopeChange || collaborator || external) {
		// From here on the node's plan needs its own approval, whatever
		// the revision goes on to become.
		rec.Scope = node.ScopeOwn
	}
	if d.Decision == interpret.Revise {
		rec.Step, rec.Kind = node.Discuss, node.Unplanned
		// Claude plans next, unless it is waiting for an answer.
		rec.Owed = len(d.Questions) == 0 && len(j.unseen) > 0 && !rec.Waiting
		return nil
	}

	rec.Step, rec.Kind = node.Plan, node.Leaf
	if d.Decision == interpret.Split {
		rec.Kind = node.Parent
	}
	if j.task == interpret.CheckOutcome && !slices.ContainsFunc(a.Children, func(c node.Child) bool { return c.Number == 0 }) {
		// Every sub-issue is closed already, so a plan with no new one
		// would be checked again, with the same result, on every pass.
		return fmt.Errorf("decision %s: an outcome check that isn't met must add a sub-issue for what is missing", d.Decision)
	}
	switch {
	case len(d.Questions) > 0:
		// The answers come first; the plan may change with them.
	case rec.Scope == node.ScopeParent || rec.IsApproved():
		// Covered by the parent's approval, or the terms an approval
		// covers didn't change: go ahead.
		p.advance(c)
	default:
		c.ask = true
	}
	return nil
}

// refuse checks the sub-issues of a plan that are to be filed in other
// repos, and the dependencies in other repos of the plan and of its local
// sub-issues, and returns what to say on the thread for the first that may
// not be, or empty when each may: its repo must be another than this one,
// than the one the node was filed from, listed in the config's repos, and
// one the App is installed on (docs/planning.md, A sub-issue in another
// repo, and Dependencies beyond the siblings). A dependency that names the
// issue it is on is refused too: GitHub won't link an issue to itself.
func (p *pass) refuse(ctx context.Context, n *node.Node, a node.Agreement) (string, error) {
	const tail = " The agreement stays as it was. Change the plan, or the config, and tell me to try again."
	for _, ch := range a.Children {
		if ch.Repo == "" {
			continue
		}
		why, err := p.barred(ctx, n, ch.Repo, false)
		if err != nil {
			return "", fmt.Errorf("decision split: sub-issue %q is in %s: %w", ch.Title, ch.Repo, err)
		}
		if why != "" {
			return github.Escape(fmt.Sprintf("I haven't taken this plan. Its sub-issue “%s” is to be filed in `%s`, %s.",
				strings.TrimSpace(ch.Title), ch.Repo, why) + tail), nil
		}
	}

	// of says which issue a dependency list is on, after the dependency's
	// name in the refusal: "" for the node itself.
	type deps struct {
		number int
		of     string
		refs   []string
	}
	all := []deps{{n.Number, "", a.BlockedBy}}
	for _, ch := range a.Children {
		if ch.Repo == "" {
			all = append(all, deps{ch.Number, " of its sub-issue “" + strings.TrimSpace(ch.Title) + "”", ch.BlockedBy})
		}
	}
	for _, d := range all {
		for _, ref := range d.refs {
			repo, number, ok := node.ParseDependency(ref)
			if !ok {
				continue // Check let none through
			}
			name := "Its dependency `" + ref + "`"
			if d.of != "" {
				name = "The dependency `" + ref + "`" + d.of
			}
			if repo == "" {
				if d.number != 0 && number == d.number {
					return github.Escape("I haven't taken this plan. " + name + " is the issue it is on, which can't block itself." + tail), nil
				}
				continue
			}
			why, err := p.barred(ctx, n, repo, true)
			if err != nil {
				return "", fmt.Errorf("decision: dependency %s: %w", ref, err)
			}
			if why != "" {
				return github.Escape(fmt.Sprintf("I haven't taken this plan. %s is in `%s`, %s.", name, repo, why) + tail), nil
			}
		}
	}
	return "", nil
}

// barred says why the plan may not reach repo, for a sub-issue filed there
// or, with dep, for a dependency there, or is empty when it may. An error
// means the loop can't tell.
func (p *pass) barred(ctx context.Context, n *node.Node, repo string, dep bool) (string, error) {
	from, _ := n.FiledFrom()
	pick := func(file, link string) string {
		if dep {
			return link
		}
		return file
	}
	switch {
	case strings.EqualFold(repo, p.Own):
		return pick("which is this repo: a sub-issue here goes without a repo",
			"which is this repo: a dependency here is written #N"), nil
	case strings.EqualFold(repo, from):
		return pick("which this issue was filed from: I don't file an issue back in the repo it came from",
			"which this issue was filed from: I don't link an issue back to the repo it came from"), nil
	case !slices.ContainsFunc(p.Repos, func(r string) bool { return strings.EqualFold(r, repo) }):
		return pick("which the config's `repos` doesn't list: I only file in the repos it lists",
			"which the config's `repos` doesn't list: I only reach the repos it lists"), nil
	}
	if p.Others == nil || p.Own == "" {
		return "", errors.New("the loop can't reach another repo")
	}
	ok, err := p.Others.Installed(ctx, repo)
	if err != nil {
		return "", fmt.Errorf("is the App installed on %s: %w", repo, err)
	}
	if ok {
		return "", nil
	}
	return pick("where the App isn't installed: I can't file an issue there",
		"where the App isn't installed: I can't read the issue there"), nil
}

// dependency is an issue another blocks, by its number, and the issue it
// is blocked by, as a BlockedBy list names it.
type dependency struct {
	number int
	ref    string
}

// dropped are the dependencies old names that a, the agreement that
// replaces it, no longer names: the node's own, and each existing local
// sub-issue's, matched by number. One that is still linked for another
// reason stays: named by the node's entry in its parent's plan, by the
// sub-issue's own plan, or as a sibling the sub-issue comes after
// (docs/planning.md, Dependencies beyond the siblings).
func (p *pass) dropped(n *node.Node, old, a node.Agreement) []dependency {
	var out []dependency
	gone := func(number int, was []string, keep ...[]string) {
		kept := map[string]bool{}
		for _, refs := range keep {
			for _, ref := range refs {
				kept[depKey(ref)] = true
			}
		}
		for _, ref := range was {
			if !kept[depKey(ref)] {
				kept[depKey(ref)] = true
				out = append(out, dependency{number, ref})
			}
		}
	}
	var inParent []string
	if parent, ok := p.nodes[n.Parent]; ok && !parent.IsNew() {
		for _, ch := range parent.Summary.Agreement.Children {
			if ch.Number == n.Number && ch.Repo == "" {
				inParent = ch.BlockedBy
			}
		}
	}
	gone(n.Number, old.BlockedBy, a.BlockedBy, inParent)

	for _, was := range old.Children {
		if was.Number == 0 || was.Repo != "" || len(was.BlockedBy) == 0 {
			continue
		}
		i := slices.IndexFunc(a.Children, func(ch node.Child) bool { return ch.Number == was.Number && ch.Repo == "" })
		if i < 0 {
			continue // dropped from the plan, so closed
		}
		now := a.Children[i]
		var siblings, own []string
		for _, dep := range now.After {
			for _, s := range a.Children {
				switch {
				case strings.TrimSpace(s.Title) != strings.TrimSpace(dep):
				case s.Repo != "" && s.Filed != "":
					siblings = append(siblings, s.Filed)
				case s.Repo == "" && s.Number != 0:
					siblings = append(siblings, "#"+strconv.Itoa(s.Number))
				}
			}
		}
		if child, ok := p.nodes[was.Number]; ok && !child.IsNew() {
			own = child.Summary.Agreement.BlockedBy
		}
		gone(was.Number, was.BlockedBy, now.BlockedBy, siblings, own)
	}
	return out
}

// depKey is a dependency as two names of the same issue compare.
func depKey(ref string) string {
	repo, number, ok := node.ParseDependency(ref)
	if !ok {
		return ref
	}
	return strings.ToLower(repo) + "#" + strconv.Itoa(number)
}

// unlistedRevision is the note on a new revision of a leaf that stalled as
// unlisted: like the one before it, it has no approval.
func unlistedRevision(rev int, summary int64) string {
	return fmt.Sprintf("Revision %d still builds on its parent's approval, which doesn't cover it, so it has no approval and I won't build it. "+
		"An owner, or a codeowner of what it touches, can put it right in one of three ways: "+
		"approve it here, in a comment or with a 👍 on the [summary](#issuecomment-%d); "+
		"move it back under the issue whose plan lists it; or revise the parent's plan to list it.", rev, summary)
}

// carry gives the sub-issues of a new plan the numbers of the ones that
// exist already, matched by number or else by title. A number Claude made
// up is dropped. A sub-issue in another repo keeps the issue filed for it,
// matched by its repo and title.
func carry(old, new []node.Child) []node.Child {
	byTitle, byNumber := map[string]int{}, map[int]bool{}
	filed := map[string]string{}
	for _, c := range old {
		if c.Repo != "" && c.Filed != "" {
			filed[strings.ToLower(c.Repo)+" "+strings.TrimSpace(c.Title)] = c.Filed
		}
		if c.Number != 0 {
			byTitle[strings.TrimSpace(c.Title)] = c.Number
			byNumber[c.Number] = true
		}
	}
	kept := map[int]bool{}
	var out []node.Child
	for _, c := range new {
		if c.Repo != "" {
			c.Number, c.Filed = 0, filed[strings.ToLower(c.Repo)+" "+strings.TrimSpace(c.Title)]
			out = append(out, c)
			continue
		}
		if !byNumber[c.Number] || kept[c.Number] {
			c.Number = byTitle[strings.TrimSpace(c.Title)]
			if kept[c.Number] {
				c.Number = 0
			}
		}
		if c.Number != 0 {
			kept[c.Number] = true
		}
		out = append(out, c)
	}
	return out
}

// askees sets whom to assign for the open questions: the owners and
// codeowners among this turn's authors, or else whoever was asked before,
// or else the node's author if they hold such a role, or else the owners
// (docs/roles.md, Whom the daemon assigns).
func (p *pass) askees(ctx context.Context, j *job, c *change, t interpret.Turn) error {
	for _, e := range t.Events {
		if e.Role >= authority.Codeowner && !slices.Contains(c.askees, e.Author) {
			c.askees = append(c.askees, e.Author)
		}
	}
	switch {
	case len(c.askees) > 0:
	case len(c.sum.Record.Asked) > 0:
		c.askees = c.sum.Record.Asked
	case j.authorRole >= authority.Codeowner:
		c.askees = []string{j.n.Author.Login}
	default:
		owners, err := p.roles.Owners(ctx)
		if err != nil {
			return err
		}
		c.askees = owners
	}
	return nil
}
