package converse

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge"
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

// newExternalWorld is a world whose repo is acme/site and whose config
// lists acme/lib, with the App installed on acme/lib too.
func newExternalWorld(t *testing.T) (*world, *forgetest.Repos) {
	t.Helper()
	w := newWorld(t)
	repos := forgetest.NewRepos(slug)
	repos.Install("acme/lib")
	w.loop.Others, w.loop.Own, w.loop.Repos = repos, "acme/site", []string{"Acme/Lib"}
	return w, repos
}

// externalSplit opens a parent at Plan whose summary holds externalPlan,
// written as a turn would have, and approves it with a 👍 on the summary,
// so the next pass carries the split out.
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

func TestAPlanNamingAnotherRepoAsksForApprovalBeforeFiling(t *testing.T) {
	w, repos := newExternalWorld(t)
	n := w.f.Open("olga", "Sign in on the site", "The site needs sign-in.")
	plan := externalPlan()
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: &plan})
	w.pass()
	rec := w.rec(n)
	is.Equal(t, node.Plan, rec.Step)
	is.Equal(t, node.ScopeOwn, rec.Scope)
	is.False(t, rec.IsApproved())
	is.Contains(t, w.last(n), "Revision 2 of the plan")
	is.Equal(t, "acme/lib", w.node(n).Summary.Agreement.Children[0].Repo)
	is.Len(t, 0, repos.Log, "nothing is filed before the approval")

	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.pass()
	is.Equal(t, node.Build, w.rec(n).Step)
	is.Equal(t, "acme/lib#1", w.node(n).Summary.Agreement.Children[0].Filed)
	is.Equal(t, hookBody, repos.Issue("acme/lib", 1).Body)
}

func TestAPlanNamingARepoItMayNotFileInIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ repo, rule string }{
		"this repo":     {"Acme/Site", "`Acme/Site`, which is this repo"},
		"unlisted":      {"acme/other", "`acme/other`, which the config's `repos` doesn't list"},
		"not installed": {"acme/gone", "`acme/gone`, where the App isn't installed"},
	} {
		t.Run(name, func(t *testing.T) {
			w, repos := newExternalWorld(t)
			repos.Install("acme/other")
			w.loop.Repos = append(w.loop.Repos, "acme/gone")
			n := w.f.Open("olga", "Sign in on the site", "The site needs sign-in.")
			w.script(n, interpret.Decision{Decision: interpret.Revise, Agreement: &node.Agreement{Outcome: "The site signs in."}})
			w.pass()
			before := w.node(n).Summary

			w.f.Say(n, "carl", "Plan it.")
			plan := externalPlan()
			plan.Children[0].Repo = tc.repo
			w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: &plan})
			w.pass()
			after := w.node(n).Summary
			is.Equal(t, before.Agreement, after.Agreement, "the plan isn't taken")
			is.Equal(t, before.Record.Rev, after.Record.Rev)
			is.Equal(t, node.Discuss, after.Record.Step)
			is.Equal(t, 0, after.Record.Fails, "a refusal isn't a failed run")
			is.Contains(t, w.last(n), "I haven't taken this plan")
			is.Contains(t, w.last(n), tc.rule)
			is.Equal(t, []string{"carl"}, w.f.Issue(n).Assignees, "assigned as for a question")
			is.Equal(t, []string{"carl"}, after.Record.Asked)
			is.Len(t, 0, repos.Log)
			is.Equal(t, 0, w.pass(), "the node waits for a person")
		})
	}
}

