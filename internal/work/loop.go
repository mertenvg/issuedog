// Package work is the work loop (docs/work.md): it builds and verifies
// one leaf at a time, and opens the leaf's pull request when its checks
// pass.
package work

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/authority"
	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/node"
	"github.com/mertenvg/issuedog/internal/nodelock"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/verify"
)

// ErrUsageLimit is what a Bench's error wraps when a run hit the usage
// limit: the pass ends without counting as an attempt.
var ErrUsageLimit = errors.New("usage limit")

// RunKind names a run for the config's per-run settings.
type RunKind string

const (
	BuildRun  RunKind = "build"
	VerifyRun RunKind = "verify"
)

// Run is one run of Claude for the bench to make.
type Run struct {
	ID   string
	Kind RunKind
	// Start is the commit the checkout is at. Target, if set, is a commit
	// the checkout also holds, at refs/heads/target.
	Start, Target string
	Prompt        string
	System        []byte
	Schema        []byte
	// AppURL is, for a verify run of a repo with an app, the URL its
	// browser opens; empty for any other run, which gets no browser.
	AppURL string
}

// Bench is the sandbox and the repo as the work loop needs them.
type Bench interface {
	// Sync fetches the remote's branches.
	Sync(ctx context.Context) error
	// Tip is a branch's commit on the remote as of the last Sync, or false
	// when there is no such branch.
	Tip(ctx context.Context, branch string) (string, bool, error)
	// Run runs Claude in a fresh checkout and returns the run's raw result
	// and the commit the checkout's HEAD ended at, which is Start when the
	// run committed nothing. For a verify run with an AppURL, that is the
	// commit the bench made of the screenshots that changed, if any did.
	Run(ctx context.Context, run Run) (raw []byte, head string, err error)
	// Check runs the verify commands in a fresh checkout of head.
	Check(ctx context.Context, id, head string, cmds []string) ([]verify.CommandResult, error)
	// Changed are the paths that differ between base and head.
	Changed(ctx context.Context, base, head string) ([]string, error)
	// Lines are the line numbers of path at head that the diff between
	// base and head's merge base and head adds or changes.
	Lines(ctx context.Context, base, head, path string) ([]int, error)
	// Conflicts reports whether head no longer merges cleanly into base.
	Conflicts(ctx context.Context, base, head string) (bool, error)
	// Push moves the branch to sha, if its tip is still old ("" for a new
	// branch).
	Push(ctx context.Context, sha, branch, old string) error
}

// Roles is what the work loop asks about people.
type Roles interface {
	Role(ctx context.Context, login string) (authority.Role, error)
	Owners(ctx context.Context) ([]string, error)
	Approvers(ctx context.Context, paths []string) ([]string, error)
}

// Settings are the config values a pass reads, as of its start.
type Settings struct {
	BaseBranch  string
	Commands    []string
	MaxAttempts int
	// AppURL is where the repo's app listens, from the config's app
	// section; empty without one.
	AppURL string
	// Attention is the config's attention rules.
	Attention []config.AttentionRule
}

// Loop is the work loop for one repo.
type Loop struct {
	Forge    forge.Forge
	Bench    Bench
	Roles    func(ctx context.Context) (Roles, error)
	Settings func(ctx context.Context) (Settings, error)
	Locks    *nodelock.Locks
	AppSlug  string
	// Others reaches the repos beside this one, where the issues filed for
	// a parent's sub-issues in other repos are read.
	Others forge.Repos
	// NewID names a run; each call must give a new name.
	NewID func() string

	idle idleLog
}

// ready reports whether a leaf can be built now, but for its blockers
// (docs/work.md, Which leaf is next).
func ready(n *node.Node) bool {
	r := n.Summary.Record
	return !n.IsNew() && !n.Closed && r.Kind == node.Leaf &&
		(r.Step == node.Build || r.Step == node.Verify) &&
		(r.IsApproved() || r.Scope == node.ScopeParent) &&
		len(n.Assignees) == 0 && !r.Stopped && !r.Waiting
}

// covered reports whether a leaf that builds on its parent's approval is
// one its parent's plan lists. A sub-issue moved under another issue isn't.
func covered(n *node.Node, nodes map[int]*node.Node) bool {
	if r := n.Summary.Record; r.IsApproved() || r.Scope != node.ScopeParent {
		return true
	}
	p, ok := nodes[n.Parent]
	return ok && !p.IsNew() && slices.ContainsFunc(p.Summary.Agreement.Children, func(c node.Child) bool { return c.Number == n.Number })
}

