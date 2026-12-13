// Package mergequeue merges approved leaf pull requests into the base
// branch, one at a time, in the order it judges best (docs/merging.md).
package mergequeue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/node"
	"github.com/mertenvg/issuedog/internal/nodelock"
	"github.com/mertenvg/issuedog/internal/work"
	"github.com/mertenvg/issuedog/internal/workspace"
)

// Git is the repo as the queue needs it.
type Git interface {
	// Sync fetches the remote's branches.
	Sync(ctx context.Context) error
	// Tip is a branch's commit as of the last Sync, or false.
	Tip(ctx context.Context, branch string) (string, bool, error)
	// Contains reports whether ancestor is in sha's history.
	Contains(ctx context.Context, sha, ancestor string) (bool, error)
	// Merge merges base into head as a merge commit, the same one for the
	// same pair, and returns it, or the paths that conflict.
	Merge(ctx context.Context, number int, base, head string) (sha string, conflicts []string, err error)
	// Changed are the paths that differ between base and head.
	Changed(ctx context.Context, base, head string) ([]string, error)
	// Push moves the branch to sha if its tip is still old.
	Push(ctx context.Context, sha, branch, old string) error
}

// Roles is what the queue asks about people.
type Roles interface {
	MayApprove(ctx context.Context, login string, paths []string) (bool, error)
	// Owners are the repo's owners, who are assigned to a stalled leaf.
	Owners(ctx context.Context) ([]string, error)
}

// stalledRetargeted is the record's stalled for a leaf whose pull request
// targets another branch than the base branch (docs/merging.md, A pull
// request that targets another branch).
const stalledRetargeted = "retargeted"

// Queue is the merge queue for one repo.
type Queue struct {
	Forge forge.Forge
	Git   Git
	Roles func(ctx context.Context) (Roles, error)
	// BaseBranch reads base_branch from the config.
	BaseBranch func(ctx context.Context) (string, error)
	// Attention reads the attention rules from the config.
	Attention func(ctx context.Context) ([]config.AttentionRule, error)
	// Tags reads tags from the config.
	Tags func(ctx context.Context) (string, error)
	// Tagger tags the base branch when a root leaf's pull request merges;
	// nil tags nothing.
	Tagger  Tagger
	Locks   *nodelock.Locks
	AppSlug string
}

// Tagger tags the base branch's tip with its next version and says so on
// the root's thread; release.Tagger is one. It returns the tag's name, or ""
// when the tip needs none, and the name of a tag it created even when the
// comment after it fails.
type Tagger interface {
	Tag(ctx context.Context, root int, baseBranch string) (string, error)
}

// cand is a leaf whose pull request is approved and whose approval covers
// its head.
type cand struct {
	n        *node.Node
	pr       forge.PR
	changed  []string
	approved time.Time
	overlap  int
}

