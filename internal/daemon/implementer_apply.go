package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file checks and applies the implementer's results (SPEC §7.2, §12):
// its commits, which move the task to verifying with its head, its
// question round, which moves it to clarifying (SPEC §9.1), and its
// hand-off, which implementer_handoff.go checks and renders.

// The implementer's outcomes, as its schema names them.
const (
	implementerCommits  = "commits"
	implementerQuestion = "question"
	implementerHandoff  = "handoff"
)

// implementerOutput is the implementer's structured output, as
// internal/agent/schemas/implementer.json gives it. It's one flat object,
// with no conditional at its top level, so checkImplementer pairs each
// outcome with its fields (SPEC §12).
type implementerOutput struct {
	Outcome   string                    `json:"outcome"`
	Title     *implementerTitle         `json:"title,omitempty"`
	Summary   *implementerSummary       `json:"summary,omitempty"`
	Questions []interviewQuestion       `json:"questions,omitempty"`
	Handoff   *implementerHandoffFields `json:"handoff,omitempty"`
	Decisions []decisionItem            `json:"decisions,omitempty"`
}

// implementerTitle is the PR title, <Type>: <Sentence> (SPEC §11.5).
type implementerTitle struct {
	Type     string `json:"type"`
	Sentence string `json:"sentence"`
}

// String is the title as the PR gets it.
func (t implementerTitle) String() string { return t.Type + ": " + t.Sentence }

// implementerSummary is the PR's summary of the change (SPEC §11.5).
type implementerSummary struct {
	WhatChanged  string   `json:"what_changed"`
	Why          string   `json:"why"`
	TestsAdded   []string `json:"tests_added"`
	TestsUpdated []string `json:"tests_updated"`
}

// implementerHandoffFields is a hand-off's fields (SPEC §9.3), as the schema
// gives them. Kind is a human task's kind (humanKinds), which the
// implementer's schema requires and checkHandoff checks. The daemon's own
// hand-offs set it to humanKindSettings. It's "" for the interviewer's
// human task, which so has no Kind line (humanFields).
type implementerHandoffFields struct {
	Kind          string   `json:"kind,omitempty"`
	Goal          string   `json:"goal"`
	WhyBlocks     string   `json:"why_blocks"`
	Steps         []string `json:"steps"`
	Links         []string `json:"links"`
	DoneWhen      string   `json:"done_when"`
	EstimatedTime string   `json:"estimated_time"`
}

// decodeImplementer decodes a run's output. A field the types don't have
// is an error (decodeCause).
func decodeImplementer(raw json.RawMessage) (implementerOutput, error) {
	var out implementerOutput
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&out); err != nil {
		return implementerOutput{}, decodeCause("the implementer's", err)
	}
	return out, nil
}

// implementerMaxTitle is GitHub's limit on a PR title, in characters.
const implementerMaxTitle = 256

// The rules checkImplementer enforces beside the interviewer's, which it
// shares where they're the same: outcome, one-line and length.
const (
	ruleCommits    = "commits"
	ruleTitleType  = "title-type"
	ruleTitleLimit = "title-length"
	// A question is asked only on a task with a story, and only a
	// direction question (SPEC §9.1).
	ruleQuestionStory = "question-story"
	ruleQuestionClass = "question-class"
)

// implementerFacts is what checkImplementer checks an output against.
type implementerFacts struct {
	TitleTypes []string // pr.title_types
	// Head is the commit the run left (Result.Head), or "" when it made
	// none past its start.
	Head string
	// Issue is the task's number, MaxQuestions loop.max_questions_per_round
	// and Notify the config's notify, for a question round's or a hand-off's
	// comment and its cc line, so its length rule counts it as it's posted.
	Issue        int
	MaxQuestions int
	Notify       []string
	// Story is the task's story (Daemon.taskStory), or nil for none. A
	// question is asked only on a story, as its round (SPEC §9.1).
	Story *github.Snapshot
	// StoryRounds is the question count of each round of every stage on
	// the story so far (ivRoundCounts of allRounds): a question round is
	// asked there as round len(StoryRounds)+1, as nextRound numbers it.
	StoryRounds []int
}

