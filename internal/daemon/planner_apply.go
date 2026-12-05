package daemon

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file checks and applies the planner's results (#247, SPEC §9.1): a
// question round, or a plan, posted as a plan revision that keeps the
// plan's data in its plan-data marker (SPEC §5, §11.4).

// planChecked is the sub-issue count Check read for run, and for a
// revision the children it read, so Apply, which follows it on the same
// issue read, renders the validation line from the facts it checked, with
// no second read: a closed child is read once per run.
type planChecked struct {
	run   string
	subs  int
	prior *planPrior // nil for a first plan
}

// Check checks r's output after its schema against the facts of r.S, the
// issue read again (facts), with checkPlan: every 11.3 rule, each
// broken one named. A broken rule is a failed attempt, with nothing
// written. So is an issue the planner no longer runs on, read again:
//   - one that isn't an epic or a story (plannerClass), such as one the
//     owner retyped to a task during the run, nor a task re-planned at its
//     attempt cap (replanTask);
//   - one planned before whose approved plan revision can't be read back
//     (planPriorOf), so a revision can't be checked.
//
// An issue planned before gets a revision, checked against its approved
// plan's children (checkStatuses). A read that fails while gathering the
// facts, of the sub-issues or the children, is a *checkReadError, so the
// result is kept and applied again on the next pass. A re-planned task
// reads none: its output is checked against a task's facts alone
// (checkReplanTask).
func (p *Planner) Check(ctx context.Context, r Result) error {
	out, err := decodePlan(r.Output)
	if err != nil {
		return err
	}
	is := state.Derive(r.S, p.Daemon.Step.AppSlug, r.Dirt.Has)
	class, err := state.ClassOf(is.Item)
	if err != nil || !plannerClass(is.Item) && !replanTask(is) {
		return &daemonCause{fmt.Errorf("the planner no longer runs on #%d, with type %q and a parent %t: "+
			"it runs only on an epic or a story, or a task re-planned at its attempt cap", r.S.Number, is.Item.Type, is.Item.HasParent)}
	}
	if class&state.AnyTask != 0 {
		return checkPlan(out, p.facts(r, is, class, planChecked{}))
	}
	if _, err := planPriorOf(r.S, p.Daemon.Step.AppSlug, is, r.Dirt.Has); err != nil {
		return planPriorCause(r.S.Number, err)
	}
	read, err := p.read(ctx, r, is, false)
	if err != nil {
		return &checkReadError{fmt.Errorf("the planner's facts on #%d: %w", r.S.Number, err)}
	}
	return checkPlan(out, p.facts(r, is, class, read))
}

// planPriorCause is Check's error for issue n, planned before, whose
// approved plan revision can't be read back: err, planPriorOf's, wraps
// errNoApprovedPlan. Its words are the daemon's, so it's a *daemonCause,
// which a public comment quotes. For plan data that doesn't read back (a
// *planDataError), the *daemonCause ends with a fixed sentence, "the
// App's plan data doesn't decode", beside the decoder's error, which only
// the log has (SPEC §5.3): the data is the App's own, but a decoder's
// words may quote the text it read, as on an agent's output (decodeCause).
func planPriorCause(n int, err error) error {
	why := fmt.Sprintf("the planner no longer runs on #%d: it was planned before, but", n)
	var data *planDataError
	if !errors.As(err, &data) {
		return &daemonCause{fmt.Errorf("%s %w", why, err)}
	}
	return fmt.Errorf("%w: %w", &daemonCause{fmt.Errorf("%s %w: the App's plan data doesn't decode", why, errNoApprovedPlan)}, data.err)
}

