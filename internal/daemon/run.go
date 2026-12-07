package daemon

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/dirsync"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/issuedog/internal/verify"
	"github.com/mertenvg/issuedog/internal/workspace"
	"github.com/mertenvg/logr/v2"
)

// Stage is one kind of stage run, such as the interviewer's (#6) or the
// implementer's. Runs runs it for issues at the stage it's registered at.
type Stage interface {
	// Agent names the stage's settings in config.Stages, such as "interviewer".
	Agent() string
	// Pending reports whether the issue has work for the stage. It's asked
	// before the trust check of in.Inputs, and again after it.
	Pending(in Input) bool
	// Context returns the run's context files by name, prompt.md and
	// system.md among them, which the agent can read but not change. An
	// error is a setup failure: no run starts, and it isn't counted.
	Context(ctx context.Context, in Input) (map[string][]byte, error)
	// Schema is the JSON schema of the stage's structured output.
	Schema() []byte
	// Apply makes the writes for a valid result, each checked first, so it
	// can run again after a crash part way (SPEC §5.2). Its moves are
	// r.Move's, keyed by run=<id>. It may run again after a restart.
	Apply(ctx context.Context, a *Applier, r Result) error
}

// Checker is a Stage that checks a valid result before it's applied, past
// what its schema can say. Runs calls Check on the issue read again, before
// Apply, and only while the run's move isn't written, so a result applied
// part way before a restart isn't checked again. An error is a failed
// attempt (SPEC §8.3), with nothing written, never a failure to apply,
// unless it's a *checkReadError: a read of what the result is checked
// against failed, which says nothing of the result, so it's a failure to
// apply, tried again on the next pass.
type Checker interface {
	Check(ctx context.Context, r Result) error
}

// Committer is a Stage whose runs make commits in their clone, such as the
// implementer's. Its runs start from the task's head (start), and their
// commits reach the bare repo only by the handoff, before the result is
// checked and applied (SPEC §3.2). Once the result applies, the task's
// head, repo.TasksRef+<n>, moves to the run's.
type Committer interface {
	// MakesCommits marks the Stage as a Committer.
	MakesCommits()
}

// AfterChecks is a Stage whose runs only follow SPEC §10.1's checks, such
// as the verifier's: only verifyTask starts one, once the head and its
// target's commit have a pass of them, and step 3 never does (work). Its
// run's clone holds the head the checks judged, which start refuses
// without that pass, and its HOME is fresh and empty (run). It isn't a
// Committer, so nothing fetches a commit it makes: its clone goes with
// whatever it holds.
type AfterChecks interface {
	// RunsAfterChecks marks the Stage as one.
	RunsAfterChecks()
}

// FailClosed is a Stage for which a run that finished with no readable
// output (agent.ErrOutput) is an output of its own, as the verifier's
// counts as request_changes (SPEC §10.2), not a failed run. Any other
// failure of its runs, such as a timeout, is a failed run as for any Stage.
type FailClosed interface {
	// NoOutput is the output standing in for a run's, which cause says
	// can't be read. It's the daemon's own, so its Schema needn't hold it,
	// and it quotes nothing of the run's output: only what a public comment
	// may (publicCause).
	NoOutput(cause error) json.RawMessage
}

// Input is what a Stage gets before a run.
type Input struct {
	RunID string
	// S is the issue as step 1 read it.
	S *github.Snapshot
	// Inputs are what step 1's Run returned, less those whose author is no
	// longer trusted.
	Inputs []github.Comment
	// Attempt is the run's number, from 1, since the stage last moved or
	// got new input, or for a task at in-progress, in its round, which the
	// verify loop's own moves don't end (attemptBound).
	Attempt int
	// Dirt is S's dirty content, and Issue is state.Derive of S, both read
	// before the first Pending.
	Dirt  Dirt
	Issue state.Issue
	// ContextDir is where the run's context files go, set with RunID, so
	// prompt.md can tell the agent where to read them.
	ContextDir string
	// Target is the commit the run's clone holds to merge first, at
	// workspace.TargetRef, set with RunID, or "" for none (SPEC §3.4).
	Target string
	// Dropped is why the task's head wasn't named as the run's start, rule
	// 2's finding on it, set with RunID, or "" when it was, or there's
	// none (SPEC §3.4, §12).
	Dropped string
	// Branch is the branch Target is on, and a dropped head's run starts
	// from, set with RunID: main, or for a task in a story, its story
	// branch (SPEC §3.4, §12).
	Branch string
	// Conflict is the main commit a conflict bug names, set with RunID,
	// which its first attempt and a dropped head's run start from, with
	// its story branch's tip as Target, or "" for any other run (SPEC §3.4,
	// §7.5, A conflict, §12).
	Conflict string
	// Head is the commit a verifier run judges, Against is what it passed
	// the checks against, main's commit, or for a task in a story its
	// story branch's tip, with the story's baseline (VerifyTarget), and
	// Checks is what verify.commands gave on them, each set with RunID, or
	// empty for any other Stage's run (SPEC §10.1, §10.2). Against isn't
	// Target, the commit a run's clone holds to merge first, which a
	// verifier run's never names.
	Head    string
	Against VerifyTarget
	Checks  []verify.CommandResult
}

// Result is a valid run result, for a Stage to apply.
type Result struct {
	RunID string
	// Seen is the newest comment the run was given.
	Seen int64
	// S is the issue, read again after the run and checked by CheckLabels.
	// Apply adds its writes to it.
	S      *github.Snapshot
	Dirt   Dirt
	Output json.RawMessage // valid by the Stage's Schema
	// Head is the commit a Committer's run left, fetched into the bare repo
	// before the result is checked and applied (handoff), or "" when the
	// run made no commits past its start, or the Stage isn't a Committer.
	Head string
	// Attempt is the run's number in its round of attempts, from 1
	// (Lease.Attempt), which the implementer's move to verifying records,
	// or 0 for a lease that names none (SPEC §8.3).
	Attempt int
	// Start is the commit the run's clone started from (Lease.Start): for a
	// verifier run, the head it judged.
	Start string
	// Failures are why each failed run of the task's round failed, by
	// attempt number, kept past its applied runs (accountFailures), for the
	// round's account at verifying, or nil for none.
	Failures map[int]string

	moveKey string            // see moveKey
	fields  map[string]string // the run's model, effort and ran (runFields)
}

// Move is a move keyed by the run, with seen=r.Seen, so the next round's
// input is what came after it (state.RoundBound), and the run's model=,
// effort= and ran= (runFields). If the table lacks it, its state error is
// keyed by moveKey, so the stage runs no more until the issue changes.
func (r Result) Move(to state.Stage, trigger state.Trigger) Move {
	m := Move{To: to, Trigger: trigger, Key: state.Key{Field: "run", ID: r.RunID}, ErrorKey: r.moveKey}
	if len(r.fields) > 0 {
		m.Fields = maps.Clone(r.fields)
	}
	if r.Seen > 0 {
		if m.Fields == nil {
			m.Fields = map[string]string{}
		}
		m.Fields[state.FieldSeen] = strconv.FormatInt(r.Seen, 10)
	}
	return m
}

// Lease is /state/lease.json, the run in progress (SPEC §8.2), or with
// Failed, the record of the last run that ended, failed or not counted:
// the count of failed attempts in a row it leaves, and any of its files a
// crash or a failed removal left (end). A
// non-task run doesn't move its issue when it starts, so Stage is also the
// stage a restart resets it to, which writes nothing: an issue at another
// stage was moved by the owner, which wins.
type Lease struct {
	Issue   int         `json:"issue"`
	Stage   state.Stage `json:"stage"`
	RunID   string      `json:"run_id"`
	Clone   string      `json:"clone"`
	Started time.Time   `json:"started"`
	Polled  time.Time   `json:"polled"` // when the last poll before pickup began
	// Seen is the newest comment the run was given, and Edits the last
	// edit of each of its inputs, as the run read them: zero for none.
	Seen  int64               `json:"seen"`
	Edits map[int64]time.Time `json:"edits,omitempty"`
	// BodyEdit is the time of the body's last edit, as the run read it: zero
	// for never edited.
	BodyEdit time.Time `json:"body_edit,omitzero"`
	// AttemptKey names the attempts the run is one of (attemptKey), and
	// Attempt is its number among them, from 1.
	AttemptKey string `json:"attempt_key"`
	Attempt    int    `json:"attempt"`
	// Model, Effort and FallbackModels are the run's settings, resolved when
	// it started (state.RunSettings), so a restart applies its result with
	// the settings it ran with, whatever the labels say by then.
	Model          string   `json:"model,omitempty"`
	Effort         string   `json:"effort,omitempty"`
	FallbackModels []string `json:"fallback_models,omitempty"`
	// Start is the commit the run's clone starts from, and Target any
	// commit it's to merge, both named when the run started (SPEC §3.4):
	// for triage, the interviewer and the planner, Start is main's, but
	// for the planner's run on a task in a story re-planned at its attempt
	// cap, which starts from its story branch's tip (storyReplan). A
	// conflict bug's first attempt starts from the main commit it names,
	// with its story branch's tip as Target (SPEC §7.5, A conflict).
	Start  string `json:"start,omitempty"`
	Target string `json:"target,omitempty"`
	// StoryTip is the story branch's tip an implementer run on a task in a
	// story named when it started, as its start, its target, or the tip its
	// head was judged against, or the planner's run on one re-planned at
	// its attempt cap named as its start, and "" for any other run (SPEC
	// §3.4, §7.5, §8.2).
	// The apply drops the result when the branch's tip has moved from it to
	// one that fails rule 2 (storyTipMoved).
	StoryTip string `json:"story_tip,omitempty"`
	// ApplyFailures counts the failed applies of the run's result.
	ApplyFailures int `json:"apply_failures,omitempty"`
	// PublicFailure is why the run failed, as failed records it, at most
	// maxLastFailure characters (lastFailure), for the attempt cap's error,
	// or the implementer's hand-off at the cap (SPEC §5.3, §8.2, §8.3), so
	// a restart still names it. It holds only
	// what that public comment may quote of the cause (publicCause), or
	// publicCauseLogged when that's nothing: failed logs the whole cause,
	// and nothing else reads it. Its key is new with that (#320), so a
	// lease from before, whose last_failure may hold a host path or
	// GitHub's text, is read with none.
	PublicFailure string `json:"public_failure,omitempty"`
	// Failures are why each failed run of the round failed, by its attempt
	// number, kept as PublicFailure, the last's, is: end writes them with
	// the count, so a restart keeps them (endedLease), for the round's
	// account (roundAccount).
	Failures map[int]string `json:"failures,omitempty"`
	// Failed marks a run that has ended, failed or not counted (end):
	// Attempt is then the count of failed attempts in a row it leaves, which
	// may be 0, so a restart doesn't reset the count. It's written before
	// the run's files are removed, so a crash or a failed removal may leave
	// them, and with no count the lease, for resume to remove.
	Failed bool `json:"failed,omitempty"`
}

// settings are the run settings l records.
func (l Lease) settings() state.Settings {
	return state.Settings{Model: l.Model, Effort: l.Effort, FallbackModels: l.FallbackModels}
}

// commits are the commits l names for the run's clone.
func (l Lease) commits() workspace.Commits {
	return workspace.Commits{Start: l.Start, Target: l.Target}
}

// kindAttempts is the state error for a stage that failed loop.max_attempts
// times in a row.
const kindAttempts = "attempts"

// maxLastFailure is the most characters of a failed attempt's cause the
// lease keeps, and a state error quotes (Lease.PublicFailure, publicCause).
const maxLastFailure = 1000

// lastFailure is cause's text as a state error quotes it (publicCause): at
// most maxLastFailure characters, its end cut and marked with "…" when
// longer.
func lastFailure(cause error) string {
	text := cause.Error()
	if utf8.RuneCountInString(text) <= maxLastFailure {
		return text
	}
	return string([]rune(text)[:maxLastFailure-1]) + "…"
}

// kindLabels is the state error for an issue whose model and effort labels
// give no run settings (state.ErrLabels).
const kindLabels = "labels"

// Runs is the stage-run harness. Its Work is the loop's stage work (SPEC
// §8.1, step 3), then a task's run, the checks or the verifier at
// verifying, or the pick of the next task (step 4), one run at a time,
// under a lease (SPEC §8.2).
type Runs struct {
	// Daemon gives the applier, trust and config of the moment.
	Daemon *Daemon
	// Stages are the registered Stages, by the stage they run at.
	Stages map[state.Stage]Stage
	// Unlabeled, if set, runs on open issues with no stage label and no
	// transition marker, such as triage (#6), in a pass where no Stage ran.
	// Its lease records the stage intake, which state.Derive gives such an
	// issue, so Stages has no Stage at intake while it's set.
	Unlabeled Stage
	Runner    *agent.Runner // its StateDir holds the lease and the results
	Workspace *workspace.Workspace
	Gate      *agent.Gate
	Env       []string         // the agent's whole environment (agent.Env)
	Now       func() time.Time // nil is time.Now
	NewID     func() string    // nil makes random run IDs; it names the checks' checkouts too
	// Commands runs verify.commands for the checks at verifying
	// (verifyTask). With none, no task gets checks or a verifier run.
	Commands *verify.Commands

	attempts   map[string]int  // failed runs, by countKey
	swept      bool            // what a crash left is removed (sweep)
	ended      string          // the ended run (a Failed lease) whose files are removed
	badSchemas map[string]bool // the agents whose Stage's schema doesn't compile, reported

	// failures holds why each of the failed runs failed
	// (Lease.PublicFailure), by countKey, then by attempt number, for the
	// attempt cap's error, which quotes the last (latestFailure), and the
	// round's account (roundFailures).
	failures map[string]map[int]string
	// kept holds, by issue number, the failures of a task's round that an
	// applied run of it ended in memory (keep), for the round's account at
	// verifying and at a later cap (accountFailures), never for the cap's
	// error. A new round's replace them, and a closed issue's are pruned
	// (pruneClosed).
	kept map[int]keptFailures

	// pickBlocked are the ready tasks the pick passes over as blocked: the
	// issue search's last answer, as of pickSearched, by GitHub's clock,
	// and those the pick found an open blocker of since, and the stories
	// it found one of, whose tasks it passes over too (schedule.go).
	pickBlocked  map[int]bool
	pickSearched time.Time
	// pickLogged is the key of the last log of why no task in a story is
	// picked, by the story's number, so a wait that lasts is logged once
	// (pickStoryOnce). A closed story's is pruned (pruneClosed).
	pickLogged map[int]string

	// passed holds the pass of the checks of each task at verifying, by
	// issue number, keyed by its head and its target's commit, so they
	// don't run again until either changes (verifyTask), and a verifier
	// run reads what they gave (checksPassed).
	passed map[int]checksPassed

	// startWaited is the key of the last log of why a task's run doesn't
	// start, by issue number, as it waits for its story branch's tip
	// (startWaitOnce). A closed task's is pruned (pruneClosed).
	startWaited map[int]string

	// prWarned is the key of the last warning the PR step logged for each
	// task, by issue number, so a wait that lasts is warned of once
	// (prWarnOnce).
	prWarned map[int]string
	// prExists is, for each task whose PR GitHub wouldn't open as an open
	// one someone else opened from its branch to main stands, by issue
	// number, the count of polls that listed a pull request changed
	// (Daemon.prPolls) when it last tried, so it tries again only once a
	// poll lists one changed (openPR).
	prExists map[int]int
}