// Pass does the queue's next step and reports whether it merged a pull
// request. It first puts each leaf's record right against its pull request:
// a merged one is finished, and an approval is recorded or dropped. Then it
// merges the first approved pull request that is ready, or, when none is,
// brings the first one up to date with the base branch.
func (q *Queue) Pass(ctx context.Context) (bool, error) {
	nodes, order, err := forge.Nodes(ctx, q.Forge, q.AppSlug)
	if err != nil {
		return false, fmt.Errorf("merge pass: %w", err)
	}
	var leaves []*node.Node
	for _, num := range order {
		n := nodes[num]
		// A stopped leaf is neither merged nor brought up to date until an
		// owner or codeowner says to go on.
		if r := n.Summary.Record; !n.IsNew() && r.Kind == node.Leaf && r.PR != 0 && r.Step == node.Review && !r.Stopped {
			leaves = append(leaves, n)
		}
	}
	if len(leaves) == 0 {
		return false, nil
	}
	roles, err := q.Roles(ctx)
	if err != nil {
		return false, fmt.Errorf("merge pass: %w", err)
	}
	baseBranch, err := q.BaseBranch(ctx)
	if err != nil {
		return false, fmt.Errorf("merge pass: %w", err)
	}
	if err := q.Git.Sync(ctx); err != nil {
		return false, fmt.Errorf("merge pass: sync: %w", err)
	}
	base, ok, err := q.Git.Tip(ctx, baseBranch)
	if err != nil || !ok {
		return false, fmt.Errorf("merge pass: the base branch %s: found=%v: %w", baseBranch, ok, err)
	}

	var cands []*cand
	open := map[int][]string{} // every open pull request's changed paths, by node
	for _, n := range leaves {
		c, err := q.review(ctx, n, roles, baseBranch, base, open)
		if err != nil {
			logr.Errorf("merge pass: #%d: %v", n.Number, err)
			continue
		}
		if c != nil {
			cands = append(cands, c)
		}
	}
	for _, c := range cands {
		for other, paths := range open {
			if other != c.n.Number {
				c.overlap += shared(c.changed, paths)
			}
		}
	}
	// An urgent node first, then the pull request least likely to conflict,
	// then the oldest approval (docs/merging.md, The merge order). A
	// pull request others are blocked by comes first by itself: a blocked
	// leaf isn't built until its blockers are closed.
	slices.SortStableFunc(cands, func(a, b *cand) int {
		ua, ub := a.n.Summary.Record.Urgent, b.n.Summary.Record.Urgent
		if ua != ub {
			if ua {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.overlap, b.overlap), a.approved.Compare(b.approved), cmp.Compare(a.n.Number, b.n.Number))
	})

	// Merge the first that is ready: up to date with the base branch, and
	// checked on its head.
	var behind *cand
	checking := false
	for _, c := range cands {
		upToDate, err := q.Git.Contains(ctx, c.pr.HeadSHA, base)
		if err != nil {
			return false, fmt.Errorf("merge pass: #%d: %w", c.n.Number, err)
		}
		if !upToDate {
			if behind == nil {
				behind = c
			}
			continue
		}
		if c.n.Summary.Record.Passed != c.pr.HeadSHA {
			checking = true // the work loop checks it next
			continue
		}
		merged, err := q.merge(ctx, c)
		if err != nil {
			return false, fmt.Errorf("merge pass: #%d: %w", c.n.Number, err)
		}
		if merged {
			return true, nil
		}
	}
	// None is ready: bring the first one up to date, and only that one, and
	// only when none is being checked, so no check is run on a head another
	// merge would move again.
	if behind != nil && !checking {
		if err := q.update(ctx, behind, baseBranch, base); err != nil {
			return false, fmt.Errorf("merge pass: #%d: %w", behind.n.Number, err)
		}
	}
	return false, nil
}

func shared(a, b []string) int {
	n := 0
	for _, p := range a {
		if slices.Contains(b, p) {
			n++
		}
	}
	return n
}

// locked runs f on the node, read again under its lock, and saves the
// node's summary when f reports a change. A node that a build holds, or
// whose record changed since the pass read it, is left for the next pass.
func (q *Queue) locked(ctx context.Context, n *node.Node, f func(n *node.Node) (bool, error)) error {
	if !q.Locks.TryLock(n.Number, nil) {
		return nil
	}
	defer q.Locks.Unlock(n.Number)
	now, err := forge.Node(ctx, q.Forge, q.AppSlug, n.Number)
	if err != nil {
		return err
	}
	was, err1 := n.Summary.Record.Marker()
	is, err2 := now.Summary.Record.Marker()
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	if was != is {
		return nil
	}
	changed, err := f(now)
	if err != nil || !changed {
		return err
	}
	body, err := now.Summary.Render()
	if err != nil {
		return err
	}
	if err := q.Forge.EditComment(ctx, now.SummaryID, body); err != nil {
		return fmt.Errorf("edit the summary: %w", err)
	}
	if add, remove := now.StepLabels(); len(add)+len(remove) > 0 {
		if err := q.Forge.Label(ctx, now.Number, add, remove); err != nil {
			return fmt.Errorf("label: %w", err)
		}
	}
	*n = *now
	return nil
}

