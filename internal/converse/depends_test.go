package converse

import (
	"context"
	"slices"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/node"
)

// leafDependingOn is leafPlan naming refs in blocked_by.
func leafDependingOn(refs ...string) *node.Agreement {
	a := leafPlan()
	a.BlockedBy = refs
	return a
}

func TestATakenLeafIsBlockedByTheIssuesItDependsOn(t *testing.T) {
	w, repos := newExternalWorld(t)
	lib := repos.Add("acme/lib", "lena", "The hook", "")
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")
	other := w.f.Open("stranger", "Sessions", "Sessions first.")

	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafDependingOn("#2", "acme/lib#1")})
	w.pass()
	is.Equal(t, node.Plan, w.rec(n).Step)
	is.Len(t, 0, w.f.Issue(n).BlockedBy, "nothing is linked before the plan is taken")
	is.Len(t, 0, repos.Log)
	sum := w.f.AppComments(n)[0]
	is.Contains(t, sum, "Blocked by: #2, [acme/lib#1](https://github.com/acme/lib/issues/1)")

	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.pass()
	is.Equal(t, node.Build, w.rec(n).Step)
	is.Equal(t, []int{other}, w.f.Issue(n).BlockedBy)
	is.Equal(t, []int{lib}, repos.BlockedBy("acme/lib", n))
	is.Equal(t, []string{"block #1 by acme/lib#1"}, repos.Log)

	// A later plan that is taken again links what is linked already
	// without an error.
	w.f.Say(n, "olga", "Also log the sign-in, same dependencies.")
	again := leafDependingOn("#2", "acme/lib#1")
	again.DoneWhen = append(again.DoneWhen, "It is logged")
	w.script(n, func(t interpret.Turn) interpret.Decision {
		return interpret.Decision{Decision: interpret.Build, Agreement: again, BasedOn: t.EventIDs()}
	})
	w.pass()
	ask, ok := w.node(n).AskComment(w.rec(n).Rev)
	is.True(t, ok)
	w.f.ThumbComment(ask, "olga")
	w.pass()
	is.Equal(t, node.Build, w.rec(n).Step)
	is.Equal(t, []int{other}, w.f.Issue(n).BlockedBy)
	is.Equal(t, []int{lib}, repos.BlockedBy("acme/lib", n))
}

func TestARevisionThatDropsADependencyRemovesItsLinkOnly(t *testing.T) {
	w, repos := newExternalWorld(t)
	repos.Add("acme/lib", "lena", "The hook", "")
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")
	w.f.Open("stranger", "Sessions", "Sessions first.")
	byHand := w.f.Open("stranger", "Audit", "Someone linked this by hand.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafDependingOn("#2", "acme/lib#1")})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.pass()
	is.NoErr(t, w.f.Block(context.Background(), n, byHand))
	rev := w.rec(n).Rev

	w.f.Say(n, "olga", "Sessions and the hook aren't needed after all.")
	w.script(n, func(t interpret.Turn) interpret.Decision {
		return interpret.Decision{Decision: interpret.Build, Agreement: leafPlan(), BasedOn: t.EventIDs()}
	})
	w.f.Log = nil
	w.pass()
	rec := w.rec(n)
	is.Equal(t, rev+1, rec.Rev, "a dropped dependency is a new revision")
	is.False(t, rec.IsApproved())
	is.Equal(t, []int{byHand}, w.f.Issue(n).BlockedBy, "the link the plan made is gone, the human's stays")
	is.True(t, slices.Contains(w.f.Log, "unblock #1 by #2"), "%v", w.f.Log)
	is.Len(t, 0, repos.BlockedBy("acme/lib", n))
	is.Equal(t, "unblock #1 by acme/lib#1", repos.Log[len(repos.Log)-1])
}

func TestASplitBlocksALocalSubIssueByTheIssuesItDependsOn(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Accounts", "People need accounts.")
	other := w.f.Open("stranger", "Sessions", "Sessions first.")
	plan := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{
		{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}, BlockedBy: []string{"#2"}},
		{Title: "B", Outcome: "b", DoneWhen: []string{"ok"}, After: []string{"A"}, BlockedBy: []string{"#2"}},
	}}
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: plan})
	w.pass()
	is.Contains(t, w.f.AppComments(n)[0], "**A**: a _(blocked by #2)_")
	is.Contains(t, w.f.AppComments(n)[0], "**B**: b _(after A)_ _(blocked by #2)_")

	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.f.Log = nil
	w.pass()
	kids := w.node(n).Summary.Agreement.Children
	a, b := kids[0].Number, kids[1].Number
	is.Equal(t, []int{other}, w.f.Issue(a).BlockedBy)
	is.Equal(t, []int{a, other}, w.f.Issue(b).BlockedBy, "after its sibling, then its dependency")

	// A revision that drops B's dependency removes that link only; its
	// sibling's stays, and so does A's.
	w.f.Say(n, "olga", "B doesn't need sessions.")
	next := *plan
	next.Children = []node.Child{kids[0], kids[1]}
	next.Children[1].BlockedBy = nil
	w.script(n, func(t interpret.Turn) interpret.Decision {
		return interpret.Decision{Decision: interpret.Split, Agreement: &next, BasedOn: t.EventIDs()}
	})
	w.pass()
	is.Equal(t, []int{other}, w.f.Issue(a).BlockedBy)
	is.Equal(t, []int{a}, w.f.Issue(b).BlockedBy)
}

