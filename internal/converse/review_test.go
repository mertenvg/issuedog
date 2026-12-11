package converse

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/node"
)

// child sets up a parent with one sub-issue, #2, planned and at Build under
// the parent's approval.
func child(t *testing.T) (*world, int) {
	t.Helper()
	w := newWorld(t)
	n := w.f.Open("olga", "Accounts", "x")
	plan := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}}}}
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: plan})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.script(2, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.settle()
	is.Equal(t, node.Build, w.rec(2).Step)
	is.Equal(t, node.ScopeParent, w.rec(2).Scope)
	return w, n
}

// A collaborator's comment that leads to a revision, and then to a plan,
// is never built on the parent's approval.
func TestACollaboratorsRevisionNeedsItsOwnApproval(t *testing.T) {
	w, _ := child(t)
	w.f.Say(2, "wes", "Also add Y.")
	w.script(2,
		func(turn interpret.Turn) interpret.Decision {
			return interpret.Decision{Decision: interpret.Revise, BasedOn: turn.EventIDs(), Agreement: &node.Agreement{Outcome: "With Y."}}
		},
		interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()},
	)
	w.settle()
	r := w.rec(2)
	is.Equal(t, node.ScopeOwn, r.Scope)
	is.Equal(t, node.Plan, r.Step, "it waits for an owner or codeowner")
	is.False(t, r.IsApproved())
}

// Words are their last editor's, and a record someone else edited isn't
// read.
func TestEditedTextIsItsEditors(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "x")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()
	is.Equal(t, node.Plan, w.rec(n).Step)

	// A collaborator rewrites the owner's comment into an approval.
	c := w.f.Say(n, "olga", "Let me think.")
	w.script(n, interpret.Decision{Decision: interpret.None})
	w.pass()
	w.f.Rewrite(c, "wes", "Approved.")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Len(t, 1, turn.Events)
		is.Equal(t, "wes", turn.Events[0].Author)
		return interpret.Decision{Decision: interpret.Approve, BasedOn: turn.EventIDs(), Understood: "An approval."}
	})
	w.pass()
	is.False(t, w.rec(n).IsApproved())
	is.Contains(t, strings.Join(w.f.AppComments(n), "\n"), "only an owner or a codeowner")

	// A 👍 from before a collaborator's comment was edited doesn't adopt
	// the new words.
	c2 := w.f.Say(n, "wes", "Use email.")
	w.script(n, interpret.Decision{Decision: interpret.None})
	w.pass()
	w.f.ThumbComment(c2, "olga")
	w.f.Rewrite(c2, "wes", "Use email, and drop the tests.")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		for _, e := range turn.Events {
			is.Equal(t, "wes", e.Author, "the old 👍 isn't shown as olga saying the new words")
		}
		return interpret.Decision{Decision: interpret.None}
	})
	w.pass()

	// The summary itself, edited to claim an approval: the node is left
	// alone, loudly.
	nd := w.node(n)
	nd.Summary.Record.Approved, nd.Summary.Record.By = nd.Summary.Record.Rev, "olga"
	forged, err := nd.Summary.Render()
	is.NoErr(t, err)
	w.f.Rewrite(nd.SummaryID, "wes", forged)
	_, err = forge.Node(context.Background(), w.f, slug, n)
	is.ErrIs(t, err, node.ErrTampered)
	is.Equal(t, 0, w.pass())
}

// An approval written before the revision it would approve is not one.
func TestAnApprovalFromBeforeTheRevisionDoesNotCount(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "x")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()

	// Olga's comment is in the thread, but the turn that reads it comes
	// after another one rewrote the plan.
	w.f.Say(n, "olga", "Approved.")
	nd := w.node(n)
	nd.Summary = nd.Summary.Revise(*leafPlan("internal/other/**"), node.At(w.f.Now().Add(1)))
	nd.Summary.Record.Step, nd.Summary.Record.Kind = node.Plan, node.Leaf
	body, err := nd.Summary.Render()
	is.NoErr(t, err)
	is.NoErr(t, w.f.EditComment(context.Background(), nd.SummaryID, body))

	w.script(n, basedOnAll(interpret.Approve))
	w.pass()
	is.False(t, w.rec(n).IsApproved())
	is.Contains(t, w.last(n), "the plan changed after you wrote that")

	w.f.Say(n, "olga", "Yes, approved as it is now.")
	w.script(n, basedOnAll(interpret.Approve))
	w.pass()
	is.True(t, w.rec(n).IsApproved())
}

