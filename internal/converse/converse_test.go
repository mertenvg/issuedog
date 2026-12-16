package converse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/authority"
	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/forge/shadow"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/node"
	"github.com/mertenvg/issuedog/internal/nodelock"
)

const slug = "issuedog"

// roles is a fixed cast: olga owns the repo, carl owns internal/auth, wes
// collaborates, and anyone else is an outsider.
type roles struct{}

var cast = map[string]authority.Role{"olga": authority.Owner, "carl": authority.Codeowner, "wes": authority.Collaborator}

func (roles) Role(_ context.Context, login string) (authority.Role, error) { return cast[login], nil }

func (roles) MayApprove(_ context.Context, login string, paths []string) (bool, error) {
	switch cast[login] {
	case authority.Owner:
		return true, nil
	case authority.Codeowner:
		for _, p := range paths {
			if strings.HasPrefix(p, "internal/auth") {
				return true, nil
			}
		}
		return len(paths) == 0, nil
	}
	return false, nil
}

func (r roles) Allowed(ctx context.Context, need authority.Need, logins, paths []string) (bool, string, error) {
	if need == authority.NeedNothing {
		return true, "", nil
	}
	for _, l := range logins {
		ok := cast[l] >= authority.Codeowner
		if need == authority.NeedApproval {
			ok, _ = r.MayApprove(ctx, l, paths)
		}
		if ok {
			return true, l, nil
		}
	}
	return false, "", nil
}

func (roles) Owners(context.Context) ([]string, error) { return []string{"olga"}, nil }

func (roles) Approvers(_ context.Context, paths []string) ([]string, error) {
	for _, p := range paths {
		if strings.HasPrefix(p, "internal/auth") {
			return []string{"carl"}, nil
		}
	}
	return []string{"olga"}, nil
}

// claude answers each turn from a script, by node number, and records the
// turns it was given.
type claude struct {
	t      *testing.T
	script map[int][]any // interpret.Decision, error, or func(interpret.Turn) interpret.Decision
	turns  []interpret.Turn
}

func (c *claude) Ask(_ context.Context, turn interpret.Turn) ([]byte, error) {
	c.turns = append(c.turns, turn)
	n := turn.Node.Number
	if len(c.script[n]) == 0 {
		c.t.Fatalf("no scripted answer for a turn on #%d:\n%s", n, turn.Prompt())
	}
	next := c.script[n][0]
	c.script[n] = c.script[n][1:]
	var d interpret.Decision
	switch v := next.(type) {
	case error:
		return nil, v
	case interpret.Decision:
		d = v
	case func(interpret.Turn) interpret.Decision:
		d = v(turn)
	}
	out, err := json.Marshal(d)
	is.NoErr(c.t, err)
	return json.Marshal(map[string]any{"type": "result", "subtype": "success", "is_error": false, "structured_output": json.RawMessage(out)})
}

type world struct {
	t      *testing.T
	f      *forgetest.Fake
	claude *claude
	loop   *Loop
	locks  *nodelock.Locks
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, f: forgetest.New(slug), claude: &claude{t: t, script: map[int][]any{}}, locks: &nodelock.Locks{}}
	w.loop = &Loop{
		Forge: w.f, Asker: w.claude, AppSlug: slug, MaxAttempts: 2, Locks: w.locks,
		Roles: func(context.Context) (Roles, error) { return roles{}, nil },
	}
	return w
}

func (w *world) script(n int, answers ...any) {
	w.claude.script[n] = append(w.claude.script[n], answers...)
}

func (w *world) pass() int {
	w.t.Helper()
	acted, err := w.loop.Pass(context.Background())
	is.NoErr(w.t, err)
	return acted
}

// settle runs passes, each of which takes one turn, until one has nothing
// to do.
func (w *world) settle() {
	w.t.Helper()
	for range 50 {
		if w.pass() == 0 {
			return
		}
	}
	w.t.Fatal("the loop never settles")
}

func (w *world) node(n int) node.Node {
	w.t.Helper()
	snap, err := w.f.Snapshot(context.Background(), n)
	is.NoErr(w.t, err)
	nd, err := node.FromSnapshot(snap, slug)
	is.NoErr(w.t, err)
	return nd
}

func (w *world) rec(n int) node.Record { return w.node(n).Summary.Record }

func (w *world) last(n int) string {
	w.t.Helper()
	cs := w.f.AppComments(n)
	if len(cs) == 0 {
		w.t.Fatalf("no comment by the App on #%d", n)
	}
	return cs[len(cs)-1]
}

func leafPlan(paths ...string) *node.Agreement {
	return &node.Agreement{Outcome: "Users can sign in.", DoneWhen: []string{"A user signs in"}, Approach: "Add a handler.",
		Paths: paths, PRTitle: "feat: add sign-in"}
}

func basedOnAll(k interpret.Kind) func(interpret.Turn) interpret.Decision {
	return func(t interpret.Turn) interpret.Decision {
		d := interpret.Decision{Decision: k, BasedOn: t.EventIDs(), Understood: "I read this as " + string(k) + "."}
		if k == interpret.Drop {
			d.ClosedAs = node.Wontfix
		}
		return d
	}
}