// checkImplementer checks out against f after the schema. Its error joins
// a *ruleError for every rule broken, and nothing may be written from an
// output that fails. Each outcome is paired with its fields here, as the
// schema has no conditional at its top level (SPEC §12):
//   - commits has a title and a summary, and no questions or hand-off. It
//     needs commits past the run's start, a title type on pr.title_types,
//     exactly as written, and a title on one line within GitHub's limit,
//     and its comment, its text (renderCommits), its pr-text marker
//     (commitsData) and its decisions marker together, within maxText
//     less textRoom.
//   - question has questions, and no title, summary or hand-off. It needs
//     a story, and every question marked direction. Its questions follow
//     the interviewer's question rules (checkQuestions), and its comment on
//     the story (renderStoryRound), with its decisions marker, fits within
//     maxText less textRoom.
//   - handoff has a hand-off, and no title, summary or questions. Every
//     field of the hand-off is filled, as a human task's (checkHandoff),
//     and its comment (renderHandoff), with its decisions marker, is
//     within maxText less textRoom.
//
// With any outcome, its decisions follow checkDecisions.
func checkImplementer(out implementerOutput, f implementerFacts) error {
	var errs []error
	fail := func(rule, format string, args ...any) {
		errs = append(errs, &ruleError{Rule: rule, Detail: fmt.Sprintf(format, args...)})
	}
	switch out.Outcome {
	case implementerCommits:
		checkCommits(out, f, fail)
	case implementerQuestion:
		checkImplementerQuestion(out, f, fail)
	case implementerHandoff:
		checkHandoff(out, f, fail)
	default:
		fail(ruleOutcome, "unknown outcome %q", out.Outcome)
	}
	checkDecisions(out.Decisions, fail)
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("check implementer output: %w", errors.Join(errs...))
}

// checkCommits is checkImplementer's rules for a commits outcome.
func checkCommits(out implementerOutput, f implementerFacts, fail func(string, string, ...any)) {
	if out.Title == nil {
		fail(ruleOutcome, "commits has a title")
	}
	if out.Summary == nil {
		fail(ruleOutcome, "commits has a summary")
	}
	if out.Questions != nil {
		fail(ruleOutcome, "commits has no questions")
	}
	if out.Handoff != nil {
		fail(ruleOutcome, "commits has no hand-off")
	}
	if f.Head == "" {
		fail(ruleCommits, "no commits past the run's start")
	}
	if t := out.Title; t != nil {
		if !slices.Contains(f.TitleTypes, t.Type) {
			fail(ruleTitleType, "the PR title's type %q isn't one of pr.title_types, %s", t.Type, strings.Join(f.TitleTypes, ", "))
		}
		if !oneLine(t.Type) || !oneLine(t.Sentence) {
			fail(ruleOneLine, "the PR title %q", t.String())
		}
		if n := textLen(t.String()); n > implementerMaxTitle {
			fail(ruleTitleLimit, "the PR title is %d characters, over %d", n, implementerMaxTitle)
		}
	}
	if out.Title != nil && out.Summary != nil {
		data, err := commitsData(*out.Title, *out.Summary)
		if err != nil {
			fail(ruleLength, "%v", err)
		} else if n := textLen(renderCommits(*out.Title, *out.Summary, f.Head)) + textLen(data) + decisionsLen(out.Decisions); n > maxText-textRoom {
			fail(ruleLength, "the comment is %d characters, over %d", n, maxText-textRoom)
		}
	}
}

// commitsData is the pr-text marker of a commits outcome's move, as
// Transition writes it after the transition marker. checkCommits measures
// it with renderCommits' text, so the comment checked is the comment
// posted.
func commitsData(title implementerTitle, sum implementerSummary) (string, error) {
	m, err := prTextMarker(title, sum)
	if err != nil {
		return "", fmt.Errorf("the comment's %w", err)
	}
	data, err := github.FormatMarker(m)
	if err != nil {
		return "", fmt.Errorf("the comment's pr-text marker: %w", err)
	}
	return data, nil
}