// keptFailures are why each failed run of a round failed, by attempt
// number, and the round's attempt key (attemptKey).
type keptFailures struct {
	Key      string
	Failures map[int]string
}

// checksPassed is a pass of SPEC §10.1's checks: the head, and the target
// it passed them against, main's commit, or for a task in a story its
// story branch's tip, with the baseline its rule 2 ran with
// (VerifyTarget), and what verify.commands gave.
type checksPassed struct {
	Head    string
	Target  VerifyTarget
	Results []verify.CommandResult
}

// holds reports whether p is a pass of head against target, its target's
// commit.
func (p checksPassed) holds(head, target string) bool {
	return p.Head == head && p.Target.SHA == target
}

// Work is Daemon.Work. Each pass it first forgets what it remembers of
// closed issues (pruneClosed). On its first pass it then removes what a crash
// left (sweep). Then it finishes a lease a run left, after a
// restart or a failed apply (resume). Then, unless a usage limit closed
// the gate, it runs the first issue, by priority then number, whose stage
// has a Stage with work pending, other than a Committer. If none ran, it
// runs Unlabeled, if set, on the newest issue, by number, with no stage
// label and no transition marker that it has work for. If none ran either,
// it runs a Committer, such as the implementer, on the first issue, by
// priority then number, whose stage has one with work pending: task work
// comes after the other stages and triage (SPEC §8.1, step 4). If none ran
// either, it runs SPEC §10.1's checks on the tip of the first open story's
// branch, by priority then number, that has no App issuedog/tip naming the
// branch, one tip a pass (tipCheck); a failure to check or post it is
// returned after the rest, which runs all the same. If none ran either,
// it runs SPEC §10.1's checks on the first task at verifying, by
// priority then number, whose head hasn't passed them, or a verifier run
// on one whose head has, with no pass of the verifier's yet, or the PR step
// on one with a pass that has a write to make (verifyTask). If none ran
// either, it runs the checks on the merge with its target, main or its
// story branch's tip, of the first task at pr-open, by priority then
// number, whose head isn't judged against that target as it is now
// (mainMoved). None of those touches the issue resume applied
// a result to, whose snapshot is from before it. If it ran none either, it
// picks the next ready task,
// moves it to in-progress and starts its run (pickTask), unless a task
// holds the worker, or step 1 didn't finish on every issue this pass. A lease
// whose issue has labels held back
// (ErrLabelsHeld) waits, and no run starts until it's applied. So does a
// saved result on an issue step 1 didn't finish on this pass (resume),
// whose wait resume logs: Work's error is then only a failure to keep the
// lease, as step 1's own, if any, is the pass's already. An issue
// with labels held back is never ready, so it starts no run either, and
// one with a stage label left out (Snapshot.LeftOut) is no Unlabeled work.
//
// Every open issue whose step 1 succeeded is ready, those with no stage
// label among them, so finding Unlabeled work costs no reads: Dirty keeps
// the histories it reads, and only the issue about to run is read again.
//
// Last, whatever it ran, it notes whether a lease holds the worker, for
// step 2's moves that take it on the next pass (workerLeaseNote).
func (r *Runs) Work(ctx context.Context, ready []Ready) (err error) {
	defer func() {
		if lerr := r.workerLeaseNote(ctx); lerr != nil {
			err = errors.Join(err, fmt.Errorf("note the worker's lease: %w", lerr))
		}
	}()
	r.pruneClosed()
	if !r.swept {
		r.swept = r.sweep(ctx)
	}
	skip, err := r.resume(ctx, ready)
	if errors.Is(err, ErrLabelsHeld) {
		// The lease waits to be applied, and no run may start before it is.
		return nil
	}
	var wait *step1Wait
	if errors.As(err, &wait) {
		// So does a lease on an issue step 1 didn't finish on, logged once.
		if wait.err != nil {
			return fmt.Errorf("the lease waiting for step 1: %w", wait.err)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if now := r.now(); !r.Gate.Open(now) {
		logr.Debugf("stage work waits for a usage limit until %s", r.Gate.OpenAt().Format(time.RFC3339))
		return nil
	}
	ready = slices.Clone(ready)
	slices.SortStableFunc(ready, func(a, b Ready) int { return cmp.Compare(priority(a.S), priority(b.S)) })
	ran, err := r.work(ctx, ready, skip, false)
	switch {
	case err != nil:
		return fmt.Errorf("stage work: %w", err)
	case ran:
		return nil
	}
	if r.Unlabeled != nil {
		newest := slices.Clone(ready)
		slices.SortStableFunc(newest, func(a, b Ready) int { return cmp.Compare(b.S.Number, a.S.Number) })
		for _, rd := range newest {
			if stageOf(rd.S) != "" || leftOutStage(rd.S) || rd.S.Number == skip {
				continue
			}
			ran, err := r.runStage(ctx, rd, r.Unlabeled, true)
			switch {
			case err != nil:
				return fmt.Errorf("unlabeled work: %w", err)
			case ran:
				return nil
			}
		}
	}
	slices.SortStableFunc(ready, func(a, b Ready) int {
		return cmp.Or(cmp.Compare(priority(a.S), priority(b.S)), cmp.Compare(a.S.Number, b.S.Number))
	})
	ran, err = r.work(ctx, ready, skip, true)
	switch {
	case err != nil:
		return fmt.Errorf("task work: %w", err)
	case ran:
		return nil
	}
	// No run is in progress here, and none starts until the checks on a
	// story branch's tip are done, so their commands never overlap a
	// claude run (tipCheck).
	// A failure there backs the tip off (tipCheck), and is returned once
	// the rest of step 4 has run, so it holds up no task.
	ran, tipErr := r.tipCheck(ctx, ready, skip)
	switch {
	case tipErr != nil:
		defer func() { err = errors.Join(fmt.Errorf("the checks on a story branch's tip: %w", tipErr), err) }()
	case ran:
		return nil
	}
	// Nor while the checks at verifying run (verifyTask).
	ran, err = r.verifyTask(ctx, ready, skip)
	switch {
	case err != nil:
		return fmt.Errorf("the checks or the verifier at %s: %w", state.Verifying, err)
	case ran:
		return nil
	}
	// Nor while the checks on a task's merge with its target run
	// (mainMoved).
	ran, err = r.mainMoved(ctx, ready, skip)
	switch {
	case err != nil:
		return fmt.Errorf("the checks at %s: %w", state.PROpen, err)
	case ran:
		return nil
	}
	if _, err := r.pickTask(ctx, ready); err != nil {
		return fmt.Errorf("the pick: %w", err)
	}
	return nil
}

// work runs the first of ready, in its order, but issue skip, whose stage
// has a Stage with work pending that is a Committer, if committers, or
// that isn't, if not, and reports whether one ran. It never runs an
// AfterChecks Stage, which only verifyTask starts.
func (r *Runs) work(ctx context.Context, ready []Ready, skip int, committers bool) (bool, error) {
	for _, rd := range ready {
		st, ok := r.Stages[stageOf(rd.S)]
		_, commits := st.(Committer)
		if _, after := st.(AfterChecks); !ok || after || commits != committers || rd.S.Number == skip {
			continue
		}
		ran, err := r.RunStage(ctx, rd, st)
		switch {
		case err != nil:
			return ran, fmt.Errorf("the %s on #%d: %w", st.Agent(), rd.S.Number, err)
		case ran:
			return true, nil
		}
	}
	return false, nil
}

// unlabeled reports whether s, whose state is is, is Unlabeled work: it has
// no stage label, none left out, and no transition marker.
func unlabeled(s *github.Snapshot, is state.Issue) bool {
	return stageOf(s) == "" && !leftOutStage(s) &&
		!slices.ContainsFunc(is.Markers, func(m github.Marker) bool { return m.Kind == "transition" })
}

// leftOutStage reports whether s has a stage label left out of its Labels
// (Snapshot.LeftOut).
func leftOutStage(s *github.Snapshot) bool {
	for l := range s.LeftOut {
		if _, ok := state.ParseLabel(l); ok {
			return true
		}
	}
	return false
}

// leaseStage returns the Stage l's run is of, and whether that's the
// Unlabeled stage, whose leases record intake.
func (r *Runs) leaseStage(l Lease) (st Stage, isUnlabeled, ok bool) {
	if l.Stage == state.Intake && r.Unlabeled != nil {
		return r.Unlabeled, true, true
	}
	st, ok = r.Stages[l.Stage]
	return st, false, ok
}

// CheckRegistered is the startup check of the registered Stages (#130's
// verify): it returns an error if Stages has a Stage at intake while
// Unlabeled is set. An intake lease always resolves to Unlabeled
// (leaseStage), so every result of that Stage would be dropped, silently.
func (r *Runs) CheckRegistered() error {
	if st, ok := r.Stages[state.Intake]; ok && r.Unlabeled != nil {
		return fmt.Errorf("a Stage (%T) is registered at %s while Unlabeled (%T) is set: "+
			"Unlabeled's leases record %s, so every result of the Stage at %s would be dropped",
			st, state.Intake, r.Unlabeled, state.Intake, state.Intake)
	}
	return nil
}

// RunStage runs st on the issue rd if it has work pending, and reports
// whether it ran. A run that fails, but not on a usage limit or in its
// setup, counts as an attempt (failed); after loop.max_attempts in a row
// the issue gets one state error (SPEC §5.3) and no more runs until the
// stage moves or gets new input, or for the implementer on a task, or the
// verifier on one, a hand-off at needs-human (atCap). A task's round also
// counts its failed verifies, as the verify loop's moves record them
// (roundAttempts), so its run is the round's attempt after the latest of
// those and the failed runs since (SPEC §8.3), and the hand-off comes once
// they reach the cap together. If posting that error, or making that hand-off, failed,
// RunStage posts it instead of a run, even when the stage has no work
// pending, as on an issue it no longer runs on; if that
// fails too, it logs the error and moves on, so the next issue gets its
// turn. A Stage whose schema doesn't compile starts no run: it's a setup
// failure, reported once (schema). A
// result asking for a move the table lacks is no attempt: it gets one
// state error (Transition), and no run starts until the issue changes
// (moveKey). A run whose result fails to apply keeps its lease, for the
// next pass to apply it (applyLease), as does one whose issue has labels
// held back, uncounted. A failed run logs the end of
// claude's stderr.
//
// The run's model, effort and fallback models are resolved from the labels
// step 1 checked (state.RunSettings), for the run's agent and attempt, and
// kept in the lease, so a label changed during the run changes only the
// next one. Labels that give no settings (state.ErrLabels) start no run
// and use no attempt: the issue gets one state error for each change to
// them that stands (labelsKey), checked before the issue is read again,
// and posted only if the issue read again would have run (reportLabels).
//
// The run's clone holds main's commit in the bare repo, as the pass's sync
// left it, and its history (SPEC §3.2, §3.4), or for a Committer, the
// task's head, if it has one, or else its base, or for an AfterChecks
// Stage, the head the checks passed (start). That commit is named before the
// issue is read again, from the bare repo alone, and the lease records it
// as the run's start (SPEC §8.2). A failure to name it starts no run, uses
// no attempt and makes no request. For a task in a story, the base is its
// story branch's tip, named only while its issuedog/tip is success
// (storyStart): until then, a Committer starts no run on it, uncounted,
// and that's logged once. It's judged before the issue is read again, so
// the wait costs no request, and again on the issue read again, which
// starts no run either when the task's story is no longer ready, or its
// tip isn't the one named; the lease records the tip it named. An issue
// with two or more branches with its prefix, or a branches state error
// standing on it or on its story, starts no run either, uncounted, and
// that's logged once (branchesWait).
func (r *Runs) RunStage(ctx context.Context, rd Ready, st Stage) (bool, error) {
	return r.runStage(ctx, rd, st, false)
}

// runStage is RunStage, or with isUnlabeled, the same for the Unlabeled
// stage st: it runs only on an issue that's unlabeled as step 1 read it,
// and as it's read again before the run, and its lease records intake.
func (r *Runs) runStage(ctx context.Context, rd Ready, st Stage, isUnlabeled bool) (bool, error) {
	a, n := r.Daemon.Step.Applier, rd.S.Number
	wrap := func(err error) error {
		if err == nil {
			return nil
		}
		return fmt.Errorf("stage run on %s/%s#%d: %w", a.Owner, a.Repo, n, err)
	}
	d, err := a.Dirty(ctx, rd.S, r.Daemon.Step.Trust)
	if err != nil {
		return false, wrap(err)
	}
	is := state.Derive(rd.S, a.AppSlug, d.Has)
	if isUnlabeled && !unlabeled(rd.S, is) {
		return false, nil
	}
	in := Input{S: rd.S, Inputs: rd.Inputs, Dirt: d, Issue: is}
	errKey := attemptKey(is, rd.Inputs)
	// The attempts the round has used: its failed runs, and for a task's,
	// the attempts its verify loop's moves record, whichever is more, as
	// failed runs since the latest of those count on from it (SPEC §8.3).
	used := r.attempts[countKey(n, errKey)]
	if _, commits := st.(Committer); commits && is.Stage == state.InProgress {
		used = max(used, roundAttempts(is, attemptBound(is, rd.Inputs)))
	}
	if used >= r.limit() && !is.Reported(kindAttempts, errKey) {
		// The cap was reached, but posting its state error failed: post it,
		// whether or not the stage has work pending, as a last attempt that
		// failed on an issue its stage no longer runs on leaves it none.
		// A post that keeps failing mustn't hold up the other issues. For a
		// task, findings on the round's last attempt hand it off at
		// verifying (verifyFindings, Verifier.Apply), so they never bring it
		// back here at the cap. Findings below it may reach a
		// loop.max_attempts lowered since: then the hand-off says nothing of
		// why, as no run failed last, so it has no failure kept. It counts the used attempts,
		// which may be more than the limit, and its seen is the newest
		// comment step 1 read, as the last run's would be. At verifying, only
		// the verifier's failed runs are counted here, and verifyTask gets
		// this far only with a pass of the checks kept, so a restart runs
		// them again before this hand-off.
		last := Lease{Issue: n, Stage: is.Stage, AttemptKey: errKey, Attempt: used, PublicFailure: latestFailure(r.failures[countKey(n, errKey)])}
		for _, c := range rd.S.Comments {
			last.Seen = max(last.Seen, c.ID)
		}
		if err := r.atCap(ctx, st, last); err != nil {
			logr.Errorf("%s/%s#%d: no %s run, as it failed loop.max_attempts times, but posting that failed again: %v",
				a.Owner, a.Repo, n, st.Agent(), err)
		}
		return false, nil
	}
	if !st.Pending(in) {
		return false, nil
	}
	if is.Reported(kindAttempts, errKey) {
		logr.Debugf("%s/%s#%d: no %s run: it failed loop.max_attempts times", a.Owner, a.Repo, n, st.Agent())
		return false, nil
	}
	if is.Reported("transition", moveKey(errKey, is.Item)) {
		logr.Debugf("%s/%s#%d: no %s run: the table lacks the move its last run asked for", a.Owner, a.Repo, n, st.Agent())
		return false, nil
	}
	if typeErrStands(rd.S, is) && typeHoldReported(is) {
		// The table has no move from here for the type, so a run's move
		// would fail too: the type error stands for it (blocked). Any type
		// error reported holds the run back, not only the one keyed by the
		// type change that stands, so a change from one unknown type to
		// another at intake gives triage no run (SPEC §5.3): step 1 posts
		// the new key's error (typeCheck).
		logr.Debugf("%s/%s#%d: no %s run: its type doesn't fit its stage, as reported", a.Owner, a.Repo, n, st.Agent())
		return false, nil
	}
	// Two or more branches with its prefix, or a branches state error on
	// it or its story, start none of its runs, uncounted (SPEC §5.3, §7.5).
	if wait, err := r.branchesWait(ctx, st, rd.S); err != nil || wait {
		return false, wrap(err)
	}
	story, ready, err := r.storyStart(ctx, st, rd.S)
	if err != nil || !ready {
		return false, wrap(err)
	}
	attempt := used + 1
	set, badLabels := state.RunSettings(state.Agent(st.Agent()), rd.S.Labels, r.Daemon.Config, attempt)
	switch {
	case errors.Is(badLabels, state.ErrLabels) && is.Reported(kindLabels, labelsKey(rd.S)):
		logr.Debugf("%s/%s#%d: no %s run: its model and effort labels give no settings, as reported: %v", a.Owner, a.Repo, n, st.Agent(), badLabels)
		return false, nil
	case badLabels != nil && !errors.Is(badLabels, state.ErrLabels):
		return false, wrap(badLabels)
	}
	schema, err := r.schema(st)
	if err != nil || schema == nil {
		return false, wrap(err)
	}
	// The start is named from the bare repo alone, before the issue is
	// read again, so a start that can't be named, such as a bare repo with
	// no main, costs no request. Labels that give no settings start no
	// run, so they need none, and their state error doesn't wait on one.
	var commits runStart
	if badLabels == nil {
		if commits, err = r.start(ctx, st, is, n, story); err != nil {
			return false, wrap(fmt.Errorf("name the run's start: %w", err))
		}
	}
	fresh, err := a.Client.Snapshot(ctx, a.Owner, a.Repo, n)
	if err == nil {
		a.hide(fresh) // nothing here runs CheckLabels on it
	}
	switch {
	case gone(err):
		logr.Infof("%s/%s#%d looks gone, deleted or transferred, so it gets no run and is read again: %v", a.Owner, a.Repo, n, err)
		r.Daemon.reread(n, true)
		return false, nil
	case err != nil:
		return false, wrap(err)
	case fresh.Closed || !isUnlabeled && stageOf(fresh) != is.Stage:
		r.Daemon.reread(n, false)
		return false, nil
	}
	// The issue read again may name another parent, or none, so its story
	// is judged again on it: a run starts only on the tip named above.
	again, ready, err := r.storyStart(ctx, st, fresh)
	if err != nil || !ready || again.StoryTip != story.StoryTip {
		r.Daemon.reread(n, false)
		return false, wrap(err)
	}
	if isUnlabeled {
		// A stage label or a transition since step 1 makes it pipeline work.
		fd, err := a.Dirty(ctx, fresh, r.Daemon.Step.Trust)
		if err != nil {
			return false, wrap(err)
		}
		if !unlabeled(fresh, state.Derive(fresh, a.AppSlug, fd.Has)) {
			logr.Debugf("%s/%s#%d: no %s run: it has a stage label or a transition since step 1", a.Owner, a.Repo, n, st.Agent())
			r.Daemon.reread(n, false)
			return false, nil
		}
	}
	if in.Inputs, err = r.trusted(ctx, rd.Inputs); err != nil {
		return false, wrap(err)
	}
	if !st.Pending(in) {
		return false, nil
	}
	if badLabels != nil {
		r.Daemon.reread(n, false)
		return false, wrap(r.reportLabels(ctx, rd.S, fresh, is.Stage, st, badLabels))
	}
	in.RunID, in.Attempt, in.Target, in.Dropped, in.Branch, in.Conflict = r.newID(), attempt, commits.Target, commits.Dropped, commits.Branch, commits.Conflict
	in.ContextDir = r.Workspace.Context(in.RunID)
	if _, after := st.(AfterChecks); after {
		// start refused a head with no pass, so passed holds this one's.
		in.Head, in.Against, in.Checks = commits.Start, commits.Against, r.passed[n].Results
	}
	l := Lease{Issue: n, Stage: is.Stage, RunID: in.RunID, Clone: r.Workspace.Dir(in.RunID),
		Started: r.now(), Polled: r.Daemon.polled, Edits: map[int64]time.Time{}, BodyEdit: rd.S.BodyEdit.At, AttemptKey: errKey, Attempt: in.Attempt,
		Model: set.Model, Effort: set.Effort, FallbackModels: set.FallbackModels, Start: commits.Start, Target: commits.Target, StoryTip: commits.StoryTip}
	l.Failures = roundFailures(l, r.failures) // so a restart after a crash keeps them
	for _, c := range rd.S.Comments {
		l.Seen = max(l.Seen, c.ID)
	}
	for _, c := range in.Inputs {
		l.Edits[c.ID] = c.Edit.At
	}
	defer r.Daemon.reread(n, false)
	if err := r.writeLease(l); err != nil {
		return true, wrap(err)
	}
	logr.Infof("%s/%s#%d: starting %s run %s, attempt %d, with model %s and effort %s", a.Owner, a.Repo, n, st.Agent(), l.RunID, in.Attempt,
		cmp.Or(l.Model, "unset"), cmp.Or(l.Effort, "unset"))
	stderr := agent.NewTail(stderrTail)
	logStderr := func() {
		if stderr.Len() > 0 {
			logr.Warnf("%s/%s#%d: run %s failed; the last %d of %d bytes claude wrote to stderr:\n%s",
				a.Owner, a.Repo, n, l.RunID, stderr.Len(), stderr.Total(), stderr.Text())
		}
	}
	raw, runErr := r.run(ctx, st, in, l.settings(), l.commits(), stderr)
	var setup *agent.SetupError
	switch {
	case ctx.Err() != nil && runErr == nil:
		return true, wrap(ctx.Err()) // the lease and result stay, for the restart to apply
	case ctx.Err() != nil || errors.As(runErr, &setup):
		// Not the agent's failure, so not an attempt: claude didn't start,
		// or the daemon is stopping, so the cleanup ignores ctx.
		return true, wrap(errors.Join(runErr, r.uncounted(context.WithoutCancel(ctx), l)))
	}
	if failed, text := outcome(raw); r.Gate.Observe(r.now(), failed, text) {
		logStderr()
		logr.Warnf("%s/%s#%d: run %s hit a usage limit, so stage work waits until %s; it isn't counted as an attempt",
			a.Owner, a.Repo, n, l.RunID, r.Gate.OpenAt().Format(time.RFC3339))
		return true, wrap(r.uncounted(ctx, l))
	}
	out, runErr := validated(st, raw, schema, runErr)
	if runErr != nil {
		logStderr()
		// The issue may have changed during the run, so failed reads it again.
		return true, wrap(r.failed(ctx, st, l, runErr)) // logged there
	}
	// Step 1's read, rd.S, is from before the run, which was given all of
	// it, so the apply has no later one to look at.
	if err := r.applyLease(ctx, l, st, raw, out, nil); !errors.Is(err, ErrLabelsHeld) {
		return true, wrap(err)
	}
	return true, nil // the lease waits for the next pass to apply it
}

// validated returns the output of st's run, whose claude printed raw and
// ended with runErr, as runStage and resume judge it: the structured output
// of a run that ended well, or the error that makes it a failed run. A
// FailClosed Stage's run that finished with no readable output has no such
// error: its output is the Stage's NoOutput.
func validated(st Stage, raw []byte, schema *agent.Schema, runErr error) (json.RawMessage, error) {
	out := json.RawMessage(nil)
	if runErr == nil {
		// Validate fails whatever outcome calls failed, and invalid output.
		out, runErr = agent.Validate(raw, schema)
	} else if sub := agent.FailedSubtype(raw); sub != nil {
		// Claude exited non-zero, so Validate doesn't run, but its result
		// may still name the subtype, such as error_max_turns, which the
		// attempt cap's error may quote where the exit status says nothing
		// (SPEC §5.3).
		runErr = fmt.Errorf("%w: %w", runErr, sub)
	}
	if fc, ok := st.(FailClosed); ok && errors.Is(runErr, agent.ErrOutput) {
		return fc.NoOutput(runErr), nil
	}
	return out, runErr
}

// stderrTail is how much of claude's stderr a failed run logs: the end.
const stderrTail = 4096

// schema compiles st's schema, before a run, as a run whose result can't
// be validated is no use. One that doesn't compile is a setup failure, so
// it starts no run and isn't counted. It's reported once: the first time,
// schema returns it as an *agent.SetupError, and after that, a nil schema
// and no error, so the stage is skipped, logged only at debug level.
func (r *Runs) schema(st Stage) (*agent.Schema, error) {
	schema, err := agent.CompileSchema(st.Schema())
	switch {
	case err == nil:
		return schema, nil
	case r.badSchemas[st.Agent()]:
		logr.Debugf("no %s run: its schema doesn't compile, as reported: %v", st.Agent(), err)
		return nil, nil
	}
	if r.badSchemas == nil {
		r.badSchemas = map[string]bool{}
	}
	r.badSchemas[st.Agent()] = true
	return nil, &agent.SetupError{Err: fmt.Errorf("no %s run starts until a restart: %w", st.Agent(), err)}
}

// run prepares the workspace, its clone of the commits c, and runs claude
// for st with the settings set, returning its output and sending its
// stderr to stderr. A Committer's run gets the App's git identity in its
// environment too (commitIdentity), and an AfterChecks Stage's run gets a
// fresh, empty HOME beside its clone, made as agent, in place of the
// agent's own, so nothing an earlier run left there reaches it (SPEC
// §3.3): Claude's credential is in its environment, so it needs nothing
// from HOME. cleanup removes that HOME, and the startup sweep one a crash
// left. Both only when r.Env has something in it: an empty one stays
// empty, so Runner.Run refuses it as a setup failure, uncounted, for
// these as for any other stage. A failure to set the run up is an
// *agent.SetupError, as Runner.Run's are.
func (r *Runs) run(ctx context.Context, st Stage, in Input, set state.Settings, c workspace.Commits, stderr io.Writer) ([]byte, error) {
	cfg := r.Daemon.Config.Stages
	turns, okT := pick(cfg.MaxTurns, st.Agent())
	budget, okB := pick(cfg.MaxBudgetUSD, st.Agent())
	timeout, okD := pick(cfg.Timeouts, st.Agent())
	if !okT || !okB || !okD {
		return nil, &agent.SetupError{Err: fmt.Errorf("no settings in config.stages for agent %q", st.Agent())}
	}
	files, err := st.Context(ctx, in)
	if err != nil {
		return nil, &agent.SetupError{Err: fmt.Errorf("context files: %w", err)}
	}
	if err := r.Workspace.Prepare(ctx, in.RunID, c, files); err != nil {
		return nil, &agent.SetupError{Err: fmt.Errorf("workspace: %w", err)}
	}
	runner := *r.Runner
	if runner.Stderr != nil {
		stderr = io.MultiWriter(runner.Stderr, stderr)
	}
	runner.Stderr = stderr
	env := r.Env
	if _, ok := st.(Committer); ok && len(r.Env) > 0 {
		env = append(slices.Clone(r.Env), commitIdentity(r.Daemon.Step.AppSlug)...)
	}
	if _, ok := st.(AfterChecks); ok && len(r.Env) > 0 {
		home := in.RunID + verify.HomeSuffix
		if err := r.Workspace.PrepareHome(ctx, home); err != nil {
			return nil, &agent.SetupError{Err: fmt.Errorf("the run's HOME: %w", err)}
		}
		env = agent.WithHome(r.Env, r.Workspace.Dir(home))
	}
	out, err := runner.Run(ctx, agent.Stage{RunID: in.RunID, Dir: r.Workspace.Dir(in.RunID), ContextDir: r.Workspace.Context(in.RunID),
		Schema: st.Schema(), MaxTurns: int(turns), MaxBudgetUSD: budget, Timeout: timeout, Env: env,
		Model: set.Model, Effort: set.Effort, FallbackModels: set.FallbackModels})
	if err != nil {
		return out, fmt.Errorf("run %s: %w", in.RunID, err)
	}
	return out, nil
}

// commitIdentity is the git identity of a Committer's runs, in their
// environment (SPEC §3.3): the App's bot, <slug>[bot], with its noreply
// address, as author and committer (appIdentity), so every commit a run
// makes names the App, whatever the clone's config says. slug is the one
// GET /app gave at startup.
func commitIdentity(slug string) []string {
	name, email := appIdentity(slug)
	return []string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email}
}

// appIdentity is the App's git identity, as a run's commits and a story's
// merge of main name it (SPEC §3.2, §3.3): the App's bot, <slug>[bot], and
// its noreply address. slug is the one GET /app gave at startup.
func appIdentity(slug string) (name, email string) {
	name = slug + "[bot]"
	return name, name + "@users.noreply.github.com"
}

// outcome reads from a run's output whether it failed, and its text: it
// failed unless it parses with subtype success and no is_error (SPEC
// §3.3). This, never a Validate error, is what the gate is told.
func outcome(raw []byte) (failed bool, text string) {
	var res agent.Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return true, string(raw)
	}
	return res.Subtype != "success" || res.IsError, res.Result
}

