package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// verifyKind is the kind of the marker on a verifier's verdict (SPEC §5).
const verifyKind = "verify"

// The verify-data marker keeps a pass's follow-up candidates in its comment
// (SPEC §5, §10.2), as the plan-data marker keeps a plan in its own:
//
//	<!-- issuedog:verify-data v=1 data=<base64url(deflate(JSON))> -->
//
// v is the format's version, and a reader refuses any other. data is the
// candidates as a JSON array, with the schema's field names (markerData). A
// run's result is scratch, so this is the only copy, and it goes after the
// comment's verify marker, whose run= it's read with, and its verify-notes
// marker (verifyNotesMarker). Only the App's markers are read
// (readVerifyData).
const (
	verifyDataKind    = "verify-data"
	verifyDataVersion = "1"
)

// The verifier's verdicts, as its schema names them (SPEC §10.2): nothing
// at the blocking bar, a defect at it, and an ambiguous criterion.
const (
	verdictPass           = "pass"
	verdictRequestChanges = "request_changes"
	verdictQuestion       = "question"
)

// verifierOutput is the verifier's output (schemas/verifier.json), but for
// NoVerdict, which no run's output can set: the schema has no such field.
// It's the daemon's cause when a run gave no readable verdict (noVerdict),
// so it's request_changes with no findings.
type verifierOutput struct {
	Verdict   string              `json:"verdict"`
	Notes     string              `json:"notes"`
	Findings  []verifierFinding   `json:"findings"`
	FollowUps []verifierFollowUp  `json:"follow_ups"`
	Questions []interviewQuestion `json:"questions"`
	Decisions []decisionItem      `json:"decisions,omitempty"`
	NoVerdict string              `json:"no_verdict"`
}

// verifierFinding is one defect at the blocking bar (SPEC §10.2).
type verifierFinding struct {
	Criterion string `json:"criterion"`
	Class     string `json:"class"`
	Detail    string `json:"detail"`
}

// verifierFollowUp is one candidate rarer than the blocking bar (SPEC §10.2).
type verifierFollowUp struct {
	Title      string `json:"title"`
	Scope      string `json:"scope"`
	Scenario   string `json:"scenario"`
	Likelihood string `json:"likelihood"`
	Impact     string `json:"impact"`
}

// decodeVerifier decodes a run's output. A field the types don't have is
// an error (decodeCause).
func decodeVerifier(raw json.RawMessage) (verifierOutput, error) {
	var out verifierOutput
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&out); err != nil {
		return verifierOutput{}, decodeCause("the verifier's", err)
	}
	return out, nil
}

// noVerdictFixed is why a run gave no readable verdict, when nothing of the
// cause is the daemon's to quote (publicCause).
const noVerdictFixed = "its output can't be read"

// noVerdict is the output that stands in for a run with no readable verdict
// (SPEC §10.2): request_changes with no findings, and in NoVerdict what a
// public comment may quote of cause, on one line, or else noVerdictFixed. So
// it holds the daemon's words alone, never the run's output.
func noVerdict(cause error) verifierOutput {
	why := cmp.Or(publicCause(cause), noVerdictFixed)
	return verifierOutput{Verdict: verdictRequestChanges, NoVerdict: strings.ReplaceAll(why, "\n", "; ")}
}

// NoOutput makes the Verifier FailClosed: a run that finished with no
// readable output counts as request_changes (SPEC §10.2), by noVerdict. Its
// fields are strings, so marshalling them can't fail. If it did, the error
// is logged, and noVerdictFixed stands for the cause.
func (*Verifier) NoOutput(cause error) json.RawMessage {
	logr.Warnf("a verifier run gave no readable verdict, which counts as %s: %v", verdictRequestChanges, cause)
	raw, err := json.Marshal(map[string]string{"verdict": verdictRequestChanges, "notes": "", "no_verdict": noVerdict(cause).NoVerdict})
	if err != nil {
		logr.Errorf("the verifier's stand-in output doesn't marshal: %v", err)
		return json.RawMessage(`{"verdict":"` + verdictRequestChanges + `","notes":"","no_verdict":"` + noVerdictFixed + `"}`)
	}
	return raw
}