// checkImplementerQuestion is checkImplementer's rules for a question
// outcome, as the interviewer's question round has them (SPEC §9.1).
func checkImplementerQuestion(out implementerOutput, f implementerFacts, fail func(string, string, ...any)) {
	if len(out.Questions) == 0 {
		fail(ruleOutcome, "question has questions")
	}
	if out.Title != nil {
		fail(ruleOutcome, "question has no title")
	}
	if out.Summary != nil {
		fail(ruleOutcome, "question has no summary")
	}
	if out.Handoff != nil {
		fail(ruleOutcome, "question has no hand-off")
	}
	story := 0
	if f.Story == nil {
		fail(ruleQuestionStory, "the task has no story, so it asks no question: decide by the simplest sound option, and record it in decisions")
	} else {
		story = f.Story.Number
	}
	for i, q := range out.Questions {
		if q.Kind != kindDirection {
			fail(ruleQuestionClass, "question %d is %q, not direction: decide it by the simplest sound option, and record it in decisions", i+1, q.Kind)
		}
	}
	checkQuestions(out.Questions, interviewFacts{MaxQuestions: f.MaxQuestions, Unclassed: true}, fail)
	text := renderStoryRound(out.Questions, story, len(f.StoryRounds)+1, f.Issue, implementerAgent, f.Notify)
	if n := textLen(text) + decisionsLen(out.Decisions); n > maxText-textRoom {
		fail(ruleLength, "the question round's comment is %d characters, over %d", n, maxText-textRoom)
	}
}

// facts are what checkImplementer holds r's output to: the config's
// pr.title_types, loop.max_questions_per_round and notify, the run's head,
// the task's number, and its story, if any, with the rounds of every stage
// on it so far. It reads only what step 1 left (Daemon.taskStory).
func (im *Implementer) facts(ctx context.Context, r Result) (implementerFacts, error) {
	c := im.Daemon.Config
	f := implementerFacts{
		TitleTypes:   c.PR.TitleTypes,
		Head:         r.Head,
		Issue:        r.S.Number,
		MaxQuestions: int(c.Loop.MaxQuestionsPerRound),
		Notify:       c.Notify,
	}
	story, dirt, err := im.Daemon.taskStory(ctx, r.S)
	if err != nil {
		return implementerFacts{}, err
	}
	if story != nil {
		f.Story = story
		f.StoryRounds = ivRoundCounts(allRounds(story, im.Daemon.Step.AppSlug, dirt.Has))
	}
	return f, nil
}

// Check checks r's output after its schema (checkImplementer): a broken
// rule is a failed attempt, with nothing written. A read that fails while
// finding the task's story is a *checkReadError, so the result is applied
// again on the next pass.
func (im *Implementer) Check(ctx context.Context, r Result) error {
	out, err := decodeImplementer(r.Output)
	if err != nil {
		return fmt.Errorf("check implementer run %s: %w", r.RunID, err)
	}
	f, err := im.facts(ctx, r)
	if err != nil {
		return &checkReadError{fmt.Errorf("the implementer's facts on #%d: %w", r.S.Number, err)}
	}
	return checkImplementer(out, f)
}

// renderCommits renders the comment of a commits outcome, on the move to
// verifying, in a fixed format: the head the run committed, the PR title,
// then the summary under the PR's headings (SPEC §11.5), the agent's text
// escaped (text, block). The head is git's, so it's the App's text.
func renderCommits(title implementerTitle, sum implementerSummary, head string) string {
	var tests []string
	for _, t := range sum.TestsAdded {
		tests = append(tests, "- added: "+inline(t))
	}
	for _, t := range sum.TestsUpdated {
		tests = append(tests, "- updated: "+inline(t))
	}
	return github.Escape(strings.Join([]string{
		"The implementer committed `" + head + "`.",
		"**PR title:** " + inline(title.Type) + ": " + inline(title.Sentence),
		"## What changed\n\n" + block(sum.WhatChanged),
		"## Why\n\n" + block(sum.Why),
		"## Tests\n\n" + orNone(strings.Join(tests, "\n")),
	}, "\n\n"))
}