// applyLease applies l's result (apply): raw, claude's output, whose
// structured output out is valid. A failure keeps the lease, counted in
// ApplyFailures, so the next pass tries again, and is returned, logged
// only by the loop; after loop.max_attempts of them, the run is a failed
// attempt, and only failed's own error is returned, as failed logs the
// cause. A failure to end the run once the
// result is applied, dropped or blocked (an endError) isn't counted, and
// leaves the lease as end or finish left it, for the next pass. Nor is an
// issue whose labels CheckLabels holds back: the error wraps
// ErrLabelsHeld, and the lease and the result stay as they are, for a
// later pass to apply once the labels are explained, or left out after
// github.HoldBound. A result its Checker rejects (a checkError) is a failed
// attempt, not a failure to apply. read is as for apply.
func (r *Runs) applyLease(ctx context.Context, l Lease, st Stage, raw []byte, out json.RawMessage, read *github.Snapshot) error {
	err := r.apply(ctx, l, st, raw, out, read)
	var ending *endError
	if err == nil || errors.As(err, &ending) {
		return err
	}
	var check *checkError
	if errors.As(err, &check) {
		return r.failed(ctx, st, l, check.err)
	}
	if errors.Is(err, ErrLabelsHeld) {
		logr.Infof("run %s on #%d waits to be applied, which isn't counted as a failure: %v", l.RunID, l.Issue, err)
		// A later pass applies it, and judges the assignees then (SPEC
		// §9.6), as for a failed apply.
		r.Daemon.assignWorked(l.Issue)
		return err
	}
	return r.applyFailed(ctx, l, st, err)
}

