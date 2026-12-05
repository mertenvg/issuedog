package daemon

import (
	"context"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// approve approves only a spec revision: with only a clean plan comment,
// the planner's move to planned, there's nothing to approve, so it moves
// nothing and makes no request, whatever the key.
func TestApproveIgnoresPlan(t *testing.T) {
	t.Parallel()
	plan, err := planRevision("Plan.\n\n<!-- issuedog:transition from=planning to=planned rev=1 run=p1 -->", 1)
	if err != nil {
		t.Fatal(err)
	}
	s := &github.Snapshot{Number: 7, Author: appAuthor, Body: "the spec", Comments: []github.Comment{
		{ID: 1, Author: appAuthor, Body: "<!-- issuedog:transition from=spec-review to=planning rev=1 body=aaaaaaaa cmd=r3 -->"},
		{ID: 2, Author: appAuthor, Body: plan},
	}}
	f := githubtest.New(t, "o/r", "issuedog")
	a := &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}
	for _, key := range []state.Key{state.CmdKey(4), state.ReactionKey(5)} {
		if err := a.approve(context.Background(), s, Dirt{}, key, "owner"); err != nil {
			t.Errorf("by %s: approve = %v, want nil", key.ID, err)
		}
	}
	if r := f.Requests(); len(r) != 0 {
		t.Errorf("requests %+v, want none", r)
	}
}

// rowClasses names the classes a §7.2 row moves, as the subject of
// inTable's reason: one, several, with a set that's all there worded as
// one, or none (#268).
func TestRowClasses(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		from, to state.Stage
		trigger  state.Trigger
		want     string
	}{
		{state.SpecReview, state.Planning, state.TriggerSpecApproved, "only an epic, or a story with no parent,"},
		{state.PlanReview, state.Planned, state.Trigger("plan-approved"), "no issue"},
		{state.Planning, state.Planned, state.TriggerPlanValid, "only an epic, or a story,"},
		{state.NeedsHuman, state.Closed, state.TriggerHumanTaskDone, "only a human task"},
		{state.Clarifying, state.Ready, state.TriggerTaskRewritten, "only a task from a plan, a task filed by the owner, a bug, " +
			"a bug before `ready`, or a task filed by the owner before `ready`,"},
		{state.Intake, state.Clarifying, state.TriggerTrusted, "only an epic, a story, a task from a plan, a task filed by the owner, " +
			"a human task, a bug, an issue with no type, a bug before `ready`, or a task filed by the owner before `ready`,"},
		{state.PlanReview, state.Closed, state.Trigger("plan-approved"), "no issue"},
	} {
		if got := rowClasses(tt.from, tt.to, tt.trigger); got != tt.want {
			t.Errorf("rowClasses(%s, %s, %s) = %q, want %q", tt.from, tt.to, tt.trigger, got, tt.want)
		}
	}
}
