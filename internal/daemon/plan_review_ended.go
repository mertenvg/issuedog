package daemon

import (
	"context"
	"fmt"
	"strconv"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// PlanReviewEndedVisit moves on an open epic or story found at
// plan-review, which is no longer a stage (SPEC §7.2): every valid plan
// moves its issue straight to planned. The loop calls it after
// ReviewVisit, and at any other stage, or on any other class, it does
// nothing.
//   - With a clean latest plan revision (state.LatestRevision), not
//     Hidden and still matching its hash, and no revision request left
//     (planRevisionRequest), the issue moves to planned, the move's rev
//     and body that revision's number and hash, as state.ApprovedPlan
//     reads them back, so ChildrenVisit creates its children or applies
//     the revision, and its seen the newest comment read (newestRead).
//   - Otherwise it moves to planning, so the planner writes a new plan.
//     Its seen is the round's bound at plan-review, so the comments posted
//     there, a revision request among them, are the planner's input
//     (state.Inputs), not passed over by the move (#1112).
//
// Each move is keyed event=o<comment id>, by the comment holding the
// issue's latest move, the one that left it at plan-review, so it's
// written once.
func (st *Step) PlanReviewEndedVisit(ctx context.Context, s *github.Snapshot) error {
	wrap := func(err error) error {
		return fmt.Errorf("end plan review on %s/%s#%d: %w", st.Owner, st.Repo, s.Number, err)
	}
	d, err := st.Dirty(ctx, s, st.trustOnceTrust())
	if err != nil {
		return wrap(err)
	}
	is := state.Derive(s, st.AppSlug, d.Has)
	if is.Stage != state.PlanReview || !plannerClass(is.Item) {
		return nil
	}
	m := Move{To: state.Planning, Trigger: state.TriggerPlanReviewEnded,
		Key:  state.Key{Field: "event", ID: "o" + strconv.FormatInt(is.TransitionComment, 10)},
		Text: "Plan review is no longer a stage: there's no clean plan revision, so the planner writes a new plan."}
	if is.Round > 0 {
		m.Fields = map[string]string{state.FieldSeen: strconv.FormatInt(is.Round, 10)}
	}
	request, err := st.planRevisionRequest(ctx, s, d, is)
	if err != nil {
		return wrap(err)
	}
	latest, ok := state.LatestRevision(s, st.AppSlug, state.PlanRevision, d.Has)
	switch {
	case !ok || latest.Hidden || !latest.Matches(s):
	case request != nil:
		m.Text = fmt.Sprintf("Plan review is no longer a stage: %s's comment after revision %d of the plan asks for a change to it, so the planner writes a new plan.",
			request.Author.Login, latest.Rev)
	default:
		m.To = state.Planned
		m.Fields = map[string]string{"rev": strconv.Itoa(latest.Rev), "body": latest.Hash,
			state.FieldSeen: strconv.FormatInt(newestRead(s, st.AppSlug, latest.Comment), 10)}
		m.Text = fmt.Sprintf("Plan review is no longer a stage: revision %d of the plan is being worked, so this issue moves to `planned`.", latest.Rev)
	}
	logr.Infof("%s/%s#%d: plan review is no longer a stage, so moving the issue to %s", st.Owner, st.Repo, s.Number, m.To)
	if err := st.Transition(ctx, s, d.Has, m); err != nil {
		return wrap(err)
	}
	return nil
}

// planRevisionRequest returns the first comment of s, in state is at
// plan-review, that planning would take as input (state.Inputs): a clean
// one by a trusted user (Step.counted), after the round's bound, that
// isn't a command and that no marker names in cmd. Under the old flow it
// was a revision request (SPEC §7.4), and since plan review ended nothing
// handles it at plan-review. It returns nil if there is none.
func (st *Step) planRevisionRequest(ctx context.Context, s *github.Snapshot, d Dirt, is state.Issue) (*github.Comment, error) {
	counts, err := st.counted(ctx, s, d)
	if err != nil {
		return nil, err
	}
	for i, c := range s.Comments {
		if _, cmd := state.ParseCommand(c.Body); counts[c.ID] && c.ID > is.Round && !cmd && !is.Keys[state.CmdKey(c.ID)] {
			return &s.Comments[i], nil
		}
	}
	return nil, nil
}

// planReviewEndedVisit is PlanReviewEndedVisit for the loop's visit, with
// in step 1's inputs on s. Once the visit moves s from plan-review to
// planning, it returns planning's inputs in their place (trustedInputs),
// as the next pass's step 1 would give them, so the planner, which runs in
// the same pass, has the comments posted at plan-review as its input.
func (st *Step) planReviewEndedVisit(ctx context.Context, s *github.Snapshot, in []github.Comment) ([]github.Comment, error) {
	d, err := st.Dirty(ctx, s, st.trustOnceTrust())
	if err != nil {
		return nil, err
	}
	if state.Derive(s, st.AppSlug, d.Has).Stage != state.PlanReview {
		return in, nil
	}
	if err := st.PlanReviewEndedVisit(ctx, s); err != nil {
		return nil, err
	}
	if d, err = st.Dirty(ctx, s, st.trustOnceTrust()); err != nil {
		return nil, err
	}
	if is := state.Derive(s, st.AppSlug, d.Has); is.Stage == state.Planning {
		return trustedInputs(ctx, st.trustOnceTrust(), s, is, d)
	}
	return in, nil
}