// applyFailed counts err, a failure to apply l's result, in ApplyFailures,
// and keeps the lease, so the next pass tries again; after
// loop.max_attempts of them, the run is a failed attempt, and only failed's
// own error is returned, as failed logs the cause.
func (r *Runs) applyFailed(ctx context.Context, l Lease, st Stage, err error) error {
	retried, cerr := r.applyCount(ctx, l, st, err)
	switch {
	case retried != nil:
		return errors.Join(retried, cerr)
	case cerr != nil:
		return fmt.Errorf("end run %s on #%d: %w", l.RunID, l.Issue, cerr)
	}
	return nil
}

// applyCount is applyFailed but for its error: when it keeps the lease,
// for the next pass to try again, it returns err with its count as
// retried, for the caller to log or return once, and only a failure to
// write the lease as its error; after loop.max_attempts, retried is nil,
// and it returns failed's own error.
func (r *Runs) applyCount(ctx context.Context, l Lease, st Stage, err error) (retried, _ error) {
	l.ApplyFailures++
	if l.ApplyFailures < r.limit() {
		// The next pass applies it, as after a crash, and judges the
		// assignees then (SPEC §9.6). The failure is the pass's error, which
		// stops the pass, so no other run takes the lease, and the loop logs
		// it, once, so it isn't logged here too.
		r.Daemon.assignWorked(l.Issue)
		retried = fmt.Errorf("applying run %s on #%d failed, %d of %d times, so it's tried again: %w",
			l.RunID, l.Issue, l.ApplyFailures, r.limit(), err)
		if err := r.writeLease(l); err != nil {
			return retried, fmt.Errorf("keep the lease of run %s on #%d: %w", l.RunID, l.Issue, err)
		}
		return retried, nil
	}
	// The run is now a failed attempt, as a run that fails is, and failed
	// logs its cause, once (SPEC §5.3), so it isn't the pass's error too.
	return nil, r.failed(ctx, st, l, fmt.Errorf("applying its result failed %d times: %w", l.ApplyFailures, err))
}

// step1Wait is resume's error for a saved result that waits, its lease
// kept, for a pass whose step 1 finishes on its issue, so no other run
// starts (Work). The wait is logged already, so err is only a failure to
// write the lease, if any.
type step1Wait struct{ err error }

func (e *step1Wait) Error() string {
	if e.err == nil {
		return "the saved result waits for step 1 to finish on its issue"
	}
	return e.err.Error()
}

func (e *step1Wait) Unwrap() error { return e.err }

// apply reads the issue again, runs CheckLabels on it, and applies out,
// l's valid result, through st, then removes the run's files. The result
// is dropped, writing nothing and with no attempt counted, when the issue
// is gone or closed, or held for its PR as a revision dropped it
// (droppedHeld), or, unless the run's result is written already
// (runApplied):
//   - when a discussion trigger holds the issue (Step.discussion), which
//     writes the hold and its notices first: then nothing of the result
//     is written (SPEC §6.4, §8.2).
//   - when its stage changed during the run: the owner's change wins, and
//     CheckLabels records one by hand. An Unlabeled run's result is also
//     dropped when the issue has a stage label, or a transition, at all.
//   - when one of its inputs was edited or deleted since the run read it,
//     or its body has a later edit by anyone but the App, so the stage
//     runs again on what's there. Edits to other comments, such as an
//     untrusted user's to their own, don't count, and nor does the App's
//     own edit, such as one a result applied part way made before a
//     restart.
//   - when a transition sits above the run's seen (runMovedSince), even
//     one back to the stage it ran at: a move to the same stage, such as
//     a changed child's when its parent's newly approved revision rewrote
//     it (SPEC §6.4), or a hold that ended back there, so the stage runs
//     again on what's there now.
//   - when it has new trusted input since the run's seen (newInput), which
//     the stage runs again with, in its read or in read, if set: step 1's
//     snapshot of the issue in this pass, after the run, which may list
//     an answer step 1 👍'd that the apply's own read doesn't list yet.
//   - when the run named its story branch's tip, l.StoryTip, and the
//     branch's tip has moved to one that fails rule 2 (storyTipMoved): the
//     task waits where it is until a tip passes (SPEC §3.4, §8.2).
//
// Then, for a Committer, the run's commits are handed to the bare repo
// (handoff): a failed fetch is a failure to apply like any other. Then a
// Checker checks the result: its error is a checkError, but for a
// checkReadError, which is a failure to apply like any other. A result
// whose move is written already is only finished, unchecked. A move the
// table lacks ends the run (blocked). Once the result applies, the task's
// head moves to the run's, if it made commits (moveTaskHead). On an
// error, the lease stays. The run marker's fields are l's settings and the
// models raw, claude's output, reports (runFields).
func (r *Runs) apply(ctx context.Context, l Lease, st Stage, raw []byte, out json.RawMessage, read *github.Snapshot) error {
	a := r.Daemon.Step.Applier
	drop := func(why string, args ...any) error {
		logr.Infof("%s/%s#%d: dropping the result of run %s, uncounted: "+why, append([]any{a.Owner, a.Repo, l.Issue, l.RunID}, args...)...)
		return r.uncounted(ctx, l)
	}
	s, err := a.Client.Snapshot(ctx, a.Owner, a.Repo, l.Issue)
	switch {
	case gone(err):
		r.Daemon.reread(l.Issue, true)
		return drop("the issue looks gone, deleted or transferred: %v", err)
	case err != nil:
		return fmt.Errorf("apply run %s: %w", l.RunID, err)
	case s.Closed:
		return drop("the issue is closed")
	}
	defer r.Daemon.reread(l.Issue, false)
	d, err := a.Dirty(ctx, s, r.Daemon.Step.Trust)
	if err == nil {
		err = a.discCheckLabels(ctx, s, r.Daemon.Step.Trust, d)
	}
	if err != nil {
		return fmt.Errorf("apply run %s: %w", l.RunID, err)
	}
	is := state.Derive(s, a.AppSlug, d.Has)
	if _, ok := droppedHeld(is); ok {
		// Held for its PR in place of the close a revision's drop would
		// make (SPEC §6.4): as on a closed issue, nothing more of the
		// result is written, even once its move is.
		return drop("a plan's revision dropped the issue, which is held for its PR")
	}
	moved := runApplied(is, l.RunID)
	if !moved {
		// A discussion trigger holds the issue, and drops the result, with
		// nothing pushed or posted from it (SPEC §6.4, §8.2). Step 1 held
		// the issue for every trigger before the run's poll, l.Polled, as
		// no run starts on a held issue, so any it finds here is one since,
		// or one step 1 couldn't see, such as a deletion made just before
		// the poll, before its updated_at moved (SPEC §16): either holds
		// the issue all the same. A hold the table lacks holds nothing
		// (Step.discussion), so then the result is judged as before.
		found, err := r.Daemon.Step.discussion(ctx, s, d)
		if err != nil {
			return fmt.Errorf("apply run %s: %w", l.RunID, err)
		}
		if is = state.Derive(s, a.AppSlug, d.Has); len(found) > 0 && is.Stage == state.Held {
			return drop("a discussion trigger, %s by %s at %s, holds the issue (the run's poll began at %s)",
				found[len(found)-1].Key, found[len(found)-1].By, found[len(found)-1].At.Format(time.RFC3339), l.Polled.Format(time.RFC3339))
		}
		_, isUnlabeled, _ := r.leaseStage(l)
		switch {
		case isUnlabeled && !unlabeled(s, is):
			return drop("the issue has a stage label or a transition since the run started")
		case is.Stage != l.Stage:
			return drop("the issue moved from %s to %s during the run", l.Stage, is.Stage)
		}
		inputs := 0
		for _, c := range s.Comments {
			at, input := l.Edits[c.ID]
			if input && !c.Edit.At.Equal(at) {
				return drop("input %d was edited since the run read it, so the stage runs again", c.ID)
			}
			if input {
				inputs++
			}
		}
		if inputs < len(l.Edits) {
			return drop("an input was deleted since the run read it, so the stage runs again")
		}
		if e := s.BodyEdit; e.At.After(l.BodyEdit) && !state.IsApp(e.By, a.AppSlug) {
			return drop("%s edited the issue's body since the run read it, so the stage runs again", login(e.By))
		}
		if id := runMovedSince(s, a.AppSlug, d.Has, l.Seen); id != 0 {
			return drop("comment %d moved the issue since the run started, so the stage runs again", id)
		}
		id, err := r.newInput(ctx, s, d, is.Stage, decisionCount(s, is, a.AppSlug, d.Has), l.Seen, read)
		if err != nil {
			return fmt.Errorf("apply run %s: %w", l.RunID, err)
		}
		if id != 0 {
			return drop("comment %d is new trusted input since the run started, so the stage runs again with it", id)
		}
		why, err := r.storyTipMoved(ctx, l, s)
		if err != nil {
			return fmt.Errorf("apply run %s: %w", l.RunID, err)
		}
		if why != "" {
			return drop("%s", why)
		}
	}
	head, err := r.handoff(ctx, l, st, moved)
	if err != nil {
		return fmt.Errorf("apply run %s: %w", l.RunID, err)
	}
	key := moveKey(l.AttemptKey, is.Item)
	res := Result{RunID: l.RunID, Seen: l.Seen, S: s, Dirt: d, Output: out, Head: head, Attempt: l.Attempt, Start: l.Start,
		Failures: r.accountFailures(Lease{Issue: l.Issue, AttemptKey: taskAttemptKey(is)}), moveKey: key, fields: runFields(l, raw)}
	if c, ok := st.(Checker); ok && !moved {
		var read *checkReadError
		switch err := c.Check(ctx, res); {
		case errors.As(err, &read):
			return fmt.Errorf("apply run %s: the %s stage's check: %w", l.RunID, st.Agent(), err)
		case err != nil:
			return &checkError{fmt.Errorf("its result failed the %s stage's check: %w", st.Agent(), err)}
		}
	}
	if err := st.Apply(ctx, a, res); err != nil {
		if StateError(err) {
			return r.blocked(ctx, s, d, st, l, key, err)
		}
		return fmt.Errorf("apply run %s: %w", l.RunID, err)
	}
	if err := r.moveTaskHead(ctx, l, head); err != nil {
		return fmt.Errorf("apply run %s: %w", l.RunID, err)
	}
	logr.Infof("%s/%s#%d: applied run %s", a.Owner, a.Repo, l.Issue, l.RunID)
	r.Daemon.assignApplied(s, d, moved) // a revision or a round waits on the owner again (SPEC §9.6)
	// The round's count of failed runs ends here. For a task's move to
	// verifying, the move's attempt= holds the round's count now (SPEC §8.3),
	// and its failures are kept for the round's account.
	if l.Stage == state.InProgress {
		r.keep(l)
	}
	delete(r.attempts, countKey(l.Issue, l.AttemptKey))
	delete(r.failures, countKey(l.Issue, l.AttemptKey))
	return r.finish(ctx, l)
}

