package state

import (
	"errors"
	"fmt"
	"strings"
)

// Placeholders in a row's From or To. They never name an issue's stage, and
// Lookup never matches them as input.
const (
	// AnyOpen as From matches every open stage, held included.
	AnyOpen Stage = "any-open"
	// PreviousAt as To is the stage in the hold marker's at field (SPEC §6.4).
	PreviousAt Stage = "previous-at"
	// PreviousOrigin as To is the stage in the marker's origin field
	// (SPEC §6.4).
	PreviousOrigin Stage = "previous-origin"
)

// Trigger names what caused a transition. Each §7.2 row has its own, but
// for TriggerCreated, whose four rows differ by class, and
// TriggerAttemptCap, TriggerMerged, TriggerUntrustedMerge and
// TriggerRoundAnswered, whose rows differ by the stage they move from.
type Trigger string

// The §7.2 triggers, one per row and in table order, TriggerCreated once
// for its four rows, TriggerAttemptCap once for its two: a task's move to
// needs-human with a hand-off once its runs reach the cap (SPEC §8.3), from
// in-progress for the implementer's failed runs, and from verifying for the
// verify loop's findings, TriggerMerged once for its two, a task's close
// once its PR merged, from pr-open or needs-human,
// TriggerUntrustedMerge once for its four: a task's hand-off once someone
// untrusted merged its PR into its story branch (SPEC §7.5), from pr-open,
// in-progress, verifying or needs-human, and TriggerRoundAnswered once for
// its two: a trusted 👍 on the latest interviewer round, at clarifying, or
// planner round, at planning, which takes each question's recommended
// option (SPEC §9.1).
const (
	TriggerTrusted Trigger = "trusted"
	// TriggerCreated is a created child's first move, intake → its first
	// stage (SPEC §7.2): planning for a story with a parent, ready for
	// a task from a plan, needs-human for a human task. The daemon writes
	// it in an App comment on the child, keyed by the parent's move to
	// planned (SPEC §5). It's also the first move of an issue the daemon
	// files for a failure on a story branch (SPEC §7.5): needs-human for
	// the human task a rule 2 failure files, and ready for a bug, keyed
	// event=t<SHA> by the failing tip.
	TriggerCreated                Trigger = "created"
	TriggerFollowUpApproved       Trigger = "follow-up-approved"
	TriggerMoreQuestions          Trigger = "more-questions"
	TriggerRoundAnswered          Trigger = "round-answered"
	TriggerSpecWritten            Trigger = "spec-written"
	TriggerTaskWritten            Trigger = "task-written"
	TriggerAnswered               Trigger = "answered"
	TriggerSpecRevise             Trigger = "spec-revise"
	TriggerSpecApproved           Trigger = "spec-approved"
	TriggerPlanQuestions          Trigger = "plan-questions"
	TriggerPlanValid              Trigger = "plan-valid"
	TriggerPlanNoReview           Trigger = "plan-no-review"
	TriggerPlanRevise             Trigger = "plan-revise"
	TriggerPlanApproved           Trigger = "plan-approved"
	TriggerParentChangedTask      Trigger = "parent-changed-task"
	TriggerParentChangedHumanTask Trigger = "parent-changed-human-task"
	TriggerParentChangedStory     Trigger = "parent-changed-story"
	TriggerDropped                Trigger = "dropped"
	TriggerStoryVerified          Trigger = "story-verified"
	TriggerChildrenClosed         Trigger = "children-closed"
	TriggerScheduled              Trigger = "scheduled"
	TriggerImplementerQuestion    Trigger = "implementer-question"
	TriggerImplemented            Trigger = "implemented"
	TriggerImplementerBlocked     Trigger = "implementer-blocked"
	TriggerFindings               Trigger = "findings"
	TriggerAttemptCap             Trigger = "attempt-cap"
	TriggerVerifierQuestion       Trigger = "verifier-question"
	TriggerVerified               Trigger = "verified"
	TriggerPersonPushed           Trigger = "person-pushed"
	TriggerNothingToMerge         Trigger = "nothing-to-merge"
	TriggerReviewChanges          Trigger = "review-changes"
	TriggerNewHead                Trigger = "new-head"
	TriggerMainMoved              Trigger = "main-moved"
	TriggerMerged                 Trigger = "merged"
	TriggerPRClosed               Trigger = "pr-closed"
	TriggerUntrustedMerge         Trigger = "untrusted-merge"
	TriggerPRReopened             Trigger = "pr-reopened"
	TriggerHandoffDone            Trigger = "handoff-done"
	TriggerHumanTaskDone          Trigger = "human-task-done"
	TriggerHold                   Trigger = "hold"
	TriggerDiscussionHold         Trigger = "discussion-hold"
	TriggerDiscussionResolved     Trigger = "discussion-resolved"
	TriggerDiscussionNoChange     Trigger = "discussion-no-change"
	TriggerSpecRewritten          Trigger = "spec-rewritten"
	TriggerPlanChanged            Trigger = "plan-changed"
	TriggerTaskRewritten          Trigger = "task-rewritten"
	TriggerHumanTaskRewritten     Trigger = "human-task-rewritten"
	TriggerResume                 Trigger = "resume"
	TriggerResumeAfterDiscussion  Trigger = "resume-after-discussion"
	TriggerClosed                 Trigger = "closed"
	// TriggerConflictMoot is the App's close, as not planned, of an open
	// conflict bug whose main commit the story branch's tip holds other
	// than through the bug's own head, so the bug is moot (SPEC §7.5, A
	// conflict merged by hand), keyed event=t<SHA> by that tip.
	TriggerConflictMoot Trigger = "conflict-moot"
	TriggerReopened     Trigger = "reopened"
	// TriggerSettingsDrafted is the interviewer's draft of a settings
	// request's overrides, clarifying → spec-review, whose marker carries
	// kind=settings (SPEC §4, §7.2).
	TriggerSettingsDrafted Trigger = "settings-drafted"
	// TriggerSettingsRefused closes a settings request at clarifying, as it
	// asks for nothing an override may set.
	TriggerSettingsRefused Trigger = "settings-refused"
	// TriggerSettingsInvalid sends an approved draft back to clarifying, as
	// it no longer applies over main's config.
	TriggerSettingsInvalid Trigger = "settings-invalid"
	// TriggerSettingsApplied closes a settings request on its draft's
	// approval, once the overrides are recorded.
	TriggerSettingsApplied Trigger = "settings-applied"
)