// verifierFacts is what checkVerifier checks an output against, and what
// its comment says.
type verifierFacts struct {
	// Head is the head the run judged (Result.Start), Attempt the attempt=
	// of the move into verifying, 0 for none (verifyAttempt), and Limit
	// loop.max_attempts.
	Head           string
	Attempt, Limit int
	// Issue is the task's number and Notify the config's notify, for the
	// comment of a hand-off or a question round and its cc line.
	Issue  int
	Notify []string
	// Scopes is the config's scopes, the ones a follow-up candidate may name.
	Scopes []string
	// MaxQuestions is loop.max_questions_per_round.
	MaxQuestions int
	// Story is the task's story (Daemon.taskStory), or nil for none. A
	// question is asked only on a story, as its round (SPEC §9.1).
	Story *github.Snapshot
	// StoryRounds is the question count of each round of every stage on
	// the story so far (ivRoundCounts of allRounds): a question round is
	// asked there as round len(StoryRounds)+1, as nextRound numbers it.
	StoryRounds []int
}

// facts are what checkVerifier holds r's output to, on an issue in state is
// whose App is appSlug, with the task's story, if any, and the rounds of
// every stage on it so far. It reads only what step 1 left
// (Daemon.taskStory).
func (v *Verifier) facts(ctx context.Context, r Result, is state.Issue, appSlug string) (verifierFacts, error) {
	c := v.Daemon.Config
	f := verifierFacts{Head: r.Start, Attempt: verifyAttempt(is), Limit: int(c.Loop.MaxAttempts), Issue: r.S.Number, Notify: c.Notify, Scopes: c.Scopes,
		MaxQuestions: int(c.Loop.MaxQuestionsPerRound)}
	story, dirt, err := v.Daemon.taskStory(ctx, r.S)
	if err != nil {
		return verifierFacts{}, fmt.Errorf("the verifier's facts on #%d: %w", r.S.Number, err)
	}
	if story != nil {
		f.Story = story
		f.StoryRounds = ivRoundCounts(allRounds(story, appSlug, dirt.Has))
	}
	return f, nil
}

// atCap reports whether the head judged is the round's last attempt's, or
// one past a loop.max_attempts lowered since (SPEC §8.3). A move into
// verifying that names no attempt never is, as verifyFindings has it.
func (f verifierFacts) atCap() bool { return f.Attempt >= f.Limit }

// questionComment is the comment a question posts on the task's story: the
// round in the SPEC §9.1 format, at the story's next round, then the line
// naming the task and the cc line (renderStoryRound). Only the questions
// reach it, so a question's notes aren't posted. With no story, which the
// check refuses, it's measured as on story #0.
func questionComment(out verifierOutput, f verifierFacts) string {
	story := 0
	if f.Story != nil {
		story = f.Story.Number
	}
	return renderStoryRound(out.Questions, story, len(f.StoryRounds)+1, f.Issue, verifierAgent, f.Notify)
}

// changesComment is the comment request_changes posts: the findings
// (renderVerdict), or on the round's last attempt, the verify cap's hand-off
// with them (renderVerifyCapHandoff).
func changesComment(out verifierOutput, f verifierFacts) string {
	if f.atCap() {
		return renderVerifyCapHandoff(f.Attempt, verdictText(f.Head, f.Attempt, f.Limit, out), f.Issue, f.Notify)
	}
	return renderVerdict(f.Head, f.Attempt, f.Limit, out)
}