// storyTipMoved returns why l's result is dropped for its story branch's
// tip, or "" when it isn't (SPEC §3.4, §8.2). Only a run that named a story
// tip, l.StoryTip, is judged, against the branch of s's story, s's parent,
// found by its prefix in the bare clone as the last sync left it
// (storyBranch). A tip still at the named one keeps the result. A tip that
// moved, as a sync after a restart or a failed apply shows, keeps it too
// when it passes rule 2 against its own baseline, the merge base of it and
// main's commit (verify.BaseOf), and drops it when it fails: then it's no
// tip the daemon would name (storyStart). So does a tip with no merge base
// with main, or more than one, as it has no baseline, a branch gone, and
// two branches with the story's prefix, as no tip is the story's. A task
// with no parent left keeps the result. It reads only the bare repo, so it
// costs no request.
func (r *Runs) storyTipMoved(ctx context.Context, l Lease, s *github.Snapshot) (string, error) {
	if l.StoryTip == "" || s.Parent == 0 {
		return "", nil
	}
	d := r.Daemon
	story := d.snaps[s.Parent]
	if story == nil {
		story = &github.Snapshot{Number: s.Parent}
	}
	branch, tip, err := d.storyBranch(ctx, story)
	switch {
	case errors.Is(err, errTwoBranches):
		return fmt.Sprintf("the story branch's tip moved from %s, and it can't tell which is the branch: %v", l.StoryTip, err), nil
	case err != nil:
		return "", fmt.Errorf("read the story branch's tip: %w", err)
	case tip == l.StoryTip:
		return "", nil
	case tip == "":
		return fmt.Sprintf("the story branch %s the run named %s on is gone", branch, l.StoryTip), nil
	}
	main, err := d.Clone.Resolve(ctx, "main")
	if err != nil {
		return "", fmt.Errorf("read main: %w", err)
	}
	f := verify.Facts{Repo: d.Clone, Head: tip, Target: main, Config: d.Config.Verify}
	base, err := verify.BaseOf(ctx, f)
	if errors.Is(err, verify.ErrMergeBases) {
		return fmt.Sprintf("the story branch's tip moved to %s, which fails rule 2, as it has no baseline: %v", tip, err), nil
	}
	if err != nil {
		return "", fmt.Errorf("read the story's baseline at %s: %w", tip, err)
	}
	f.Baseline, f.Base = base, base
	finding, err := verify.Rule2(ctx, f)
	if err != nil {
		return "", fmt.Errorf("check the story branch's tip %s: %w", tip, err)
	}
	if finding != nil {
		return fmt.Sprintf("the story branch's tip moved to %s, which fails rule 2:\n%s", tip, finding.Detail), nil
	}
	logr.Infof("#%d: its story branch %s's tip moved from %s to %s during run %s, which passes rule 2, so the result is kept",
		l.Issue, branch, l.StoryTip, tip, l.RunID)
	return "", nil
}

// runApplied reports whether is shows the result of run runID written: its
// move, or for a verifier's pass, which moves nothing, its verdict's marker
// (SPEC §8.2). A crash after that write leaves a run that's only to finish,
// neither dropped nor counted as failed.
func runApplied(is state.Issue, runID string) bool {
	return is.Moved(state.Key{Field: "run", ID: runID}) || verdictRun(is, runID)
}

// checkError is a Checker's rejection of a run's result, which applyLease
// counts as a failed attempt (SPEC §8.3), not a failure to apply.
type checkError struct{ err error }

func (e *checkError) Error() string { return e.err.Error() }
func (e *checkError) Unwrap() error { return e.err }

// checkReadError is a Checker's failure to read what it checks a result
// against, such as the timeline or trust, which applyLease counts as a
// failure to apply, kept for the next pass, not as a failed attempt: the
// result may be fine.
type checkReadError struct{ err error }

func (e *checkReadError) Error() string { return e.err.Error() }
func (e *checkReadError) Unwrap() error { return e.err }

// runMovedSince returns the ID of the first comment on s above seen, the
// newest comment a run was given, that carries a transition marker of the
// App's that counts, in clean content (SPEC §5.1), or 0 if none does
// (SPEC §8.2). The run's own move isn't one apply asks about: a result
// whose move is written is only finished.
func runMovedSince(s *github.Snapshot, appSlug string, dirty func(int64) bool, seen int64) int64 {
	for _, c := range s.Comments {
		if c.ID <= seen || dirty(c.ID) {
			continue
		}
		for _, m := range github.TrustedMarkers(c.Author, c.Body, appSlug) {
			if m.Kind == "transition" {
				return c.ID
			}
		}
	}
	return 0
}

// newInput returns the ID of the first comment on s that's new trusted
// input since seen, the newest comment a run was given, or 0 if there's
// none (SPEC §8.2): one above seen, by a trusted user, that
// isn't a command and isn't dirty. The App's comments, and other bots',
// aren't, as no bot is trusted. A result applied without it would lose
// it, such as an answer step 1 👍'd before a delayed apply. d is s's dirty
// content. Failing one on s, it looks at the comments of read, if set,
// that s doesn't list: step 1's snapshot of the issue, read after the run
// but before s, so s's read lags behind it (SPEC §8.2). Step 1 may have
// 👍'd such a comment as an answer, and with the result applied, that 👍
// would come before the move, under a seen below it, and a dirty record
// of the move couldn't tell it from one the run read (reviewDirtyRead).
// Whether such a comment is dirty isn't known, so it counts as input: at
// worst, the stage runs again.
// An overrule of one of the listed decisions (overruleOf) is input only
// at stage clarifying, planning, spec-review or plan-review, where it
// answers or asks for a revision as any trusted comment does: elsewhere
// it's recorded (DecisionsVisit), and the next run's context lists it.
func (r *Runs) newInput(ctx context.Context, s *github.Snapshot, d Dirt, stage state.Stage, listed int, seen int64, read *github.Snapshot) (int64, error) {
	ok := map[string]bool{}
	comments := slices.Clone(s.Comments)
	if read != nil {
		for _, c := range read.Comments {
			if !slices.ContainsFunc(s.Comments, func(x github.Comment) bool { return x.ID == c.ID }) {
				comments = append(comments, c)
			}
		}
	}
	for _, c := range comments {
		if _, cmd := state.ParseCommand(c.Body); c.ID <= seen || cmd || c.Author.Type == "Bot" || d.Has(c.ID) {
			continue
		}
		if _, over := overruleOf(c, listed); over && !overruleInput(stage) {
			continue
		}
		t, checked := ok[c.Author.Login]
		if !checked {
			var err error
			if t, err = r.Daemon.Step.Trust.Trusted(ctx, c.Author.Login); err != nil {
				return 0, fmt.Errorf("new input: trust %s: %w", c.Author.Login, err)
			}
			ok[c.Author.Login] = t
		}
		if t {
			return c.ID, nil
		}
	}
	return 0, nil
}

