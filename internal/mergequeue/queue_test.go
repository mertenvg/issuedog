package mergequeue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/node"
	"github.com/mertenvg/issuedog/internal/nodelock"
	"github.com/mertenvg/issuedog/internal/release"
	"github.com/mertenvg/issuedog/internal/work"
)

const slug = "issuedog"

type people struct{}

func (people) MayApprove(_ context.Context, login string, paths []string) (bool, error) {
	switch login {
	case "olga":
		return true, nil
	case "carl":
		for _, p := range paths {
			if strings.HasPrefix(p, "internal/auth") {
				return true, nil
			}
		}
	}
	return false, nil
}

func (people) Owners(context.Context) ([]string, error) { return []string{"olga"}, nil }

// git is a fake repo: a commit's name lists what it holds, so "m2+a" holds
// m2, and merging base m2 into head "m1+a" gives "m2+a".
type git struct {
	tips      map[string]string
	changed   map[string][]string // by head's own part, such as "a"
	conflicts map[string][]string
	pushes    []string
}

func own(head string) string { return head[strings.Index(head, "+")+1:] }

func (g *git) Sync(context.Context) error { return nil }
func (g *git) Tip(_ context.Context, b string) (string, bool, error) {
	s, ok := g.tips[b]
	return s, ok, nil
}
func (g *git) Contains(_ context.Context, sha, ancestor string) (bool, error) {
	return strings.HasPrefix(sha, ancestor), nil
}
func (g *git) Merge(_ context.Context, _ int, base, head string) (string, []string, error) {
	if c := g.conflicts[own(head)]; c != nil {
		return "", c, nil
	}
	return base + "+" + own(head), nil, nil
}
func (g *git) Changed(_ context.Context, _, head string) ([]string, error) {
	return g.changed[own(head)], nil
}
func (g *git) Push(_ context.Context, sha, branch, old string) error {
	if g.tips[branch] != old {
		return errors.New("stale")
	}
	g.tips[branch] = sha
	g.pushes = append(g.pushes, branch+"="+sha)
	return nil
}

type world struct {
	t     *testing.T
	f     *forgetest.Fake
	g     *git
	q     *Queue
	rules []config.AttentionRule // the config's attention rules
	tags  string                 // the config's tags
	next  versions
}

// versions stands in for the version computation: the version for a
// commit, or none for a commit it hasn't got.
type versions map[string]release.Version

func (v versions) Next(_ context.Context, commit string) (release.Version, bool, error) {
	ver, ok := v[commit]
	return ver, ok, nil
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, rules: []config.AttentionRule{{Why: config.DefaultAttentionWhy, Paths: []string{config.Path}}}, f: forgetest.New(slug), g: &git{tips: map[string]string{"main": "m1"}, changed: map[string][]string{}, conflicts: map[string][]string{}},
		next: versions{}}
	w.q = &Queue{
		Forge: w.f, Git: w.g, Locks: &nodelock.Locks{}, AppSlug: slug,
		Roles:      func(context.Context) (Roles, error) { return people{}, nil },
		BaseBranch: func(context.Context) (string, error) { return "main", nil },
		Attention:  func(context.Context) ([]config.AttentionRule, error) { return w.rules, nil },
		Tags:       func(context.Context) (string, error) { return w.tags, nil },
		Tagger:     &release.Tagger{Forge: w.f, Git: w.g, Next: w.next},
	}
	return w
}

// leaf files a root leaf at Review with an open pull request whose head is
// "m1+<name>", already checked, touching paths.
func (w *world) leaf(name string, urgent bool, paths ...string) (issue, pr int) {
	w.t.Helper()
	return w.review(w.f.Open("olga", name, "body"), name, urgent, paths...)
}

// subLeaf files a leaf as leaf does, as a sub-issue of a new root.
func (w *world) subLeaf(name string, paths ...string) (issue, pr int) {
	w.t.Helper()
	root := w.f.Open("olga", "root of "+name, "body")
	return w.review(w.f.OpenUnder(root, "olga", name, "body"), name, false, paths...)
}