// checkVerifier checks out against f after the schema. Its error joins a
// *ruleError for every rule broken, and a verdict that fails counts as no
// readable verdict (SPEC §10.2), so each names only the daemon's words,
// never the run's text: it reaches a public comment. Each verdict is paired
// with its fields here, as the schema has no conditional at its top level.
// A field the verdict leaves empty is as good as left out, so a pass with
// "findings": [] is a pass (SPEC §12):
//   - pass has no findings or questions, each follow-up candidate is whole
//     (checkFollowUps), and its comment, its text, its verify-notes marker
//     and its verify-data marker together (passText), is within maxText
//     less textRoom. So at the worst, candidates too long to keep make a
//     pass no readable verdict, as notes too long do, and the task goes
//     back through the verify loop.
//   - request_changes has findings and no questions, each finding's
//     criterion is on one line, and the comment it posts (changesComment),
//     the findings or at the cap the hand-off, is within maxText less
//     textRoom.
//   - question has questions and no findings. It needs a story (rule
//     question-story), and every question marked direction (rule
//     question-class). They follow the interviewer's question rules
//     (checkVerifierQuestions), and the comment it posts on the story
//     (questionComment) is within maxText less textRoom.
//
// Any other verdict's candidates aren't looked at, as it drops them. With
// any verdict, its decisions follow checkDecisions, and a pass's comment
// and a request_changes' count their decisions marker in their length.
// A stand-in for a run with no readable verdict has nothing to check.
func checkVerifier(out verifierOutput, f verifierFacts) error {
	if out.NoVerdict != "" {
		return nil
	}
	var errs []error
	fail := func(rule, format string, args ...any) {
		errs = append(errs, &ruleError{Rule: rule, Detail: fmt.Sprintf(format, args...)})
	}
	switch out.Verdict {
	case verdictPass:
		if len(out.Findings) > 0 {
			fail(ruleOutcome, "pass has no findings")
		}
		if len(out.Questions) > 0 {
			fail(ruleOutcome, "pass has no questions")
		}
		checkFollowUps(out.FollowUps, f.Scopes, fail)
		text, notes, data, err := passText(f.Head, out)
		if err != nil {
			fail(ruleLength, "%v", err)
		} else if n := textLen(text) + textLen(notes) + textLen(data) + decisionsLen(out.Decisions); n > maxText-textRoom {
			fail(ruleLength, "the comment is %d characters, over %d", n, maxText-textRoom)
		}
	case verdictRequestChanges:
		if len(out.Findings) == 0 {
			fail(ruleOutcome, "request_changes has findings")
		}
		if len(out.Questions) > 0 {
			fail(ruleOutcome, "request_changes has no questions")
		}
		for i, finding := range out.Findings {
			if !oneLine(finding.Criterion) {
				fail(ruleOneLine, "the criterion of finding %d", i+1)
			}
		}
		if n := textLen(changesComment(out, f)) + decisionsLen(out.Decisions); n > maxText-textRoom {
			fail(ruleLength, "the comment is %d characters, over %d", n, maxText-textRoom)
		}
	case verdictQuestion:
		if len(out.Questions) == 0 {
			fail(ruleOutcome, "question has questions")
		}
		if len(out.Findings) > 0 {
			fail(ruleOutcome, "question has no findings")
		}
		if f.Story == nil {
			fail(ruleQuestionStory, "the task has no story, so the verifier asks no question")
		}
		for i, q := range out.Questions {
			if q.Kind != kindDirection {
				fail(ruleQuestionClass, "question %d isn't marked direction", i+1)
			}
		}
		errs = append(errs, checkVerifierQuestions(out.Questions, f)...)
		if n := textLen(questionComment(out, f)); n > maxText-textRoom {
			fail(ruleLength, "the comment is %d characters, over %d", n, maxText-textRoom)
		}
	default:
		fail(ruleOutcome, "the verdict isn't one the schema names")
	}
	checkDecisions(out.Decisions, fail)
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("check verifier output: %w", errors.Join(errs...))
}

// checkFollowUps checks a pass's candidates: each field on one line, and
// each scope one of scopes, exactly. With no scopes no candidate can name
// one, so any candidate fails, as the preamble tells the run (verifierPreamble).
func checkFollowUps(fs []verifierFollowUp, scopes []string, fail func(rule, format string, args ...any)) {
	for i, c := range fs {
		for _, field := range []struct{ name, value string }{
			{"title", c.Title}, {"scope", c.Scope}, {"scenario", c.Scenario}, {"likelihood", c.Likelihood}, {"impact", c.Impact},
		} {
			if !oneLine(field.value) {
				fail(ruleOneLine, "the %s of follow-up candidate %d", field.name, i+1)
			}
		}
		if !slices.Contains(scopes, c.Scope) {
			fail(ruleScope, "the scope of follow-up candidate %d isn't one the repo lists", i+1)
		}
	}
}

// checkVerifierQuestions is checkQuestions on a question's round. Its details
// may quote the run's text, and a broken rule reaches a public comment here
// (noVerdict), so each error's *ruleError names the rule alone, and only the
// log, which reads the whole error, gets the detail, as decodeCause keeps a
// decoder's words.
func checkVerifierQuestions(qs []interviewQuestion, f verifierFacts) []error {
	var errs []error
	checkQuestions(qs, interviewFacts{MaxQuestions: f.MaxQuestions, Unclassed: true}, func(rule, format string, args ...any) {
		public := &ruleError{Rule: rule, Detail: "a question breaks the interviewer's question rules"}
		errs = append(errs, fmt.Errorf("%w: %s", public, fmt.Sprintf(format, args...)))
	})
	return errs
}

