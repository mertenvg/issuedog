package converse

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/node"
)

// alreadyDone is the opening of the comment on a node closed as already
// done.
const alreadyDone = "I checked on the base branch that every done-when item holds, so there is nothing left to build. Closing this as done."

// tagCalls is a Tagger that records the roots it is asked to tag.
type tagCalls struct{ roots []int }

func (c *tagCalls) Tag(_ context.Context, root int, _ string) (string, error) {
	c.roots = append(c.roots, root)
	return "", nil
}

// checked is the outcome and done-when list a met carries for a node that
// has none agreed.
func checked() *node.Agreement {
	return &node.Agreement{Outcome: "Users can sign in.", DoneWhen: []string{"A user signs in"}}
}

// nodeAt files a root by olga whose summary holds a and a record at step,
// changed by each of fs, and assigns olga, as asked to approve it. Its body
// is seen, so a turn waits for a comment.
func (w *world) nodeAt(step node.Step, a node.Agreement, fs ...func(*node.Record)) int {
	w.t.Helper()
	ctx := context.Background()
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")
	rec := node.Record{Step: step, Kind: node.Leaf, Rev: 1, Scope: node.ScopeOwn, Changed: w.f.Now(),
		Seen: w.f.Now(), SeenIDs: []string{node.BodyID(n)}, Asked: []string{"olga"}}
	if step == node.Discuss {
		rec.Kind = node.Unplanned
	}
	for _, f := range fs {
		f(&rec)
	}
	body, err := node.Summary{Record: rec, Agreement: a}.Render()
	is.NoErr(w.t, err)
	_, err = w.f.Comment(ctx, n, body)
	is.NoErr(w.t, err)
	is.NoErr(w.t, w.f.Assign(ctx, n, []string{"olga"}, nil))
	return n
}

// closedAsDone checks that n was closed as completed in the turn's one
// comment, which opens by saying so ahead of Claude's reply, with no drop
// label and nobody assigned.
func (w *world) closedAsDone(n int, reply string) {
	w.t.Helper()
	is.True(w.t, w.f.Issue(n).Closed)
	is.False(w.t, w.f.Issue(n).NotPlanned)
	is.Equal(w.t, node.DropReason(""), w.rec(n).ClosedAs)
	is.Len(w.t, 0, w.f.Issue(n).Labels)
	is.Len(w.t, 0, w.f.Issue(n).Assignees)
	is.Equal(w.t, alreadyDone+"\n\n"+reply, w.last(n))
}

func TestARootOnItsFirstTurnIsClosedAsAlreadyDone(t *testing.T) {
	w := newWorld(t)
	tags := &tagCalls{}
	w.loop.Tagger, w.loop.BaseBranch = tags, "main"
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")
	w.script(n, interpret.Decision{Decision: interpret.Met, Agreement: checked(), Reply: "#4 added sign-in; a user signs in."})
	is.Equal(t, 1, w.pass())

	w.closedAsDone(n, "#4 added sign-in; a user signs in.")
	nd := w.node(n)
	is.Equal(t, "Users can sign in.", nd.Summary.Agreement.Outcome, "the summary records what was checked")
	is.Equal(t, []string{"A user signs in"}, nd.Summary.Agreement.DoneWhen)
	is.Equal(t, node.Discuss, nd.Summary.Record.Step, "the step is left where it is")
	is.Equal(t, 2, nd.Summary.Record.Rev)

	// The summary is revised before the close, and nothing is tagged.
	log := w.f.Log
	edit := slices.Index(log, "edit comment on #1")
	closed := slices.Index(log, "close #1 done=true")
	is.True(t, edit >= 0 && closed > edit, "the summary is edited before the close")
	is.Len(t, 0, tags.roots)
	is.Equal(t, 0, w.pass())
}

// A parent's outcome check that is met still tags its root.
func TestARootParentMetStillCallsTheTagger(t *testing.T) {
	w := newWorld(t)
	tags := &tagCalls{}
	w.loop.Tagger, w.loop.BaseBranch = tags, "main"
	n, child := w.rootParent()
	w.f.SetClosed(child, true)
	w.script(n, interpret.Decision{Decision: interpret.Met})
	w.settle()
	is.True(t, w.f.Issue(n).Closed)
	is.Equal(t, []int{n}, tags.roots)
}