// resume finishes the lease a run left, if there is one, and returns the
// issue it applied a result to, which gets no stage work this pass. A
// valid saved result is applied (applyLease), a Committer's after its
// bundle is fetched from the clone, if it wasn't yet (handoff), with step
// 1's snapshot of the issue, as apply's read: the one in ready, Work's, or
// else the one step 1 ran on in this pass though the issue was touched
// after (Daemon.stepRead). On an issue step 1 didn't finish on, it waits
// (step1Gaps, below). A saved result that hit a usage limit closes the
// gate, and isn't counted, as in RunStage.
// Otherwise the run counts as a failed attempt, its clone is deleted, and
// the issue, at its pre-run stage (see Lease), runs again when its stage
// has work pending. So does a FailClosed Stage's run that exited non-zero
// with an output its Stage stood in for (validated) and whose first apply
// failed: no result was saved, so nothing is left to apply, which is the
// safe side (SPEC §8.3). For a held or closed issue, the clone is deleted; a
// valid saved result is dropped; without one, the run counts as a failed
// attempt unless it hit a usage limit or was applied; and the lease stays,
// marked ended, while it holds a count. A Failed lease only gives its
// count (endedLease). A saved result whose issue has labels held back
// waits, its lease kept (applyLease). So does a valid saved result on an
// issue step 1 didn't finish on this pass (Daemon.step1Gaps), neither
// applied nor dropped, but counted as a failure to apply (applyCount), so
// after loop.max_attempts such passes and failed applies in all, the run
// is a failed attempt. A saved result a FailClosed Stage has an output for
// is a valid one here (validated). A wait on an issue whose read found it
// gone isn't counted, as the next read drops it or runs step 1 on it. And
// one on an issue whose last snapshot shows it held is dropped, uncounted, as apply
// would drop it whatever step 1 left unhandled (step1Held).
func (r *Runs) resume(ctx context.Context, ready []Ready) (int, error) {
	l, ok, err := r.readLease(ctx)
	if err != nil || !ok {
		return 0, err
	}
	if l.Failed {
		return 0, r.endedLease(ctx, l)
	}
	st, _, ok := r.leaseStage(l)
	if !ok {
		logr.Warnf("dropping the lease of run %s on #%d: no Stage is registered for %s", l.RunID, l.Issue, l.Stage)
		return 0, r.finish(ctx, l)
	}
	raw, err := os.ReadFile(r.resultPath(l.RunID))
	var out json.RawMessage
	if err == nil {
		var schema *agent.Schema
		if schema, err = agent.CompileSchema(st.Schema()); err != nil {
			return 0, fmt.Errorf("resume run %s: %w", l.RunID, err)
		}
		if out, err = validated(st, raw, schema, nil); err != nil {
			logr.Infof("the saved result of run %s on #%d isn't valid: %v", l.RunID, l.Issue, err)
		}
		// A failed result a FailClosed Stage has an output for is told to
		// the gate too, as runStage tells it every result.
		if failed, text := outcome(raw); (out == nil || failed) && r.Gate.Observe(r.now(), failed, text) {
			logr.Warnf("the saved result of run %s on #%d hit a usage limit, so stage work waits until %s; it isn't counted as an attempt",
				l.RunID, l.Issue, r.Gate.OpenAt().Format(time.RFC3339))
			return 0, r.uncounted(ctx, l)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("resume run %s: %w", l.RunID, err)
	}
	if out == nil {
		// A crash in finish, after the result went, left a run that was
		// applied: that's no failure.
		a := r.Daemon.Step.Applier
		s, err := a.Client.Snapshot(ctx, a.Owner, a.Repo, l.Issue)
		switch {
		case gone(err):
			r.Daemon.reread(l.Issue, true)
			logr.Infof("dropping the lease of run %s: #%d looks gone, deleted or transferred: %v", l.RunID, l.Issue, err)
			return 0, r.finish(ctx, l)
		case err != nil:
			return 0, fmt.Errorf("resume run %s: %w", l.RunID, err)
		}
		d, err := a.Dirty(ctx, s, r.Daemon.Step.Trust)
		if err != nil {
			return 0, fmt.Errorf("resume run %s: %w", l.RunID, err)
		}
		if runApplied(state.Derive(s, a.AppSlug, d.Has), l.RunID) {
			logr.Infof("run %s on #%d was applied before the restart, so only its files are left to remove", l.RunID, l.Issue)
			return 0, r.finish(ctx, l)
		}
		logr.Infof("run %s on #%d left no valid result, so it's a failed attempt, its clone is deleted, and #%d stays at %s to run again",
			l.RunID, l.Issue, l.Issue, l.Stage)
		return 0, r.failed(ctx, st, l, &daemonCause{errors.New("no valid result was saved")})
	}
	if gap, ok := r.Daemon.step1Gaps[l.Issue]; ok {
		if r.step1Held(l.Issue) {
			logr.Infof("%s/%s#%d: dropping the result of run %s, uncounted: the issue is held, and step 1 didn't finish on it this pass, as %s",
				r.Daemon.Step.Owner, r.Daemon.Step.Repo, l.Issue, l.RunID, gap.why)
			return 0, r.uncounted(ctx, l)
		}
		// Step 1 may have left a command unhandled, such as a /hold whose
		// first write failed, which would drop the result (SPEC §8.2). So
		// the result waits for a pass whose step 1 finishes on the issue,
		// and counts as a failure to apply, so one whose step 1 keeps
		// failing doesn't hold up stage work for ever.
		cause := fmt.Errorf("step 1 didn't finish on #%d this pass, as %s, and may have left a command unhandled", l.Issue, gap.why)
		if gap.uncounted {
			logr.Infof("run %s on #%d waits to be applied, which isn't counted as a failure: %v", l.RunID, l.Issue, cause)
			r.Daemon.assignWorked(l.Issue)
			return 0, &step1Wait{}
		}
		retried, err := r.applyCount(ctx, l, st, cause)
		switch {
		case retried != nil:
			// Logged here, once: the pass's error is step 1's own.
			logr.Warnf("%v", retried)
			return 0, &step1Wait{err}
		case err != nil:
			return 0, fmt.Errorf("resume run %s: %w", l.RunID, err)
		}
		return 0, nil
	}
	logr.Infof("applying the saved result of run %s on #%d", l.RunID, l.Issue)
	read := r.Daemon.stepRead[l.Issue]
	if i := slices.IndexFunc(ready, func(rd Ready) bool { return rd.S.Number == l.Issue }); i >= 0 {
		read = ready[i].S
	}
	if err := r.applyLease(ctx, l, st, raw, out, read); err != nil {
		return l.Issue, fmt.Errorf("resume run %s: %w", l.RunID, err)
	}
	return l.Issue, nil
}

// step1Held reports whether the last snapshot of issue n, this pass's
// read or an earlier one, shows it held, for resume: apply would then drop
// its saved result, uncounted, whatever command step 1 left unhandled, as
// every way out of the hold writes a move above the run's seen (SPEC
// §8.2). A read that failed, or found it gone, leaves no snapshot, so it
// isn't.
func (r *Runs) step1Held(n int) bool {
	s := r.Daemon.snaps[n]
	return s != nil && slices.ContainsFunc(s.Labels, discHeldLabel)
}

// endedLease takes the count of l, the Failed lease of a run that ended
// (end), and removes what a crash or a failed removal in end left: the
// run's files, unless this process removed them, and the lease, if it
// holds no count. A lease with a count stays, for a restart.
func (r *Runs) endedLease(ctx context.Context, l Lease) error {
	r.count(l)
	if l.RunID != r.ended {
		if err := r.cleanup(ctx, l); err != nil {
			return fmt.Errorf("resume ended run %s: %w", l.RunID, err)
		}
		r.ended = l.RunID
	}
	if l.Attempt > 0 {
		return nil
	}
	if err := r.remove(r.leasePath()); err != nil {
		return fmt.Errorf("resume ended run %s: %w", l.RunID, err)
	}
	return nil
}

// failed records l's run as a failed attempt: it ends the run (end),
// keeping the lease, as Failed, for the count, with what a public comment
// may quote of cause as its PublicFailure (publicCause), or, if nothing,
// publicCauseLogged. It logs cause in full. The last attempt allowed posts
// one state error (reportCap), naming that cause, after which RunStage
// runs no more, or for the implementer or the verifier on a task, hands
// the task off to the owner, naming it too (atCap). If that fails,
// RunStage does it instead of starting a run, whether or not the stage has
// work pending then.
//
// A verifier's failed run is counted here on its own attempts at
// verifying, by l.AttemptKey, so it writes nothing below the cap, and
// never reaches the task's round: that's read from the verify loop's
// moves (roundAttempts), and the next one's attempt= is the move into
// verifying's (verifyAttempt), however many of these fail (SPEC §8.3).
func (r *Runs) failed(ctx context.Context, st Stage, l Lease, cause error) error {
	l.PublicFailure = cmp.Or(publicCause(cause), publicCauseLogged)
	n := r.count(l)
	logr.Warnf("%s run %s on #%d failed, attempt %d of %d: %v", st.Agent(), l.RunID, l.Issue, n, r.limit(), cause)
	if err := r.end(ctx, l, n); err != nil {
		return fmt.Errorf("record the failed attempt: %w", err)
	}
	if n < r.limit() {
		return nil
	}
	return r.atCap(ctx, st, l)
}

// atCap is what the attempt cap does once l's run is the last of
// loop.max_attempts failed in a row, or for a task, the last attempt of its
// round (SPEC §8.3). For a Committer's run at in-progress, the
// implementer's on a task, an AfterChecks Stage's at verifying, the
// verifier's, or the planner's at planning, on a task re-planned at its
// cap, it's a hand-off at needs-human (capHandoff), which releases
// the worker. For every other stage, and the planner's on an epic or a
// story, it's the kind=attempts state error (reportCap), and the stage
// runs no more until the round changes.
func (r *Runs) atCap(ctx context.Context, st Stage, l Lease) error {
	_, commits := st.(Committer)
	_, after := st.(AfterChecks)
	plans := st.Agent() == plannerAgent
	if commits && l.Stage == state.InProgress || after && l.Stage == state.Verifying || plans && l.Stage == state.Planning {
		return r.capHandoff(ctx, st, l)
	}
	return r.reportCap(ctx, nil, st, l)
}

// capHandoff is the implementer's attempt cap on a task (SPEC §8.3, §9.3):
// l's run was the last of the round's loop.max_attempts attempts, failed
// runs and failed verifies, or the findings of an earlier attempt reached
// a loop.max_attempts lowered since they moved the task back, so the task
// moves in-progress → needs-human on attempt-cap, keyed
// event=a<l.AttemptKey> (capHandoffKey), with seen=l.Seen, the newest
// comment on step 1's snapshot the last run started from, or for a
// hand-off made in place of a run, this pass's, as the findings move has
// it (verifyFindings), so a comment posted during that run is above the
// hand-off's round bound (SPEC §5). Its comment is a hand-off in the
// implementer's form whose opening says the round's attempts failed,
// l.Attempt of them, or loop.max_attempts if more, as a limit lowered
// since may be below l.Attempt, and for a run that failed last, quotes
// why, as the cap's state error would (renderCapHandoff).
// That releases the worker (SPEC §8.1), and /done or a trusted 👍 on the
// hand-off sends the task back to ready, a new round (handback.go).
//
// On a task not re-planned before (replannedBefore), the move is to
// planning on replan instead, keyed the same, with replan=1 and seen=:
// the task is re-planned once before any hand-off (SPEC §8.3). Its
// comment is renderReplanNotice's, with the round's account since
// taskRoundBound (roundAccount), which quotes why each failed run failed
// (accountFailures). It hands nothing off, so it has no cc line.
// On a task re-planned before, it hands off, and the comment gives,
// after its opening, round one's account, the re-plan's reason, each
// earlier capped round's account since and this round's (replanHistory).
//
// With l.Stage verifying, it's the verifier's cap: l's run was the last of
// loop.max_attempts failed in a row on the head, so the task moves
// verifying → needs-human the same way, keyed and with seen= the same, but
// its text and fields are the verifier's (renderVerifierCapHandoff): they
// count the verifier's runs on the head, not the task's round, which none
// of them is an attempt of. On a task re-planned before, it gives each
// round's account and the re-plan's after why the last run failed
// (replanHistory), this round's last, when the round has an attempt to
// account for: a person's head has none.
//
// With l.Stage planning, it's the planner's cap on a task re-planned at
// its cap: its runs re-planning it failed, so the task moves planning →
// needs-human the same way, with the planner's text and fields and round
// one's account (renderReplanCapHandoff, replanAccount).
//
// It reads the issue again, and runs CheckLabels on it before its move,
// as a run's apply does. Like reportCap, it moves nothing on an issue
// that's closed, gone, or has moved on, by a marker or a stage label not
// yet recorded. A task retyped since, which the table no longer moves to
// needs-human, gets reportCap's state error instead, and so does a task
// at planning whose move there isn't a re-plan's (replanTask), as one a
// person moved there by hand: it was never re-planned by that move, so
// the hand-off would name a re-plan and round one's account it doesn't
// have. An error is the caller's: RunStage makes the hand-off on its next
// pass instead of a run, as it posts reportCap's state error then.
func (r *Runs) capHandoff(ctx context.Context, st Stage, l Lease) error {
	a := r.Daemon.Step.Applier
	wrap := func(err error) error { return fmt.Errorf("hand off the attempt cap on #%d: %w", l.Issue, err) }
	s, err := a.Client.Snapshot(ctx, a.Owner, a.Repo, l.Issue)
	switch {
	case gone(err):
		logr.Infof("#%d looks gone, so it gets no attempt cap hand-off: %v", l.Issue, err)
		return nil
	case err != nil:
		return wrap(err)
	}
	defer r.Daemon.reread(l.Issue, false)
	d, err := a.Dirty(ctx, s, r.Daemon.Step.Trust)
	if err == nil {
		err = a.discCheckLabels(ctx, s, r.Daemon.Step.Trust, d)
	}
	if err != nil {
		return wrap(err)
	}
	is := state.Derive(s, a.AppSlug, d.Has)
	if s.Closed || is.Stage != l.Stage || otherStage(s, l.Stage) {
		return nil
	}
	if class, err := state.ClassOf(is.Item); err != nil || class&state.AnyTask == 0 || l.Stage == state.Planning && !replanTask(is) {
		if err := r.reportCap(ctx, s, st, l); err != nil {
			return wrap(err)
		}
		return nil
	}
	attempts := max(r.limit(), l.Attempt)
	if l.Stage == state.InProgress && !replannedBefore(is) {
		account := roundAccount(s, is, taskRoundBound(is), r.accountFailures(l), "")
		m := Move{To: state.Planning, Trigger: state.TriggerReplan, Key: capHandoffKey(l.AttemptKey), Fields: replanFields(l.Seen),
			Text: renderReplanNotice(attempts, account)}
		if err := a.Transition(ctx, s, d.Has, m); err != nil {
			return wrap(err)
		}
		logr.Warnf("%s/%s#%d: the task's %d attempts in its round failed, %s runs and verifies, so it's re-planned once at %s",
			a.Owner, a.Repo, l.Issue, attempts, st.Agent(), state.Planning)
		return nil
	}
	var text, failed string
	switch notify := r.Daemon.Config.Notify; l.Stage {
	case state.Verifying:
		history := ""
		if replannedBefore(is) {
			// The round's failures are the implementer's runs', kept past
			// the apply of its move here, not the verifier's.
			failures := r.accountFailures(Lease{Issue: l.Issue, AttemptKey: taskAttemptKey(is)})
			if account := roundAccount(s, is, taskRoundBound(is), failures, ""); account != "" {
				history = replanHistory(s, is, account)
			}
		}
		text = renderVerifierCapHandoff(attempts, l.PublicFailure, history, l.Issue, notify)
		failed = fmt.Sprintf("the %s's %d runs on the task's head failed", st.Agent(), attempts)
	case state.Planning:
		round1, _ := replanAccount(s, is)
		text = renderReplanCapHandoff(attempts, l.PublicFailure, round1, l.Issue, notify)
		failed = fmt.Sprintf("the %s's %d runs re-planning the task failed", st.Agent(), attempts)
	default:
		history := replanHistory(s, is, roundAccount(s, is, taskRoundBound(is), r.accountFailures(l), ""))
		text = renderCapHandoff(attempts, l.PublicFailure, history, l.Issue, notify)
		failed = fmt.Sprintf("the task's %d attempts in its round failed, %s runs and verifies", attempts, st.Agent())
	}
	m := Move{To: state.NeedsHuman, Trigger: state.TriggerAttemptCap, Key: capHandoffKey(l.AttemptKey), Text: text}
	if l.Seen > 0 {
		m.Fields = map[string]string{state.FieldSeen: strconv.FormatInt(l.Seen, 10)}
	}
	if err := a.Transition(ctx, s, d.Has, m); err != nil {
		return wrap(err)
	}
	logr.Warnf("%s/%s#%d: %s, so it's handed off to the owner at %s", a.Owner, a.Repo, l.Issue, failed, state.NeedsHuman)
	return nil
}

// count adds l's attempt to the count of its attempts, which it returns,
// and keeps l's failures: an ended lease's (Lease.Failures), and its
// PublicFailure, if it has one, at its attempt (roundFailures).
func (r *Runs) count(l Lease) int {
	if r.attempts == nil {
		r.attempts, r.failures = map[string]int{}, map[string]map[int]string{}
	}
	key := countKey(l.Issue, l.AttemptKey)
	if fs := roundFailures(l, r.failures); len(fs) > 0 {
		r.failures[key] = fs
	}
	r.attempts[key] = max(r.attempts[key], l.Attempt)
	return r.attempts[key]
}

// roundFailures is why each failed run of l's round failed, by attempt
// number: those mem, Runs.failures, holds for it, then those l holds, its
// Failures and its PublicFailure at its Attempt, or nil for none: the
// failures since the round's latest applied run. It's a copy.
func roundFailures(l Lease, mem map[string]map[int]string) map[int]string {
	var fs map[int]string
	add := func(k int, f string) {
		if k < 1 || f == "" {
			return
		}
		if fs == nil {
			fs = map[int]string{}
		}
		fs[k] = f
	}
	for k, f := range mem[countKey(l.Issue, l.AttemptKey)] {
		add(k, f)
	}
	for k, f := range l.Failures {
		add(k, f)
	}
	add(l.Attempt, l.PublicFailure)
	return fs
}

// accountFailures is why each failed run of l's round failed, by attempt
// number, for its account (roundAccount): those kept past an applied run
// of it (keep), then roundFailures', or nil for none. It's a copy. The
// cap's error reads roundFailures' alone, the failures since the round's
// latest applied run, so a cap reached through findings quotes no run's.
func (r *Runs) accountFailures(l Lease) map[int]string {
	fs := roundFailures(l, r.failures)
	k, ok := r.kept[l.Issue]
	if !ok || k.Key != l.AttemptKey {
		return fs
	}
	all := maps.Clone(k.Failures)
	maps.Copy(all, fs)
	return all
}

// keep keeps the failures of l's round, a task's at in-progress, as its
// account reads them (accountFailures), past the apply of l's result,
// which ends the round's count in memory. They replace any kept for
// another round of l's issue. They live in memory alone, so after a
// restart the account says the daemon's log has why.
func (r *Runs) keep(l Lease) {
	fs := r.accountFailures(l)
	if len(fs) == 0 {
		delete(r.kept, l.Issue)
		return
	}
	if r.kept == nil {
		r.kept = map[int]keptFailures{}
	}
	r.kept[l.Issue] = keptFailures{Key: l.AttemptKey, Failures: fs}
}

// latestFailure is the failure of the latest attempt in fs, or "" for
// none: the last failure, as Lease.PublicFailure holds it.
func latestFailure(fs map[int]string) string {
	if len(fs) == 0 {
		return ""
	}
	return fs[slices.Max(slices.Collect(maps.Keys(fs)))]
}

// reportCap posts the state error for l's stage failing loop.max_attempts
// times, keyed by l.AttemptKey, on s or, if nil, the issue read again. An
// issue that has it, has moved on, by a marker or a stage label not yet
// recorded, or is closed or gone gets none. For the Unlabeled stage, whose
// round of input never changes, the text names the ways into the pipeline
// instead of new input. For every stage, it then quotes l.PublicFailure, if
// set: why the last attempt failed (SPEC §5.3), fenced and escaped,
// as it may quote the agent's output (SPEC §5.1), or, for
// publicCauseLogged, says the daemon's log has it (publicCauseText).
func (r *Runs) reportCap(ctx context.Context, s *github.Snapshot, st Stage, l Lease) error {
	a := r.Daemon.Step.Applier
	wrap := func(err error) error { return fmt.Errorf("report the attempt cap on #%d: %w", l.Issue, err) }
	if s == nil {
		fresh, err := a.Client.Snapshot(ctx, a.Owner, a.Repo, l.Issue)
		if gone(err) {
			logr.Infof("#%d looks gone, so it gets no attempt cap error: %v", l.Issue, err)
			return nil
		}
		if err != nil {
			return wrap(err)
		}
		a.hide(fresh)
		s = fresh
	}
	d, err := a.Dirty(ctx, s, r.Daemon.Step.Trust)
	if err != nil {
		return wrap(err)
	}
	if is := state.Derive(s, a.AppSlug, d.Has); s.Closed || is.Stage != l.Stage || otherStage(s, l.Stage) || is.Reported(kindAttempts, l.AttemptKey) {
		return nil
	}
	marker, err := github.FormatMarker(github.Marker{Kind: "error", Fields: map[string]string{"kind": kindAttempts, "key": l.AttemptKey}})
	if err != nil {
		return wrap(err)
	}
	text := fmt.Sprintf("The %s run failed %d times in a row, so I've stopped running it here. "+
		"New input, or a move to another stage, lets it run again.", st.Agent(), r.limit())
	if _, isUnlabeled, _ := r.leaseStage(l); isUnlabeled {
		// No input counts at intake, so nothing runs it again: only a way
		// into the pipeline (SPEC §6.2) moves the issue on.
		text = fmt.Sprintf("The %s run failed %d times in a row, so I've stopped running it here, and a comment won't start it again. "+
			"A code owner can bring this issue into the pipeline with a stage label, the `approved` label or `/track`.", st.Agent(), r.limit())
	}
	if quote := l.PublicFailure; quote != "" {
		if quote == publicCauseLogged {
			quote = ""
		}
		text += publicCauseText("attempt", quote)
	}
	if err := a.comment(ctx, s, join(github.Escape(discCC(text, a.Notify)), marker)); err != nil {
		return wrap(err)
	}
	logr.Errorf("state error: the %s run on %s/%s#%d failed %d times", st.Agent(), a.Owner, a.Repo, l.Issue, r.limit())
	return nil
}

// otherStage reports whether s has a stage label for another stage than
// st, such as one the owner set that step 1 hasn't recorded yet.
func otherStage(s *github.Snapshot, st state.Stage) bool {
	return slices.ContainsFunc(s.Labels, func(l string) bool {
		got, ok := state.ParseLabel(l)
		return ok && got != st
	})
}

// reportLabels posts the state error for the model and effort labels of
// the issue step 1 read as s, which give st's run no settings (cause, a
// state.ErrLabels error), keyed by labelsKey, which it doesn't have yet.
// fresh is the issue read again, open and at stage, with work
// pending: if it has another stage label, such as one the owner just set,
// or other model and effort labels than s, which may fix them, it gets
// none. cause quotes the labels, which the App didn't write, so the text
// is escaped (SPEC §5.1).
func (r *Runs) reportLabels(ctx context.Context, s, fresh *github.Snapshot, stage state.Stage, st Stage, cause error) error {
	a, n := r.Daemon.Step.Applier, s.Number
	if otherStage(fresh, stage) || !slices.Equal(overrideLabels(s.Labels), overrideLabels(fresh.Labels)) {
		logr.Debugf("%s/%s#%d: no %s run, and no state error yet: its stage or its model and effort labels changed since step 1", a.Owner, a.Repo, n, st.Agent())
		return nil
	}
	marker, err := github.FormatMarker(github.Marker{Kind: "error", Fields: map[string]string{"kind": kindLabels, "key": labelsKey(s)}})
	if err != nil {
		return fmt.Errorf("report the labels of #%d: %w", n, err)
	}
	// cause reads "<agent> run settings: override labels: <why>".
	why := cause.Error()
	if _, after, ok := strings.Cut(why, state.ErrLabels.Error()+": "); ok {
		why = after
	}
	text := fmt.Sprintf("I can't start the %s run, because of this issue's model and effort labels: %s. Nothing runs here until they're fixed: "+
		"at most one label of each kind, each naming a model in models.allowed or an effort level.", st.Agent(), why)
	if err := a.comment(ctx, fresh, join(github.Escape(discCC(text, a.Notify)), marker)); err != nil {
		return fmt.Errorf("report the labels of #%d: %w", n, err)
	}
	logr.Errorf("state error: %s/%s#%d: no %s run: %v", a.Owner, a.Repo, n, st.Agent(), cause)
	return nil
}

// labelsKey keys the labels state error of s, as step 1 read it: the ID
// of the newest change to its model and effort labels that stands
// (Snapshot.SettingsEvent), as CheckLabels judged it. Each such change is a
// new occurrence (SPEC §5.3), so the same wrong labels set again after a
// fix are reported again, but an untrusted change and the App's revert of
// it don't count, so they post nothing. It costs no read: step 1's
// CheckLabels set it from the timeline when it last checked s, which may
// have been in an earlier pass, as step 1 runs only on changed issues.
func labelsKey(s *github.Snapshot) string { return strconv.FormatInt(s.SettingsEvent, 10) }

// overrideLabels returns the model and effort labels of all four kinds in
// labels, in lower case and sorted.
func overrideLabels(labels []string) []string {
	var set []string
	for _, l := range labels {
		if github.OverrideLabel(l) {
			set = append(set, strings.ToLower(l))
		}
	}
	slices.Sort(set)
	return set
}

// runFields are the run marker's fields for l's run: model= and effort=,
// as it started with them, and ran=, the models raw, claude's output,
// reports in modelUsage, comma-separated. One left unset, so claude used
// its default, or with no models reported, is left out. A value a marker
// can't hold, such as a modelUsage key with a space, a '>' or a comma, is
// left out and logged, so it can't fail the apply.
func runFields(l Lease, raw []byte) map[string]string {
	fields := map[string]string{}
	for _, f := range []struct{ name, value string }{{"model", l.Model}, {"effort", l.Effort}} {
		switch {
		case f.value == "":
		case !markerValue(f.value):
			logr.Warnf("run %s on #%d: its marker leaves out %s %q, which a marker can't hold", l.RunID, l.Issue, f.name, f.value)
		default:
			fields[f.name] = f.value
		}
	}
	models, err := agent.ModelsRan(raw)
	if err != nil {
		logr.Warnf("run %s on #%d: its marker has no ran=, as its output names no models: %v", l.RunID, l.Issue, err)
	}
	var ran []string
	for _, m := range models {
		if strings.Contains(m, ",") || !markerValue(m) {
			logr.Warnf("run %s on #%d: its marker's ran= leaves out the model %q claude reported, which a marker can't hold", l.RunID, l.Issue, m)
			continue
		}
		ran = append(ran, m)
	}
	if len(ran) > 0 {
		fields["ran"] = strings.Join(ran, ",")
	}
	return fields
}

// markerValue reports whether v is a value FormatMarker writes.
func markerValue(v string) bool {
	_, err := github.FormatMarker(github.Marker{Kind: "transition", Fields: map[string]string{"model": v}})
	return err == nil
}

// blocked ends l's run, whose result asked for a move the table lacks
// (cause, a StateError), on s. Running again can't fix that, so it's no
// attempt. It makes sure the issue has one state error keyed by key, the
// run's moveKey, so no run starts until the issue changes: Transition
// posts it for a move by Result.Move, and blocked for any other. When the
// type is the cause (typeErrStands), the type error stands for it instead,
// as in Transition, and the stage waits for the type to change. Only an
// error that isn't cause is returned, as Transition logged cause.
func (r *Runs) blocked(ctx context.Context, s *github.Snapshot, d Dirt, st Stage, l Lease, key string, cause error) error {
	a := r.Daemon.Step.Applier
	is := state.Derive(s, a.AppSlug, d.Has)
	switch {
	case typeErrStands(s, is):
		// Its type error stands for it, and keeps the stage from running
		// until the type changes (runStage).
		if err := a.typeErrReport(ctx, s, is); err != nil {
			return fmt.Errorf("report run %s's move: %w", l.RunID, err)
		}
	case !is.Reported("transition", key):
		marker, err := github.FormatMarker(github.Marker{Kind: "error", Fields: map[string]string{"kind": "transition", "key": key}})
		if err != nil {
			return fmt.Errorf("report run %s's move: %w", l.RunID, err)
		}
		text := fmt.Sprintf("I can't apply the result of the %s run: %v. It won't run again until this issue changes.", st.Agent(), cause)
		if err := a.comment(ctx, s, join(github.Escape(discCC(text, a.Notify)), marker)); err != nil {
			return fmt.Errorf("report run %s's move: %w", l.RunID, err)
		}
		logr.Errorf("state error: %s/%s#%d: run %s: %v", a.Owner, a.Repo, l.Issue, l.RunID, cause)
	}
	logr.Infof("%s/%s#%d: run %s asked for a move the table lacks, so the %s stage waits for the issue to change", a.Owner, a.Repo, l.Issue, l.RunID, st.Agent())
	return r.uncounted(ctx, l)
}

// uncounted ends l's run without counting it as an attempt (end): a setup
// failure, a usage limit, a shutdown, a dropped result, or a move the
// table lacks. A count of attempts before it stays, as a Failed lease.
func (r *Runs) uncounted(ctx context.Context, l Lease) error {
	return r.end(ctx, l, max(l.Attempt-1, 0))
}

// end ends l's run, leaving count failed attempts in a row. It writes the
// lease as Failed, holding count and the round's failures (roundFailures),
// before it removes anything, so a crash
// or a failed removal after that leaves a lease that resume only takes the
// count from (endedLease), never one it counts as another failed attempt.
// Then it removes the run's files (cleanup), and the lease if count is 0.
// Its error is an endError.
//
// A gap remains: when the ended lease isn't written, its write failing
// before the rename puts it in place, the lease stays the run's, so resume
// treats the run as one a restart cut short, and so it does after a crash
// in the short window before that write. A write that fails only at its
// dir sync has put the ended lease in place, so resume only takes its
// count (endedLease) and removes the result, unapplied. A usage
// limit is then observed twice, once more on resume, if claude exited 0,
// as the runner saved its result; with a non-zero exit there's no saved
// result, so it's counted as a failed attempt, as are a setup failure and
// a shutdown, which leave none either.
func (r *Runs) end(ctx context.Context, l Lease, count int) error {
	l.Failures = roundFailures(l, r.failures)
	l.Attempt, l.Failed, l.ApplyFailures = count, true, 0
	err := r.writeLease(l)
	if err == nil {
		err = r.cleanup(ctx, l)
	}
	if err == nil {
		r.ended = l.RunID
		if count == 0 {
			err = r.remove(r.leasePath())
		}
	}
	if err != nil {
		return &endError{fmt.Errorf("end run %s: %w", l.RunID, err)}
	}
	return nil
}

// moveKey keys the state error for a run's move the table lacks: the
// attempt key, and a hash of what decides the issue's class, so a move, a
// new input, or a change of type or parent lets the stage run again.
func moveKey(attemptKey string, it state.Item) string {
	return attemptKey + "-" + state.BodyHash(fmt.Sprintf("%+v", it))
}

// attemptKey names the stage's current round of attempts: its stage and
// its bound (attemptBound), so a move or a new input starts a new one.
func attemptKey(is state.Issue, inputs []github.Comment) string {
	return fmt.Sprintf("%s-%d", is.Stage, attemptBound(is, inputs))
}

// attemptBound is the bound of is's current round of attempts (SPEC
// §8.3): the newest of the round's start and the inputs, of which step 1
// gives none at in-progress (state.Issue.Inputs). The round's start
// is the latest transition's bound (roundBound), but at in-progress, the
// implementer's stage, where a task's verify loop's own moves start no
// round, so its failed runs and its failed verifies count in one: there
// it's taskRoundBound's. It's judged by the issue's stage, not the
// Stage's, so openErrors, which has no Stage, keys a round as RunStage
// does. It reads only is, so it costs no request.
func attemptBound(is state.Issue, inputs []github.Comment) int64 {
	bound := roundBound(is)
	if is.Stage == state.InProgress {
		bound = taskRoundBound(is)
	}
	for _, c := range inputs {
		bound = max(bound, c.ID)
	}
	return bound
}

// roundBound is the bound of is's latest transition (state.RoundBound). A
// move out of held keeps the bound from before the hold
// (state.HeldStack.Seen), so after one it's at least the move's comment,
// as the move starts a round.
func roundBound(is state.Issue) int64 {
	bound := is.Round
	if state.Stage(ivLatestMove(is).Fields["from"]) == state.Held {
		bound = max(bound, is.TransitionComment)
	}
	return bound
}

// taskAttemptKey is the attempt key of task is's round at in-progress
// (attemptKey), the implementer's runs', from any stage of its verify
// loop, as taskRoundBound reads past the loop's own moves.
func taskAttemptKey(is state.Issue) string {
	return fmt.Sprintf("%s-%d", state.InProgress, taskRoundBound(is))
}

// taskRoundBound is the start of task is's round at in-progress (SPEC
// §8.3): the bound of its latest transition other than the verify loop's
// own moves (verifyLoopMove), such as the pick's, an owner's or one out of
// held, which roundBound would give were it the latest. With no comment
// IDs for its markers, as in an Issue built by hand, it's roundBound's.
func taskRoundBound(is state.Issue) int64 {
	if len(is.MarkerComments) < len(is.Markers) {
		return roundBound(is)
	}
	var bound int64
	for i, m := range is.Markers {
		id, ok := is.MarkerComment(i)
		b, bounds := state.RoundBound(m, id)
		if !ok || !bounds || verifyLoopMove(m) {
			continue
		}
		if state.Stage(m.Fields["from"]) == state.Held {
			b = max(b, id)
		}
		bound = b
	}
	return bound
}

// roundAttempts is the count of task is's round that starts at bound
// (attemptBound), as its markers record it: the attempt= of its verify
// loop's latest move in a comment above bound (verifyLoopMove), or 0 with
// none, or one that names none. Failed runs since are counted in memory
// and the lease (Runs.attempts). It reads only is, so it costs no
// request.
func roundAttempts(is state.Issue, bound int64) int {
	attempts := 0
	for i, m := range is.Markers {
		if id, ok := is.MarkerComment(i); ok && id > bound && verifyLoopMove(m) {
			attempts = markerAttempt(m)
		}
	}
	return attempts
}

// verifyLoopMove reports whether m is one of a task's verify loop's own
// moves (SPEC §8.3): the implementer's move in-progress → verifying, keyed
// by its run, or the move back on findings, verifying → in-progress, keyed
// as a failed verify's (verifyKeyed). An owner's move between those stages,
// by a stage label, is keyed by its timeline event, a number, so it isn't
// one: it starts a round.
func verifyLoopMove(m github.Marker) bool {
	if m.Kind != "transition" {
		return false
	}
	from, to := state.Stage(m.Fields["from"]), state.Stage(m.Fields["to"])
	return from == state.InProgress && to == state.Verifying && m.Fields["run"] != "" ||
		from == state.Verifying && to == state.InProgress && verifyKeyed(m)
}

// verifyKeyed reports whether m, a move out of verifying, is keyed as a
// failed verify's: event=v<comment id> (verifyKey) for the checks', or
// run=, for the verifier's.
func verifyKeyed(m github.Marker) bool {
	return strings.HasPrefix(m.Fields["event"], "v") || m.Fields["run"] != ""
}

// markerAttempt is m's attempt=, a number above 0, or 0 for none.
func markerAttempt(m github.Marker) int {
	n, err := strconv.Atoi(m.Fields[fieldAttempt])
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// fieldAttempt is the marker field attempt=<n>, a run's number in its
// task's round, on the verify loop's moves (SPEC §5, §8.3).
const fieldAttempt = "attempt"

// countKey is the key of issue n's attempts in Runs.attempts.
func countKey(n int, attemptKey string) string { return strconv.Itoa(n) + "/" + attemptKey }

// trusted returns the inputs whose author the current trust trusts,
// checking each author once (#84).
func (r *Runs) trusted(ctx context.Context, inputs []github.Comment) ([]github.Comment, error) {
	ok := map[string]bool{}
	var kept []github.Comment
	for _, c := range inputs {
		t, seen := ok[c.Author.Login]
		if !seen {
			var err error
			if t, err = r.Daemon.Step.Trust.Trusted(ctx, c.Author.Login); err != nil {
				return nil, fmt.Errorf("trust %s: %w", c.Author.Login, err)
			}
			ok[c.Author.Login] = t
			if !t {
				logr.Infof("dropping the inputs of %s, who is no longer trusted", c.Author.Login)
			}
		}
		if t {
			kept = append(kept, c)
		}
	}
	return kept, nil
}

func (r *Runs) leasePath() string { return filepath.Join(r.Runner.StateDir, "lease.json") }
func (r *Runs) resultPath(id string) string {
	return filepath.Join(r.Runner.StateDir, "runs", id+".json")
}

// validID reports whether id can name a run's files.
func validID(id string) bool {
	return id != "" && filepath.Base(id) == id && !strings.HasPrefix(id, ".")
}

// readLease reads the lease, if there is one. One that can't be read is
// logged and removed, as nothing can resume it, with its clone if it names
// one in the workspace.
func (r *Runs) readLease(ctx context.Context) (Lease, bool, error) {
	data, err := os.ReadFile(r.leasePath())
	if errors.Is(err, fs.ErrNotExist) {
		return Lease{}, false, nil
	}
	if err != nil {
		return Lease{}, false, fmt.Errorf("read the lease: %w", err)
	}
	var l Lease
	err = json.Unmarshal(data, &l)
	if err == nil && !validID(l.RunID) {
		err = fmt.Errorf("bad run ID %q", l.RunID)
	}
	if err == nil {
		return l, true, nil
	}
	logr.Errorf("removing %s, which nothing can resume: %v", r.leasePath(), err)
	if id := filepath.Base(l.Clone); l.Clone != "" && filepath.Dir(l.Clone) == r.Workspace.RunsDir && validID(id) {
		if err := r.Workspace.Cleanup(ctx, id); err != nil {
			logr.Errorf("removing the clone %s of the bad lease: %v", l.Clone, err)
		}
	} else {
		logr.Warnf("the bad lease names no clone in %s, so any clone it had is left for the sweep at startup", r.Workspace.RunsDir)
	}
	if err := r.remove(r.leasePath()); err != nil {
		return Lease{}, false, fmt.Errorf("remove the lease: %w", err)
	}
	return Lease{}, false, nil
}

// workerLeaseNote notes in Daemon.workerLeased whether a lease holds the
// worker, as pickHeld judges one: it stands, and isn't marked ended. Work
// calls it last, so step 2 of the next pass, which comes before Work,
// knows it at no request (workerFree). A daemon whose Work hasn't run yet,
// as on a start's first pass, knows of none, but a task's lease is for a
// task at in-progress or verifying, whose stage label holds the worker
// too. A lease that can't be read is taken to hold it. A Runs with no
// Daemon, as a sweep's alone, notes nothing.
func (r *Runs) workerLeaseNote(ctx context.Context) error {
	if r.Daemon == nil {
		return nil
	}
	l, ok, err := r.readLease(ctx)
	if err != nil {
		r.Daemon.workerLeased = true
		return fmt.Errorf("read the lease: %w", err)
	}
	r.Daemon.workerLeased = ok && !l.Failed
	return nil
}

// writeLease writes the lease through a temp file and a rename, then syncs
// the state dir, so a restart reads the whole of one lease or another.
func (r *Runs) writeLease(l Lease) error {
	data, err := json.Marshal(l)
	if err != nil {
		return fmt.Errorf("write the lease: %w", err)
	}
	f, err := os.CreateTemp(r.Runner.StateDir, "lease.*.tmp")
	if err != nil {
		return fmt.Errorf("write the lease: %w", err)
	}
	defer func() {
		// After the rename the temp file is gone, which is fine.
		if err := os.Remove(f.Name()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			logr.Warnf("removing %s: %v", f.Name(), err)
		}
	}()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), r.leasePath())
	}
	if err == nil {
		err = dirsync.Sync(r.Runner.StateDir)
	}
	if err != nil {
		return fmt.Errorf("write the lease: %w", err)
	}
	return nil
}