// verdictOn reports whether is has a clean pass of the verifier's on head:
// a verify marker of the App's, in clean content, with verdict=pass and
// that head=. No head has none. It reads only is, so it costs no request.
func verdictOn(is state.Issue, head string) bool {
	for _, m := range is.Markers {
		if m.Kind == verifyKind && m.Fields["verdict"] == verdictPass && head != "" && m.Fields["head"] == head {
			return true
		}
	}
	return false
}

// verdictRun reports whether is has a verify marker of run runID's: its
// verdict is written (SPEC §8.2).
func verdictRun(is state.Issue, runID string) bool {
	for _, m := range is.Markers {
		if m.Kind == verifyKind && runID != "" && m.Fields["run"] == runID {
			return true
		}
	}
	return false
}

// Apply writes a verdict (SPEC §10.2). A verdict already written is left as
// it is, as its marker is the record (verdictRun), and a move already written
// only has its labels finished (runMoved), so a replay or a restart, at any
// write, posts nothing more. Output that doesn't decode, or fails
// checkVerifier, counts as no readable verdict (noVerdict), as a run's that
// never had any does (NoOutput).
//
// A pass is one comment naming the head the run judged, r.Start, its notes
// and its follow-up candidates, escaped (passText), carrying the verify
// marker: verdict=, run=, head=, the attempt= of the move into verifying, if
// it names one, and the run's model=, effort= and ran=. The verify-notes
// marker follows it, keeping the notes for the task's PR (SPEC §11.5). With
// candidates, the verify-data marker follows that, so they're on GitHub for
// the next pass's step 1 to file (FollowUpsVisit), and a restart loses
// none. With decisions, their decisions marker goes last, for the issue
// body's Decisions section (DecisionsVisit). It files nothing itself, so a
// failed create can't fail the run's apply, and moves nothing,
// whatever the checks say next: the task waits at verifying, holding the
// worker, and the PR step of a later pass, once the checks hold on the head
// and main, opens or updates its PR and moves it to pr-open (Runs.openPR),
// and they run again when main moves or the daemon restarts.
//
// A request_changes is the implementer attempt that made the head failing
// verify, so it's one of the verify loop's moves (verifyLoopMove), and the
// round goes on (SPEC §8.3). See applyChanges. Its notes and candidates are
// dropped, and its decisions, with any, go on its move's comment as their
// marker. On a person's head (personHead), no implementer made it, so it
// counts no attempt: the task goes back to pr-open on person-pushed
// instead, with the head's check a failure (Verifier.personChanges).
//
// A question is a question round on the task's story, and the owner's
// answer starts a new round of attempts. See Verifier.applyQuestion. Its
// notes, candidates and decisions are dropped. A story not at planned makes
// the apply wait for a later pass (errApplyWaits).
func (v *Verifier) Apply(ctx context.Context, a *Applier, r Result) error {
	wrap := func(err error) error {
		return fmt.Errorf("apply verifier run %s on %s/%s#%d: %w", r.RunID, a.Owner, a.Repo, r.S.Number, err)
	}
	is := state.Derive(r.S, a.AppSlug, r.Dirt.Has)
	if verdictRun(is, r.RunID) {
		logr.Debugf("%s/%s#%d: run %s's verdict is written already", a.Owner, a.Repo, r.S.Number, r.RunID)
		return nil
	}
	if m, moved := runMoved(is, r, verifierTriggers); moved {
		logr.Debugf("%s/%s#%d: run %s's move is written already, so only its labels are left", a.Owner, a.Repo, r.S.Number, r.RunID)
		if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
			return wrap(err)
		}
		return nil
	}
	f, err := v.facts(ctx, r, is, a.AppSlug)
	if err != nil {
		return wrap(err)
	}
	out, err := decodeVerifier(r.Output)
	if err == nil {
		err = checkVerifier(out, f)
	}
	if err != nil {
		logr.Warnf("%s/%s#%d: run %s gave no readable verdict, which counts as %s: %v", a.Owner, a.Repo, r.S.Number, r.RunID, verdictRequestChanges, err)
		out = noVerdict(err)
	}
	if out.Verdict == verdictRequestChanges {
		if personHead(is) {
			err = v.personChanges(ctx, r, is, out, f)
		} else {
			err = applyChanges(ctx, a, r, out, f)
		}
		if err != nil {
			return wrap(err)
		}
		return nil
	}
	if out.Verdict == verdictQuestion {
		if err := v.applyQuestion(ctx, a, r, out, f); err != nil {
			return wrap(err)
		}
		return nil
	}
	fields := map[string]string{"verdict": verdictPass, "run": r.RunID, "head": r.Start}
	maps.Copy(fields, r.fields)
	if f.Attempt > 0 {
		fields[fieldAttempt] = strconv.Itoa(f.Attempt)
	}
	marker, err := github.FormatMarker(github.Marker{Kind: verifyKind, Fields: fields})
	if err != nil {
		return wrap(err)
	}
	text, notes, data, err := passText(r.Start, out)
	if err != nil {
		return wrap(err)
	}
	marker += "\n" + notes
	if data != "" {
		marker += "\n" + data
	}
	dec, err := decisionsData(out.Decisions)
	if err != nil {
		return wrap(err)
	}
	if dec != "" {
		marker += "\n" + dec
	}
	if err := a.comment(ctx, r.S, join(text, marker)); err != nil {
		return wrap(err)
	}
	logr.Infof("%s/%s#%d: run %s passes its head %s, which waits at %s", a.Owner, a.Repo, r.S.Number, r.RunID, r.Start, state.Verifying)
	return nil
}

