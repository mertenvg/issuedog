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
//     Hidden and still matching its hash, the issue moves to planned, the
//     move's rev and body that revision's number and hash, as
//     state.ApprovedPlan reads them back, so ChildrenVisit creates its
//     children or applies the revision, and its seen the newest comment
//     read (newestRead).
//   - Otherwise it moves to planning, so the planner writes a new plan.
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
	if latest, ok := state.LatestRevision(s, st.AppSlug, state.PlanRevision, d.Has); ok && !latest.Hidden && latest.Matches(s) {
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