// Row is one row of the §7.2 transition table. Its fields are unexported, so
// the only rows that exist are the table's, reached through Lookup.
type Row struct {
	from, to Stage
	// classes are the classes the row applies to. They follow the "Applies
	// to" column, narrowed where the trigger names a narrower class (a human
	// task, a story with a parent).
	classes Class
	trigger Trigger
}

// From is the row's from stage: a stage, or AnyOpen.
func (r Row) From() Stage { return r.from }

// To is the row's to stage: a stage, PreviousAt or PreviousOrigin.
func (r Row) To() Stage { return r.to }

// Classes are the classes the row applies to.
func (r Row) Classes() Class { return r.classes }

// Trigger is the row's trigger.
func (r Row) Trigger() Trigger { return r.trigger }

// ErrNoTransition means the table has no row for a transition (SPEC §7.2).
var ErrNoTransition = errors.New("no such transition")

// epicOrOwnerStory is "epic, or story with no parent".
const epicOrOwnerStory = ClassEpic | ClassOwnerStory

// settingsOrNew is a settings request, or an issue that may become one: the
// moves out of clarifying are made before the class is known, as the
// draft's move is what gives it kind=settings.
const settingsOrNew = ClassSettings | ClassUntyped | epicOrOwnerStory

// table is every §7.2 row, phases 2 and 3 included, in SPEC order.
var table = []Row{
	{Intake, Clarifying, All, TriggerTrusted},
	{Intake, Planning, ClassStory, TriggerCreated},
	{Intake, Ready, ClassTask, TriggerCreated},
	{Intake, Ready, ClassTask, TriggerFollowUpApproved},
	{Intake, NeedsHuman, ClassHumanTask, TriggerCreated},
	{Intake, Ready, ClassBug, TriggerCreated},
	{Clarifying, Clarifying, All, TriggerMoreQuestions},
	{Clarifying, Clarifying, All, TriggerRoundAnswered},
	{Clarifying, SpecReview, epicOrOwnerStory, TriggerSpecWritten},
	{Clarifying, Ready, NewBugOrOwnerTask, TriggerTaskWritten},
	{Clarifying, Ready, AnyTask, TriggerAnswered},
	{Clarifying, SpecReview, settingsOrNew, TriggerSettingsDrafted},
	{Clarifying, Closed, settingsOrNew, TriggerSettingsRefused},
	{SpecReview, Clarifying, epicOrOwnerStory | ClassSettings, TriggerSpecRevise},
	{SpecReview, Planning, epicOrOwnerStory, TriggerSpecApproved},
	{SpecReview, Clarifying, ClassSettings, TriggerSettingsInvalid},
	{SpecReview, Closed, ClassSettings, TriggerSettingsApplied},
	{Planning, Planning, ClassEpic | AnyStory, TriggerPlanQuestions},
	{Planning, Planning, ClassEpic | AnyStory, TriggerRoundAnswered},
	{Planning, PlanReview, ClassEpic | AnyStory, TriggerPlanValid},
	{Planning, Planned, AnyStory, TriggerPlanNoReview},
	{PlanReview, Planning, ClassEpic | AnyStory, TriggerPlanRevise},
	{PlanReview, Planned, ClassEpic | AnyStory, TriggerPlanApproved},
	{AnyOpen, Ready, AnyTask, TriggerParentChangedTask},
	{AnyOpen, NeedsHuman, ClassHumanTask, TriggerParentChangedHumanTask},
	{AnyOpen, Planning, ClassStory, TriggerParentChangedStory},
	{AnyOpen, Held, All, TriggerDropped},
	{Planned, Closed, AnyStory | ClassEpic, TriggerStoryVerified},
	{Planned, Closed, ClassEpic, TriggerChildrenClosed},
	{Ready, InProgress, AnyTask, TriggerScheduled},
	{InProgress, Clarifying, AnyTask, TriggerImplementerQuestion},
	{InProgress, Verifying, AnyTask, TriggerImplemented},
	{InProgress, NeedsHuman, AnyTask, TriggerImplementerBlocked},
	{InProgress, NeedsHuman, AnyTask, TriggerAttemptCap},
	{Verifying, InProgress, AnyTask, TriggerFindings},
	{Verifying, NeedsHuman, AnyTask, TriggerAttemptCap},
	{Verifying, Clarifying, AnyTask, TriggerVerifierQuestion},
	{Verifying, PROpen, AnyTask, TriggerVerified},
	{Verifying, PROpen, AnyTask, TriggerPersonPushed},
	{Verifying, Closed, AnyTask, TriggerNothingToMerge},
	{PROpen, InProgress, AnyTask, TriggerReviewChanges},
	{PROpen, Verifying, AnyTask, TriggerNewHead},
	{PROpen, PROpen, AnyTask, TriggerMainMoved},
	{PROpen, Closed, AnyTask, TriggerMerged},
	{NeedsHuman, Closed, AnyTask, TriggerMerged},
	{PROpen, NeedsHuman, AnyTask, TriggerPRClosed},
	{PROpen, NeedsHuman, AnyTask, TriggerUntrustedMerge},
	{InProgress, NeedsHuman, AnyTask, TriggerUntrustedMerge},
	{Verifying, NeedsHuman, AnyTask, TriggerUntrustedMerge},
	{NeedsHuman, NeedsHuman, AnyTask, TriggerUntrustedMerge},
	{NeedsHuman, PROpen, AnyTask, TriggerPRReopened},
	{NeedsHuman, Ready, AnyTask, TriggerHandoffDone},
	{NeedsHuman, Closed, ClassHumanTask, TriggerHumanTaskDone},
	{AnyOpen, Held, All, TriggerHold},
	{AnyOpen, Held, All, TriggerDiscussionHold},
	{Held, Clarifying, All, TriggerDiscussionResolved},
	{Clarifying, PreviousOrigin, All, TriggerDiscussionNoChange},
	{Clarifying, SpecReview, epicOrOwnerStory, TriggerSpecRewritten},
	{Clarifying, Planning, ClassEpic | AnyStory, TriggerPlanChanged},
	{Clarifying, Ready, AnyTask | NewBugOrOwnerTask, TriggerTaskRewritten},
	{Clarifying, NeedsHuman, ClassHumanTask, TriggerHumanTaskRewritten},
	{Held, PreviousAt, All, TriggerResume},
	{Held, Clarifying, All, TriggerResumeAfterDiscussion},
	{AnyOpen, Closed, All, TriggerClosed},
	{AnyOpen, Closed, ClassBug, TriggerConflictMoot},
	{Closed, Held, All, TriggerReopened},
}