// applyQuestion writes a question: first the round on the task's story,
// asked by the verifier (askOnStory), the next of every stage's there
// (nextRound, SPEC §9.1), its comment questionComment's; then r.Move's
// move, keyed by the run, with seen=, the lease's, and the run's model=,
// effort= and ran=: verifying → clarifying on verifier-question, with
// story= and round=, and no questions=, so the task's own rounds don't
// count it, and its comment linking the story's round (renderTaskAsked).
// That releases the worker (SPEC §8.1), and the task waits there for the
// story's answer. A story not at planned, with no round of the run's on it,
// makes the apply wait for a later pass (errApplyWaits), the task still at
// verifying.
func (v *Verifier) applyQuestion(ctx context.Context, a *Applier, r Result, out verifierOutput, f verifierFacts) error {
	// The story is read again, as the task is, before its move.
	story, err := a.Client.Snapshot(ctx, a.Owner, a.Repo, f.Story.Number)
	if err != nil {
		return fmt.Errorf("read the task's story #%d: %w", f.Story.Number, err)
	}
	dirt, err := a.Dirty(ctx, story, v.Daemon.Step.Trust)
	if err != nil {
		return fmt.Errorf("read the task's story #%d: %w", story.Number, err)
	}
	sis := state.Derive(story, a.AppSlug, dirt.Has)
	if key := (state.Key{Field: "run", ID: r.RunID}); !sis.Moved(key) && sis.Stage != state.Planned {
		logr.Infof("%s/%s#%d: run %s's question waits for its story #%d, at %s, to be at %s", a.Owner, a.Repo, r.S.Number, r.RunID, story.Number, sis.Stage, state.Planned)
		return fmt.Errorf("story #%d is at %s, not %s: %w", story.Number, sis.Stage, state.Planned, errApplyWaits)
	}
	round, err := askOnStory(ctx, a, story, dirt, r, out.Questions, verifierAgent, f.Notify)
	if err != nil {
		return fmt.Errorf("ask the verifier's question on story #%d: %w", story.Number, err)
	}
	m := r.Move(state.Clarifying, state.TriggerVerifierQuestion)
	if m.Fields == nil {
		m.Fields = map[string]string{}
	}
	m.Fields[fieldStory], m.Fields["round"] = strconv.Itoa(story.Number), strconv.Itoa(round)
	m.Text = renderTaskAsked(story.Number, round, verifierAgent)
	if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
		return fmt.Errorf("move the task to %s on the verifier's question: %w", state.Clarifying, err)
	}
	logr.Infof("%s/%s#%d: run %s asked round %d on story #%d, on its head %s, moving to %s",
		a.Owner, a.Repo, r.S.Number, r.RunID, round, story.Number, f.Head, state.Clarifying)
	return nil
}