// needsRecheck reports whether the leaf's pull request was brought up to
// date and its new head isn't checked yet.
func needsRecheck(n *node.Node) bool {
	r := n.Summary.Record
	return !n.IsNew() && !n.Closed && r.Kind == node.Leaf && r.Step == node.Review &&
		r.Covers != "" && r.Covers != r.Passed && !r.Stopped
}

// Pass builds the next ready leaf, if there is one, and reports whether it
// built anything. The usage limit ends the pass with an error matching
// ErrUsageLimit. A pass that built, rechecked and stalled nothing logs the
// idle line, when it is due (docs/running.md, Startup).
func (l *Loop) Pass(ctx context.Context) (bool, error) {
	var t tally
	done, acted, err := l.pass(ctx, &t)
	switch {
	case done || acted:
		l.idle.forget()
	case err == nil:
		l.idle.log(l.Forge.Now(), t)
	}
	return done, err
}

// pass is Pass, and also reports whether it stalled or took back a leaf. It
// tallies the nodes it reads in t, for the idle line.
func (l *Loop) pass(ctx context.Context, t *tally) (bool, bool, error) {
	nodes, order, err := forge.Nodes(ctx, l.Forge, l.AppSlug)
	if err != nil {
		return false, false, fmt.Errorf("work pass: %w", err)
	}
	acted := l.stalls(ctx, nodes, order)
	t.count(nodes, order)
	// A pull request the merge queue brought up to date is checked first: a
	// merge is waiting on it (docs/merging.md).
	for _, num := range order {
		n := nodes[num]
		if !needsRecheck(n) {
			continue
		}
		done, err := l.held(ctx, n.Number, func(ctx context.Context) (bool, error) { return l.recheck(ctx, n.Number) })
		if done || err != nil {
			return done, acted, err
		}
	}
	var cands []*node.Node
	for _, num := range order {
		n := nodes[num]
		// A leaf its parent's plan doesn't list was said to stall above.
		if !ready(n) || !covered(n, nodes) {
			continue
		}
		cands = append(cands, n)
	}
	// An urgent leaf first, then the one that became ready first.
	slices.SortStableFunc(cands, func(a, b *node.Node) int {
		ra, rb := a.Summary.Record, b.Summary.Record
		if ra.Urgent != rb.Urgent {
			if ra.Urgent {
				return -1
			}
			return 1
		}
		return cmp.Or(ra.Changed.Compare(rb.Changed), cmp.Compare(a.Number, b.Number))
	})
	states := map[string]filedState{}
	for _, n := range cands {
		if l.heldByOthers(ctx, n, nodes, states) {
			t.Blocked++
			continue
		}
		blocked, err := l.Forge.BlockersOpen(ctx, n.Number)
		if err != nil {
			return false, acted, fmt.Errorf("work pass: #%d: %w", n.Number, err)
		}
		if blocked {
			t.Blocked++
			continue
		}
		done, err := l.held(ctx, n.Number, func(ctx context.Context) (bool, error) { return l.build(ctx, n.Number, nodes) })
		if done || err != nil {
			return done, acted, err
		}
	}
	return false, acted, nil
}

// filedState is what a pass read of an issue in another repo: one filed
// for a sub-issue, or one a leaf depends on.
type filedState struct {
	state forge.IssueState
	err   error
}

// heldByOthers reports whether a leaf waits on an issue in another repo:
// one its parent's plan puts it after whose filed issue isn't closed as
// completed, or one it depends on, named in its own plan or in its entry
// in its parent's, that is still open. A sub-issue in another repo not
// filed yet holds the leaf too, and so does an issue whose state can't be
// read, which is logged (docs/work.md, Which leaf is next). Each issue is
// read once per pass, through states. A dependency in this repo holds the
// leaf through its link, which BlockersOpen reads.
func (l *Loop) heldByOthers(ctx context.Context, n *node.Node, nodes map[int]*node.Node, states map[string]filedState) bool {
	deps := n.Summary.Agreement.BlockedBy
	if p, ok := nodes[n.Parent]; ok && !p.IsNew() {
		kids := p.Summary.Agreement.Children
		if i := slices.IndexFunc(kids, func(c node.Child) bool { return c.Number == n.Number }); i >= 0 {
			for _, dep := range kids[i].After {
				j := slices.IndexFunc(kids, func(c node.Child) bool {
					return c.Repo != "" && strings.TrimSpace(c.Title) == strings.TrimSpace(dep)
				})
				if j < 0 {
					continue
				}
				ref := kids[j].Filed
				if ref == "" {
					return true
				}
				got, ok := l.readOther(ctx, n, ref, states)
				if !ok || got != forge.StateCompleted {
					return true
				}
			}
			deps = append(slices.Clone(deps), kids[i].BlockedBy...)
		}
	}
	for _, dep := range deps {
		if repo, _, ok := node.ParseDependency(dep); !ok || repo == "" {
			continue
		}
		got, ok := l.readOther(ctx, n, dep, states)
		switch {
		case !ok || got == forge.StateOpen:
			return true
		case got == forge.StateGone || got == forge.StateMoved:
			// Nothing says the work is done or dropped.
			logr.Warnf("work pass: #%d waits on %s, which is %s", n.Number, dep, got)
			return true
		}
		// Closed either way frees the leaf: the dependency is settled.
	}
	return false
}