// review puts issue at Review as a leaf, as leaf describes.
func (w *world) review(issue int, name string, urgent bool, paths ...string) (int, int) {
	w.t.Helper()
	ctx := context.Background()
	branch, head := "issuedog/"+name, "m1+"+name
	w.g.tips[branch], w.g.changed[name] = head, paths
	pr, err := w.f.OpenPR(ctx, branch, "main", "feat: "+name, "Closes")
	is.NoErr(w.t, err)
	w.f.SetPR(pr, func(p *forge.PR) { p.HeadSHA = head })
	sum := node.Summary{Record: node.Record{Step: node.Review, Kind: node.Leaf, Rev: 1, Approved: 1, Scope: node.ScopeOwn,
		PR: pr, Passed: head, Urgent: urgent}}
	body, err := sum.Render()
	is.NoErr(w.t, err)
	_, err = w.f.Comment(ctx, issue, body)
	is.NoErr(w.t, err)
	is.NoErr(w.t, w.f.Label(ctx, issue, []string{"issuedog:review"}, nil))
	return issue, pr
}

func (w *world) pass() bool {
	w.t.Helper()
	merged, err := w.q.Pass(context.Background())
	is.NoErr(w.t, err)
	return merged
}

func (w *world) rec(n int) node.Record {
	w.t.Helper()
	nd, err := forge.Node(context.Background(), w.f, slug, n)
	is.NoErr(w.t, err)
	return nd.Summary.Record
}

func (w *world) pr(n int) forge.PR {
	w.t.Helper()
	pr, err := w.f.PR(context.Background(), n)
	is.NoErr(w.t, err)
	return pr
}

func TestMergesOnlyWithAStandingApproval(t *testing.T) {
	w := newWorld(t)
	n, pr := w.leaf("a", false, "internal/web/a.go")

	is.False(t, w.pass(), "no review yet")
	w.f.Review(pr, "wes", forge.Approved, "")
	w.f.Review(pr, "carl", forge.Approved, "")
	is.False(t, w.pass(), "neither may approve these files")
	is.Equal(t, "", w.rec(n).Covers)

	w.f.Review(pr, "olga", forge.Approved, "")
	w.f.Review(pr, "olga", forge.Commented, "one more thought")
	is.True(t, w.pass(), "a later comment doesn't undo an approval")
	is.True(t, w.pr(pr).Merged)
	is.True(t, w.f.Issue(n).Closed)
	is.False(t, w.f.Issue(n).NotPlanned)
	is.Len(t, 0, w.f.Issue(n).Labels)
	is.Equal(t, []string{"issuedog/a"}, w.f.Deleted)
	is.False(t, w.pass())
}

func TestChangesRequestedAndAMovedHead(t *testing.T) {
	w := newWorld(t)
	n, pr := w.leaf("a", false, "internal/auth/a.go")
	w.f.Review(pr, "carl", forge.Approved, "")
	w.f.Review(pr, "olga", forge.ChangesRequested, "rename it")
	is.False(t, w.pass(), "an owner asks for changes")
	w.f.Review(pr, "olga", forge.Approved, "")
	w.f.Refuse[pr] = true
	is.False(t, w.pass(), "GitHub refuses: a required check is running")
	is.Equal(t, "m1+a", w.rec(n).Covers)
	is.False(t, w.f.Issue(n).Closed)

	// Someone pushes after the approval, so the head isn't one the daemon
	// built and checked: the approval no longer covers it.
	w.f.Refuse[pr] = false
	w.g.tips["issuedog/a"], w.g.changed["a2"] = "m1+a2", []string{"internal/auth/a.go"}
	w.f.SetPR(pr, func(p *forge.PR) { p.HeadSHA = "m1+a2" })
	is.False(t, w.pass())
	is.Equal(t, "", w.rec(n).Covers)
	notes := w.f.AppComments(pr)
	is.Len(t, 1, notes)
	is.Contains(t, notes[0], "needs approval again")
	is.False(t, w.pass())
	is.Len(t, 1, w.f.AppComments(pr), "said once")

	w.f.Review(pr, "carl", forge.Approved, "")
	is.False(t, w.pass(), "approved again, but the new head isn't checked yet")
	is.Equal(t, "m1+a2", w.rec(n).Covers)
}

