package daemon

import (
	"context"
	"fmt"
	"maps"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/state"
)

// New is the daemon as it runs, on the Applier a, the bare clone clone,
// the config cfg and the trust tr, all from startup: a reads main from
// clone, for a human task's file check, and reads the story branches in
// it, for a story branch failure's tip check (humanCheck), the digest,
// assignment and the merge of main into story branches are on, and step 1
// is NewStep's, asking the daemon's config of the moment for
// models.allowed, and applying a settings request's approval to the
// daemon's installation overrides (settingsHook). Its Work is unset: that
// is stage work, with the Stages RegisterStages gives. main's startDaemon and the whole-run tests both
// build the daemon with it, so the two can't drift apart (#330).
func New(a *Applier, clone *repo.Repo, cfg *config.Config, tr github.Trust) *Daemon {
	a.ReadMain = clone.ReadFile
	a.StoryBranches = clone.Branches
	d := &Daemon{Clone: clone, Config: cfg, Digest: true, Assign: true, StoryMain: true}
	d.Step = NewStep(a, tr, d.CurrentModels, d.settingsHook())
	return d
}

// RegisterStages returns the Stages to register on d, by stage, and the
// Unlabeled stage: the interviewer at clarifying, the planner at planning,
// the implementer at in-progress, the verifier at verifying (SPEC §12), and
// triage for open issues with no stage label (SPEC §6.2).
// main's stageWork and the whole-run tests both register them with it
// (#330).
func RegisterStages(d *Daemon) (map[state.Stage]Stage, Stage) {
	return map[state.Stage]Stage{
		state.Clarifying: &Interviewer{Daemon: d},
		state.Planning:   &Planner{Daemon: d},
		state.InProgress: &Implementer{Daemon: d},
		state.Verifying:  &Verifier{Daemon: d},
	}, &Triage{Daemon: d}
}

// NewStep is step 1 as the daemon runs it, on the Applier a, with the trust
// tr: the command and reaction handlers merged so far, /track and /ignore
// among them, and the reaction triggers: first the end of a discussion hold
// once a 👍 or a counter comment resolves it, on a held issue; then a 👍 on a
// revision, a 👍 on the latest interviewer or planner round and a 👍 on a
// flag, each at its own stages, spec-review or plan-review for a spec or
// plan revision, clarifying or planning for a round, and intake for a
// flag, so at most one of them acts on an issue; then a 👍 on a follow-up,
// or on its addendum on its story, which the story's snapshot the daemon holds gives
// (Step.HeldSnap), at intake too, but with a stage label, so triage never
// flagged it; then a 👍 on a human task itself, at needs-human, which a hold
// the first ended may have returned it to; then a 👍 on a task's latest
// hand-off comment, at needs-human too, which acts on no human task, so at
// most one of the two acts on an issue; then a 👍 on a state error, at any
// stage. The loop's reloads replace its Trust and the daemon's Config, so the
// handlers and the triggers ask for the current trust, and models for the
// current models.allowed, rather than keeping what they had at the start. New
// builds step 1 with it, for main's startDaemon and the whole-run tests both,
// so the two can't drift apart (#218). An approved settings draft is
// applied through hook, the daemon's installation overrides (applySettings):
// with a nil hook, as in tests that don't need one, it's rejected, saying
// why (settingsNotWired).
func NewStep(a *Applier, tr github.Trust, models func() config.Models, hook *settingsHook) *Step {
	a.settings = hook
	st := &Step{Applier: a, Trust: tr, Models: models}
	st.Commands = Commands(st.CurrentTrust())
	st.Commands["approve"] = ApproveCommand()
	st.Commands["revise"] = ReviseCommand()
	st.Commands["done"] = DoneCommand()
	maps.Copy(st.Commands, SettingCommands(st.CurrentTrust(), models))
	maps.Copy(st.Commands, FlagCommands())
	approve, answer := ApproveByReaction(st.CurrentTrust()), FlagByReaction(st.CurrentTrust())
	roundAnswer := AnswerByReaction(st.CurrentTrust())
	errAck, resolved := ErrorByReaction(st.CurrentTrust()), ResolveByReaction(st.CurrentTrust())
	done, handback := DoneByReaction(st.CurrentTrust()), HandoffByReaction(st.CurrentTrust())
	followUp := FollowUpByReaction(st.CurrentTrust(), st.HeldSnap)
	st.Reactions = func(ctx context.Context, a *Applier, s *github.Snapshot, d Dirt) error {
		if err := resolved(ctx, a, s, d); err != nil {
			return fmt.Errorf("discussion hold resolved: %w", err)
		}
		if err := approve(ctx, a, s, d); err != nil {
			return fmt.Errorf("approval by 👍: %w", err)
		}
		if err := roundAnswer(ctx, a, s, d); err != nil {
			return fmt.Errorf("round answer by 👍: %w", err)
		}
		if err := answer(ctx, a, s, d); err != nil {
			return fmt.Errorf("flag answer by 👍: %w", err)
		}
		if err := followUp(ctx, a, s, d); err != nil {
			return fmt.Errorf("follow-up approval by 👍: %w", err)
		}
		if err := done(ctx, a, s, d); err != nil {
			return fmt.Errorf("human task done by 👍: %w", err)
		}
		if err := handback(ctx, a, s, d); err != nil {
			return fmt.Errorf("hand-off done by 👍: %w", err)
		}
		// Last, so an error a move above ended gets no read.
		if err := errAck(ctx, a, s, d); err != nil {
			return fmt.Errorf("state error ack by 👍: %w", err)
		}
		return nil
	}
	return st
}
