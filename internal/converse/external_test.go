package converse

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/forge/shadow"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/node"
)

// hookBody is the body the daemon files for externalPlan's sub-issue in
// acme/lib, from acme/site.
const hookBody = "The library exposes a hook.\n\nIt is documented.\n\n### Done when\n\n- A hook exists\n- It is in the README\n\n<!-- issuedog:filed from=acme/site -->\n"

// externalPlan is a parent's plan with a sub-issue in acme/lib and a local
// sibling after it.
func externalPlan() node.Agreement {
	return node.Agreement{
		Outcome: "The site signs in.", DoneWhen: []string{"Sign-in works"}, Approach: "Check sign-in on the site.",
		Children: []node.Child{
			{Repo: "acme/lib", Title: "Expose the sign-in hook", Outcome: "The library exposes a hook.\n\nIt is documented.", DoneWhen: []string{"A hook exists", "It is in the README"}},
			{Title: "Call the hook", Outcome: "The site calls it.", DoneWhen: []string{"ok"}, After: []string{"Expose the sign-in hook"}},
		},
	}
}

// newExternalWorld is a world whose repo is acme/site, with the App
// installed on acme/lib too.
func newExternalWorld(t *testing.T) (*world, *forgetest.Repos) {
	t.Helper()
	w := newWorld(t)
	repos := forgetest.NewRepos(slug)
	repos.Install("acme/lib")
	w.loop.Others, w.loop.Own = repos, "acme/site"
	return w, repos
}

// externalSplit opens a parent at Plan whose summary holds externalPlan,
// written as a turn would have, and approves it with a 👍 on the summary,
// so the next pass carries the split out. The decision schema refuses a
// sub-issue's repo for now, so no turn can propose this plan yet.
func (w *world) externalSplit() int {
	w.t.Helper()
	ctx := context.Background()
	n := w.f.Open("olga", "Sign in on the site", "The site needs sign-in.")
	rec := node.Record{Step: node.Plan, Kind: node.Parent, Rev: 2, Scope: node.ScopeOwn, Changed: w.f.Now(),
		Seen: w.f.Now(), SeenIDs: []string{node.BodyID(n)}}
	body, err := node.Summary{Record: rec, Agreement: externalPlan()}.Render()
	is.NoErr(w.t, err)
	id, err := w.f.Comment(ctx, n, body)
	is.NoErr(w.t, err)
	w.f.ThumbComment(id, "olga")
	return n
}

func TestASplitFilesASubIssueInAnotherRepo(t *testing.T) {
	w, repos := newExternalWorld(t)
	n := w.externalSplit()
	w.pass()

	rec := w.rec(n)
	is.Equal(t, node.Build, rec.Step)
	is.Equal(t, 2, rec.Rev, "recording the filed issue keeps the revision")
	is.True(t, rec.IsApproved(), "and the approval")
	kids := w.node(n).Summary.Agreement.Children
	is.Equal(t, "acme/lib#1", kids[0].Filed)
	is.Equal(t, 0, kids[0].Number)
	is.Equal(t, 2, kids[1].Number)

	filed := repos.Issue("acme/lib", 1)
	is.Equal(t, "Expose the sign-in hook", filed.Title)
	is.Equal(t, hookBody, filed.Body, "the outcome, the done-when list and the marker, nothing else")
	is.Equal(t, slug+"[bot]", filed.Author)
	is.Equal(t, []string{"file in acme/lib: Expose the sign-in hook", "block #2 by acme/lib#1"}, repos.Log)
	is.Equal(t, []int{1}, repos.BlockedBy("acme/lib", 2))
	is.Len(t, 0, w.f.Issue(2).BlockedBy, "nothing local blocks the sibling")
	is.Contains(t, w.f.AppComments(n)[0], "[acme/lib#1](https://github.com/acme/lib/issues/1) **Expose the sign-in hook**")
}