// review puts a leaf's record right against its pull request, and returns
// the leaf as a candidate when its approval covers the pull request's head.
func (q *Queue) review(ctx context.Context, n *node.Node, roles Roles, baseBranch, base string, open map[int][]string) (*cand, error) {
	pr, err := q.Forge.PR(ctx, n.Summary.Record.PR)
	if err != nil {
		return nil, err
	}
	if n.Summary.Record.Stalled == stalledRetargeted && (pr.Base == baseBranch || !pr.Open && !pr.Merged) {
		// Put right, by targeting the base branch again or by a close
		// without a merge: the leaf goes on as before, on this pass.
		err := q.locked(ctx, n, func(n *node.Node) (bool, error) {
			return true, q.unstall(ctx, n)
		})
		if err != nil {
			return nil, err
		}
		if n.Summary.Record.Stalled != "" {
			return nil, nil // a build holds it, or it changed: the next pass
		}
	}
	if pr.Base != baseBranch {
		// Someone pointed the pull request at another branch. Merged
		// there or not, the leaf's change isn't on the base branch, so it
		// stays stalled. It is said once, while the pull request is open.
		if n.Summary.Record.Stalled == stalledRetargeted || !pr.Open {
			return nil, nil
		}
		return nil, q.locked(ctx, n, func(n *node.Node) (bool, error) {
			return true, q.stall(ctx, n, roles, pr, baseBranch)
		})
	}
	if pr.Merged {
		return nil, q.finish(ctx, n, pr)
	}
	if !pr.Open {
		return nil, nil // closed without merging: a turn decides what next
	}
	changed, err := q.Git.Changed(ctx, base, pr.HeadSHA)
	if err != nil {
		return nil, err
	}
	open[n.Number] = changed
	if err := q.attend(ctx, n, pr, changed); err != nil {
		// A comment or a label never holds a merge.
		logr.Errorf("merge pass: #%d: the attention comments on #%d: %v", n.Number, pr.Number, err)
	}
	approval, err := q.approval(ctx, pr, roles, changed)
	if err != nil {
		return nil, err
	}
	covers := n.Summary.Record.Covers
	switch {
	case approval == nil:
		covers = ""
	case approval.Commit == pr.HeadSHA:
		covers = pr.HeadSHA
	case pr.HeadSHA == n.Summary.Record.Passed:
		// The head moved since the approval, by a build pass of the
		// daemon's own that passed its checks, as after a conflict with
		// the base branch: the approval stands.
		covers = pr.HeadSHA
	case covers != pr.HeadSHA:
		// The head moved since the approval, and the daemon didn't move
		// it: the approval no longer covers what changed.
		covers = ""
	}
	if covers != n.Summary.Record.Covers {
		lost := covers == "" && approval != nil
		err := q.locked(ctx, n, func(n *node.Node) (bool, error) {
			n.Summary.Record.Covers = covers
			if lost {
				note := fmt.Sprintf("This pull request changed since @%s approved it, so it needs approval again.", approval.Author.Login)
				if _, err := q.Forge.Comment(ctx, pr.Number, note); err != nil {
					return false, fmt.Errorf("comment: %w", err)
				}
			}
			return true, nil
		})
		if err != nil {
			return nil, err
		}
	}
	if n.Summary.Record.Covers != pr.HeadSHA || approval == nil {
		return nil, nil
	}
	return &cand{n: n, pr: pr, changed: changed, approved: approval.At}, nil
}

// attend puts right the attention comments and the label on a leaf's open
// pull request against its changed paths, the screenshots left out, so a
// push by a person shows on the next pass (docs/merging.md, The pull
// request). The verifier's comments are kept unless their file left the
// diff. Nothing in the queue reads them to decide a merge. A leaf a build
// holds is left to it: its pass writes them itself.
func (q *Queue) attend(ctx context.Context, n *node.Node, pr forge.PR, changed []string) error {
	if !q.Locks.TryLock(n.Number, nil) {
		return nil
	}
	defer q.Locks.Unlock(n.Number)
	rules, err := q.Attention(ctx)
	if err != nil {
		return err
	}
	changed = slices.DeleteFunc(slices.Clone(changed), func(p string) bool { return strings.HasPrefix(p, workspace.ScreenshotsDir+"/") })
	return work.Attention(ctx, q.Forge, n, pr.Number, pr.HeadSHA, rules, changed)
}

// stall assigns the owners to a leaf whose pull request targets another
// branch, records them in asked, and says on the issue what is wrong and how
// to put it right. The caller saves the record after, so a stall that fails
// halfway is tried again on the next pass.
func (q *Queue) stall(ctx context.Context, n *node.Node, roles Roles, pr forge.PR, baseBranch string) error {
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
		if err := q.Forge.Assign(ctx, n.Number, add, nil); err != nil {
			return fmt.Errorf("assign: %w", err)
		}
		n.Assignees = append(n.Assignees, add...)
	}
	note := fmt.Sprintf("Pull request #%d targets `%s`, not the base branch `%s`, so I won't merge it: merged there, this change wouldn't reach `%s`.\n\n"+
		"To put it right, change the pull request's base back to `%s`. I'll go on with it once it targets `%s` again.",
		pr.Number, pr.Base, baseBranch, baseBranch, baseBranch, baseBranch)
	if _, err := q.Forge.Comment(ctx, n.Number, github.Escape(note)); err != nil {
		return fmt.Errorf("comment: %w", err)
	}
	rec := &n.Summary.Record
	rec.Stalled = stalledRetargeted
	rec.Asked = slices.Sorted(slices.Values(owners))
	return nil
}