// read reads what a plan on r's issue, in state is, is checked against,
// once: the count of its sub-issues before the plan's are created
// (plannerSubIssues), or for a revision, of an issue planned before, its
// approved plan's children, with that count (planPrior.read). Check reads
// it, and keeps it for run r.RunID, and Apply takes it from there, with
// cached, on the same run. Apply reads it only if Check didn't, as when
// it's called on its own.
func (p *Planner) read(ctx context.Context, r Result, is state.Issue, cached bool) (planChecked, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cached && p.checked.run == r.RunID && r.RunID != "" {
		return p.checked, nil
	}
	a := p.Daemon.Step.Applier
	prior, err := planPriorOf(r.S, a.AppSlug, is, r.Dirt.Has)
	if err != nil {
		return planChecked{}, err
	}
	read := planChecked{run: r.RunID, prior: prior}
	if prior != nil {
		if err := prior.read(ctx, p.Daemon.Step, r.S); err != nil {
			return planChecked{}, err
		}
		read.subs = prior.Subs
	} else {
		subs, err := plannerSubIssues(ctx, a, r.S.Number)
		if err != nil {
			return planChecked{}, fmt.Errorf("its sub-issues: %w", err)
		}
		read.subs = len(subs)
	}
	p.checked = read
	return read, nil
}

// facts are what checkPlan holds r's output to on an issue in state is, of
// class class, with the sub-issues and, for a revision, the children read
// read:
//   - the config's scopes, plan.max_tasks, models.allowed,
//     loop.max_questions_per_round and notify;
//   - the round a question round is asked as, the next of every stage's
//     (nextRound, #253);
//   - the issue's priority, p2 with none, as the preamble gives it;
//   - the plan revision a plan is posted as, one more than the latest
//     (state.LatestRevision of plans, which number on their own), and
//     whether it skips review (planSkipsReview), and the move's marker
//     fields (Result.Move): they change the comment, so the length rule
//     counts it as it's posted, but for the run's ID (planCommentBody);
//   - for a revision, the approved plan and its children (planPrior);
//   - for a re-planned task, its header's parent, the attempts of the
//     round its re-plan ended (replanAttempts), the App's slug and the
//     day by GitHub's clock, which its body's Decisions line gives.
func (p *Planner) facts(r Result, is state.Issue, class state.Class, read planChecked) planFacts {
	c, a := p.Daemon.Config, p.Daemon.Step.Applier
	latest, _ := state.LatestRevision(r.S, a.AppSlug, state.PlanRevision, r.Dirt.Has)
	f := planFacts{
		Issue:        r.S.Number,
		Class:        class,
		Scopes:       c.Scopes,
		MaxTasks:     int(c.Plan.MaxTasks),
		Models:       c.Models,
		MaxQuestions: int(c.Loop.MaxQuestionsPerRound),
		Round:        nextRound(allRounds(r.S, a.AppSlug, r.Dirt.Has)),
		SubIssues:    read.subs,
		Priority:     "p" + strconv.Itoa(priority(r.S)),
		Notify:       c.Notify,
		Rev:          latest.Rev + 1,
		NoReview:     planSkipsReview(c.Plan.Review, class, is),
		Fields:       r.Move(state.PlanReview, state.TriggerPlanValid).Fields,
		Prior:        read.prior,
	}
	if class&state.AnyTask != 0 {
		f.Parent, f.Attempts = taskParent(r.S), replanAttempts(is, int(c.Loop.MaxAttempts))
		f.By, f.Date = a.AppSlug, a.Client.Now().UTC().Format("2006-01-02")
	}
	return f
}

// planSkipsReview reports whether a plan on an issue in state is, of class
// class, skips review and goes straight to planned (SPEC §11.3, §7.2):
// only a story's, only when review, plan.review, is false, only
// when the move that put the issue at planning (planEntry) carries no
// origin, so the planning doesn't follow a discussion hold (SPEC §6.4),
// and only for a first plan, of an issue never planned before. After a
// discussion hold, and for any revision, however the issue came back to
// planning (SPEC §7.2), the owner reviews the plan, whatever plan.review
// says: a revision can close issues.
func planSkipsReview(review bool, class state.Class, is state.Issue) bool {
	return !review && class&state.AnyStory != 0 && planEntry(is).Fields["origin"] == "" && !plannedBefore(is)
}