// implementerTriggers are the triggers of the implementer's moves, by the
// stage each moves a task to from in-progress (SPEC §7.2).
var implementerTriggers = map[state.Stage]state.Trigger{
	state.Verifying:  state.TriggerImplemented,
	state.Clarifying: state.TriggerImplementerQuestion,
	state.NeedsHuman: state.TriggerImplementerBlocked,
}

// verifierTriggers are the triggers of the verifier's moves, by the stage
// each moves a task to from verifying (SPEC §7.2), and of the PR step's
// move to pr-open on its pass, which is keyed by the pass's run (prMove),
// so a verifier's apply that finds it written finishes it too (runMoved).
// A person's head's move to pr-open, on person-pushed, keyed by the
// pass's run (personPass) or by the request_changes' (personChanges), is
// finished the same way: a move written already only has its labels
// finished (Transition), which reads no row, so pr-open's one trigger
// stands for both rows.
var verifierTriggers = map[state.Stage]state.Trigger{
	state.InProgress: state.TriggerFindings,
	state.NeedsHuman: state.TriggerAttemptCap,
	state.Clarifying: state.TriggerVerifierQuestion,
	state.PROpen:     state.TriggerVerified,
}

// runMoved returns the move r's run wrote on an issue in state is, as a
// Move to finish (Transition): to the stage its marker names, on that
// move's trigger among triggers, the stage's own, whichever outcome it was.
// It reports false if no transition marker carries the run's key.
func runMoved(is state.Issue, r Result, triggers map[state.Stage]state.Trigger) (Move, bool) {
	for _, m := range is.Markers {
		if m.Kind == "transition" && m.Fields["run"] == r.RunID {
			to := state.Stage(m.Fields["to"])
			return r.Move(to, triggers[to]), true
		}
	}
	return Move{}, false
}