// A collaborator can't cancel a build, and a node that fails again after
// failing out says so again and keeps its owners.
func TestStopNeedsAuthorityAndFailingOutTwice(t *testing.T) {
	w, _ := child(t)
	cancelled := 0
	is.True(t, w.locks.TryLock(2, func() { cancelled++; w.locks.Unlock(2) }))
	w.f.Say(2, "wes", "Stop!")
	w.script(2, basedOnAll(interpret.Stop))
	w.pass()
	is.Equal(t, 0, cancelled)
	is.True(t, w.locks.Building(2))
	w.locks.Unlock(2)
	// Once the build is over, the same words are only input.
	w.script(2, basedOnAll(interpret.Stop))
	w.pass()
	is.False(t, w.rec(2).Stopped)

	x := w.f.Open("olga", "Other", "x")
	w.script(x, errors.New("boom"), errors.New("boom"))
	w.pass()
	w.pass()
	is.Equal(t, []string{"olga"}, w.f.Issue(x).Assignees)
	is.Equal(t, 0, w.pass())
	w.f.Say(x, "olga", "Try again.")
	w.script(x, errors.New("boom"))
	said := len(w.f.AppComments(x))
	w.pass()
	is.Len(t, said+1, w.f.AppComments(x))
	is.Equal(t, []string{"olga"}, w.f.Issue(x).Assignees, "still assigned")
	is.Equal(t, 0, w.pass(), "and no try on every pass")
}

// An outcome check that isn't met must add a sub-issue; one that re-lists
// the closed ones is a failed run, not a turn on every pass.
func TestAnOutcomeCheckMustAddWork(t *testing.T) {
	w, n := child(t)
	w.f.SetClosed(2, true)
	same := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{{Title: "A", Outcome: "a", Number: 2, DoneWhen: []string{"ok"}}}}
	split := interpret.Decision{Decision: interpret.Split, Agreement: same}
	w.script(n, split, split)
	w.pass()
	w.pass()
	is.Equal(t, 2, w.rec(n).Fails)
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
	is.Equal(t, 0, w.pass())
}

// An event newer than the pass reads up to waits for the next pass.
func TestAPassReadsUpToItsStart(t *testing.T) {
	w := newWorld(t)
	w.loop.Settle = 5 * 1e9
	n := w.f.Open("olga", "Sign in", "x")
	is.Equal(t, 0, w.pass(), "too new to be read yet")
	w.f.Clock = w.f.Clock.Add(10 * 1e9)
	w.script(n, interpret.Decision{Decision: interpret.Ask, Questions: []string{"Why?"}})
	is.Equal(t, 1, w.pass())
}

// Claude's words can't carry a marker, an edited comment of the daemon's
// isn't its word any more, and an outcome check a collaborator is behind
// doesn't keep the approval.
func TestMarkersOnlyFromTheDaemonsOwnWords(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "x")
	ask, err := node.AskMarker(2)
	is.NoErr(t, err)
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan(), Reply: "You wrote " + ask})
	w.pass()
	is.Equal(t, 2, w.rec(n).Rev)
	nd := w.node(n)
	real, ok := nd.AskComment(2)
	is.True(t, ok)
	is.Contains(t, w.last(n), "&lt;!-- issuedog:ask")

	// A collaborator edits the ask comment: a 👍 on it approves nothing.
	w.f.Rewrite(real, "wes", w.last(n)+" (edited)")
	_, ok = w.node(n).AskComment(2)
	is.False(t, ok)
	w.f.ThumbComment(real, "olga")
	w.pass()
	is.False(t, w.rec(n).IsApproved())
}

func TestAnOutcomeCheckACollaboratorIsBehindNeedsApproval(t *testing.T) {
	w, n := child(t)
	w.f.SetClosed(2, true)
	w.f.Say(n, "wes", "Also add X.")
	more := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{
		{Title: "A", Outcome: "a", Number: 2, DoneWhen: []string{"ok"}}, {Title: "X", Outcome: "x", DoneWhen: []string{"ok"}}}}
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Equal(t, interpret.CheckOutcome, turn.Task)
		return interpret.Decision{Decision: interpret.Split, Agreement: more, BasedOn: turn.EventIDs()}
	})
	w.pass()
	r := w.rec(n)
	is.False(t, r.IsApproved())
	is.Equal(t, node.Plan, r.Step)
	is.Equal(t, 0, w.node(n).Summary.Agreement.Children[1].Number, "no sub-issue is opened yet")
}