// sweep removes what a crash left (SPEC §8.2), before any run starts: the
// temp leases a crash in writeLease left, the temp results one in the
// runner's save left, and, against the lease, every run's checkout and
// context dir but the lease's run's, with the temp git configs
// (workspace.Sweep). The lease's run's files are resume's to remove. It
// reports whether it read the lease: while that fails, resume fails too,
// so no run starts, and the next pass sweeps again.
func (r *Runs) sweep(ctx context.Context) bool {
	sweepTemps(filepath.Join(r.Runner.StateDir, "lease.*.tmp"), "temp lease")
	sweepTemps(filepath.Join(r.Runner.StateDir, "runs", "*.tmp"), "temp result")
	l, ok, err := r.readLease(ctx)
	if err != nil {
		logr.Errorf("sweeping the leftover runs waits for the lease: %v", err)
		return false
	}
	keep := ""
	if ok {
		keep = l.RunID
	}
	if err := r.Workspace.Sweep(ctx, keep); err != nil {
		logr.Errorf("sweeping the leftover runs: %v", err)
	}
	return true
}

// sweepTemps removes the files pattern matches, each a leftover what.
func sweepTemps(pattern, what string) {
	tmps, err := filepath.Glob(pattern)
	if err != nil {
		logr.Errorf("finding leftover %ss: %v", what, err)
	}
	for _, tmp := range tmps {
		if err := os.Remove(tmp); err != nil {
			logr.Errorf("removing the leftover %s %s: %v", what, tmp, err)
			continue
		}
		logr.Infof("removed the leftover %s %s", what, tmp)
	}
}