// planEntry returns the move that put is at planning: its latest
// transition that bounds a round, looking through the planner's question
// rounds (planRoundMove) and their answers by 👍 (roundAnswerMove), which
// keep the issue at planning, and through
// holds, as ivHoldLatest does with entries: a move into held, a held →
// held marker, and a /resume back to the stage the issue was at, which
// carries the round's bound (seen), keep the move from before the hold.
// A move out of held that is an entry of its own, carrying at or by, isn't
// looked through.
func planEntry(is state.Issue) github.Marker {
	var last github.Marker
	for _, m := range is.Markers {
		if _, ok := state.RoundBound(m, 0); !ok {
			continue
		}
		from, to := state.Stage(m.Fields["from"]), state.Stage(m.Fields["to"])
		out := from == state.Held && to != state.Held
		resume := out && m.Fields[state.FieldSeen] != "" && m.Fields["at"] == "" && m.Fields["by"] == "" &&
			to == state.Stage(last.Fields["to"])
		if (to == state.Held || resume || planRoundMove(m) || roundAnswerMove(m)) && last.Kind != "" {
			continue
		}
		last = m
	}
	return last
}

// Apply writes r's question round or plan, which Check passed, on r.S.
// Each write is checked first, so it can run again after a crash part way
// (SPEC §5.2). Once the run's move is written, it only finishes the move's
// labels (Transition), at the stage the move put the issue at, so it
// renders and reads nothing, and nothing it reads since can change where
// the move went. Otherwise it renders only output checkPlan passes, with
// the facts Check read (facts, subIssues), so the plan comment's
// validation line, which states the rules as facts, is true:
//   - A question round's move is planning → planning on plan-questions,
//     with round= and questions=, the round the next of every stage's
//     (#253), and its text the round in the SPEC §9.1 format, then the cc
//     line (renderQuestions), with the direction questions alone, which
//     questions= counts, once each implementation question is recorded
//     under the body's Decisions heading (recordImplementation).
//   - A plan's move is planning → plan-review on plan-valid, or, when it
//     skips review (planSkipsReview), which a revision never does,
//     planning → planned on plan-no-review. It is one comment: the plan (renderPlan), the move's
//     transition marker, with rev=, the plan-data marker (planDataMarker),
//     with a revision's kept items in full (planPrior.keptData),
//     then the plan revision marker, rev= one more than the latest plan
//     revision, with the hash of everything above it (Move.PlanRev).
//   - On a task re-planned at its attempt cap, the task outcome rewrites
//     the body and moves planning → ready on replanned (applyTask), with
//     no sub-issues read.
//
// Each move is r.Move's, keyed by the run, with seen= and the run's
// model= and effort=.
func (p *Planner) Apply(ctx context.Context, a *Applier, r Result) error {
	wrap := func(err error) error {
		return fmt.Errorf("apply planner run %s on %s/%s#%d: %w", r.RunID, a.Owner, a.Repo, r.S.Number, err)
	}
	out, err := decodePlan(r.Output)
	if err != nil {
		return wrap(err)
	}
	is := state.Derive(r.S, a.AppSlug, r.Dirt.Has)
	if is.Moved(state.Key{Field: "run", ID: r.RunID}) {
		logr.Debugf("%s/%s#%d: run %s's move is written already, so only its labels are left", a.Owner, a.Repo, r.S.Number, r.RunID)
		if err := a.Transition(ctx, r.S, r.Dirt.Has, r.Move(is.Stage, state.TriggerPlanValid)); err != nil {
			return wrap(err)
		}
		return nil
	}
	class, err := state.ClassOf(is.Item)
	if err != nil {
		return wrap(fmt.Errorf("the issue's class: %w", err))
	}
	if class&state.AnyTask != 0 {
		if err := p.applyTask(ctx, a, r, is, out, p.facts(r, is, class, planChecked{})); err != nil {
			return wrap(err)
		}
		return nil
	}
	read, err := p.read(ctx, r, is, true)
	if err != nil {
		return wrap(err)
	}
	f := p.facts(r, is, class, read)
	// Nothing is rendered from output that fails: the comment's text
	// states what checkPlan checked.
	if err := checkPlan(out, f); err != nil {
		return wrap(err)
	}
	if out.Outcome == outcomeQuestions {
		if err := a.recordImplementation(ctx, r.S, out.Questions, plannerAgent, f.Round); err != nil {
			return wrap(err)
		}
		posted := directionQuestions(out.Questions)
		m := r.Move(state.Planning, state.TriggerPlanQuestions)
		if m.Fields == nil {
			m.Fields = map[string]string{}
		}
		m.Fields["round"], m.Fields["questions"] = strconv.Itoa(f.Round), strconv.Itoa(len(posted))
		m.Text = renderQuestions(interviewOutput{Questions: posted}, r.S.Number, f.Round, roundReplyThumb, f.Notify)
		logr.Infof("%s/%s#%d: posting planner round %d, of %d questions", a.Owner, a.Repo, r.S.Number, f.Round, len(posted))
		if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
			return wrap(err)
		}
		return nil
	}
	data, err := planDataMarker(f.Prior.keptData(*out.Plan))
	if err != nil {
		return wrap(err)
	}
	to, trigger := state.PlanReview, state.TriggerPlanValid
	if f.NoReview {
		to, trigger = state.Planned, state.TriggerPlanNoReview
	}
	m := r.Move(to, trigger)
	m.Text, m.PlanRev, m.Markers = renderPlan(*out.Plan, f.view()), f.Rev, []github.Marker{data}
	logr.Infof("%s/%s#%d: posting plan revision %d, moving to %s", a.Owner, a.Repo, r.S.Number, f.Rev, to)
	if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
		return wrap(err)
	}
	return nil
}