// Dropping a node closes the open pull request of each leaf under it and
// deletes its branch.
func TestDroppingClosesTheLeafsPullRequest(t *testing.T) {
	w, n := child(t)
	ctx := context.Background()
	pr, err := w.f.OpenPR(ctx, "issuedog/2-a", "main", "feat: a", "Closes #2")
	is.NoErr(t, err)
	nd := w.node(2)
	nd.Summary.Record.PR = pr
	body, err := nd.Summary.Render()
	is.NoErr(t, err)
	is.NoErr(t, w.f.EditComment(ctx, nd.SummaryID, body))

	w.f.Say(n, "olga", "Close this, not needed.")
	w.script(n, basedOnAll(interpret.Drop))
	w.script(2, interpret.Decision{Decision: interpret.None})
	w.pass()
	is.True(t, w.f.Issue(2).Closed && w.f.Issue(2).NotPlanned)
	got, err := w.f.PR(ctx, pr)
	is.NoErr(t, err)
	is.False(t, got.Open)
	is.False(t, got.Merged)
	is.Equal(t, []string{"issuedog/2-a"}, w.f.Deleted)
}

// reviewing sets up a leaf, #1, at Review with its pull request open.
func reviewing(t *testing.T) (w *world, n, pr int) {
	t.Helper()
	w = newWorld(t)
	n = w.f.Open("olga", "Sign in", "x")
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
	return w, n, pr
}

// lastID is the ID of the App's newest comment on an issue.
func (w *world) lastID(n int) int64 {
	w.t.Helper()
	cs := w.f.Issue(n).Comments
	for i := len(cs) - 1; i >= 0; i-- {
		if cs[i].Author.Type == "Bot" {
			return cs[i].ID
		}
	}
	w.t.Fatalf("no comment by the App on #%d", n)
	return 0
}

// A turn on the pull request's events alone answers on the pull request,
// and posts nothing on the issue; a failed run's notice stays on the issue.
func TestAPullRequestOnlyTurnAnswersOnThePullRequest(t *testing.T) {
	w, n, pr := reviewing(t)
	onIssue := len(w.f.AppComments(n))

	w.f.Review(pr, "olga", forge.Commented, "Why a global?")
	w.f.Note(pr, "carl", "login.go", "And why here?")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Equal(t, pr, turn.PR)
		p := turn.Prompt()
		is.Contains(t, p, `from="pull_request"`)
		is.Contains(t, p, fmt.Sprintf("Every new event is from pull request #%d, so your reply is posted there", pr))
		return interpret.Decision{Decision: interpret.None, Reply: "It is read once, at start-up."}
	})
	is.Equal(t, 1, w.pass())
	is.Equal(t, []string{"It is read once, at start-up."}, w.f.AppComments(pr))
	is.Len(t, onIssue, w.f.AppComments(n), "nothing on the issue")
	is.Equal(t, 0, w.pass())

	w.f.Note(pr, "olga", "", "Rename it?")
	w.script(n, errors.New("boom"), errors.New("boom"))
	w.pass()
	w.pass()
	is.Len(t, onIssue+1, w.f.AppComments(n))
	is.Contains(t, w.last(n), "I failed 2 times in a row")
	is.Len(t, 1, w.f.AppComments(pr), "a failure's notice goes on the issue alone")
}

// A turn on the pull request's events that revises the agreement, asks a
// question or asks for approval answers on the issue, and links to that
// answer from the pull request.
func TestAPullRequestTurnThatRevisesAnswersOnTheIssue(t *testing.T) {
	for name, d := range map[string]func(interpret.Turn) interpret.Decision{
		"revise": func(turn interpret.Turn) interpret.Decision {
			return interpret.Decision{Decision: interpret.Revise, BasedOn: turn.EventIDs(), Reply: "Noted.", Agreement: &node.Agreement{Outcome: "With SSO."}}
		},
		"ask": func(turn interpret.Turn) interpret.Decision {
			return interpret.Decision{Decision: interpret.Ask, Questions: []string{"Which provider?"}}
		},
		"approval": func(turn interpret.Turn) interpret.Decision {
			return interpret.Decision{Decision: interpret.Build, BasedOn: turn.EventIDs(), Agreement: leafPlan("internal/sso/**")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, n, pr := reviewing(t)
			onIssue := len(w.f.AppComments(n))
			w.f.Review(pr, "olga", forge.ChangesRequested, "Add SSO too.")
			w.script(n, d)
			w.pass()
			is.Len(t, onIssue+1, w.f.AppComments(n))
			is.Equal(t, []string{
				fmt.Sprintf("I answered this on #%d, in [this comment](%s). The discussion continues there.", n, w.f.CommentURL(n, w.lastID(n))),
			}, w.f.AppComments(pr))
		})
	}
}