// applyChanges writes a request_changes, as r.Move's move, keyed by the run,
// with seen=, the lease's, and the run's model=, effort= and ran=. The move
// is the checks' own (verifyFindings) in all but its key and its comment:
//   - below the round's last attempt, verifying → in-progress on findings,
//     with head=, the head the run judged, and attempt=, that of the move
//     into verifying, if it names one, so the round's count lives on the
//     issue (SPEC §8.3). Its comment is renderVerdict's.
//   - on that attempt or past it, verifying → needs-human on attempt-cap,
//     and its comment the verify cap's hand-off, with the findings in it,
//     which ends in the cc line for notify. That releases the worker
//     (SPEC §8.1), and /done or a trusted 👍 on the hand-off sends the task
//     back to ready, a new round (handback.go).
//
// Either move carries the run's decisions marker, if it has decisions.
func applyChanges(ctx context.Context, a *Applier, r Result, out verifierOutput, f verifierFacts) error {
	if f.atCap() {
		m := r.Move(state.NeedsHuman, state.TriggerAttemptCap)
		m.Text = changesComment(out, f)
		var err error
		if m.Markers, err = withDecisions(m.Markers, out.Decisions); err != nil {
			return fmt.Errorf("hand off the verify cap: %w", err)
		}
		if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
			return fmt.Errorf("hand off the verify cap: %w", err)
		}
		logr.Warnf("%s/%s#%d: run %s fails its head %s on attempt %d of %d, so it's handed off to the owner at %s",
			a.Owner, a.Repo, r.S.Number, r.RunID, f.Head, f.Attempt, f.Limit, state.NeedsHuman)
		return nil
	}
	m := r.Move(state.InProgress, state.TriggerFindings)
	if m.Fields == nil {
		m.Fields = map[string]string{}
	}
	m.Fields["head"] = f.Head
	if f.Attempt > 0 {
		m.Fields[fieldAttempt] = strconv.Itoa(f.Attempt)
	}
	m.Text = changesComment(out, f)
	var err error
	if m.Markers, err = withDecisions(m.Markers, out.Decisions); err != nil {
		return fmt.Errorf("move the task back on the verifier's findings: %w", err)
	}
	if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
		return fmt.Errorf("move the task back on the verifier's findings: %w", err)
	}
	logr.Infof("%s/%s#%d: run %s fails its head %s, in %d findings, so it's back at %s", a.Owner, a.Repo, r.S.Number, r.RunID, f.Head, len(out.Findings), state.InProgress)
	return nil
}

// renderPass renders the comment of a pass: the head the run judged, which
// is git's, so it's the App's text, then its notes, the agent's text (block),
// then each of fs, numbered from F1, as #621 names it, its fields the agent's
// text too.
func renderPass(head, notes string, fs []verifierFollowUp) string {
	parts := []string{"The verifier passed `" + head + "`.", block(notes)}
	if len(fs) > 0 {
		parts = append(parts, "**Follow-up candidates, not filed yet:**")
	}
	for i, c := range fs {
		parts = append(parts, fmt.Sprintf("**F%d. %s** · scope:%s\n%s", i+1, inline(ivWordingStrong(c.Title)), inline(c.Scope),
			bullets([]string{"Scenario: " + c.Scenario, "Likelihood: " + c.Likelihood, "Impact: " + c.Impact})))
	}
	return strings.Join(parts, "\n\n")
}

// passText is what a pass posts around its verify marker: its text, escaped
// (renderPass), its verify-notes marker as written, which goes right after
// the verify marker, and its verify-data marker as written, which goes after
// that, or "" with no candidates. checkVerifier measures the three, and
// Apply posts them, so the comment checked is the comment written.
func passText(head string, out verifierOutput) (text, notes, data string, err error) {
	text = github.Escape(renderPass(head, out.Notes, out.FollowUps))
	n, err := verifyNotesMarker(out.Notes)
	if err != nil {
		return "", "", "", fmt.Errorf("the pass comment's %w", err)
	}
	notes, err = github.FormatMarker(n)
	if err != nil {
		return "", "", "", fmt.Errorf("the pass comment's verify-notes marker: %w", err)
	}
	if len(out.FollowUps) == 0 {
		return text, notes, "", nil
	}
	m, err := verifyDataMarker(out.FollowUps)
	if err != nil {
		return "", "", "", fmt.Errorf("the pass comment's %w", err)
	}
	data, err = github.FormatMarker(m)
	if err != nil {
		return "", "", "", fmt.Errorf("the pass comment's verify-data marker: %w", err)
	}
	return text, notes, data, nil
}