func TestAnApprovalStandsThroughTheDaemonsOwnCommits(t *testing.T) {
	w := newWorld(t)
	a, prA := w.leaf("a", false, "x.go")
	b, prB := w.leaf("b", false, "y.go")
	c, prC := w.leaf("c", false, "z.go")
	for _, pr := range []int{prA, prB, prC} {
		w.f.Review(pr, "olga", forge.Approved, "")
	}
	is.True(t, w.pass())
	is.True(t, w.pr(prA).Merged, "the oldest approval first")
	is.True(t, w.f.Issue(a).Closed)

	// main moved: b is brought up to date and keeps its approval, but
	// waits for its check; c isn't touched until b is through.
	w.g.tips["main"] = "m2"
	is.False(t, w.pass())
	is.Equal(t, []string{"issuedog/b=m2+b"}, w.g.pushes)
	w.f.SetPR(prB, func(p *forge.PR) { p.HeadSHA = "m2+b" })
	rb := w.rec(b)
	is.Equal(t, "m2+b", rb.Covers)
	is.Equal(t, "m1+b", rb.Passed)
	is.Equal(t, node.Review, rb.Step)
	is.False(t, w.pass(), "not merged before the work loop checked the new head")
	is.Len(t, 1, w.g.pushes)

	// The work loop checks it; then it merges.
	nd, err := forge.Node(context.Background(), w.f, slug, b)
	is.NoErr(t, err)
	nd.Summary.Record.Passed = "m2+b"
	body, err := nd.Summary.Render()
	is.NoErr(t, err)
	is.NoErr(t, w.f.EditComment(context.Background(), nd.SummaryID, body))
	is.True(t, w.pass())
	is.True(t, w.pr(prB).Merged)

	// c conflicts with the new main: back to Build.
	w.g.tips["main"] = "m3"
	w.g.conflicts["c"] = []string{"z.go"}
	is.False(t, w.pass())
	rc := w.rec(c)
	is.Equal(t, node.Build, rc.Step)
	is.Equal(t, "", rc.Covers)
	is.Contains(t, w.f.AppComments(prC)[0], "conflicts with this change in `z.go`")
	is.Contains(t, w.f.AppComments(prC)[0], "The approval stands")
	is.Equal(t, []string{"issuedog:build"}, w.f.Issue(c).Labels)
	is.False(t, w.pass())

	// The work loop resolves the conflict and its checks pass on the new
	// head. The approval, given on the old head, stands: it merges.
	w.g.conflicts["c"] = nil
	w.g.tips["issuedog/c"], w.g.changed["c"] = "m3+c", []string{"z.go"}
	w.f.SetPR(prC, func(p *forge.PR) { p.HeadSHA = "m3+c" })
	nd, err = forge.Node(context.Background(), w.f, slug, c)
	is.NoErr(t, err)
	nd.Summary.Record.Step, nd.Summary.Record.Passed = node.Review, "m3+c"
	body, err = nd.Summary.Render()
	is.NoErr(t, err)
	is.NoErr(t, w.f.EditComment(context.Background(), nd.SummaryID, body))
	is.True(t, w.pass())
	is.True(t, w.pr(prC).Merged)
	is.Len(t, 1, w.f.AppComments(prC), "and nobody is asked to approve again")
}

func TestTheMergeOrder(t *testing.T) {
	w := newWorld(t)
	_, prA := w.leaf("a", false, "shared.go", "a.go")
	_, prB := w.leaf("b", false, "b.go")
	_, prU := w.leaf("u", true, "shared.go")
	_, prD := w.leaf("d", false, "shared.go") // open, not approved: still counts as overlap
	for _, pr := range []int{prA, prB, prU} {
		w.f.Review(pr, "olga", forge.Approved, "")
	}
	var order []int
	for range 3 {
		is.True(t, w.pass())
		for _, pr := range []int{prA, prB, prU} {
			if w.pr(pr).Merged && !contains(order, pr) {
				order = append(order, pr)
			}
		}
	}
	is.Equal(t, []int{prU, prB, prA}, order, "urgent, then the least overlap, then the rest")
	is.False(t, w.pr(prD).Merged)
}

