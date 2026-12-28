package work

import (
	"bytes"
	"context"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/node"
)

// countedRepos counts the reads of an issue's state.
type countedRepos struct {
	*forgetest.Repos
	reads int
}

func (c *countedRepos) State(ctx context.Context, repo string, number int) (forge.IssueState, error) {
	c.reads++
	return c.Repos.State(ctx, repo, number)
}

// afterFiled files a parent whose plan has a sub-issue in acme/lib and the
// local leaves named after it, which build on the parent's approval, and
// returns the parent and the leaves. The sub-issue in acme/lib is filed as
// filed, or not yet when it is "".
func (w *world) afterFiled(filed string, titles ...string) (parent int, leaves []int) {
	w.t.Helper()
	parent = w.leaf("Sign in on the site", 0, func(r *node.Record) { r.Kind = node.Parent })
	kids := []node.Child{{Repo: "acme/lib", Title: "Expose the hook", Outcome: "o", DoneWhen: []string{"ok"}, Filed: filed}}
	for _, title := range titles {
		n := w.leaf(title, parent, func(r *node.Record) { r.Approved, r.By, r.Scope = 0, "", node.ScopeParent })
		leaves = append(leaves, n)
		kids = append(kids, node.Child{Title: title, Outcome: "o", Number: n, After: []string{" Expose the hook "}})
	}
	w.edit(parent, func(s *node.Summary) { s.Agreement.Children = kids })
	return parent, leaves
}

func TestALeafAfterAFiledIssueWaitsUntilItIsCompleted(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	w := newWorld(t)
	repos := &countedRepos{Repos: forgetest.NewRepos(slug)}
	repos.Install("acme/lib")
	w.loop.Others = repos
	parent, leaves := w.afterFiled("", "Call the hook", "Document the call")
	var logs bytes.Buffer
	logtest.CaptureTo(t, &logs, logr.I)

	is.False(t, w.pass(), "a sub-issue not filed yet holds the leaves after it")
	is.Equal(t, []string{"open nodes: 3, waiting on a person: 0, leaves blocked by an open issue: 2, parents waiting on their sub-issues: 1"},
		idleLines(&logs))
	is.Equal(t, 0, repos.reads)

	filed := repos.Add("acme/lib", slug+"[bot]", "Expose the hook", "o")
	w.edit(parent, func(s *node.Summary) { s.Agreement.Children[0].Filed = node.FiledRef("acme/lib", filed) })
	is.False(t, w.pass(), "an open filed issue holds them")
	is.Equal(t, 1, repos.reads, "the filed issue is read once in a pass")

	repos.SetState("acme/lib", filed, forge.StateNotPlanned)
	is.False(t, w.pass(), "so does one closed as not planned")
	is.Len(t, 0, w.b.runs)
	is.Len(t, 1, idleLines(&logs), "the counts stayed the same")

	repos.SetState("acme/lib", filed, forge.StateCompleted)
	w.buildsOnce()
	is.True(t, w.pass(), "one closed as completed frees them")
	is.Equal(t, node.Review, w.rec(leaves[0]).Step)
}

func TestAFailedReadOfAFiledIssueHoldsTheLeaf(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	w := newWorld(t)
	// The App isn't installed on acme/lib, so its issue can't be read.
	w.loop.Others = forgetest.NewRepos(slug)
	_, leaves := w.afterFiled("acme/lib#4", "Call the hook")
	ready := w.leaf("Ready", 0, nil)
	var logs bytes.Buffer
	logtest.CaptureTo(t, &logs, logr.All)

	w.buildsOnce()
	is.True(t, w.pass(), "the pass goes on to the next leaf")
	is.Equal(t, node.Review, w.rec(ready).Step)
	is.Equal(t, node.Build, w.rec(leaves[0]).Step)
	logr.Wait()
	is.Contains(t, logs.String(), "work pass: #2 waits on acme/lib#4, whose state can't be read")

	is.False(t, w.pass(), "a pass with nothing else to build is idle, not failed")
	is.Equal(t, []string{"open nodes: 3, waiting on a person: 1, leaves blocked by an open issue: 1, parents waiting on their sub-issues: 1"},
		idleLines(&logs))
}

// dependsOn makes leaf n's own plan name refs in blocked_by.
func (w *world) dependsOn(n int, refs ...string) {
	w.t.Helper()
	w.edit(n, func(s *node.Summary) { s.Agreement.BlockedBy = refs })
}