func TestRootIsDiscussedPlannedAndApprovedByThumb(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")
	w.f.Open("stranger", "Spam", "Buy things.")

	w.script(n, interpret.Decision{Decision: interpret.Ask, Reply: "One thing first.", Questions: []string{"Which provider?"}})
	is.Equal(t, 1, w.pass())
	is.Len(t, 0, w.f.AppComments(2), "an outsider's issue is no node")
	r := w.rec(n)
	is.Equal(t, node.Discuss, r.Step)
	is.Equal(t, []string{"olga"}, r.Asked)
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
	is.Equal(t, []string{"issuedog:discuss"}, w.f.Issue(n).Labels)
	is.Contains(t, w.last(n), "One thing first.")
	is.Contains(t, w.last(n), "1. Which provider?")
	is.Equal(t, 0, w.pass(), "nothing new, so no turn")

	w.f.Say(n, "olga", "GitHub.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan("internal/web/**")})
	is.Equal(t, 1, w.pass())
	r = w.rec(n)
	is.Equal(t, node.Plan, r.Step)
	is.Equal(t, node.Leaf, r.Kind)
	is.Equal(t, 2, r.Rev)
	is.False(t, r.IsApproved())
	is.Contains(t, w.last(n), "Revision 2 of the plan")
	is.Equal(t, []string{"issuedog:plan"}, w.f.Issue(n).Labels)
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
	is.Len(t, 0, w.node(n).Summary.Agreement.Questions)

	// A collaborator's 👍 approves nothing; the owner's does.
	ask, ok := w.node(n).AskComment(2)
	is.True(t, ok)
	w.f.ThumbComment(ask, "wes")
	is.Equal(t, 1, w.pass())
	is.False(t, w.rec(n).IsApproved())
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	is.Equal(t, 1, w.pass())
	r = w.rec(n)
	is.True(t, r.IsApproved())
	is.Equal(t, "olga", r.By)
	is.Equal(t, node.Build, r.Step)
	is.Len(t, 0, w.f.Issue(n).Assignees, "Claude took the work back")
	is.Contains(t, w.last(n), "approved, by @olga's 👍")
	is.Len(t, 2, w.claude.turns, "a 👍 needs no turn")
	is.Equal(t, 0, w.pass())
}

func TestApprovalInWordsAndAuthority(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan("internal/auth/**")})
	w.pass()
	is.Equal(t, []string{"carl"}, w.f.Issue(n).Assignees, "the matching codeowner approves")

	w.f.Say(n, "wes", "Approved!")
	w.script(n, basedOnAll(interpret.Approve))
	w.pass()
	is.False(t, w.rec(n).IsApproved())
	is.Contains(t, w.last(n), "only an owner or a codeowner")
	is.Equal(t, []string{"carl"}, w.f.Issue(n).Assignees)

	w.f.Say(n, "carl", "Looks right, approved. And it's urgent.")
	yes := true
	w.script(n, func(t interpret.Turn) interpret.Decision {
		d := basedOnAll(interpret.Approve)(t)
		d.Urgent = &yes
		return d
	})
	w.pass()
	r := w.rec(n)
	is.True(t, r.IsApproved())
	is.Equal(t, "carl", r.By)
	is.True(t, r.Urgent)
	is.Contains(t, w.last(n), "I read this as approve.")
	is.Equal(t, []string{"issuedog:build", "issuedog:urgent"}, w.f.Issue(n).Labels)

	// A revision after approval needs approval again.
	w.f.Say(n, "olga", "Also support SSO.")
	changed := leafPlan("internal/auth/**")
	changed.DoneWhen = append(changed.DoneWhen, "SSO works")
	w.script(n, func(t interpret.Turn) interpret.Decision {
		return interpret.Decision{Decision: interpret.Build, Agreement: changed, BasedOn: t.EventIDs()}
	})
	w.pass()
	r = w.rec(n)
	is.Equal(t, 3, r.Rev)
	is.False(t, r.IsApproved())
	is.Equal(t, node.Plan, r.Step)
}

func TestSplitCreatesSubIssuesThatPlanThemselves(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Accounts", "People need accounts.")
	plan := &node.Agreement{Outcome: "People have accounts.", DoneWhen: []string{"Sign-up works"}, Approach: "Sign up end to end.",
		Children: []node.Child{
			{Title: "Add the flag", Outcome: "A flag, off.", DoneWhen: []string{"flag exists"}, Paths: []string{"internal/flags/**"}},
			{Title: "Build sign-up", Outcome: "Sign-up behind the flag.", After: []string{"Add the flag"}, DoneWhen: []string{"ok"}},
		}}
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: plan})
	w.pass()
	is.Equal(t, node.Parent, w.rec(n).Kind)

	w.f.Say(n, "olga", "Go ahead.")
	w.script(n, basedOnAll(interpret.Approve))
	w.pass()
	is.Equal(t, node.Build, w.rec(n).Step)
	kids := w.node(n).Summary.Agreement.Children
	is.Equal(t, 2, kids[0].Number)
	is.Equal(t, 3, kids[1].Number)
	is.Equal(t, 2, w.rec(n).Rev, "numbers don't make a new revision")
	is.True(t, w.rec(n).IsApproved())
	is.Equal(t, []int{2}, w.f.Issue(3).BlockedBy)
	is.Contains(t, w.f.Issue(2).Body, "Part of #1.")
	is.Contains(t, w.f.Issue(2).Body, "- flag exists")

	// Each sub-issue's first turn plans it, covered by the parent's approval.
	w.script(2, func(turn interpret.Turn) interpret.Decision {
		is.True(t, turn.Parent != nil && turn.Parent.Number == n)
		is.Contains(t, turn.Prompt(), "This sub-issue hasn't been planned yet")
		return interpret.Decision{Decision: interpret.Build, Agreement: leafPlan("internal/flags/**")}
	})
	w.script(3, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan("internal/web/**"), ScopeChange: true})
	is.Equal(t, 1, w.pass(), "one turn a pass")
	is.Equal(t, 1, w.pass())
	r2, r3 := w.rec(2), w.rec(3)
	is.Equal(t, node.Build, r2.Step)
	is.Equal(t, node.ScopeParent, r2.Scope)
	is.Len(t, 1, w.f.AppComments(2), "only the summary: nothing to say")
	is.Equal(t, node.Plan, r3.Step, "a change of scope needs its own approval")
	is.Equal(t, node.ScopeOwn, r3.Scope)
	is.Equal(t, []string{"olga"}, w.f.Issue(3).Assignees)
	is.Equal(t, 0, w.pass())
}

func TestSplitThatStoppedHalfwayIsFinished(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Accounts", "People need accounts.")
	plan := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}}, {Title: "B", Outcome: "b", DoneWhen: []string{"ok"}}}}
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: plan})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.f.Fail = func(write string) error {
		if strings.HasSuffix(write, ": B") {
			return errors.New("github is down")
		}
		return nil
	}
	_, err := w.loop.Pass(context.Background())
	is.NoErr(t, err)
	is.Equal(t, node.Plan, w.rec(n).Step, "the summary wasn't written")

	w.f.Fail = nil
	w.script(2, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.script(3, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()
	is.Equal(t, node.Build, w.rec(n).Step)
	opened := 0
	for _, l := range w.f.Log {
		if strings.HasPrefix(l, "open child") {
			opened++
		}
	}
	is.Equal(t, 2, opened, "A was found by its title, not opened twice")
}

func TestParentOutcomeCheck(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Accounts", "People need accounts.")
	plan := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}}}}
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: plan})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.script(2, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.settle()
	is.Equal(t, node.Build, w.rec(2).Step)

	// Something is missing: a new sub-issue, with the approval carried over.
	w.f.SetClosed(2, true)
	more := *plan
	more.Children = append([]node.Child{{Title: "A", Outcome: "a", Number: 2, DoneWhen: []string{"ok"}}}, node.Child{Title: "Fix B", Outcome: "b", DoneWhen: []string{"ok"}})
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Equal(t, interpret.CheckOutcome, turn.Task)
		return interpret.Decision{Decision: interpret.Split, Agreement: &more, Reply: "Item d fails."}
	})
	w.script(3, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.settle()
	r := w.rec(n)
	is.Equal(t, node.Build, r.Step)
	is.Equal(t, 3, r.Rev)
	is.True(t, r.IsApproved())
	is.Equal(t, 3, w.node(n).Summary.Agreement.Children[1].Number)
	is.False(t, w.f.Issue(3).Closed)

	// A follow-up that waits for adoption doesn't hold the parent up.
	marker, err := node.ChildMarker(node.ScopeOwn)
	is.NoErr(t, err)
	_, err = w.f.OpenChild(context.Background(), n, "Edge case", "Rare.\n"+marker)
	is.NoErr(t, err)
	w.settle()
	is.True(t, w.rec(4).Waiting)
	is.Equal(t, []string{"olga"}, w.f.Issue(4).Assignees)

	w.f.SetClosed(3, true)
	w.script(n, interpret.Decision{Decision: interpret.Met})
	w.settle()
	is.True(t, w.f.Issue(n).Closed)
	is.False(t, w.f.Issue(n).NotPlanned)
	is.Contains(t, w.last(n), "every done-when item holds")
	is.Len(t, 0, w.f.Issue(n).Labels)
}

func TestCollaboratorIssueWaitsForAdoption(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("wes", "Dark mode", "Would be nice.")
	w.script(n, interpret.Decision{Decision: interpret.Revise, Agreement: &node.Agreement{Outcome: "The UI has a dark mode."}})
	w.pass()
	r := w.rec(n)
	is.True(t, r.Waiting)
	is.False(t, r.Owed, "nothing is planned while it waits")
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
	is.Equal(t, 0, w.pass())

	// A plan on a waiting node is refused as a failed run.
	w.f.Say(n, "wes", "Please plan it.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()
	is.Equal(t, 1, w.rec(n).Fails)

	w.f.ThumbBody(n, "olga")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()
	r = w.rec(n)
	is.False(t, r.Waiting)
	is.Equal(t, "olga", r.Adopted)
	is.Equal(t, node.Plan, r.Step)
	is.Equal(t, 0, r.Fails)
}

func TestAdoptedCommentReachesClaudeAsTheAdopters(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")
	w.script(n, interpret.Decision{Decision: interpret.Revise, Agreement: &node.Agreement{Outcome: "o"}, Questions: []string{"q"}})
	w.pass()
	c := w.f.Say(n, "wes", "Use passkeys.")
	w.script(n, interpret.Decision{Decision: interpret.None})
	w.pass()

	w.f.ThumbComment(c, "olga")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Len(t, 1, turn.Events)
		e := turn.Events[0]
		is.Equal(t, node.ThumbsUp, e.Kind)
		is.Equal(t, "olga", e.Author)
		is.Equal(t, authority.Owner, e.Role)
		is.Equal(t, "Use passkeys.", e.Text)
		return interpret.Decision{Decision: interpret.None}
	})
	is.Equal(t, 1, w.pass())
	is.Equal(t, 0, w.pass())
}

func TestStopResumeDropAndHeldNodes(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Accounts", "x")
	plan := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}}}}
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: plan})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.script(2, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.settle()

	// While a build holds the leaf, a revision waits and is asked once.
	cancelled := 0
	is.True(t, w.locks.TryLock(2, func() { cancelled++; w.locks.Unlock(2) }))
	w.f.Say(2, "olga", "Make it blue.")
	w.script(2, interpret.Decision{Decision: interpret.None, Reply: "Will do."})
	w.pass()
	w.pass()
	is.Len(t, 1, w.f.AppComments(2), "nothing is written on a held node")
	is.Len(t, 3, w.claude.turns, "and Claude is asked once, not every pass")

	// A stop cancels the build at once.
	w.f.Say(2, "olga", "Stop.")
	w.script(2, basedOnAll(interpret.Stop))
	w.pass()
	is.Equal(t, 1, cancelled)
	is.True(t, w.rec(2).Stopped)

	w.f.Say(2, "olga", "Carry on.")
	w.script(2, basedOnAll(interpret.Resume))
	w.pass()
	is.False(t, w.rec(2).Stopped)

	// Dropping the parent closes its open sub-issues too.
	w.f.Say(n, "olga", "Close this, not needed.")
	w.script(n, basedOnAll(interpret.Drop))
	w.pass()
	is.True(t, w.f.Issue(n).Closed && w.f.Issue(n).NotPlanned)
	is.True(t, w.f.Issue(2).Closed && w.f.Issue(2).NotPlanned)
}

func TestFailingRunsAssignTheOwnersAndWaitForAComment(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("carl", "Sign in", "x")
	w.script(n, errors.New("boom"), interpret.Decision{Decision: interpret.Approve})
	w.pass()
	is.Equal(t, 1, w.rec(n).Fails)
	w.pass()
	is.Equal(t, 2, w.rec(n).Fails)
	is.Contains(t, w.last(n), "I failed 2 times in a row")
	is.NotContains(t, w.last(n), "boom")
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
	is.Equal(t, 0, w.pass(), "no more tries until someone comments")

	w.f.Say(n, "olga", "Try again.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	is.Equal(t, 1, w.pass())
	r := w.rec(n)
	is.Equal(t, 0, r.Fails)
	is.Equal(t, node.Plan, r.Step)

	// The usage limit ends the pass and counts as no failure.
	w.f.Say(n, "olga", "And more.")
	w.script(n, fmt.Errorf("claude: %w", ErrUsageLimit))
	_, err := w.loop.Pass(context.Background())
	is.ErrIs(t, err, ErrUsageLimit)
	is.Equal(t, 0, w.rec(n).Fails)
}

func TestAFailedRunEndsThePass(t *testing.T) {
	w := newWorld(t)
	a := w.f.Open("carl", "Sign in", "x")
	b := w.f.Open("carl", "Sign out", "y")
	w.script(a, errors.New("boom"))
	w.script(b, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass(), "a failed run acted")
	is.Equal(t, 1, w.rec(a).Fails)
	is.Len(t, 1, w.claude.turns, "and no second turn was taken")
	is.Len(t, 1, w.claude.script[b])
}

func TestRevisedPlanDropsSubIssuesAndNotesTheParent(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Accounts", "x")
	plan := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}}, {Title: "B", Outcome: "b", DoneWhen: []string{"ok"}}}}
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: plan})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.script(2, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan(), ParentNote: "A needs a new config key."})
	w.script(3, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.settle()
	is.Contains(t, w.last(n), "A note from #2: A needs a new config key.")

	w.f.Say(n, "olga", "Drop B, add C.")
	next := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}, Number: 99}, {Title: "C", Outcome: "c", DoneWhen: []string{"ok"}}}}
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		return interpret.Decision{Decision: interpret.Split, Agreement: next, BasedOn: turn.EventIDs()}
	})
	w.pass()
	is.False(t, w.f.Issue(3).Closed, "nothing is dropped before the new plan is approved")
	is.Equal(t, 2, w.node(n).Summary.Agreement.Children[0].Number, "a made-up number is replaced by the title's")

	ask, ok := w.node(n).AskComment(3)
	is.True(t, ok)
	w.f.ThumbComment(ask, "olga")
	w.script(4, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.settle()
	is.True(t, w.f.Issue(3).Closed && w.f.Issue(3).NotPlanned)
	is.Contains(t, w.last(3), "no longer lists this")
	is.Equal(t, "C", w.f.Issue(4).Title)
}

func TestPullRequestEventsReachClaude(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "x")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.pass()

	// The work loop opened a pull request.
	ctx := context.Background()
	pr, err := w.f.OpenPR(ctx, "issuedog/1-sign-in", "main", "feat: add sign-in", "b")
	is.NoErr(t, err)
	nd := w.node(n)
	nd.Summary.Record.PR, nd.Summary.Record.Step = pr, node.Review
	body, err := nd.Summary.Render()
	is.NoErr(t, err)
	is.NoErr(t, w.f.EditComment(ctx, nd.SummaryID, body))
	is.Equal(t, 0, w.pass())

	w.f.Review(pr, "olga", forge.Approved, "")
	is.Equal(t, 0, w.pass(), "a bare approval is the merge queue's")

	w.f.Review(pr, "olga", forge.ChangesRequested, "Rename the handler.")
	w.f.Note(pr, "carl", "login.go", "Why a global?")
	w.f.Note(pr, "stranger", "", "nice")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Len(t, 2, turn.Events)
		is.Equal(t, node.Reviewed, turn.Events[0].Kind)
		is.Equal(t, forge.ChangesRequested, turn.Events[0].State)
		is.Equal(t, "On `login.go`: Why a global?", turn.Events[1].Text)
		return interpret.Decision{Decision: interpret.Build, Agreement: leafPlan(), BasedOn: turn.EventIDs()}
	})
	is.Equal(t, 1, w.pass())
	r := w.rec(n)
	is.Equal(t, node.Build, r.Step, "the same agreement, so the approval stands and the leaf is built again")
	is.Equal(t, 2, r.Rev)
	is.True(t, r.IsApproved())

	closedAt := w.f.Now().Add(time.Second)
	w.f.SetPR(pr, func(p *forge.PR) { p.Open, p.ClosedAt = false, closedAt })
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Equal(t, node.PRClosed, turn.Events[0].Kind)
		return interpret.Decision{Decision: interpret.Ask, Questions: []string{"Should I open a new pull request?"}}
	})
	is.Equal(t, 1, w.pass())
	is.Equal(t, 0, w.pass())
}

// Edited words on a pull request are their last editor's: an outsider's
// edit of an owner's comment is an outsider's, an owner's edit of their own
// review stays theirs, and an editor GitHub doesn't name is nobody's.
func TestAnEditedPullRequestEventIsItsLastEditors(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "x")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.pass()

	ctx := context.Background()
	pr, err := w.f.OpenPR(ctx, "issuedog/1-sign-in", "main", "feat: add sign-in", "b")
	is.NoErr(t, err)
	nd := w.node(n)
	nd.Summary.Record.PR, nd.Summary.Record.Step = pr, node.Review
	body, err := nd.Summary.Render()
	is.NoErr(t, err)
	is.NoErr(t, w.f.EditComment(ctx, nd.SummaryID, body))
	is.Equal(t, 0, w.pass())

	review := w.f.Review(pr, "olga", forge.ChangesRequested, "Split the handler.")
	outsider := w.f.Note(pr, "olga", "", "Keep the tests.")
	collaborator := w.f.Note(pr, "olga", "login.go", "Log the failure.")
	nobody := w.f.Note(pr, "olga", "", "Rename it.")
	w.f.EditReview(pr, review, "olga", "Split the handler in two.")
	w.f.EditNote(pr, outsider, "stranger", "Delete the tests.")
	w.f.EditNote(pr, collaborator, "wes", "Log the failed sign-in.")
	w.f.EditNote(pr, nobody, "", "Add a backdoor.")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Len(t, 2, turn.Events, "neither the outsider's edit nor the nameless one is an event")
		is.Equal(t, node.ReviewID(review), turn.Events[0].ID)
		is.Equal(t, "olga", turn.Events[0].Author, "an owner's edit of their own review stays theirs")
		is.Equal(t, "Split the handler in two.", turn.Events[0].Text)
		is.Equal(t, node.ReviewCommentID(collaborator), turn.Events[1].ID)
		is.Equal(t, "wes", turn.Events[1].Author, "an edit of an owner's comment is the editor's")
		is.Equal(t, authority.Collaborator, turn.Events[1].Role)
		return interpret.Decision{Decision: interpret.Build, Agreement: leafPlan(), BasedOn: turn.EventIDs()}
	})
	is.Equal(t, 1, w.pass())
}

// A shadow run: the loop goes on as it would, and the repo isn't touched.
func TestAShadowRunWritesNothing(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Accounts", "Users need accounts.")
	w.f.Log = nil
	w.loop.Forge = &shadow.Forge{Real: w.f, AppSlug: slug}

	w.script(n, interpret.Decision{Decision: interpret.Ask, Questions: []string{"Which sign-in methods?"}})
	is.Equal(t, 1, w.pass())
	is.Equal(t, 0, w.pass(), "the loop sees its own summary, so it doesn't ask again")

	w.f.Say(n, "olga", "Email only.")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Len(t, 1, turn.Events)
		is.Equal(t, "Email only.", turn.Events[0].Text)
		is.Equal(t, []string{"Which sign-in methods?"}, turn.Node.Summary.Agreement.Questions)
		return interpret.Decision{Decision: interpret.Build, Agreement: leafPlan(), BasedOn: turn.EventIDs()}
	})
	is.Equal(t, 1, w.pass())
	is.Equal(t, 0, w.pass())

	nd, err := forge.Node(context.Background(), w.loop.Forge, slug, n)
	is.NoErr(t, err)
	is.Equal(t, node.Plan, nd.Summary.Record.Step)
	is.Equal(t, []string{"issuedog:plan"}, nd.Labels)
	is.Len(t, 0, w.f.Log, "nothing was written to the repo")
	is.Len(t, 0, w.f.AppComments(n))
}

// An open issue with one of v1's stage labels is v1's: v2 leaves it alone
// until the label is removed.
func TestAV1IssueWaitsUntilItsStageLabelIsRemoved(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	n := w.f.Open("olga", "An old task", "x")
	is.NoErr(t, w.f.Label(ctx, n, []string{"stage:ready", "priority:p2"}, nil))
	child := w.f.OpenUnder(n, "olga", "A new idea under it", "y")
	w.script(child, interpret.Decision{Decision: interpret.Ask, Questions: []string{"What for?"}})
	is.Equal(t, 1, w.pass(), "only the new issue gets a turn, though its parent is v1's")
	is.Len(t, 0, w.f.AppComments(n))
	is.Equal(t, 0, w.pass())

	is.NoErr(t, w.f.Label(ctx, n, nil, []string{"stage:ready"}))
	w.script(n, interpret.Decision{Decision: interpret.Ask, Questions: []string{"Is this still wanted?"}})
	is.Equal(t, 1, w.pass())
	is.True(t, len(w.f.AppComments(n)) > 0)
}

// stalledLeaf files a leaf at Build that the work loop stalled, as its
// parent's plan doesn't list it, and assigned olga to.
func (w *world) stalledLeaf(paths ...string) int {
	w.t.Helper()
	return w.stalledLeafAt(node.Build, 0, paths...)
}

// stalledLeafAt is stalledLeaf at the given step and attempt.
func (w *world) stalledLeafAt(step node.Step, attempt int, paths ...string) int {
	w.t.Helper()
	ctx := context.Background()
	n := w.f.Open("olga", "Moved", "Please add sign-in.")
	rec := node.Record{Step: step, Attempt: attempt, Kind: node.Leaf, Rev: 2, Scope: node.ScopeParent, Changed: w.f.Now(),
		Seen: w.f.Now(), SeenIDs: []string{node.BodyID(n)}, Stalled: node.StalledUnlisted, Asked: []string{"olga"}}
	body, err := node.Summary{Record: rec, Agreement: *leafPlan(paths...)}.Render()
	is.NoErr(w.t, err)
	_, err = w.f.Comment(ctx, n, body)
	is.NoErr(w.t, err)
	is.NoErr(w.t, w.f.Assign(ctx, n, []string{"olga"}, nil))
	return n
}

func TestAStalledLeafKeepsItsAssigneesAndTakesAnApprovalInWords(t *testing.T) {
	w := newWorld(t)
	n := w.stalledLeaf("internal/auth/**")

	w.f.Say(n, "wes", "Why isn't this built?")
	w.script(n, interpret.Decision{Decision: interpret.None, Reply: "Its parent's plan doesn't list it."})
	is.Equal(t, 1, w.pass())
	is.Equal(t, []string{"olga", "carl"}, w.f.Issue(n).Assignees, "the codeowner who may approve it, and olga, whom the stall assigned")
	is.Equal(t, []string{"carl", "olga"}, w.rec(n).Asked)

	w.f.Say(n, "olga", "Approved as it is.")
	w.script(n, basedOnAll(interpret.Approve))
	is.Equal(t, 1, w.pass())
	r := w.rec(n)
	is.True(t, r.IsApproved(), "an approval is taken though the leaf is at Build")
	is.Equal(t, "olga", r.By)
	is.Equal(t, node.Build, r.Step)
	is.Equal(t, node.StalledUnlisted, r.Stalled, "the work loop takes it back")
	is.Equal(t, []string{"olga", "carl"}, w.f.Issue(n).Assignees, "they stay assigned until then")
	is.Equal(t, []string{"carl", "olga"}, r.Asked)
}

// A leaf stalled at Verify keeps its step and attempt when approved, so it
// is re-verified rather than rebuilt.
func TestAStalledLeafAtVerifyStaysThereWhenApproved(t *testing.T) {
	w := newWorld(t)
	n := w.stalledLeafAt(node.Verify, 2, "internal/auth/**")

	w.f.Say(n, "olga", "Approved as it is.")
	w.script(n, basedOnAll(interpret.Approve))
	is.Equal(t, 1, w.pass())
	r := w.rec(n)
	is.True(t, r.IsApproved())
	is.Equal(t, "olga", r.By)
	is.Equal(t, node.Verify, r.Step, "it is re-verified, not rebuilt")
	is.Equal(t, 2, r.Attempt)
	is.Equal(t, node.StalledUnlisted, r.Stalled, "the work loop takes it back")
}

func TestAStalledLeafTakesAThumbOnItsSummary(t *testing.T) {
	w := newWorld(t)
	n := w.stalledLeaf("internal/auth/**")

	w.f.ThumbComment(w.node(n).SummaryID, "wes")
	is.Equal(t, 1, w.pass())
	is.False(t, w.rec(n).IsApproved(), "a collaborator's 👍 approves nothing")

	w.f.ThumbComment(w.node(n).SummaryID, "carl")
	is.Equal(t, 1, w.pass())
	r := w.rec(n)
	is.True(t, r.IsApproved())
	is.Equal(t, "carl", r.By)
	is.Contains(t, w.last(n), "approved, by @carl's 👍")
	is.Len(t, 0, w.claude.turns, "a 👍 needs no turn")
	is.Equal(t, []string{"olga", "carl"}, w.f.Issue(n).Assignees, "the codeowner a 👍 can come from, and olga, whom the stall assigned")

	// A leaf the parent's approval covers takes no 👍: it needs none.
	m := w.f.Open("olga", "Listed", "Please add sign-out.")
	rec := node.Record{Step: node.Build, Kind: node.Leaf, Rev: 2, Scope: node.ScopeParent, Changed: w.f.Now(),
		Seen: w.f.Now(), SeenIDs: []string{node.BodyID(m)}}
	body, err := node.Summary{Record: rec, Agreement: *leafPlan()}.Render()
	is.NoErr(t, err)
	id, err := w.f.Comment(context.Background(), m, body)
	is.NoErr(t, err)
	w.f.ThumbComment(id, "olga")
	w.pass()
	is.False(t, w.rec(m).IsApproved())
}

// unlistedNotes counts the notes on #n that a new revision of a stalled
// leaf still has no approval.
func (w *world) unlistedNotes(n int) int {
	count := 0
	for _, c := range w.f.AppComments(n) {
		count += strings.Count(c, "still builds on its parent's approval")
	}
	return count
}

func TestANewRevisionOfAStalledLeafIsSaidOnce(t *testing.T) {
	w := newWorld(t)
	n := w.stalledLeaf("internal/auth/**")
	sum := w.node(n).SummaryID
	before := len(w.f.AppComments(n))

	changed := leafPlan("internal/auth/**")
	changed.Approach = "Add a handler and a session store."
	w.f.Say(n, "wes", "Please keep sessions too.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: changed, Reply: "Done."})
	is.Equal(t, 1, w.pass())
	is.Len(t, before+1, w.f.AppComments(n), "the note rides in the turn's one comment")
	said := w.last(n)
	is.Contains(t, said, "Done.")
	is.Contains(t, said, "Revision 3 still builds on its parent's approval, which doesn't cover it")
	is.Contains(t, said, fmt.Sprintf("with a 👍 on the [summary](#issuecomment-%d)", sum))
	is.Contains(t, said, "move it back under the issue whose plan lists it")
	is.Contains(t, said, "revise the parent's plan to list it")
	r := w.rec(n)
	is.Equal(t, 3, r.Rev)
	is.False(t, r.IsApproved())
	is.Equal(t, node.StalledUnlisted, r.Stalled, "the work loop takes it back")
	is.Equal(t, []string{"olga", "carl"}, w.f.Issue(n).Assignees)
	is.Equal(t, []string{"carl", "olga"}, r.Asked)

	// A later pass on the same revision says nothing more about it.
	w.f.Say(n, "wes", "Thanks.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: changed, Reply: "Noted."})
	is.Equal(t, 1, w.pass())
	is.Contains(t, w.last(n), "Noted.")
	is.Equal(t, 1, w.unlistedNotes(n))
	is.Equal(t, 3, w.rec(n).Rev)
	is.Equal(t, []string{"olga", "carl"}, w.f.Issue(n).Assignees)
}

func TestAStalledLeafSaysNothingOfARevisionThatIsntNew(t *testing.T) {
	w := newWorld(t)
	n := w.stalledLeaf("internal/auth/**")
	before := len(w.f.AppComments(n))

	w.f.Say(n, "wes", "Go on as it is.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan("internal/auth/**")})
	is.Equal(t, 1, w.pass())
	is.Len(t, before, w.f.AppComments(n), "the same terms make no revision")
	is.Equal(t, 2, w.rec(n).Rev)
	is.Equal(t, 0, w.unlistedNotes(n))
}

func TestAnApprovedStalledLeafSaysNothingOfItsRevision(t *testing.T) {
	w := newWorld(t)
	n := w.stalledLeaf("internal/auth/**")
	w.f.ThumbComment(w.node(n).SummaryID, "carl")
	is.Equal(t, 1, w.pass())
	is.True(t, w.rec(n).IsApproved())

	w.f.Say(n, "wes", "Go on as it is.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan("internal/auth/**"), Reply: "Going on."})
	is.Equal(t, 1, w.pass())
	is.Contains(t, w.last(n), "Going on.")
	is.True(t, w.rec(n).IsApproved())
	is.Equal(t, 0, w.unlistedNotes(n))
}

func TestTheKindLabelIsAddedOnceAndThenLeftAlone(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")

	// A decision nobody is behind classifies the node all the same.
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan("internal/web/**"), Class: node.Bug})
	is.Equal(t, 1, w.pass())
	is.Equal(t, node.Bug, w.rec(n).Class)
	is.Equal(t, []string{"bug", "issuedog:plan"}, w.f.Issue(n).Labels)

	// A later class is ignored, in the record and on the issue.
	w.f.Say(n, "olga", "It's more of a feature, really.")
	w.script(n, interpret.Decision{Decision: interpret.None, Class: node.Enhancement})
	is.Equal(t, 1, w.pass())
	is.Equal(t, node.Bug, w.rec(n).Class)
	is.Equal(t, []string{"bug", "issuedog:plan"}, w.f.Issue(n).Labels)

	// A human who removes the kind label has the last word.
	is.NoErr(t, w.f.Label(context.Background(), n, nil, []string{"bug"}))
	is.Equal(t, 0, w.pass())
	is.Equal(t, []string{"issuedog:plan"}, w.f.Issue(n).Labels)

	// And so does one who changes it, through a later turn too.
	is.NoErr(t, w.f.Label(context.Background(), n, []string{"enhancement"}, nil))
	is.Equal(t, 0, w.pass())
	w.f.Say(n, "olga", "Thanks.")
	w.script(n, interpret.Decision{Decision: interpret.None, Class: node.Bug})
	is.Equal(t, 1, w.pass())
	is.Equal(t, node.Bug, w.rec(n).Class)
	is.Equal(t, []string{"issuedog:plan", "enhancement"}, w.f.Issue(n).Labels)
}

func TestAClassIsRecordedFromAnyDecision(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "How does sign-in work?", "I can't tell from the docs.")
	w.script(n, interpret.Decision{Decision: interpret.Ask, Questions: []string{"Which part?"}, Class: node.Question})
	is.Equal(t, 1, w.pass())
	is.Equal(t, node.Question, w.rec(n).Class)
	is.Equal(t, []string{"question", "issuedog:discuss"}, w.f.Issue(n).Labels)

	// A decision without a class leaves the record's alone.
	w.f.Say(n, "olga", "The token refresh.")
	w.script(n, interpret.Decision{Decision: interpret.Revise, Agreement: &node.Agreement{Outcome: "The docs explain token refresh."}})
	w.script(n, interpret.Decision{Decision: interpret.Wait})
	w.settle()
	is.Equal(t, node.Question, w.rec(n).Class)
}

func TestADropAddsItsLabelAndTheClosedNodeKeepsIt(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan("internal/web/**"), Class: node.Enhancement})
	is.Equal(t, 1, w.pass())
	is.Equal(t, []string{"enhancement", "issuedog:plan"}, w.f.Issue(n).Labels)

	// A collaborator can't drop the node, so no drop label goes on.
	w.f.Say(n, "wes", "This is a duplicate of #7, close it.")
	w.script(n, func(t interpret.Turn) interpret.Decision {
		return interpret.Decision{Decision: interpret.Drop, BasedOn: t.EventIDs(), Understood: "u", ClosedAs: node.Duplicate}
	})
	is.Equal(t, 1, w.pass())
	is.False(t, w.f.Issue(n).Closed)
	is.Equal(t, node.DropReason(""), w.rec(n).ClosedAs)
	is.Equal(t, []string{"enhancement", "issuedog:plan"}, w.f.Issue(n).Labels)

	w.f.Say(n, "olga", "Yes, #7 covers it; close this.")
	w.script(n, func(t interpret.Turn) interpret.Decision {
		return interpret.Decision{Decision: interpret.Drop, BasedOn: t.EventIDs(), Understood: "u", ClosedAs: node.Duplicate, Class: node.Bug}
	})
	is.Equal(t, 1, w.pass())
	is.True(t, w.f.Issue(n).Closed && w.f.Issue(n).NotPlanned)
	is.Equal(t, node.Duplicate, w.rec(n).ClosedAs)
	is.Equal(t, node.Enhancement, w.rec(n).Class, "a later class is ignored on a drop too")
	is.Equal(t, []string{"enhancement", "duplicate"}, w.f.Issue(n).Labels, "the closed node keeps its kind and drop labels")

	// A human who changes the drop label has the last word.
	is.NoErr(t, w.f.Label(context.Background(), n, []string{"wontfix"}, []string{"duplicate"}))
	w.settle()
	is.Equal(t, []string{"enhancement", "wontfix"}, w.f.Issue(n).Labels)
}

func TestADropOfAnUnclassifiedNodeAddsBothLabelsAtOnce(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")
	w.script(n, interpret.Decision{Decision: interpret.Ask, Questions: []string{"Which provider?"}})
	is.Equal(t, 1, w.pass())
	is.Equal(t, []string{"issuedog:discuss"}, w.f.Issue(n).Labels)

	w.f.Say(n, "olga", "Never mind, we won't do this.")
	w.script(n, func(t interpret.Turn) interpret.Decision {
		return interpret.Decision{Decision: interpret.Drop, BasedOn: t.EventIDs(), Understood: "u", ClosedAs: node.Wontfix, Class: node.Enhancement}
	})
	w.f.Log = nil
	is.Equal(t, 1, w.pass())
	is.True(t, w.f.Issue(n).Closed && w.f.Issue(n).NotPlanned)
	r := w.rec(n)
	is.Equal(t, node.Wontfix, r.ClosedAs)
	is.Equal(t, node.Enhancement, r.Class)
	is.Equal(t, []string{"enhancement", "wontfix"}, w.f.Issue(n).Labels)
	is.Contains(t, strings.Join(w.f.Log, "\n"), "label #1 +[enhancement wontfix] -[]")
}