func TestAPlanNamingTheRepoTheIssueWasFiledFromIsRefused(t *testing.T) {
	w, f := newFiledWorld(t, "acme/lib")
	repos := forgetest.NewRepos(slug)
	repos.Install("acme/lib")
	w.loop.Others, w.loop.Own = repos, "acme/site"
	n := w.file(f, "acme/lib")
	w.pass()
	is.True(t, w.rec(n).Waiting)

	w.f.ThumbBody(n, "olga")
	plan := externalPlan()
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: &plan})
	w.pass()
	rec := w.rec(n)
	is.Equal(t, node.Discuss, rec.Step)
	is.Equal(t, 1, rec.Rev)
	is.Len(t, 0, w.node(n).Summary.Agreement.Children)
	is.Contains(t, w.last(n), "`acme/lib`, which this issue was filed from")
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
	is.Len(t, 0, repos.Log)
}

func TestAPlanNamingAnotherRepoNeedsApprovalUnderAnApprovedParent(t *testing.T) {
	w, repos := newExternalWorld(t)
	n := w.f.Open("olga", "Accounts", "People need accounts.")
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: &node.Agreement{Outcome: "o", DoneWhen: []string{"d"},
		Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}}}}})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.pass()
	is.Equal(t, node.Build, w.rec(n).Step)

	plan := externalPlan()
	w.script(2, interpret.Decision{Decision: interpret.Split, Agreement: &plan})
	w.pass()
	rec := w.rec(2)
	is.Equal(t, node.Plan, rec.Step)
	is.Equal(t, node.ScopeOwn, rec.Scope, "the parent's approval doesn't cover it")
	is.False(t, rec.IsApproved())
	is.Contains(t, w.last(2), "Revision 2 of the plan")
	is.Equal(t, []string{"olga"}, w.f.Issue(2).Assignees)
	is.Len(t, 0, repos.Log)
}

func TestAnOutcomeCheckNamingAnotherRepoNeedsApproval(t *testing.T) {
	w, repos := newExternalWorld(t)
	n := w.f.Open("olga", "Accounts", "People need accounts.")
	plan := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}}}}
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: plan})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.script(2, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.settle()
	w.f.SetClosed(2, true)

	more := *plan
	more.Children = []node.Child{{Title: "A", Outcome: "a", Number: 2, DoneWhen: []string{"ok"}}, {Repo: "acme/lib", Title: "Fix B", Outcome: "b", DoneWhen: []string{"ok"}}}
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Equal(t, interpret.CheckOutcome, turn.Task)
		return interpret.Decision{Decision: interpret.Split, Agreement: &more, Reply: "Item d fails."}
	})
	w.pass()
	r := w.rec(n)
	is.Equal(t, node.Plan, r.Step)
	is.Equal(t, 3, r.Rev)
	is.False(t, r.IsApproved(), "the approval isn't carried over")
	is.Contains(t, w.last(n), "Revision 3 of the plan")
	is.Len(t, 0, repos.Log)
}

func TestAnOutcomeCheckWaitsOnAFiledIssue(t *testing.T) {
	w, repos := newExternalWorld(t)
	n := w.externalSplit()
	w.script(2, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.settle()
	is.Equal(t, "acme/lib#1", w.node(n).Summary.Agreement.Children[0].Filed)
	w.f.SetClosed(2, true)
	turns := len(w.claude.turns)

	// Every local sub-issue is closed, but the filed issue isn't done: no
	// turn is asked for, which the script would fail.
	w.settle()
	repos.SetState("acme/lib", 1, forge.StateNotPlanned)
	w.settle()
	// One whose state can't be read holds the check too, and is logged.
	w.loop.Others = forgetest.NewRepos(slug)
	stop := logtest.Capture(t, logr.All)
	w.settle()
	is.Contains(t, stop(), "its outcome check waits on acme/lib#1, whose state can't be read")
	is.Len(t, turns, w.claude.turns)
	is.Equal(t, node.Build, w.rec(n).Step)

	w.loop.Others = repos
	repos.SetState("acme/lib", 1, forge.StateCompleted)
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Equal(t, interpret.CheckOutcome, turn.Task)
		return interpret.Decision{Decision: interpret.Met}
	})
	w.settle()
	is.True(t, w.f.Issue(n).Closed)
	is.Contains(t, w.last(n), "every done-when item holds")
}