func TestANodeAtPlanAwaitingApprovalIsClosedAsAlreadyDone(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "Please add sign-in.")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()
	is.Equal(t, node.Plan, w.rec(n).Step)
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees, "asked to approve the plan")

	w.f.Say(n, "olga", "Didn't #4 do this already?")
	w.script(n, interpret.Decision{Decision: interpret.Met, Reply: "Yes: #4 added it, and a user signs in."})
	is.Equal(t, 1, w.pass())
	w.closedAsDone(n, "Yes: #4 added it, and a user signs in.")
	r := w.rec(n)
	is.Equal(t, node.Plan, r.Step)
	is.Equal(t, 2, r.Rev, "the agreed list is kept as it was")
	is.Equal(t, *leafPlan(), w.node(n).Summary.Agreement)
}

func TestAMetOutsideAnOutcomeCheck(t *testing.T) {
	agreed := *leafPlan()
	unagreed := node.Agreement{Outcome: "Users can sign in."}
	for name, tc := range map[string]struct {
		step   node.Step
		a      node.Agreement
		rec    func(*node.Record)
		met    *node.Agreement
		closes bool
		err    string // what the failed run says, when it fails
	}{
		"at discuss with an agreed list":            {step: node.Discuss, a: agreed, closes: true},
		"at plan with an agreed list":               {step: node.Plan, a: agreed, closes: true},
		"at discuss with no list, carrying one":     {step: node.Discuss, a: unagreed, met: checked(), closes: true},
		"at plan with no list, carrying one":        {step: node.Plan, a: unagreed, met: checked(), closes: true},
		"at discuss with an agreed list, carrying":  {step: node.Discuss, a: agreed, met: checked(), err: "the node's done-when list is agreed already, so the met carries no agreement"},
		"at plan with an agreed list, carrying":     {step: node.Plan, a: agreed, met: checked(), err: "the node's done-when list is agreed already"},
		"at discuss with no list, carrying none":    {step: node.Discuss, a: unagreed, err: "the node has no done-when list yet, so the met carries the one that was checked"},
		"at build":                                  {step: node.Build, a: agreed, err: "the node is at build, and only an outcome check or a node at discuss or plan ends in met"},
		"at verify":                                 {step: node.Verify, a: agreed, err: "the node is at verify"},
		"at review":                                 {step: node.Review, a: agreed, err: "the node is at review"},
		"stopped at plan":                           {step: node.Plan, a: agreed, rec: func(r *node.Record) { r.Stopped = true }, err: "the node is stopped"},
		"waiting at discuss":                        {step: node.Discuss, a: unagreed, met: checked(), rec: func(r *node.Record) { r.Waiting = true }, err: "the node waits for adoption"},
		"waiting at discuss with an agreed list":    {step: node.Discuss, a: agreed, rec: func(r *node.Record) { r.Waiting = true }, err: "the node waits for adoption"},
		"stopped at discuss with no list, carrying": {step: node.Discuss, a: unagreed, met: checked(), rec: func(r *node.Record) { r.Stopped = true }, err: "the node is stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.loop.MaxAttempts = 1
			tags := &tagCalls{}
			w.loop.Tagger, w.loop.BaseBranch = tags, "main"
			var fs []func(*node.Record)
			if tc.rec != nil {
				fs = append(fs, tc.rec)
			}
			n := w.nodeAt(tc.step, tc.a, fs...)
			w.f.Say(n, "olga", "Is this done already?")
			w.script(n, interpret.Decision{Decision: interpret.Met, Agreement: tc.met, Reply: "#4 did it."})
			is.Equal(t, 1, w.pass())
			is.Len(t, 1, w.claude.turns)
			is.Len(t, 0, tags.roots, "nothing is tagged")

			if tc.closes {
				w.closedAsDone(n, "#4 did it.")
				want := tc.a
				if tc.met != nil {
					want = *tc.met
				}
				is.Equal(t, want, w.node(n).Summary.Agreement)
				is.Equal(t, tc.step, w.rec(n).Step)
				return
			}
			is.False(t, w.f.Issue(n).Closed, "nothing is closed")
			r := w.rec(n)
			is.Equal(t, 1, r.Fails)
			is.Equal(t, tc.step, r.Step)
			is.Equal(t, tc.a, w.node(n).Summary.Agreement, "the summary is as it was")
			is.Contains(t, w.last(n), "my decision didn't hold together (decision met: "+tc.err)
			is.False(t, strings.Contains(w.last(n), alreadyDone))
		})
	}
}