// Lookup returns the row for moving an issue of class from one stage to
// another on trigger. from and to are actual stages: a row from AnyOpen
// matches any open stage, and a row to PreviousAt or PreviousOrigin matches
// any open stage but held. The caller passes the stage it read from the
// marker; Lookup can't check it. class must be a single class, as ClassOf
// returns. A missing row is an error wrapping ErrNoTransition.
func Lookup(from, to Stage, class Class, trigger Trigger) (Row, error) {
	if class == 0 || class&(class-1) != 0 || class&^All != 0 {
		return Row{}, fmt.Errorf("look up %s → %s on %s: class %s is not a single class", from, to, trigger, class)
	}
	for _, r := range table {
		if r.trigger == trigger && r.classes&class != 0 && r.matchFrom(from) && r.matchTo(to, class) {
			return r, nil
		}
	}
	return Row{}, fmt.Errorf("look up %s → %s for %s on %s: %w", from, to, class, trigger, ErrNoTransition)
}

func (r Row) matchFrom(s Stage) bool {
	if r.from == AnyOpen {
		return s.Open()
	}
	return r.from == s
}

// matchTo also keeps an untyped issue from leaving clarifying through a
// previous stage, since it can't have been past clarifying (SPEC §4).
func (r Row) matchTo(s Stage, class Class) bool {
	if r.to == PreviousAt || r.to == PreviousOrigin {
		if class == ClassUntyped {
			return s == Intake || s == Clarifying
		}
		return s.Open() && s != Held
	}
	return r.to == s
}