// Apply writes r's result, which Check passed, on r.S, as r.Move's move,
// keyed by the run, with seen= and the run's model=, effort= and ran=:
//   - commits: in-progress → verifying on implemented, with head=, the
//     run's head (Result.Head), attempt=, the run's number in its round
//     (Result.Attempt), and its comment renderCommits', with the pr-text
//     marker after the transition marker (prTextMarker), which keeps the
//     title and the summary for the task's PR (SPEC §11.5).
//   - question: first the round on the task's story (askOnStory), the
//     next of every stage's there (nextRound, SPEC §9.1); then the task's
//     in-progress → clarifying on implementer-question, with story= and
//     round=, and no questions=, so the task's own rounds don't count it,
//     and its comment linking the story's round (renderTaskAsked). A story
//     not at planned, with no round of the run's on it, makes the apply
//     wait for a later pass (errApplyWaits), the task still at
//     in-progress.
//   - handoff: in-progress → needs-human on implementer-blocked, and its
//     comment the hand-off (renderHandoff), ending in the cc line.
//
// Each move with decisions carries their decisions marker last, which the
// issue body's Decisions section reads (DecisionsVisit). One without has
// none, and its comment is as it was.
//
// Each write is checked first, so it can run again after a crash part way
// (SPEC §5.2). Once the run's move is written, it only finishes the move's
// labels (Transition), at the stage the move put the issue at, whichever
// outcome it was (runMoved). Nothing is rendered from output that
// fails checkImplementer.
func (im *Implementer) Apply(ctx context.Context, a *Applier, r Result) error {
	wrap := func(err error) error {
		return fmt.Errorf("apply implementer run %s on %s/%s#%d: %w", r.RunID, a.Owner, a.Repo, r.S.Number, err)
	}
	is := state.Derive(r.S, a.AppSlug, r.Dirt.Has)
	if m, moved := runMoved(is, r, implementerTriggers); moved {
		logr.Debugf("%s/%s#%d: run %s's move is written already, so only its labels are left", a.Owner, a.Repo, r.S.Number, r.RunID)
		if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
			return wrap(err)
		}
		return nil
	}
	out, err := decodeImplementer(r.Output)
	if err != nil {
		return wrap(err)
	}
	f, err := im.facts(ctx, r)
	if err != nil {
		return wrap(err)
	}
	if err := checkImplementer(out, f); err != nil {
		return wrap(err)
	}
	if out.Outcome == implementerQuestion {
		// The story is read again, as the task is, before its move.
		story, err := a.Client.Snapshot(ctx, a.Owner, a.Repo, f.Story.Number)
		if err != nil {
			return wrap(err)
		}
		dirt, err := a.Dirty(ctx, story, im.Daemon.Step.Trust)
		if err != nil {
			return wrap(err)
		}
		sis := state.Derive(story, a.AppSlug, dirt.Has)
		if key := (state.Key{Field: "run", ID: r.RunID}); !sis.Moved(key) && sis.Stage != state.Planned {
			logr.Infof("%s/%s#%d: run %s's question waits for its story #%d, at %s, to be at %s", a.Owner, a.Repo, r.S.Number, r.RunID, story.Number, sis.Stage, state.Planned)
			return wrap(fmt.Errorf("story #%d is at %s, not %s: %w", story.Number, sis.Stage, state.Planned, errApplyWaits))
		}
		round, err := askOnStory(ctx, a, story, dirt, r, out.Questions, implementerAgent, f.Notify)
		if err != nil {
			return wrap(err)
		}
		m := r.Move(state.Clarifying, state.TriggerImplementerQuestion)
		if m.Fields == nil {
			m.Fields = map[string]string{}
		}
		m.Fields[fieldStory], m.Fields["round"] = strconv.Itoa(story.Number), strconv.Itoa(round)
		m.Text = renderTaskAsked(story.Number, round, implementerAgent)
		if m.Markers, err = withDecisions(m.Markers, out.Decisions); err != nil {
			return wrap(err)
		}
		logr.Infof("%s/%s#%d: run %s asked round %d on story #%d, moving to %s", a.Owner, a.Repo, r.S.Number, r.RunID, round, story.Number, state.Clarifying)
		if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
			return wrap(err)
		}
		return nil
	}
	if out.Outcome == implementerHandoff {
		m := r.Move(state.NeedsHuman, state.TriggerImplementerBlocked)
		m.Text = renderHandoff(handoffIntro, *out.Handoff, f.Issue, f.Notify)
		if m.Markers, err = withDecisions(m.Markers, out.Decisions); err != nil {
			return wrap(err)
		}
		logr.Infof("%s/%s#%d: run %s hands off an owner action, moving to %s", a.Owner, a.Repo, r.S.Number, r.RunID, state.NeedsHuman)
		if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
			return wrap(err)
		}
		return nil
	}
	m := r.Move(state.Verifying, state.TriggerImplemented)
	if m.Fields == nil {
		m.Fields = map[string]string{}
	}
	m.Fields["head"] = r.Head
	if r.Attempt > 0 {
		// The round's count lives on this move and the findings move, so a
		// restart reads it back (SPEC §8.3).
		m.Fields[fieldAttempt] = strconv.Itoa(r.Attempt)
	}
	m.Text = renderCommits(*out.Title, *out.Summary, r.Head)
	data, err := prTextMarker(*out.Title, *out.Summary)
	if err != nil {
		return wrap(err)
	}
	m.Markers = append(m.Markers, data)
	if m.Markers, err = withDecisions(m.Markers, out.Decisions); err != nil {
		return wrap(err)
	}
	logr.Infof("%s/%s#%d: run %s committed %s, moving to %s", a.Owner, a.Repo, r.S.Number, r.RunID, r.Head, state.Verifying)
	if err := a.Transition(ctx, r.S, r.Dirt.Has, m); err != nil {
		return wrap(err)
	}
	return nil
}