// readOther reads the state of the issue in another repo that ref names,
// as owner/name#N, once per pass through states, and reports false, having
// logged why, when it can't be read. States is keyed on the lower-cased repo
// and the number, as GitHub matches repo names, so two spellings of one issue
// share a read; a ref that doesn't parse keeps its spelling.
func (l *Loop) readOther(ctx context.Context, n *node.Node, ref string, states map[string]filedState) (forge.IssueState, bool) {
	key := ref
	if repo, number, ok := node.ParseFiled(ref); ok {
		key = node.FiledRef(strings.ToLower(repo), number)
	}
	got, ok := states[key]
	if !ok {
		got = l.readFiled(ctx, ref)
		states[key] = got
	}
	if got.err != nil {
		logr.Errorf("work pass: #%d waits on %s, whose state can't be read: %v", n.Number, ref, got.err)
		return "", false
	}
	return got.state, true
}

// readFiled reads the state of the issue in another repo that ref names,
// as owner/name#N.
func (l *Loop) readFiled(ctx context.Context, ref string) filedState {
	repo, number, ok := node.ParseFiled(ref)
	switch {
	case !ok:
		return filedState{err: fmt.Errorf("%q isn't owner/name#N", ref)}
	case l.Others == nil:
		return filedState{err: errors.New("the loop can't reach another repo")}
	}
	state, err := l.Others.State(ctx, repo, number)
	return filedState{state: state, err: err}
}

// held runs one job on a node under its build lock, which a stop can
// cancel. It reports false when the node is locked already or the job found
// nothing to do, so the pass goes on to the next.
func (l *Loop) held(ctx context.Context, number int, job func(ctx context.Context) (bool, error)) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if !l.Locks.TryLock(number, cancel) {
		return false, nil
	}
	did, err := job(ctx)
	stopped := ctx.Err() != nil
	l.Locks.Unlock(number)
	switch {
	case errors.Is(err, ErrUsageLimit):
		return false, fmt.Errorf("work pass: #%d: %w", number, err)
	case stopped:
		logr.Infof("work pass: the work on #%d was cancelled", number)
		return true, nil
	case err != nil:
		return true, fmt.Errorf("work pass: #%d: %w", number, err)
	}
	return did, nil
}

// branch is the leaf's branch: its pull request's, once it has one, so a
// new title doesn't start a second branch.
func (l *Loop) branch(ctx context.Context, n *node.Node) (string, error) {
	if pr := n.Summary.Record.PR; pr != 0 {
		got, err := l.Forge.PR(ctx, pr)
		if err != nil {
			return "", fmt.Errorf("read pull request #%d: %w", pr, err)
		}
		if got.Open && got.Head != "" {
			return got.Head, nil
		}
	}
	return Branch(n.Number, n.Title), nil
}

var slugRE = regexp.MustCompile(`[^a-z0-9]+`)

// Branch is a leaf's branch: issuedog/<number>-<slug of its title>.
func Branch(number int, title string) string {
	slug := strings.Trim(slugRE.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	if slug == "" {
		return repo.BranchPrefix + strconv.Itoa(number)
	}
	return repo.BranchPrefix + strconv.Itoa(number) + "-" + slug
}

// FindingsKind is the kind of the marker in the comment that holds a failed
// pass's findings: <!-- issuedog:findings rev=2 attempt=1 -->.
const FindingsKind = "findings"

// lastFindings are the findings of the newest failed pass on the node's
// current revision, or "".
func lastFindings(n *node.Node) string {
	rev := strconv.Itoa(n.Summary.Record.Rev)
	for i := len(n.Thread) - 1; i >= 0; i-- {
		c := n.Thread[i]
		if !n.AppWrote(c) {
			continue
		}
		for _, m := range github.ParseMarkers(c.Body) {
			if m.Kind == FindingsKind && m.Fields["rev"] == rev {
				return c.Body
			}
		}
	}
	return ""
}

func parentView(n *node.Node, nodes map[int]*node.Node) *interpret.ParentView {
	p, ok := nodes[n.Parent]
	if !ok || p.IsNew() {
		return nil
	}
	return &interpret.ParentView{Number: p.Number, Title: p.Title, Summary: p.Summary}
}