// unstall takes back a leaf whose stall was put right: it unassigns the
// people the stall assigned, if they still are, and leaves anyone else.
func (q *Queue) unstall(ctx context.Context, n *node.Node) error {
	rec := &n.Summary.Record
	var remove []string
	for _, a := range rec.Asked {
		if slices.Contains(n.Assignees, a) {
			remove = append(remove, a)
		}
	}
	if len(remove) > 0 {
		if err := q.Forge.Assign(ctx, n.Number, nil, remove); err != nil {
			return fmt.Errorf("unassign: %w", err)
		}
		n.Assignees = slices.DeleteFunc(slices.Clone(n.Assignees), func(a string) bool { return slices.Contains(remove, a) })
	}
	rec.Stalled, rec.Asked = "", nil
	return nil
}

// approval is the approving review that stands on a pull request, or nil:
// the newest approval among the people who may approve its changed files,
// unless one of them asks for changes in a newer review of their own
// (docs/merging.md, Approval).
func (q *Queue) approval(ctx context.Context, pr forge.PR, roles Roles, changed []string) (*forge.Review, error) {
	reviews, err := q.Forge.Reviews(ctx, pr.Number)
	if err != nil {
		return nil, err
	}
	latest := map[string]forge.Review{}
	for _, r := range reviews {
		if r.Author.Type != "User" {
			continue
		}
		if r.State == forge.Dismissed {
			// A dismissed review leaves its author with no review that
			// counts: an older approval of theirs doesn't come back.
			delete(latest, strings.ToLower(r.Author.Login))
			continue
		}
		if r.State != forge.Approved && r.State != forge.ChangesRequested {
			continue
		}
		ok, err := roles.MayApprove(ctx, r.Author.Login, changed)
		if err != nil {
			return nil, err
		}
		if ok {
			latest[strings.ToLower(r.Author.Login)] = r
		}
	}
	var best *forge.Review
	for _, r := range latest {
		if r.State == forge.ChangesRequested {
			return nil, nil
		}
		if best == nil || r.At.After(best.At) {
			best = &r
		}
	}
	return best, nil
}

// update merges the base branch into a pull request's branch. A clean merge
// keeps the approval: the record's covers moves to the merge commit. A
// conflict sends the leaf back to Build, and the approval stands for what
// that build pass commits, once it has passed its checks (docs/merging.md,
// Keeping an approval).
func (q *Queue) update(ctx context.Context, c *cand, baseBranch, base string) error {
	return q.locked(ctx, c.n, func(n *node.Node) (bool, error) {
		rec := &n.Summary.Record
		sha, conflicts, err := q.Git.Merge(ctx, n.Number, base, c.pr.HeadSHA)
		if err != nil {
			return false, fmt.Errorf("merge %s into %s: %w", baseBranch, c.pr.Head, err)
		}
		if len(conflicts) > 0 {
			rec.Step, rec.Covers, rec.Attempt = node.Build, "", 0
			note := fmt.Sprintf("`%s` moved and now conflicts with this change in %s. I'm resolving the conflict. The approval stands: this merges once the result passes its checks.",
				baseBranch, "`"+strings.Join(conflicts, "`, `")+"`")
			if _, err := q.Forge.Comment(ctx, c.pr.Number, github.Escape(note)); err != nil {
				return false, fmt.Errorf("comment: %w", err)
			}
			return true, nil
		}
		if err := q.Git.Push(ctx, sha, c.pr.Head, c.pr.HeadSHA); err != nil {
			return false, fmt.Errorf("push the update of %s: %w", c.pr.Head, err)
		}
		rec.Covers = sha
		return true, nil
	})
}