// cleanup removes the run's clone and context files, its fresh HOME if it
// had one (run), its bundle file and its result, then its ref in the bare
// repo (handoff). The ref goes after the result, so while a result is left
// to apply again, a run whose bundle was fetched still has its ref.
func (r *Runs) cleanup(ctx context.Context, l Lease) error {
	for _, id := range []string{l.RunID, l.RunID + verify.HomeSuffix} {
		if err := r.Workspace.Cleanup(ctx, id); err != nil {
			return fmt.Errorf("clean up run %s: %w", l.RunID, err)
		}
	}
	for _, path := range []string{r.bundlePath(l.RunID), r.resultPath(l.RunID)} {
		if err := r.remove(path); err != nil {
			return fmt.Errorf("clean up run %s: %w", l.RunID, err)
		}
	}
	if err := r.Daemon.Clone.DeleteRef(ctx, repo.RunsRef+l.RunID); err != nil {
		return fmt.Errorf("clean up run %s: %w", l.RunID, err)
	}
	return nil
}

// finish removes the run's files (cleanup), then the lease. The lease goes
// last, so a crash before it only repeats this. Its error is an endError.
func (r *Runs) finish(ctx context.Context, l Lease) error {
	err := r.cleanup(ctx, l)
	if err == nil {
		err = r.remove(r.leasePath())
	}
	if err != nil {
		return &endError{fmt.Errorf("finish run %s: %w", l.RunID, err)}
	}
	return nil
}

// endError is a failure to end a run (end, finish) whose result, if any,
// is dealt with: applied, dropped or blocked. That's no failure to apply
// it, so applyLease doesn't count it.
type endError struct{ err error }

func (e *endError) Error() string { return e.err.Error() }
func (e *endError) Unwrap() error { return e.err }

// remove removes path, if it's there, then syncs its dir, so the removal
// survives a crash.
func (r *Runs) remove(path string) error {
	if err := os.Remove(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("remove %s: %w", path, err)
	}
	return dirsync.Sync(filepath.Dir(path))
}

func (r *Runs) limit() int { return int(r.Daemon.Config.Loop.MaxAttempts) }

// pruneClosed forgets what the daemon remembers of each closed issue, so
// its memory doesn't grow with every story and task that ever closed: by
// issue number, the keys of the last logs in Daemon.storyWarned,
// Daemon.prMergeLogged, startWaited and pickLogged, its round's failures
// kept past an apply (kept), and by its branch,
// issuedog/<n>-, its tip as judged (Daemon.tips), as merged onto
// (Daemon.tipsMerged) and as backed off (Daemon.tipFailed). An issue is
// closed when the poll last listed it closed (Daemon.closedListed), or its
// snapshot is. An open issue's stay. It makes no request.
func (r *Runs) pruneClosed() {
	d := r.Daemon
	if d == nil {
		return
	}
	closed := func(n int) bool {
		s := d.snaps[n]
		return d.closedListed[n] || s != nil && s.Closed
	}
	for _, m := range []map[int]string{d.storyWarned, d.prMergeLogged, r.startWaited, r.pickLogged} {
		maps.DeleteFunc(m, func(n int, _ string) bool { return closed(n) })
	}
	maps.DeleteFunc(r.kept, func(n int, _ keptFailures) bool { return closed(n) })
	closedBranch := func(branch string) bool {
		n, ok := branchIssue(branch)
		return ok && closed(n)
	}
	maps.DeleteFunc(d.tips, func(b string, _ tipJudged) bool { return closedBranch(b) })
	maps.DeleteFunc(d.tipsMerged, func(b, _ string) bool { return closedBranch(b) })
	maps.DeleteFunc(d.tipFailed, func(b string, _ tipFailure) bool { return closedBranch(b) })
}

func (r *Runs) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runs) newID() string {
	if r.NewID != nil {
		return r.NewID()
	}
	return strings.ToLower(rand.Text()[:8])
}

// pick is a PerStage's value for agent name. The triage agent has the
// interviewer's (SPEC §6.2), so config needn't change.
func pick[T any](p config.PerStage[T], name string) (T, bool) {
	switch name {
	case "interviewer", "triage":
		return p.Interviewer, true
	case "planner":
		return p.Planner, true
	case "implementer":
		return p.Implementer, true
	case "verifier":
		return p.Verifier, true
	}
	var zero T
	return zero, false
}

// priority is s's priority:pN, or 2 with none (SPEC §5).
func priority(s *github.Snapshot) int {
	for _, l := range s.Labels {
		if p, ok := strings.CutPrefix(strings.ToLower(l), "priority:p"); ok && len(p) == 1 && p[0] >= '0' && p[0] <= '3' {
			return int(p[0] - '0')
		}
	}
	return 2
}

// stageOf is the stage s's first stage label names, or "".
func stageOf(s *github.Snapshot) state.Stage {
	for _, l := range s.Labels {
		if st, ok := state.ParseLabel(l); ok {
			return st
		}
	}
	return ""
}

// overruleInput reports whether an overrule posted at stage is new input
// to a run (newInput): at clarifying and planning it's an answer, and at
// spec-review and plan-review a revision request (SPEC §8.2).
func overruleInput(stage state.Stage) bool {
	return roundStage(stage) || stage == state.SpecReview || stage == state.PlanReview
}