// applyTask is Apply's task outcome on task is, re-planned at its attempt
// cap (SPEC §8.3), with the facts f, once its move isn't written yet:
// nothing is written from output that fails checkPlan. The body is
// rewritten whole (taskWriteBody), as the task f.replanBody renders,
// its origin marker kept last (ivOriginMarker), then the scope:* label is
// the output's alone (taskSetScope), then the task moves planning → ready
// on replanned, keyed by the run, with replan=1 and seen=, its comment
// saying it was re-planned and why (renderReplanned), after the line
// naming whose edit the body replaced, if any. Each write is checked
// first, so a replay after a crash writes each once (SPEC §5.2).
func (p *Planner) applyTask(ctx context.Context, a *Applier, r Result, is state.Issue, out planOutput, f planFacts) error {
	if err := checkPlan(out, f); err != nil {
		return err
	}
	marker, err := ivOriginMarker(is)
	if err != nil {
		return err
	}
	replaced, err := taskWriteBody(ctx, a, r.S, r.Dirt, r.RunID, ivWithMarker(f.replanBody(*out.Task), marker))
	if err != nil {
		return err
	}
	if err := taskSetScope(ctx, a, r.S, out.Task.Scope); err != nil {
		return err
	}
	m := r.Move(state.Ready, state.TriggerReplanned)
	if m.Fields == nil {
		m.Fields = map[string]string{}
	}
	m.Fields[fieldReplan] = "1"
	m.Text = renderReplanned(out.Task.Reason)
	if replaced != "" {
		m.Text = rewriteReplacedText("task", replaced) + "\n\n" + m.Text
	}
	logr.Infof("%s/%s#%d: the re-planned task is rewritten, so it starts a new round at %s", a.Owner, a.Repo, r.S.Number, state.Ready)
	return a.Transition(ctx, r.S, r.Dirt.Has, m)
}