func TestADependencyInAnotherRepoNeedsNoApprovalUnderAnApprovedParent(t *testing.T) {
	w, repos := newExternalWorld(t)
	lib := repos.Add("acme/lib", "lena", "The hook", "")
	n := w.f.Open("olga", "Accounts", "People need accounts.")
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: &node.Agreement{Outcome: "o", DoneWhen: []string{"d"},
		Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}}}}})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.pass()

	w.script(2, interpret.Decision{Decision: interpret.Build, Agreement: leafDependingOn("acme/lib#1")})
	w.pass()
	rec := w.rec(2)
	is.Equal(t, node.Build, rec.Step)
	is.Equal(t, node.ScopeParent, rec.Scope, "it files nothing in acme/lib")
	is.Equal(t, []int{lib}, repos.BlockedBy("acme/lib", 2))
	is.Len(t, 0, w.f.Issue(2).Assignees)
}

func TestARefusedLinkToADependencyIsLogged(t *testing.T) {
	w, repos := newExternalWorld(t)
	repos.Add("acme/lib", "lena", "The hook", "")
	repos.RefuseLinks("acme/lib")
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafDependingOn("acme/lib#1")})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	stop := logtest.Capture(t, logr.All)
	w.pass()
	logs := stop()

	is.Equal(t, node.Build, w.rec(n).Step, "the plan is taken")
	is.Len(t, 0, repos.BlockedBy("acme/lib", n))
	is.Contains(t, logs, "#1 isn't blocked by acme/lib#1")
}

func TestADependencyGitHubCantLinkFailsTheWrite(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Accounts", "People need accounts.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafDependingOn("#99")})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	_, err := w.loop.Pass(context.Background())
	is.NoErr(t, err)
	is.Equal(t, node.Plan, w.rec(n).Step, "the summary wasn't written")
	is.False(t, w.rec(n).IsApproved())
}

func TestAPlanNamingADependencyItMayNotHaveIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		plan *node.Agreement
		rule string
	}{
		"unlisted":      {leafDependingOn("acme/other#3"), "Its dependency `acme/other#3` is in `acme/other`, which the config's `repos` doesn't list"},
		"not installed": {leafDependingOn("acme/gone#3"), "Its dependency `acme/gone#3` is in `acme/gone`, where the App isn't installed"},
		"itself":        {leafDependingOn("#1"), "Its dependency `#1` is the issue it is on"},
		"a sub-issue's": {&node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{
			{Title: "A", Outcome: "a", BlockedBy: []string{"acme/other#3"}}}},
			"The dependency `acme/other#3` of its sub-issue “A” is in `acme/other`, which the config's `repos` doesn't list"},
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
			kind := interpret.Build
			if len(tc.plan.Children) > 0 {
				kind = interpret.Split
			}
			w.script(n, interpret.Decision{Decision: kind, Agreement: tc.plan})
			w.pass()
			after := w.node(n).Summary
			is.Equal(t, before.Agreement, after.Agreement, "the plan isn't taken")
			is.Equal(t, before.Record.Rev, after.Record.Rev)
			is.Equal(t, 0, after.Record.Fails, "a refusal isn't a failed run")
			is.Contains(t, w.last(n), "I haven't taken this plan")
			is.Contains(t, w.last(n), tc.rule)
			is.Equal(t, []string{"carl"}, w.f.Issue(n).Assignees, "assigned as for a question")
			is.Len(t, 0, repos.Log)
		})
	}
}

func TestADependencyOnTheRepoTheIssueWasFiledFromIsRefused(t *testing.T) {
	w, f := newFiledWorld(t, "acme/lib")
	others := forgetest.NewRepos(slug)
	others.Install("acme/lib")
	w.loop.Others, w.loop.Own = others, "acme/site"
	n := w.file(f, "acme/lib")
	w.pass()
	w.f.ThumbBody(n, "olga")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafDependingOn("acme/lib#1")})
	w.pass()
	is.Equal(t, node.Discuss, w.rec(n).Step)
	is.Contains(t, w.last(n), "Its dependency `acme/lib#1` is in `acme/lib`, which this issue was filed from")
	is.Len(t, 0, others.Log)
}