// merge squash-merges a candidate and finishes its leaf. GitHub refusing
// the merge, as for a required check that is still running, is no error:
// the pull request waits, and the pass goes on to the next.
func (q *Queue) merge(ctx context.Context, c *cand) (bool, error) {
	if !q.Locks.TryLock(c.n.Number, nil) {
		return false, nil
	}
	defer q.Locks.Unlock(c.n.Number)
	// A merge can't be taken back, so the record is read once more under
	// the lock: a stop or a revision written since the pass read the leaf
	// wins, and the next pass decides again.
	now, err := forge.Node(ctx, q.Forge, q.AppSlug, c.n.Number)
	if err != nil {
		return false, err
	}
	was, err1 := c.n.Summary.Record.Marker()
	is, err2 := now.Summary.Record.Marker()
	if err := errors.Join(err1, err2); err != nil {
		return false, err
	}
	if was != is || now.Closed {
		return false, nil
	}
	err = q.Forge.Merge(ctx, c.pr.Number, c.pr.HeadSHA)
	if errors.Is(err, github.ErrNotMergeable) || errors.Is(err, github.ErrHeadMoved) {
		logr.Infof("merge pass: GitHub won't merge #%d for #%d yet: %v", c.pr.Number, c.n.Number, err)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	logr.Infof("merged #%d for #%d", c.pr.Number, c.n.Number)
	if err := q.finishLocked(ctx, c.n, c.pr); err != nil {
		return true, err
	}
	q.tag(ctx, c.n)
	return true, nil
}

// finish closes a leaf whose pull request merged, whoever merged it.
func (q *Queue) finish(ctx context.Context, n *node.Node, pr forge.PR) error {
	if !q.Locks.TryLock(n.Number, nil) {
		return nil
	}
	defer q.Locks.Unlock(n.Number)
	if err := q.finishLocked(ctx, n, pr); err != nil {
		return err
	}
	q.tag(ctx, n)
	return nil
}

// finishLocked removes the leaf's labels, closes it as done, and deletes
// its branch. GitHub closes the leaf itself through “Closes #N” when the
// base branch is the default branch; closing it again is harmless, and on
// any other base branch it is the only close (docs/merging.md, After the
// merge).
func (q *Queue) finishLocked(ctx context.Context, n *node.Node, pr forge.PR) error {
	n.Closed = true
	if add, remove := n.StepLabels(); len(add)+len(remove) > 0 {
		if err := q.Forge.Label(ctx, n.Number, add, remove); err != nil {
			return fmt.Errorf("label: %w", err)
		}
	}
	if err := q.Forge.Close(ctx, n.Number, true); err != nil {
		return fmt.Errorf("close: %w", err)
	}
	if err := q.Forge.DeleteBranch(ctx, pr.Head); err != nil {
		return fmt.Errorf("delete %s: %w", pr.Head, err)
	}
	return nil
}

// tag tags the base branch after a root leaf is finished, when the config
// says tags: semver (docs/tagging.md). A sub-issue's merge tags nothing. A
// tag or comment that fails is logged and said on the leaf's thread, and
// the close and the branch deletion stand.
func (q *Queue) tag(ctx context.Context, n *node.Node) {
	if n.Parent != 0 || q.Tagger == nil || q.Tags == nil {
		return
	}
	tags, err := q.Tags(ctx)
	if err != nil {
		logr.Errorf("merge pass: #%d: read tags from the config: %v", n.Number, err)
		return
	}
	if tags != config.TagsSemver {
		return
	}
	baseBranch, err := q.BaseBranch(ctx)
	if err != nil {
		logr.Errorf("merge pass: #%d: read base_branch from the config: %v", n.Number, err)
		return
	}
	name, err := q.Tagger.Tag(ctx, n.Number, baseBranch)
	if err == nil {
		if name != "" {
			logr.Infof("tagged %s as %s for #%d", baseBranch, name, n.Number)
		}
		return
	}
	logr.Errorf("merge pass: #%d: %v", n.Number, err)
	note := fmt.Sprintf("I couldn't tag `%s` with its next version after this merge: %v", baseBranch, err)
	if name != "" {
		note = fmt.Sprintf("I tagged `%s` as `%s` after this merge, but couldn't say so: %v", baseBranch, name, err)
	}
	if _, err := q.Forge.Comment(ctx, n.Number, github.Escape(note)); err != nil {
		logr.Errorf("merge pass: #%d: say the failed tag: %v", n.Number, err)
	}
}