func contains(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestAPullRequestMergedByHandIsFinished(t *testing.T) {
	w := newWorld(t)
	n, pr := w.leaf("a", false, "a.go")
	w.f.SetPR(pr, func(p *forge.PR) { p.Open, p.Merged = false, true })
	is.False(t, w.pass())
	is.True(t, w.f.Issue(n).Closed)
	is.Equal(t, []string{"issuedog/a"}, w.f.Deleted)

	// One closed without merging is left for a turn.
	m, pr2 := w.leaf("b", false, "b.go")
	w.f.SetPR(pr2, func(p *forge.PR) { p.Open = false })
	is.False(t, w.pass())
	is.False(t, w.f.Issue(m).Closed)
}

func TestAStoppedLeafIsNotMerged(t *testing.T) {
	w := newWorld(t)
	n, pr := w.leaf("a", false, "a.go")
	w.f.Review(pr, "olga", forge.Approved, "")
	set := func(stopped bool) {
		nd, err := forge.Node(context.Background(), w.f, slug, n)
		is.NoErr(t, err)
		nd.Summary.Record.Stopped = stopped
		body, err := nd.Summary.Render()
		is.NoErr(t, err)
		is.NoErr(t, w.f.EditComment(context.Background(), nd.SummaryID, body))
	}
	set(true)
	w.g.tips["main"] = "m2"
	is.False(t, w.pass())
	is.False(t, w.pr(pr).Merged)
	is.Len(t, 0, w.g.pushes, "nor brought up to date")
	set(false)
	w.g.tips["main"] = "m1"
	is.True(t, w.pass())
}

func TestADismissedReview(t *testing.T) {
	w := newWorld(t)
	_, pr := w.leaf("a", false, "a.go")
	// An approval, then the same person asks for changes, and someone
	// dismisses that: the older approval doesn't come back.
	w.f.Review(pr, "olga", forge.Approved, "")
	w.f.Review(pr, "olga", forge.Dismissed, "")
	is.False(t, w.pass())
	is.False(t, w.pr(pr).Merged)
}

// retargeted files an approved leaf whose pull request targets scratch,
// and runs the pass that stalls it.
func (w *world) retargeted() (n, pr int) {
	w.t.Helper()
	n, pr = w.leaf("a", false, "a.go")
	w.f.Review(pr, "olga", forge.Approved, "")
	w.f.SetPR(pr, func(p *forge.PR) { p.Base = "scratch" })
	is.False(w.t, w.pass())
	is.Equal(w.t, stalledRetargeted, w.rec(n).Stalled)
	return n, pr
}

func TestARetargetedPullRequestSaysSoOnce(t *testing.T) {
	w := newWorld(t)
	n, pr := w.retargeted()
	is.False(t, w.pr(pr).Merged)
	r := w.rec(n)
	is.Equal(t, []string{"olga"}, r.Asked)
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
	notes := w.f.AppComments(n)
	is.Len(t, 2, notes, "the summary and one comment")
	is.Contains(t, notes[1], fmt.Sprintf("Pull request #%d targets `scratch`, not the base branch `main`", pr))
	is.Contains(t, notes[1], "change the pull request's base back to `main`")
	is.Contains(t, notes[0], "stalled: retargeted")
	is.Len(t, 0, w.f.AppComments(pr), "said on the issue, not on the pull request")

	// Someone unassigns the owner, but the cause is the same: nothing
	// more is said.
	is.NoErr(t, w.f.Assign(context.Background(), n, nil, []string{"olga"}))
	writes := len(w.f.Log)
	is.False(t, w.pass())
	is.Len(t, writes, w.f.Log, "a later pass on the same cause writes nothing")
	is.Len(t, 0, w.f.Issue(n).Assignees)
}

func TestARetargetedPullRequestGoesOnOnceTargetedBack(t *testing.T) {
	w := newWorld(t)
	n, pr := w.retargeted()
	is.NoErr(t, w.f.Assign(context.Background(), n, []string{"wes"}, nil))

	w.f.SetPR(pr, func(p *forge.PR) { p.Base = "main" })
	is.True(t, w.pass(), "taken back and merged on the same pass")
	is.True(t, w.pr(pr).Merged)
	is.True(t, w.f.Issue(n).Closed)
	r := w.rec(n)
	is.Equal(t, "", r.Stalled)
	is.Len(t, 0, r.Asked)
	is.Equal(t, []string{"wes"}, w.f.Issue(n).Assignees, "only the people the stall assigned are unassigned")
	is.Len(t, 2, w.f.AppComments(n), "nothing more is said")
}

func TestARetargetedPullRequestClosedWithoutMerging(t *testing.T) {
	w := newWorld(t)
	n, pr := w.retargeted()

	w.f.SetPR(pr, func(p *forge.PR) { p.Open = false })
	is.False(t, w.pass())
	r := w.rec(n)
	is.Equal(t, "", r.Stalled)
	is.Len(t, 0, r.Asked)
	is.Len(t, 0, w.f.Issue(n).Assignees)
	is.False(t, w.f.Issue(n).Closed, "a turn decides what next")
	is.Equal(t, node.Review, r.Step)
	is.Len(t, 2, w.f.AppComments(n))
}

func TestAPullRequestMergedIntoAnotherBranchStaysStalled(t *testing.T) {
	w := newWorld(t)
	n, pr := w.retargeted()

	w.f.SetPR(pr, func(p *forge.PR) { p.Merged, p.Open = true, false })
	writes := len(w.f.Log)
	is.False(t, w.pass())
	is.Len(t, writes, w.f.Log)
	is.Equal(t, stalledRetargeted, w.rec(n).Stalled)
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
	is.False(t, w.f.Issue(n).Closed, "the leaf's change isn't on the base branch")

	// One merged there before a pass saw it open is left alone too.
	m, pr2 := w.leaf("b", false, "b.go")
	w.f.SetPR(pr2, func(p *forge.PR) { p.Base, p.Merged, p.Open = "scratch", true, false })
	is.False(t, w.pass())
	is.False(t, w.f.Issue(m).Closed)
}

// A stop written after the pass read the leaf, and before its merge, wins.
func TestAStopWrittenDuringThePassWins(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	n, pr := w.leaf("a", false, "a.go")
	w.f.Review(pr, "olga", forge.Approved, "")
	read, err := forge.Node(ctx, w.f, slug, n)
	is.NoErr(t, err)
	stopped := *read
	stopped.Summary.Record.Stopped = true
	body, err := stopped.Summary.Render()
	is.NoErr(t, err)
	is.NoErr(t, w.f.EditComment(ctx, read.SummaryID, body))

	merged, err := w.q.merge(ctx, &cand{n: read, pr: w.pr(pr)})
	is.NoErr(t, err)
	is.False(t, merged)
	is.False(t, w.pr(pr).Merged)
}

// push moves a leaf's branch, as a person's push does, to a head that
// changes paths.
func (w *world) push(name, own string, pr int, paths ...string) {
	head := "m1+" + own
	w.g.tips["issuedog/"+name], w.g.changed[own] = head, paths
	w.f.SetPR(pr, func(p *forge.PR) { p.HeadSHA = head })
}

// onFiles are the App's review comments on a pull request, as
// "path:line body".
func (w *world) onFiles(pr int) []string {
	var out []string
	for _, c := range w.f.AppReviewComments(pr) {
		out = append(out, fmt.Sprintf("%s:%d %s", c.Path, c.Line, c.Body))
	}
	return out
}

const configLook = ".issuedog/config.yaml:0 **Look closer:**\nthe daemon's own config changes\n\n<!-- issuedog:attention -->"

func TestAPersonsPushPutsTheAttentionCommentsRight(t *testing.T) {
	w := newWorld(t)
	w.rules = append(w.rules, config.AttentionRule{Why: "pictures", Paths: []string{".issuedog/screenshots/"}})
	_, pr := w.leaf("a", false, "a.go")
	is.False(t, w.pass())
	is.Len(t, 0, w.onFiles(pr))
	is.Len(t, 0, w.pr(pr).Labels)

	// A push that adds a match gets its comment and the label, at the new
	// head; the screenshots are left out.
	w.push("a", "b", pr, "a.go", ".issuedog/config.yaml", ".issuedog/screenshots/a.png")
	is.False(t, w.pass())
	is.Equal(t, []string{configLook}, w.onFiles(pr))
	is.Contains(t, strings.Join(w.f.Log, "\n"), fmt.Sprintf("review comment on #%d .issuedog/config.yaml:0 at m1+b", pr))
	is.Equal(t, []string{"pr:attention"}, w.pr(pr).Labels)

	// One that takes the match out again loses both.
	w.push("a", "c", pr, "a.go")
	is.False(t, w.pass())
	is.Len(t, 0, w.onFiles(pr))
	is.Len(t, 0, w.pr(pr).Labels)
}

func TestTheMergePassKeepsTheVerifiersCommentsOnTheDiff(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	_, pr := w.leaf("a", false, "a.go", "b.go")
	look := func(path string) int64 {
		id, err := w.f.ReviewComment(ctx, pr, "m1+a", path, 3, "**Look closer:** this loops\n\n"+work.VerifierMarker)
		is.NoErr(t, err)
		return id
	}
	a, b := look("a.go"), look("b.go")
	is.NoErr(t, w.f.Label(ctx, pr, []string{"pr:attention"}, nil))

	// Neither file matches a rule; both are still in the diff.
	writes := len(w.f.Log)
	is.False(t, w.pass())
	is.Len(t, writes, w.f.Log, "a pull request that is right gets no write")

	// b.go left the diff: its comment goes, and a.go's keeps the label.
	w.push("a", "b", pr, "a.go")
	is.False(t, w.pass())
	got := w.f.AppReviewComments(pr)
	is.Len(t, 1, got)
	is.Equal(t, a, got[0].ID)
	is.Contains(t, strings.Join(w.f.Log, "\n"), fmt.Sprintf("delete review comment %d on #%d", b, pr))
	is.Equal(t, []string{"pr:attention"}, w.pr(pr).Labels)

	// a.go left too: no attention comment is left, nor the label.
	w.push("a", "c", pr, "c.go")
	is.False(t, w.pass())
	is.Len(t, 0, w.onFiles(pr))
	is.Len(t, 0, w.pr(pr).Labels)
}

func TestAPullRequestWithTheRightAttentionGetsNoWrite(t *testing.T) {
	w := newWorld(t)
	_, pr := w.leaf("a", false, "a.go", ".issuedog/config.yaml")
	is.False(t, w.pass())
	is.Equal(t, []string{configLook}, w.onFiles(pr))

	writes := len(w.f.Log)
	is.False(t, w.pass())
	is.Len(t, writes, w.f.Log)
}

func TestTheAttentionCommentsNeverHoldAMerge(t *testing.T) {
	w := newWorld(t)
	_, pr := w.leaf("a", false, "a.go", ".issuedog/config.yaml")
	w.f.Review(pr, "olga", forge.Approved, "")
	w.f.Fail = func(write string) error {
		if strings.HasPrefix(write, "review comment") {
			return errors.New("GitHub is down")
		}
		return nil
	}
	is.True(t, w.pass())
	is.True(t, w.pr(pr).Merged)

	// Nor does a config the rules can't be read from.
	w2 := newWorld(t)
	_, pr2 := w2.leaf("a", false, "a.go")
	w2.f.Review(pr2, "olga", forge.Approved, "")
	w2.q.Attention = func(context.Context) ([]config.AttentionRule, error) { return nil, errors.New("no config") }
	is.True(t, w2.pass())
	is.True(t, w2.pr(pr2).Merged)
}

func TestABuildHoldingTheLeafWritesItsOwnAttention(t *testing.T) {
	w := newWorld(t)
	n, pr := w.leaf("a", false, ".issuedog/config.yaml")
	is.True(t, w.q.Locks.TryLock(n, nil))
	is.False(t, w.pass())
	is.Len(t, 0, w.onFiles(pr))
	w.q.Locks.Unlock(n)
	is.False(t, w.pass())
	is.Equal(t, []string{configLook}, w.onFiles(pr))
}

// A root leaf's merge, with tags: semver, tags main's tip and says so once
// on the leaf; whoever merged the pull request.
func TestARootLeafsMergeTagsTheBaseBranch(t *testing.T) {
	w := newWorld(t)
	w.tags = config.TagsSemver
	w.next["m1"] = release.Version{Minor: 1}
	n, pr := w.leaf("a", false, "a.go")
	w.f.Review(pr, "olga", forge.Approved, "")
	is.True(t, w.pass())
	is.True(t, w.f.Issue(n).Closed)
	is.Equal(t, []forgetest.Tag{{Name: "v0.1.0", SHA: "m1"}}, w.f.Tags)
	notes := w.f.AppComments(n)
	is.Len(t, 2, notes, "the summary and one comment")
	is.Equal(t, "I tagged `main` at m1 as `v0.1.0`.", notes[1])
	is.Len(t, 0, w.f.AppComments(pr), "said on the leaf, not on the pull request")

	// One a person merged is tagged the same way.
	w.g.tips["main"] = "m2"
	w.next["m2"] = release.Version{Minor: 1, Patch: 1}
	m, pr2 := w.leaf("b", false, "b.go")
	w.f.SetPR(pr2, func(p *forge.PR) { p.Open, p.Merged = false, true })
	is.False(t, w.pass())
	is.True(t, w.f.Issue(m).Closed)
	is.Equal(t, []forgetest.Tag{{Name: "v0.1.0", SHA: "m1"}, {Name: "v0.1.1", SHA: "m2"}}, w.f.Tags)
	is.Equal(t, "I tagged `main` at m2 as `v0.1.1`.", w.f.AppComments(m)[1])
}

// noTag merges a leaf in w and checks that its merge made no tag and no
// comment.
func noTag(t *testing.T, w *world, n, pr int) {
	t.Helper()
	w.f.Review(pr, "olga", forge.Approved, "")
	is.True(t, w.pass())
	is.True(t, w.f.Issue(n).Closed)
	is.Len(t, 0, w.f.Tags)
	is.Len(t, 1, w.f.AppComments(n), "the summary alone")
	is.NotContains(t, strings.Join(w.f.Log, "\n"), "tag ")
}

func TestASubIssuesMergeTagsNothing(t *testing.T) {
	w := newWorld(t)
	w.tags = config.TagsSemver
	w.next["m1"] = release.Version{Minor: 1}
	n, pr := w.subLeaf("a", "a.go")
	noTag(t, w, n, pr)
}

func TestARepoWithoutTagsIsTaggedNever(t *testing.T) {
	w := newWorld(t)
	w.next["m1"] = release.Version{Minor: 1}
	n, pr := w.leaf("a", false, "a.go")
	noTag(t, w, n, pr)
}

// A tip that needs no tag, as one with a v* tag on it already, gets none.
func TestATaggedTipGetsNoTag(t *testing.T) {
	w := newWorld(t)
	w.tags = config.TagsSemver
	n, pr := w.leaf("a", false, "a.go")
	noTag(t, w, n, pr)
}

func TestAFailedTagLeavesTheCloseInPlace(t *testing.T) {
	w := newWorld(t)
	w.tags = config.TagsSemver
	w.next["m1"] = release.Version{Minor: 1}
	w.f.Fail = func(write string) error {
		if strings.HasPrefix(write, "tag ") {
			return errors.New("GitHub is down")
		}
		return nil
	}
	n, pr := w.leaf("a", false, "a.go")
	w.f.Review(pr, "olga", forge.Approved, "")
	is.True(t, w.pass())
	is.True(t, w.pr(pr).Merged)
	is.True(t, w.f.Issue(n).Closed)
	is.False(t, w.f.Issue(n).NotPlanned)
	is.Equal(t, []string{"issuedog/a"}, w.f.Deleted)
	is.Len(t, 0, w.f.Tags)
	notes := w.f.AppComments(n)
	is.Len(t, 2, notes, "the summary and one comment")
	is.Contains(t, notes[1], "I couldn't tag `main` with its next version after this merge")
	is.Contains(t, notes[1], "GitHub is down")
	is.False(t, w.pass())
	is.Len(t, 2, w.f.AppComments(n), "said once")
}