func TestALeafWaitsWhileAnIssueInAnotherRepoItDependsOnIsOpen(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	w := newWorld(t)
	repos := &countedRepos{Repos: forgetest.NewRepos(slug)}
	repos.Install("acme/lib")
	w.loop.Others = repos
	dep := repos.Add("acme/lib", "lena", "The hook", "")
	ref := node.FiledRef("acme/lib", dep)
	first := w.leaf("Call the hook", 0, nil)
	w.dependsOn(first, ref, "#99")
	// The other names it in its entry in its parent's plan only, so it
	// waits even though no link was made.
	parent := w.leaf("Sign in on the site", 0, func(r *node.Record) { r.Kind = node.Parent })
	second := w.leaf("Document the call", parent, func(r *node.Record) { r.Approved, r.By, r.Scope = 0, "", node.ScopeParent })
	w.edit(parent, func(s *node.Summary) {
		s.Agreement.Children = []node.Child{{Title: "Document the call", Outcome: "o", Number: second, BlockedBy: []string{ref}}}
	})
	var logs bytes.Buffer
	logtest.CaptureTo(t, &logs, logr.I)

	is.False(t, w.pass(), "an open dependency holds both")
	is.Equal(t, []string{"open nodes: 3, waiting on a person: 0, leaves blocked by an open issue: 2, parents waiting on their sub-issues: 1"},
		idleLines(&logs))
	is.Equal(t, 1, repos.reads, "the issue is read once in a pass")
	is.Len(t, 0, w.b.runs)

	repos.SetState("acme/lib", dep, forge.StateNotPlanned)
	w.buildsOnce()
	is.True(t, w.pass(), "closed either way frees them")
	is.Equal(t, node.Review, w.rec(first).Step)
	w.buildsOnce()
	is.True(t, w.pass())
	is.Equal(t, node.Review, w.rec(second).Step)
}

func TestTwoSpellingsOfADependencyAreReadOnceInAPass(t *testing.T) {
	w := newWorld(t)
	repos := &countedRepos{Repos: forgetest.NewRepos(slug)}
	repos.Install("acme/lib")
	w.loop.Others = repos
	dep := repos.Add("acme/lib", "lena", "The hook", "")
	first := w.leaf("Call the hook", 0, nil)
	w.dependsOn(first, node.FiledRef("Acme/Lib", dep))
	second := w.leaf("Document the call", 0, nil)
	w.dependsOn(second, node.FiledRef("acme/lib", dep))

	is.False(t, w.pass(), "an open dependency holds both")
	is.Equal(t, 1, repos.reads, "the issue is read once in a pass, however it is spelled")
	is.False(t, w.pass())
	is.Equal(t, 2, repos.reads, "and once in the next")
	is.Len(t, 0, w.b.runs)
}

func TestADependencyThatCantBeReadHoldsTheLeaf(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	w := newWorld(t)
	repos := forgetest.NewRepos(slug)
	w.loop.Others = repos
	unread := w.leaf("Call the hook", 0, nil)
	// The App isn't installed on acme/lib, so its issue can't be read.
	w.dependsOn(unread, "acme/lib#4")
	repos.Install("acme/gone")
	gone := w.leaf("Document the call", 0, nil)
	w.dependsOn(gone, "acme/gone#4")
	ready := w.leaf("Ready", 0, nil)
	var logs bytes.Buffer
	logtest.CaptureTo(t, &logs, logr.All)

	w.buildsOnce()
	is.True(t, w.pass(), "the pass goes on to the next leaf")
	is.Equal(t, node.Review, w.rec(ready).Step)
	is.Equal(t, node.Build, w.rec(unread).Step)
	is.Equal(t, node.Build, w.rec(gone).Step)
	logr.Wait()
	is.Contains(t, logs.String(), "work pass: #1 waits on acme/lib#4, whose state can't be read")
	is.Contains(t, logs.String(), "work pass: #2 waits on acme/gone#4, which is gone")

	is.False(t, w.pass(), "a pass with nothing else to build is idle, not failed")
	is.Equal(t, []string{"open nodes: 3, waiting on a person: 1, leaves blocked by an open issue: 2, parents waiting on their sub-issues: 0"},
		idleLines(&logs))
}