func TestASplitThatStoppedHalfwayFilesNothingTwice(t *testing.T) {
	w, repos := newExternalWorld(t)
	// An issue a person filed with the same title isn't the daemon's, and
	// neither is one the App filed from another repo.
	repos.Add("acme/lib", "olga", "Expose the sign-in hook", "By hand.")
	other, err := node.FiledMarker("acme/other")
	is.NoErr(t, err)
	repos.Add("acme/lib", slug+"[bot]", "Expose the sign-in hook", "From elsewhere.\n"+other)
	n := w.externalSplit()
	w.f.Fail = func(write string) error {
		if strings.HasSuffix(write, ": Call the hook") {
			return errors.New("github is down")
		}
		return nil
	}
	_, err = w.loop.Pass(context.Background())
	is.NoErr(t, err)
	is.Equal(t, node.Plan, w.rec(n).Step, "the summary wasn't written")
	is.Equal(t, "", w.node(n).Summary.Agreement.Children[0].Filed)

	w.f.Fail = nil
	w.pass()
	is.Equal(t, node.Build, w.rec(n).Step)
	is.Equal(t, "acme/lib#3", w.node(n).Summary.Agreement.Children[0].Filed)
	is.Equal(t, []string{"file in acme/lib: Expose the sign-in hook", "block #2 by acme/lib#3"}, repos.Log,
		"the issue filed before the stop was found by its marker and title, not filed twice")
}

func TestARefusedLinkToAFiledIssueIsLogged(t *testing.T) {
	w, repos := newExternalWorld(t)
	repos.RefuseLinks("acme/lib")
	n := w.externalSplit()
	stop := logtest.Capture(t, logr.All)
	w.pass()
	logs := stop()

	is.Equal(t, node.Build, w.rec(n).Step, "the split goes on")
	is.Equal(t, "acme/lib#1", w.node(n).Summary.Agreement.Children[0].Filed)
	is.Equal(t, 2, w.node(n).Summary.Agreement.Children[1].Number)
	is.Len(t, 0, repos.BlockedBy("acme/lib", 2))
	is.Contains(t, logs, "#2 isn't blocked by acme/lib#1")
}

func TestAShadowRunFilesNothingInAnotherRepo(t *testing.T) {
	w, repos := newExternalWorld(t)
	n := w.externalSplit()
	w.f.Log = nil
	w.loop.Forge = &shadow.Forge{Real: w.f, AppSlug: slug}
	w.loop.Others = &shadow.Repos{Real: repos}
	stop := logtest.Capture(t, logr.All)
	w.pass()
	logs := stop()

	is.Contains(t, logs, "shadow: would file in acme/lib: Expose the sign-in hook")
	is.Contains(t, logs, hookBody)
	is.Len(t, 0, repos.Log, "nothing was written to acme/lib")
	is.True(t, repos.Issue("acme/lib", 1) == nil)
	is.Len(t, 0, w.f.Log, "nor to the repo itself")
	is.Equal(t, node.Plan, w.rec(n).Step)
}

func TestARevisedPlanKeepsTheIssueFiledForASubIssue(t *testing.T) {
	old := externalPlan().Children
	old[0].Filed = "acme/lib#7"
	next := externalPlan().Children
	next = append(next, node.Child{Repo: "acme/other", Title: "Expose the sign-in hook", Outcome: "Elsewhere."})
	got := carry(old, next)
	is.Equal(t, "acme/lib#7", got[0].Filed)
	is.Equal(t, "", got[2].Filed, "the same title in another repo isn't that issue")
}

// The decision schema still refuses a sub-issue's repo, so no turn can
// propose a plan that files anything yet.
func TestAPlanNamingAnotherRepoIsRefusedForNow(t *testing.T) {
	w, repos := newExternalWorld(t)
	n := w.f.Open("olga", "Sign in on the site", "The site needs sign-in.")
	plan := externalPlan()
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: &plan})
	stop := logtest.Capture(t, logr.All)
	w.pass()
	logs := stop()
	is.Contains(t, logs, "additional properties 'repo' not allowed")
	is.Equal(t, 1, w.rec(n).Fails)
	is.Len(t, 0, w.node(n).Summary.Agreement.Children)
	is.Len(t, 0, repos.Log)
}