// Fits reports whether an issue like it can be at stage s (SPEC §4,
// §7.2). If not, a type change left the issue where it doesn't
// belong, and that is a kind=type state error (SPEC §5.3).
//   - An unknown type, which ClassOf rejects, fits only intake: the
//     pipeline never takes it in.
//   - Intake, clarifying and held fit every other type, untyped included:
//     any issue can be at them, and the interviewer types it at clarifying.
//   - Any other stage, closed included, fits the issue's class when a §7.2
//     row for that class has the stage as its from or to, a settings
//     request's draft's to only for a settings request. The rows from
//     "any open" don't count, as their from would let their classes be
//     at every stage. Their to doesn't count either, and needn't: other rows
//     have each of their classes at that stage.
//
// Anything that isn't a §7.1 stage or closed, such as AnyOpen, fits nothing.
func Fits(s Stage, it Item) bool {
	if !s.Open() && s != Closed {
		return false
	}
	c, err := ClassOf(it)
	if err != nil {
		// ClassOf's only error is an unknown type.
		return s == Intake
	}
	switch s {
	case Intake, Clarifying, Held:
		// Rows for all lead from each of these today, but the rule doesn't
		// rest on that.
		return true
	}
	for _, r := range table {
		if r.from != AnyOpen && (r.classes&c != 0 && r.from == s || r.toClasses()&c != 0 && r.to == s) {
			return true
		}
	}
	return false
}

// toClasses are the classes an issue can have once r moves it: r's own,
// but for a settings request's draft, whose move is what makes the issue
// one, so only a settings request is at its to.
func (r Row) toClasses() Class {
	if r.trigger == TriggerSettingsDrafted {
		return r.classes & ClassSettings
	}
	return r.classes
}

var classNames = []string{"epic", "story", "owner-story", "task", "owner-task", "human-task", "bug", "untyped", "new-bug", "new-owner-task", "settings"}

// String names the classes in c, joined by "|".
func (c Class) String() string {
	var names []string
	for i, n := range classNames {
		if c&(1<<i) != 0 {
			names = append(names, n)
		}
	}
	if c&^All != 0 || len(names) == 0 {
		names = append(names, fmt.Sprintf("%#x", uint(c&^All)))
	}
	return strings.Join(names, "|")
}