// verifyDataMarker is the verify-data marker holding fs.
func verifyDataMarker(fs []verifierFollowUp) (github.Marker, error) {
	data, err := markerData(fs)
	if err != nil {
		return github.Marker{}, fmt.Errorf("verify data: %w", err)
	}
	return github.Marker{Kind: verifyDataKind, Fields: map[string]string{"v": verifyDataVersion, "data": data}}, nil
}

// readVerifyData reads the candidates back from c's verify-data marker, as
// verifyDataMarker wrote them. It reports false, with no error, when c has no
// verify-data marker the App wrote: one in a comment by anyone else, a
// malformed one ParseMarkers skips, or an escaped one in text the App quoted
// are no marker. One that doesn't read back is an error: a second one,
// another version, data that isn't base64url, raw DEFLATE, or a JSON array,
// and an entry of it that's null or isn't a whole candidate
// (wholeCandidate). So it gives only candidates checkFollowUps could have
// passed (SPEC §5). It doesn't check whether c is dirty: the caller does, by
// reading only a marker Derive counted (verifierCandidates).
func readVerifyData(c github.Comment, appSlug string) ([]verifierFollowUp, bool, error) {
	var found []github.Marker
	for _, m := range github.TrustedMarkers(c.Author, c.Body, appSlug) {
		if m.Kind == verifyDataKind {
			found = append(found, m)
		}
	}
	if len(found) == 0 {
		return nil, false, nil
	}
	if len(found) > 1 {
		return nil, false, fmt.Errorf("verify data in comment %d: %d verify-data markers, not one", c.ID, len(found))
	}
	m := found[0]
	if v := m.Fields["v"]; v != verifyDataVersion {
		return nil, false, fmt.Errorf("verify data in comment %d: version %q, not %s", c.ID, v, verifyDataVersion)
	}
	var raws []json.RawMessage
	if err := readMarkerData(m.Fields["data"], &raws); err != nil {
		return nil, false, fmt.Errorf("verify data in comment %d: %w", c.ID, err)
	}
	if raws == nil {
		return nil, false, fmt.Errorf("verify data in comment %d: null, not a list", c.ID)
	}
	fs := make([]verifierFollowUp, 0, len(raws))
	for i, raw := range raws {
		if string(raw) == "null" {
			return nil, false, fmt.Errorf("verify data in comment %d: candidate %d is null", c.ID, i+1)
		}
		f, err := wholeCandidate(raw)
		if err != nil {
			return nil, false, fmt.Errorf("verify data in comment %d: candidate %d: %w", c.ID, i+1, err)
		}
		fs = append(fs, f)
	}
	return fs, true, nil
}

// candidateFields are a candidate's fields, as its JSON names them.
var candidateFields = []string{"title", "scope", "scenario", "likelihood", "impact"}

// wholeCandidate reads raw, one entry of a verify-data marker's array, as a
// whole candidate (SPEC §5): an object with exactly candidateFields as its
// keys, in their case, each a string on one line that isn't blank
// (oneLine), as checkFollowUps passed it. A missing field, another key, a
// key in another case, a value that isn't a string, null among them, and an
// empty, whitespace-only or multi-line one are each an error, naming the
// field and not its text.
func wholeCandidate(raw json.RawMessage) (verifierFollowUp, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return verifierFollowUp{}, fmt.Errorf("not an object: %w", err)
	}
	for key := range fields {
		if !slices.Contains(candidateFields, key) {
			return verifierFollowUp{}, fmt.Errorf("the key %q isn't a candidate's field", key)
		}
	}
	values := make(map[string]string, len(candidateFields))
	for _, name := range candidateFields {
		v, ok := fields[name]
		if !ok {
			return verifierFollowUp{}, fmt.Errorf("no %s", name)
		}
		if string(v) == "null" {
			return verifierFollowUp{}, fmt.Errorf("the %s is null, not a string", name)
		}
		var text string
		if err := json.Unmarshal(v, &text); err != nil {
			return verifierFollowUp{}, fmt.Errorf("the %s: %w", name, err)
		}
		if !oneLine(text) {
			return verifierFollowUp{}, fmt.Errorf("the %s is empty, blank or more than one line", name)
		}
		values[name] = text
	}
	return verifierFollowUp{
		Title: values["title"], Scope: values["scope"], Scenario: values["scenario"],
		Likelihood: values["likelihood"], Impact: values["impact"],
	}, nil
}