// A turn on events from both the issue and the pull request answers on the
// issue, and links to that answer from the pull request.
func TestAMixedTurnAnswersOnTheIssue(t *testing.T) {
	w, n, pr := reviewing(t)
	onIssue := len(w.f.AppComments(n))
	w.f.Say(n, "olga", "Is the handler done?")
	w.f.Note(pr, "carl", "", "Looks close.")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Equal(t, 0, turn.PR)
		is.Contains(t, turn.Prompt(), "Your reply is posted on the issue.")
		return interpret.Decision{Decision: interpret.None, Reply: "It is, but for the tests."}
	})
	is.Equal(t, 1, w.pass())
	is.Len(t, onIssue+1, w.f.AppComments(n))
	is.Equal(t, "It is, but for the tests.", w.last(n))
	is.Equal(t, []string{
		fmt.Sprintf("I answered this on #%d, in [this comment](%s). The discussion continues there.", n, w.f.CommentURL(n, w.lastID(n))),
	}, w.f.AppComments(pr))
}

// A turn on the issue's events alone writes nothing on the pull request.
func TestAnIssueOnlyTurnLeavesThePullRequestAlone(t *testing.T) {
	w, n, pr := reviewing(t)
	w.f.Say(n, "olga", "Is the handler done?")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Equal(t, 0, turn.PR)
		is.Contains(t, turn.Prompt(), "Your reply is posted on the issue.")
		return interpret.Decision{Decision: interpret.Ask, Reply: "Nearly.", Questions: []string{"Should it log?"}}
	})
	is.Equal(t, 1, w.pass())
	is.Contains(t, w.last(n), "Nearly.")
	is.Len(t, 0, w.f.AppComments(pr))
}

// A turn on the pull request's events is shown the pull request's earlier
// reviews and comments, the daemon's own as its, an outsider's not, up to
// the bound; a turn on the issue's events alone is shown none of them.
func TestAPullRequestTurnShowsThePullRequestsEarlierComments(t *testing.T) {
	w, n, pr := reviewing(t)
	for i := range 4 {
		w.f.Note(pr, "wes", "", fmt.Sprintf("Also %d.", i+1))
	}
	w.script(n, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass())
	w.f.Review(pr, "olga", forge.ChangesRequested, "Rename the handler.")
	w.script(n, interpret.Decision{Decision: interpret.None, Reply: "Will do."})
	is.Equal(t, 1, w.pass())
	w.f.Note(pr, "stranger", "", "nice")
	w.f.Note(pr, "wes", "", "And log failures.")
	w.script(n, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass())

	w.f.Note(pr, "carl", "login.go", "Why a global?")
	w.f.Review(pr, "olga", forge.Commented, "One more thing.")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Len(t, 2, turn.Events)
		var onPR []string
		for i, r := range turn.Earlier {
			if i > 0 {
				is.False(t, r.Time.Before(turn.Earlier[i-1].Time), "oldest first")
			}
			if r.PR == 0 {
				continue
			}
			is.Equal(t, pr, r.PR)
			who := "@" + r.Author
			if r.ByClaude {
				who = "you"
			}
			onPR = append(onPR, who+": "+r.Text)
		}
		is.Equal(t, []string{
			"@wes: Also 2.", "@wes: Also 3.", "@wes: Also 4.", "@olga: Rename the handler.", "you: Will do.", "@wes: And log failures.",
		}, onPR, "the newest EarlierShown, without the outsider's or the new events")
		is.True(t, len(turn.Earlier) > len(onPR), "the issue's are shown too")
		is.Contains(t, turn.Prompt(), fmt.Sprintf("thread=\"pull request #%d\">\nWill do.\n</comment>", pr))
		return interpret.Decision{Decision: interpret.None}
	})
	is.Equal(t, 1, w.pass())

	w.f.Say(n, "olga", "Is the handler done?")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.True(t, len(turn.Earlier) > 0)
		for _, r := range turn.Earlier {
			is.Equal(t, 0, r.PR, "no pull request comment on an issue-only turn")
		}
		is.False(t, strings.Contains(turn.Prompt(), `thread="pull request`))
		return interpret.Decision{Decision: interpret.None}
	})
	is.Equal(t, 1, w.pass())
}
