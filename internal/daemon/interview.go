package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// The interviewer's outcomes.
const (
	outcomeQuestions = "questions"
	outcomeSpec      = "spec"
	outcomeTyped     = "typed"
	// outcomeUnchanged is only for the clarifying after a discussion hold
	// (#189, SPEC §6.4): nothing in the discussion changes the issue, so it
	// goes back to its origin.
	outcomeUnchanged = "unchanged"
	// The interviewer's plan outcome is outcomePlan, the planner's name
	// for a plan, as outcomeQuestions is both stages' question round. It's
	// only for the clarifying after a discussion hold from planning,
	// plan-review or planned (ivPlanOrigin), on an epic or a story (#294):
	// the spec stands, but its plan changes, so the issue goes to
	// planning, with the message as the planner's notes.

	// outcomeTask is a bug's, or an owner task's, body in the SPEC §11.2
	// template, once nothing open blocks it (SPEC §9.1): the App rewrites
	// the body as the task, and it goes to ready. At the clarifying after a
	// discussion hold, it's also any task's or bug's whose body the
	// discussion changes (SPEC §6.4).
	outcomeTask = "task"
	// outcomeHuman is a human task's body in the SPEC §9.3 template, only at
	// the clarifying after a discussion hold, when the discussion changes
	// the owner's action (SPEC §6.4, §9.1): the App rewrites the body, and
	// it goes back to needs-human.
	outcomeHuman = "human"
	// outcomeSettings is a settings request's changes (SPEC §4, §9.1): a key and
	// its new value, or a reset to main's value, each, and a message at
	// most. It's for an issue that may get a spec, or a settings request
	// back at clarifying, and it gets no spec: its draft is rendered
	// (renderSettingsDraft) for the owner's approval.
	outcomeSettings = "settings"
)

// interviewOutput is the interviewer's structured output, as
// internal/agent/schemas/interviewer.json gives it. It's one flat object,
// and checkInterview matches its parts to its outcome.
type interviewOutput struct {
	Outcome   string              `json:"outcome"`
	Type      *interviewType      `json:"type,omitempty"`
	Message   string              `json:"message,omitempty"`
	Questions []interviewQuestion `json:"questions,omitempty"`
	Spec      *interviewSpec      `json:"spec,omitempty"`
	Task      *interviewTask      `json:"task,omitempty"`
	// Human is a human task's fields, in the implementer's hand-off's shape,
	// its "Done when" one line of text, which handoffTask converts to a
	// human task's, as for a hand-off.
	Human *implementerHandoffFields `json:"human,omitempty"`
	// Settings is a settings outcome's changes, in order (outcomeSettings).
	Settings []interviewSetting `json:"settings,omitempty"`
}

// interviewSetting is one change of a settings outcome: Key, a dotted key,
// set to Value, one line of YAML, or with Reset back to main's value.
type interviewSetting struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
	Reset bool   `json:"reset,omitempty"`
}

// interviewType is the type the interviewer sets, and why.
type interviewType struct {
	Value  string `json:"value"`
	Reason string `json:"reason"`
}

// interviewQuestion is one question of a round. Its options are
// Recommended, then Others. Kind is the interviewer's and the planner's
// class of it, kindDirection or kindImplementation (SPEC §9.1), and "" on
// the implementer's and the verifier's, which aren't classed.
type interviewQuestion struct {
	Kind        string          `json:"kind,omitempty"`
	Text        string          `json:"text"`
	Blocks      []int           `json:"blocks"`
	Recommended interviewOption `json:"recommended"`
	Others      []string        `json:"others"`
}

// A question's kinds (SPEC §9.1). A direction question is what is built,
// for whom, scope, user-visible behaviour, or a trade-off the owner cares
// about; it's posted. An implementation question is everything else: its
// recommended option decides it, recorded under the body's Decisions
// heading (decidedLine), and it's never posted.
const (
	kindDirection      = "direction"
	kindImplementation = "implementation"
)

// kindMeaning says what each kind is, for the preambles (SPEC §12).
const kindMeaning = "A `direction` question is what is built, for whom, scope, user-visible behaviour, " +
	"or a trade-off the owner cares about, such as cost or security posture; an `implementation` question is everything else."

// questionKinds is the interviewer's and the planner's preamble line on
// the kinds (SPEC §12), but on a bug or a task (ivTaskKinds).
const questionKinds = "Each question has a `kind`. Only `direction` questions are posted; each `implementation` question is decided " +
	"by its `recommended` option and recorded under the issue's Decisions heading with its `why`, " +
	"so a round needs at least one `direction` question. The owner answers in plain words or with a 👍 that takes every recommended option. " +
	kindMeaning

// ivTaskKinds is questionKinds on a bug or a task, whose round is the
// owner's direction round for the work, so it has no implementation
// question (checkKinds).
const ivTaskKinds = "This round is the owner's direction round for the work, so every question is `direction`; " +
	"decide anything else yourself and write it into the task. " + kindMeaning

// directionQuestions are qs's direction questions, in order: those a
// round posts.
func directionQuestions(qs []interviewQuestion) []interviewQuestion {
	var dir []interviewQuestion
	for _, q := range qs {
		if q.Kind == kindDirection {
			dir = append(dir, q)
		}
	}
	return dir
}

// interviewOption is a question's recommended option.
type interviewOption struct {
	Text string `json:"text"`
	Why  string `json:"why"`
}

// interviewSpec is the spec's sections (SPEC §11.1).
type interviewSpec struct {
	Problem            string              `json:"problem"`
	Goals              []string            `json:"goals"`
	OutOfScope         []string            `json:"out_of_scope"`
	UsersAndFlows      string              `json:"users_and_flows"`
	Constraints        []string            `json:"constraints"`
	AcceptanceCriteria []string            `json:"acceptance_criteria"`
	Decisions          []interviewDecision `json:"decisions"`
}

// interviewTask is a task's sections (SPEC §11.2), as a plan's task has
// them: its scope, without the scope: prefix, then the body's sections.
// The daemon writes the header and the headings (renderTask).
type interviewTask struct {
	Scope              string   `json:"scope"`
	Context            string   `json:"context"`
	Change             string   `json:"change"`
	AcceptanceCriteria []string `json:"acceptance_criteria"`
	DefinitionOfDone   []string `json:"definition_of_done"`
	TestPlan           string   `json:"test_plan"`
}

// interviewDecision is one Decisions line. Answer is a–d or free for an
// answer, superseded (Summary is the later question's ID) or dropped
// (Summary is why), or "" for a decision made without asking, whose
// Question is "". By and Round are "" and 0 when nobody answered.
type interviewDecision struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
	Summary  string `json:"summary"`
	By       string `json:"by"`
	Round    int    `json:"round"`
}

// decodeInterview decodes a run's output. A field the types don't have is
// an error (decodeCause).
func decodeInterview(raw json.RawMessage) (interviewOutput, error) {
	var out interviewOutput
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&out); err != nil {
		return interviewOutput{}, decodeCause("the interviewer's", err)
	}
	return out, nil
}

// interviewFacts is what checkInterview checks an output against.
type interviewFacts struct {
	Issue        int
	MaxQuestions int  // loop.max_questions_per_round
	MayType      bool // the interviewer may set the type (SPEC §4)
	Untyped      bool // the issue has no type, so a spec must set one
	// Rounds is the question count of each round so far: Rounds[0] is
	// round 1's. A round is asked as round len(Rounds)+1.
	Rounds []int
	// Trusted is the logins with trusted comments on the issue, and those
	// whose 👍 answered a round (roundAnswerLogins): the only ones a
	// decision may name.
	Trusted []string
	Notify  []string // config's notify, for the cc line
	// Origin is the stage the issue was at before its first discussion
	// hold, while it's at the clarifying after one (ivHoldOrigin), or "".
	// Only then may the interviewer return unchanged, and not when it's
	// clarifying itself: the issue is there already. Only after a hold
	// from planning, plan-review or planned may it return plan.
	Origin state.Stage
	// Class is the issue's class (state.ClassOf), or 0 if it has none the
	// table knows. Only an epic or a story may get plan, and a story with
	// a parent (ClassStory) gets no spec and no typed outcome (SPEC §4,
	// §9.1): its body is its parent's plan item. Only a bug, or a task the
	// owner filed, before ready (state.NewBugOrOwnerTask), or a task or a
	// bug at the clarifying after a hold, may get task, and only a human
	// task at the clarifying after a hold may get human. A bug or a task
	// gets no type (ivTaskClasses): its runs write its task.
	Class state.Class
	// Scopes is config's scopes, the only ones a task may have (SPEC
	// §11.3).
	Scopes []string
	// Parent and Priority are a task's header's (SPEC §11.2), as
	// renderTask writes them: the parent, "#N", "owner/repo#N" or "none"
	// (taskParent), and the priority, such as "p2". Scope is the issue's
	// scope label's name (scopeOf), or "", which a human task's header
	// names (humanHeader).
	Parent, Priority, Scope string
	// Check is a human task's "Done when" check, from its origin marker
	// (state.Origin.Check), which its rewrite keeps (renderHuman), and
	// BlocksOn the issue its "Why it blocks" names when it blocks none
	// (humanBlocksOn).
	Check    state.Check
	BlocksOn int
	// Options is the option count of each question asked whose round
	// comment reads back (ivWordingOptions), so a decision's letter must
	// name one of its options (#229). A question missing from it may be
	// answered a to d, as its comment may not read back.
	Options map[questionID]int
	// Unclassed is set for the implementer's and the verifier's questions,
	// which have no kind, so checkQuestions skips the kind rules.
	Unclassed bool
	// Main is the config on main, whose value of a key a settings draft's
	// reset names (settingsMainValues), for the draft's length.
	Main *config.Config
}

// The rules checkInterview enforces. Each failure names one.
const (
	ruleOutcome            = "outcome"
	ruleQuestionCount      = "question-count"
	ruleBlocks             = "blocks"
	ruleOptions            = "options"
	ruleOneLine            = "one-line"
	ruleTypeAllowed        = "type-allowed"
	ruleTypeValue          = "type-value"
	ruleSpecType           = "spec-type"
	ruleCriteria           = "criteria"
	ruleDecisionQuestion   = "decision-question"
	ruleDecisionAnswer     = "decision-answer"
	ruleDecisionBy         = "decision-by"
	ruleDecisionRound      = "decision-round"
	ruleDecisionSuperseded = "decision-superseded"
	ruleDecisionDropped    = "decision-dropped"
	ruleDecisionCoverage   = "decision-coverage"
	ruleLength             = "length"
	ruleUnchanged          = "unchanged"
	rulePlan               = "plan"
	ruleParentStory        = "parent-story"
	ruleTask               = "task"
	ruleSection            = "section"
	ruleHuman              = "human"
	ruleKind               = "kind"
	ruleDirection          = "direction"
	ruleSettings           = "settings"
)

// ruleError is an output that breaks a rule.
type ruleError struct {
	Rule, Detail string
}

func (e *ruleError) Error() string { return "rule " + e.Rule + ": " + e.Detail }

// maxText is GitHub's limit on a comment or body, in characters. textRoom
// is kept free of it for the markers, the revision text and a dirty note
// that go with the rendered text.
const (
	maxText  = 65536
	textRoom = 1024
)

// checkInterview checks out against f after the schema (SPEC §9.1's
// Checks, and §11.1's Decisions rules). Its error joins a *ruleError for every rule
// broken. Nothing may be written from an output that fails.
func checkInterview(out interviewOutput, f interviewFacts) error {
	var errs []error
	fail := func(rule, format string, args ...any) {
		errs = append(errs, &ruleError{Rule: rule, Detail: fmt.Sprintf(format, args...)})
	}
	switch out.Outcome {
	case outcomeQuestions:
		if out.Spec != nil || out.Task != nil || out.Human != nil || out.Message != "" || len(out.Questions) == 0 {
			fail(ruleOutcome, "a question round has questions, and a type at most")
		}
		checkQuestions(out.Questions, f, fail)
	case outcomeSpec:
		if out.Spec == nil || out.Task != nil || out.Human != nil || len(out.Questions) > 0 {
			fail(ruleOutcome, "a spec has a spec, and a type and a message at most")
		}
		if out.Spec != nil {
			checkSpec(*out.Spec, f, fail)
		}
		if f.Untyped && out.Type == nil {
			fail(ruleSpecType, "a spec on an issue with no type sets it to epic or story")
		}
	case outcomeTyped:
		if out.Type == nil || out.Spec != nil || out.Task != nil || out.Human != nil || out.Message != "" || len(out.Questions) > 0 {
			fail(ruleOutcome, "typed has a type and nothing else")
		}
	case outcomeUnchanged:
		if out.Type != nil || out.Spec != nil || out.Task != nil || out.Human != nil || len(out.Questions) > 0 {
			fail(ruleOutcome, "unchanged has a message at most")
		}
		if f.Origin == "" || f.Origin == state.Clarifying {
			fail(ruleUnchanged, "unchanged is only for the clarifying after a discussion hold from another stage")
		}
	case outcomePlan:
		if out.Type != nil || out.Spec != nil || out.Task != nil || out.Human != nil || len(out.Questions) > 0 || strings.TrimSpace(out.Message) == "" {
			fail(ruleOutcome, "plan has a message and nothing else")
		}
		if !ivPlanOrigin(f.Origin) || f.Class&(state.ClassEpic|state.AnyStory) == 0 {
			fail(rulePlan, "plan is only for an epic or a story at the clarifying after a discussion hold from planning, plan-review or planned")
		}
	case outcomeTask:
		if out.Task == nil || out.Type != nil || out.Spec != nil || out.Human != nil || out.Message != "" || len(out.Questions) > 0 {
			fail(ruleOutcome, "task has a task and nothing else")
		}
		if f.Class&state.NewBugOrOwnerTask == 0 && (f.Origin == "" || f.Class&state.AnyTask == 0) {
			fail(ruleTask, "task is only for a bug, or a task the owner filed, before it has been at ready, "+
				"or for a task or a bug at the clarifying after a discussion hold")
		}
		if out.Task != nil {
			checkTask(*out.Task, f, fail)
		}
	case outcomeHuman:
		checkHuman(out, f, fail)
	case outcomeSettings:
		checkSettings(out, f, fail)
	default:
		fail(ruleOutcome, "unknown outcome %q", out.Outcome)
	}
	if out.Outcome != outcomeSettings && out.Settings != nil {
		fail(ruleOutcome, "only a settings outcome has settings")
	}
	if f.Class == state.ClassStory && (out.Outcome == outcomeSpec || out.Outcome == outcomeTyped) {
		fail(ruleParentStory, "a story with a parent gets only questions, unchanged or plan, never %s", out.Outcome)
	}
	if t := out.Type; t != nil {
		switch {
		case !f.MayType:
			fail(ruleTypeAllowed, "the interviewer may not set this issue's type")
		case out.Outcome != outcomeTyped && f.Class&ivTaskClasses != 0:
			// A typed outcome on a bug or a task is only the replay of its own
			// typing, which Check's ivStillRuns lets through alone (SPEC §4).
			fail(ruleTypeAllowed, "a bug or a task keeps its type: the interviewer writes its task, and never sets a type on it")
		}
		if !oneLine(t.Reason) {
			fail(ruleOneLine, "the type's reason")
		}
		if bugOrTask := t.Value == "bug" || t.Value == "task"; out.Outcome == outcomeTyped && !bugOrTask {
			fail(ruleTypeValue, "typed sets bug or task, not %q", t.Value)
		} else if out.Outcome != outcomeTyped && t.Value != "epic" && t.Value != "story" {
			fail(ruleTypeValue, "a %s output sets epic or story, not %q", out.Outcome, t.Value)
		}
	}
	texts, err := renderedTexts(out, f)
	if err != nil {
		fail(ruleHuman, "the human task doesn't render: %v", err)
	}
	for _, t := range texts {
		if n := textLen(t.text); n > maxText-textRoom {
			fail(ruleLength, "the %s is %d characters, over %d", t.what, n, maxText-textRoom)
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("check interviewer output: %w", errors.Join(errs...))
}

// checkTask checks a task's sections (SPEC §9.1's Checks): every section
// filled, at least one acceptance criterion and one line of the definition
// of done, each one line, and a scope from f.Scopes, as a plan's task's
// scope is checked (SPEC §11.3), by the planner's rule, ruleScope. The
// body's length is renderedTexts'.
func checkTask(t interviewTask, f interviewFacts, fail func(string, string, ...any)) {
	for _, s := range []struct{ name, text string }{{"context", t.Context}, {"change", t.Change}, {"test plan", t.TestPlan}} {
		if strings.TrimSpace(s.text) == "" {
			fail(ruleSection, "the task's %s is empty", s.name)
		}
	}
	if len(t.AcceptanceCriteria) == 0 {
		fail(ruleCriteria, "a task has at least one acceptance criterion")
	}
	if len(t.DefinitionOfDone) == 0 {
		fail(ruleSection, "the task's definition of done is empty")
	}
	for _, list := range [][]string{t.AcceptanceCriteria, t.DefinitionOfDone} {
		for _, item := range list {
			if !oneLine(item) {
				fail(ruleOneLine, "list item %q", item)
			}
		}
	}
	if !slices.Contains(f.Scopes, t.Scope) {
		fail(ruleScope, "the task's scope %q isn't on the list", t.Scope)
	}
}

// checkHuman is checkInterview's rules for a human outcome, as
// checkHandoff's are for the implementer's hand-off: it has a human task
// and nothing else (rule outcome); only a human task at the clarifying
// after a discussion hold gets one (rule human), and only while the check
// on its origin marker reads, as its "Done when" names the check
// (humanDoneWhen); and every field of SPEC §9.3's template is filled, at
// least one step and one link included, each one line (checkHumanTask,
// rule human-task or one-line). The body's length is renderedTexts'.
func checkHuman(out interviewOutput, f interviewFacts, fail func(string, string, ...any)) {
	if out.Human == nil || out.Type != nil || out.Spec != nil || out.Task != nil || out.Message != "" || len(out.Questions) > 0 {
		fail(ruleOutcome, "human has a human task and nothing else")
	}
	if f.Class != state.ClassHumanTask || f.Origin == "" {
		fail(ruleHuman, "human is only for a human task at the clarifying after a discussion hold")
	}
	if f.Check.Kind == state.CheckUnreadable {
		fail(ruleHuman, "the check on the human task's origin marker can't be read, so its Done when can't be written")
	}
	if out.Human != nil {
		checkHumanTask("the human task", handoffTask(*out.Human), false, fail)
	}
}

// checkSettings is checkInterview's rules for a settings outcome (SPEC
// §9.1's Checks): it has settings, and a message at most (rule outcome);
// only an issue that may get a spec, or a settings request, gets one, never
// a bug, a task, a human task or a story with a parent (ivOutcomes); and it
// has at least one entry, each with its own key, a dotted key
// (config.ValidKey), and either a value on one line or a reset, never both
// (rule settings), as the draft's marker holds them
// (state.SettingsDraftMarker). A key no override may set passes: the
// request is listed as the owner made it, and issuedog refuses it. The
// draft's length is renderedTexts'.
func checkSettings(out interviewOutput, f interviewFacts, fail func(string, string, ...any)) {
	if out.Type != nil || out.Spec != nil || out.Task != nil || out.Human != nil || len(out.Questions) > 0 {
		fail(ruleOutcome, "settings has settings, and a message at most")
	}
	if f.Class&(ivTaskClasses|state.ClassStory) != 0 {
		fail(ruleSettings, "settings is only for an issue that may get a spec, or a settings request")
	}
	if len(out.Settings) == 0 {
		fail(ruleSettings, "settings has at least one entry")
	}
	seen := map[string]bool{}
	for i, s := range out.Settings {
		at := "entry " + strconv.Itoa(i+1)
		if err := config.ValidKey(s.Key); err != nil {
			fail(ruleSettings, "%s: %v", at, err)
		}
		if seen[s.Key] {
			fail(ruleSettings, "%s: key %q is listed already", at, s.Key)
		}
		seen[s.Key] = true
		switch {
		case s.Reset && s.Value != "":
			fail(ruleSettings, "%s: %s has both a value and a reset", at, s.Key)
		case s.Reset:
		case !oneLine(s.Value):
			fail(ruleSettings, "%s: %s's value isn't one line of YAML, nor is it a reset", at, s.Key)
		}
	}
}

// checkQuestions checks a round's questions, qs (SPEC §9.1's Checks): all
// of them, posted or not, within f.MaxQuestions. Unless f.Unclassed, each
// has a kind, the round has a direction question, as only those are
// posted, and on a bug or a task every question is direction, as its
// round is the owner's direction round for the work.
func checkQuestions(qs []interviewQuestion, f interviewFacts, fail func(string, string, ...any)) {
	if len(qs) > f.MaxQuestions {
		fail(ruleQuestionCount, "%d questions, over the limit of %d", len(qs), f.MaxQuestions)
	}
	if !f.Unclassed {
		checkKinds(qs, f.Class, fail)
	}
	for i, q := range qs {
		at := "question " + strconv.Itoa(i+1)
		if len(q.Blocks) == 0 {
			fail(ruleBlocks, "%s blocks nothing", at)
		}
		if len(q.Others) == 0 || len(q.Others) > 3 {
			fail(ruleOptions, "%s has %d options, not 2 to 4", at, len(q.Others)+1)
		}
		ivWordingDuplicates(at, append([]string{q.Recommended.Text}, q.Others...), fail)
		for _, s := range append([]string{q.Text, q.Recommended.Text, q.Recommended.Why}, q.Others...) {
			if !oneLine(s) {
				fail(ruleOneLine, "%s: %q", at, s)
			}
		}
	}
}

// checkKinds checks qs's kinds on an issue of class, as checkQuestions
// says.
func checkKinds(qs []interviewQuestion, class state.Class, fail func(string, string, ...any)) {
	for i, q := range qs {
		switch {
		case q.Kind != kindDirection && q.Kind != kindImplementation:
			fail(ruleKind, "question %d has kind %q, not direction or implementation", i+1, q.Kind)
		case q.Kind == kindImplementation && class&ivTaskClasses != 0:
			fail(ruleDirection, "question %d is implementation, but a bug's or a task's round is the owner's direction round "+
				"for the work, so every question is direction: decide the rest and write it into the task", i+1)
		}
	}
	if len(qs) > 0 && len(directionQuestions(qs)) == 0 {
		fail(ruleDirection, "a round has at least one direction question, as only those are posted")
	}
}

// ivWordingDuplicates fails rule options for each of a question's options,
// opts, in order, the recommended one first, that is the same as an
// earlier one (#229): the same text once case is ignored, leading and
// trailing space is dropped and each run of spaces is one space. at names
// the question.
func ivWordingDuplicates(at string, opts []string, fail func(string, string, ...any)) {
	for j, o := range opts {
		for k := range j {
			if strings.EqualFold(strings.Join(strings.Fields(opts[k]), " "), strings.Join(strings.Fields(o), " ")) {
				fail(ruleOptions, "%s: option %c is the same as option %c, %q", at, rune('a'+j), rune('a'+k), opts[k])
				break
			}
		}
	}
}

func checkSpec(s interviewSpec, f interviewFacts, fail func(string, string, ...any)) {
	if len(s.AcceptanceCriteria) == 0 {
		fail(ruleCriteria, "a spec has at least one acceptance criterion")
	}
	for _, list := range [][]string{s.Goals, s.OutOfScope, s.Constraints, s.AcceptanceCriteria} {
		for _, item := range list {
			if !oneLine(item) {
				fail(ruleOneLine, "list item %q", item)
			}
		}
	}
	answered := map[questionID]bool{}
	for i, d := range s.Decisions {
		at := "decision " + strconv.Itoa(i+1)
		if d.Question == "" {
			if d.Answer != "" || d.By != "" || d.Round != 0 {
				fail(ruleDecisionAnswer, "%s: a decision made without asking has no answer, by or round", at)
			}
			if !oneLine(d.Summary) {
				fail(ruleOneLine, "%s: %q", at, d.Summary)
			}
			continue
		}
		q, ok := parseQuestionID(d.Question)
		if !ok || !q.askedBy(f.Rounds) {
			fail(ruleDecisionQuestion, "%s: %s wasn't asked", at, d.Question)
			continue
		}
		answered[q] = true
		switch d.Answer {
		case "a", "b", "c", "d", "free":
			if n, ok := f.Options[q]; ok && d.Answer != "free" && int(d.Answer[0]-'a') >= n {
				fail(ruleDecisionAnswer, "%s: %s had %d options, a to %c, so it has no option %q", at, d.Question, n, rune('a'+n-1), d.Answer)
			}
			if !oneLine(d.Summary) {
				fail(ruleOneLine, "%s: %q", at, d.Summary)
			}
			if !slices.ContainsFunc(f.Trusted, func(l string) bool { return strings.EqualFold(l, d.By) }) {
				fail(ruleDecisionBy, "%s: %q has no trusted comment on the issue, nor a 👍 that answered a round", at, d.By)
			}
			if d.Round < q.round || d.Round > len(f.Rounds) {
				fail(ruleDecisionRound, "%s: round %d isn't from %d to %d", at, d.Round, q.round, len(f.Rounds))
			}
			continue
		case "superseded":
			if later, ok := parseQuestionID(d.Summary); !ok || !later.askedBy(f.Rounds) || later.round <= q.round {
				fail(ruleDecisionSuperseded, "%s: %s isn't superseded by %q, a question asked in a later round", at, d.Question, d.Summary)
			}
		case "dropped":
			if strings.TrimSpace(d.Summary) == "" {
				fail(ruleDecisionDropped, "%s: %s is dropped with no reason", at, d.Question)
			} else if !oneLine(d.Summary) {
				fail(ruleOneLine, "%s: %q", at, d.Summary)
			}
		default:
			fail(ruleDecisionAnswer, "%s: unknown answer %q", at, d.Answer)
			continue
		}
		if d.By != "" || d.Round != 0 {
			fail(ruleDecisionAnswer, "%s: a %s question has no by or round", at, d.Answer)
		}
	}
	var missing []string
	for r, n := range f.Rounds {
		for i := 1; i <= n; i++ {
			if q := (questionID{r + 1, i}); !answered[q] {
				missing = append(missing, q.String())
			}
		}
	}
	if len(missing) > 0 {
		fail(ruleDecisionCoverage, "%s asked but not in decisions", strings.Join(missing, ", "))
	}
}

// rendered is a text an output renders to, and what it is.
type rendered struct{ what, text string }

// renderedTexts is what out renders to under f. Its error is a human
// task's that doesn't render, for any cause but an unreadable check, which
// renders nothing, as checkHuman refuses it.
func renderedTexts(out interviewOutput, f interviewFacts) ([]rendered, error) {
	if out.Outcome == outcomeUnchanged {
		return []rendered{{"comment", renderUnchanged(out, f.Origin, "", f.Notify)}}, nil
	}
	if out.Outcome == outcomePlan {
		return []rendered{{"comment", renderPlanChange(out, f.Notify)}}, nil
	}
	if out.Outcome == outcomeTask {
		if out.Task == nil {
			return nil, nil
		}
		return []rendered{{"body", renderTask(*out.Task, f.Parent, f.Priority)}}, nil
	}
	if out.Outcome == outcomeHuman {
		// It names no issue the task blocks here, which a few characters of
		// textRoom cover, as its apply reads them (ivHumanBlocks).
		if out.Human == nil || f.Check.Kind == state.CheckUnreadable {
			return nil, nil
		}
		body, err := renderHuman(*out.Human, f.Check, humanHeader(f.Parent, f.Scope, f.Priority), nil, f.BlocksOn, f.Notify)
		if err != nil {
			return nil, fmt.Errorf("render the human task: %w", err)
		}
		return []rendered{{"body", body}}, nil
	}
	if out.Outcome == outcomeSettings {
		texts := []rendered{{"revision comment", discCC(renderSettingsNote(out), f.Notify)}}
		// A reset's line names main's value, as applySettings renders it,
		// so a long one, such as a list's, counts too (#1166). A draft
		// whose marker an entry breaks renders no body: checkSettings
		// fails it already.
		if body, err := renderSettingsDraft(out.Settings, settingsMainValues(f.Main, out.Settings)); err == nil {
			texts = append(texts, rendered{"body", body})
		}
		return texts, nil
	}
	if out.Outcome != outcomeSpec {
		posted := out
		posted.Questions = directionQuestions(out.Questions)
		return []rendered{{"comment", renderQuestions(posted, f.Issue, len(f.Rounds)+1, roundReplyThumb, f.Notify)}}, nil
	}
	texts := []rendered{{"revision comment", discCC(renderSpecNote(out), f.Notify)}}
	if out.Spec != nil {
		texts = append(texts, rendered{"body", renderSpec(*out.Spec)})
	}
	return texts, nil
}

// textLen is text's length in UTF-16 code units, which is never less than
// its length in characters, however GitHub counts them.
func textLen(text string) int {
	n := 0
	for _, r := range text {
		n += max(utf16.RuneLen(r), 1)
	}
	return n
}

// oneLine reports whether s is one line that isn't blank.
func oneLine(s string) bool {
	return !strings.ContainsAny(s, "\r\n") && strings.TrimSpace(s) != ""
}

// questionID is the ID Q<round>.<n> of a round's nth question.
type questionID struct{ round, n int }

var questionIDRE = regexp.MustCompile(`^Q([1-9][0-9]*)\.([1-9][0-9]*)$`)

func parseQuestionID(s string) (questionID, bool) {
	m := questionIDRE.FindStringSubmatch(s)
	if m == nil {
		return questionID{}, false
	}
	r, err := strconv.Atoi(m[1])
	if err != nil {
		return questionID{}, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil {
		return questionID{}, false
	}
	return questionID{r, n}, true
}

func (q questionID) askedBy(rounds []int) bool {
	return q.round <= len(rounds) && q.n <= rounds[q.round-1]
}

func (q questionID) String() string { return fmt.Sprintf("Q%d.%d", q.round, q.n) }

// The line a round ends with (SPEC §9.1): an interviewer's or a planner's
// round takes a 👍 as its recommended options too (SPEC §9.2), an
// implementer's or a verifier's plain words only.
const (
	roundReplyThumb = "Reply in plain words, in one comment, or react 👍 to this comment to take every recommended option."
	roundReplyPlain = "Reply in plain words, in one comment."
)

// renderQuestions renders a question round of out, as round round on issue
// (SPEC §9.1): the type line first when out sets a type, then the
// questions with the recommended option first and the reply line, then the
// cc line for notify (SPEC §9). A typed output renders as the type
// line and the cc line. A question's text goes inside the App's bold, so
// it's escaped for it first (ivWordingStrong). The recommended option's
// text holds no recommendedSep (recommendedText), so the first one on its
// line is always the one before its why.
func renderQuestions(out interviewOutput, issue, round int, reply string, notify []string) string {
	var parts []string
	if t := out.Type; t != nil {
		parts = append(parts, renderTypeLine(*t))
	}
	if len(out.Questions) > 0 {
		lines := []string{fmt.Sprintf("### Questions for #%d (round %d)", issue, round)}
		for i, q := range out.Questions {
			blocks := make([]string, len(q.Blocks))
			for j, b := range q.Blocks {
				blocks[j] = "#" + strconv.Itoa(b)
			}
			lines = append(lines, "", fmt.Sprintf("**%d. %s** Blocks: %s", i+1, inline(ivWordingStrong(q.Text)), strings.Join(blocks, ", ")),
				"   a. "+recommendedText(q.Recommended.Text)+recommendedSep+inline(q.Recommended.Why))
			for j, o := range q.Others {
				lines = append(lines, "   "+string(rune('b'+j))+". "+inline(o))
			}
		}
		parts = append(parts, strings.Join(append(lines, "", reply), "\n"))
	}
	return github.Escape(strings.Join(append(parts, ccLines(notify)...), "\n\n"))
}

// recommendedSep is what a round's recommended option line has between
// the option's text and its why (SPEC §9.1).
const recommendedSep = " (recommended): "

// recommendedText is the recommended option's text t, inline, with the "("
// of each recommendedSep in it backslash-escaped, so it reads as typed but
// holds no recommendedSep: AnswerByReaction cuts the line at the first one
// (#956).
func recommendedText(t string) string {
	return strings.ReplaceAll(inline(t), recommendedSep, ` \`+recommendedSep[1:])
}

// renderSpec renders s as the issue body, in the SPEC §11.1 template.
func renderSpec(s interviewSpec) string {
	decisions := make([]string, len(s.Decisions))
	for i, d := range s.Decisions {
		q, summary := inline(d.Question), inline(d.Summary)
		switch d.Answer {
		case "":
			decisions[i] = "- Added, not asked: " + summary
		case "superseded":
			decisions[i] = "- " + q + " → superseded by " + summary
		case "dropped":
			decisions[i] = "- " + q + " → dropped: " + summary
		default:
			answer := inline(d.Answer)
			if answer == "free" {
				answer = "free text"
			}
			decisions[i] = fmt.Sprintf("- %s → %s: %s (%s, round %d)", q, answer, summary, inline(d.By), d.Round)
		}
	}
	return github.Escape(strings.Join([]string{
		"## Problem\n\n" + block(s.Problem),
		"## Goals\n\n" + bullets(s.Goals),
		"## Out of scope\n\n" + bullets(s.OutOfScope),
		"## Users and flows\n\n" + block(s.UsersAndFlows),
		"## Constraints\n\n" + bullets(s.Constraints),
		"## Acceptance criteria\n\n" + bullets(s.AcceptanceCriteria),
		"## Decisions\n\n" + orNone(strings.Join(decisions, "\n")),
	}, "\n\n"))
}

// renderTask renders t as the issue body, in the SPEC §11.2 template: the
// header, with parent, t's scope and pri, then the sections a plan's task
// has (taskSections), escaped. parent is the header's text for the
// issue's parent (taskParent), and t's scope is one from the list
// (checkTask), so neither is agent text.
func renderTask(t interviewTask, parent, pri string) string {
	header := fmt.Sprintf("**Parent:** %s   **Scope:** scope:%s   **Priority:** %s", parent, inline(t.Scope), pri)
	return github.Escape(strings.Join(append([]string{header},
		taskSections(t.Context, t.Change, t.AcceptanceCriteria, t.DefinitionOfDone, t.TestPlan)...), "\n\n"))
}

// renderHuman renders h, a human outcome's fields, as a human task's body
// (SPEC §9.3), escaped, without its origin marker, as humanBody writes one
// from a plan: header, the task's first line (humanHeader), then the
// template's fields (humanFields), each filled, then the cc line for
// notify. "Why it blocks" names blocks, the open issues it blocks, or
// blocksOn when it blocks none (humanWhyBlocks, humanBlocksOn), then h's
// reason. "Done when" is h's text for a plain-text one, the zero check, or
// else the daemon's sentence on check, the one its origin marker keeps
// (humanDoneWhen), which a check of a kind it doesn't know is an error of.
func renderHuman(h implementerHandoffFields, check state.Check, header string, blocks []int, blocksOn int, notify []string) (string, error) {
	t := handoffTask(h)
	done, err := humanDoneWhen(t.DoneWhen.Text, check)
	if err != nil {
		return "", fmt.Errorf("its done when: %w", err)
	}
	fields := humanFields(t, humanWhyBlocks(t.WhyBlocks, blocks, blocksOn), done)
	return github.Escape(strings.Join(append([]string{header, fields}, ccLines(notify)...), "\n\n")), nil
}

// humanHeader is a human task's first line, as its rewrite writes it (SPEC
// §9.3, §11.2): its parent (taskParent), its scope, the scope:* label's
// name (scopeOf), escaped, or "none", and its priority, such as "p2".
func humanHeader(parent, scope, pri string) string {
	sc := "none"
	if scope != "" {
		sc = "scope:" + inline(scope)
	}
	return fmt.Sprintf("**Parent:** %s   **Scope:** %s   **Priority:** %s", parent, sc, pri)
}

// humanBlocksOn is the issue a human task's "Why it blocks" names when it
// blocks no open issue (humanWhyBlocks): its parent, in this repo, or else
// the task itself, as a hand-off names its task (renderHandoff).
func humanBlocksOn(s *github.Snapshot) int {
	if s.Parent != 0 && s.ParentRepo == "" {
		return s.Parent
	}
	return s.Number
}

// taskParent is a task's header's parent for s (SPEC §11.2): "#N", or
// "owner/repo#N" for a parent in another repo, or "none".
func taskParent(s *github.Snapshot) string {
	switch {
	case s.Parent == 0:
		return "none"
	case s.ParentRepo != "":
		return s.ParentRepo + "#" + strconv.Itoa(s.Parent)
	}
	return "#" + strconv.Itoa(s.Parent)
}

// renderTypeLine is the line naming the type t sets, and why, that starts
// the comment of an output that sets one (SPEC §9.1).
func renderTypeLine(t interviewType) string {
	return "Type: " + inline(t.Value) + ", because " + lowerFirst(inline(t.Reason))
}

// renderSpecNote renders the text of a spec's revision comment, before the
// revision: the type line when out sets a type, out's message, and the
// decisions made without asking. The cc line goes after the revision
// (PostRevision).
func renderSpecNote(out interviewOutput) string {
	var parts, added []string
	if t := out.Type; t != nil {
		parts = append(parts, renderTypeLine(*t))
	}
	if strings.TrimSpace(out.Message) != "" {
		parts = append(parts, block(out.Message))
	}
	if out.Spec != nil {
		for _, d := range out.Spec.Decisions {
			if d.Question == "" {
				added = append(added, d.Summary)
			}
		}
	}
	if len(added) > 0 {
		parts = append(parts, "Added, not asked:\n\n"+bullets(added))
	}
	return github.Escape(strings.Join(parts, "\n\n"))
}

// renderUnchanged renders an unchanged outcome's comment (#189): that the
// discussion changed nothing, so the issue goes back to origin, or for a
// task held at in-progress, whose run the hold dropped, to ready
// (resumeTo, SPEC §6.4), then standing, the App's line on a revision that
// still stands, if any, then out's message, then the cc line for notify
// when the issue waits on the owner there, at a review stage or at
// needs-human.
func renderUnchanged(out interviewOutput, origin state.Stage, standing string, notify []string) string {
	parts := []string{fmt.Sprintf("Nothing in the discussion during the hold changes this issue, so it goes back to `%s`.", origin)}
	if to := resumeTo(origin); to != origin {
		parts[0] = fmt.Sprintf("Nothing in the discussion during the hold changes this issue. The hold from `%s` dropped the task's run, "+
			"so it goes back to `%s`.", origin, to)
	}
	if standing != "" {
		parts = append(parts, standing)
	}
	if strings.TrimSpace(out.Message) != "" {
		parts = append(parts, block(out.Message))
	}
	if origin == state.SpecReview || origin == state.PlanReview || origin == state.NeedsHuman {
		parts = append(parts, ccLines(notify)...)
	}
	return github.Escape(strings.Join(parts, "\n\n"))
}

// renderPlanChange renders a plan outcome's comment (#294): that the
// discussion changes the plan, so the issue goes to planning, then out's
// message, then that the planner posts a new plan for the owner's 👍,
// then the cc line for notify.
func renderPlanChange(out interviewOutput, notify []string) string {
	parts := []string{
		"The discussion during the hold changes this issue's plan, but not its spec, so it goes to `planning`.",
		block(out.Message),
		"The planner reads these notes and the discussion, and posts a new plan for your 👍.",
	}
	return github.Escape(strings.Join(append(parts, ccLines(notify)...), "\n\n"))
}

func ccLines(notify []string) []string {
	if len(notify) == 0 {
		return nil
	}
	return []string{"cc @" + strings.Join(notify, " @")}
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "None."
	}
	return s
}

// Agent text is made safe to post with these. github.Escape does markers.
var (
	// atEntityRE is an HTML entity for "@", which GitHub may mention on.
	atEntityRE = regexp.MustCompile(`(?i)&(?:#0*64|#x0*40|commat);`)
	// tagRE starts an HTML tag, comment or declaration. Inline, it could
	// add a heading or hide what follows, and at the start of a line it
	// starts an HTML block that could swallow the template's headings.
	tagRE = regexp.MustCompile(`<([A-Za-z/!?])`)
	// container is the block quote, list item and footnote definition
	// markers before a line's text: GFM's containers, any of which may hold
	// a heading, a fence or a setext underline.
	container = `(?:[ \t]*(?:>|[-*+][ \t]|\d{1,9}[.)][ \t]|\[\^[^\]]*\]:))*[ \t]*`
	headingRE = regexp.MustCompile(`^(` + container + `)#{1,2}([ \t]|$)`)
	taskRE    = regexp.MustCompile(`^(` + container + `(?:[-*+]|\d{1,9}[.)])[ \t]+)\[[ \txX]\](?:[ \t]+|$)`)
	// breakRE is a line a CommonMark parser could read as a code fence or
	// a setext heading's underline, at any indent and in any container.
	// Its second group starts at the character block escapes.
	breakRE = regexp.MustCompile("^(" + container + ")(`{3,}|~{3,}|=+[ \t]*$|-+[ \t]*$)")
	// fenceRE is the only fence block keeps: one at column 0, outside any
	// container, whose info string has no backtick if it's a backtick
	// fence. CommonMark reads such a line as a fence wherever block meets
	// it, since block escapes every other fence and HTML block.
	fenceRE = regexp.MustCompile("^(?:(`{3,})[^`]*|(~{3,}).*)$")
)

// defuse puts a zero-width space after each "@", or HTML entity for one,
// that isn't followed by a space or the end of text, so agent text can't
// mention anyone (SPEC §9).
func defuse(text string) string {
	parts := strings.Split(atEntityRE.ReplaceAllString(text, "@"), "@")
	for i := 1; i < len(parts); i++ {
		if r, _ := utf8.DecodeRuneInString(parts[i]); parts[i] != "" && !unicode.IsSpace(r) && r != '\u200b' {
			parts[i] = "\u200b" + parts[i]
		}
	}
	return strings.Join(parts, "@")
}

// normalize drops every U+FEFF from text and turns each C0 control
// character, other than those in keep, into a space. GitHub's parser
// drops a BOM at the start of a document, turns NUL into U+FFFD and reads
// \v and \f as spaces in some places but not others. After this, the text
// posted is the text block reads line by line, so their line starts can't
// differ, and no pattern here has to know about those characters.
func normalize(text, keep string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\ufeff':
			return -1
		case r < 0x20 && !strings.ContainsRune(keep, r):
			return ' '
		}
		return r
	}, text)
}

// escapeBoxes backslash-escapes the "[" of every task list box in line,
// "[ ]", "[x]", "[X]" or "[\t]", wherever it is, unless a backslash is
// before it already. A box with a backslash before its "[" is never a
// checkbox, in any container or position, and reads as "[ ]".
func escapeBoxes(line string) string {
	out := make([]byte, 0, len(line))
	for i := 0; i < len(line); i++ {
		if line[i] == '[' && i+2 < len(line) && line[i+2] == ']' && strings.IndexByte(" \txX", line[i+1]) >= 0 && (i == 0 || line[i-1] != '\\') {
			out = append(out, '\\')
		}
		out = append(out, line[i])
	}
	return string(out)
}

// text is agent text on one line: normalized, with its HTML tags escaped
// and its mentions defused.
func text(s string) string {
	s = normalize(strings.ReplaceAll(s, "\r\n", " "), "\t")
	return defuse(tagRE.ReplaceAllString(strings.TrimSpace(s), "&lt;${1}"))
}

// ivWordingStrongChars are the characters ivWordingStrong escapes outside
// a code span: those that could open or close emphasis, a link or a
// strikethrough, and the backslash, so no backslash in the text can undo
// an escape, its own or the App's.
const ivWordingStrongChars = `\*_[]~`

// ivWordingStrong is raw agent text made safe to go inside the App's
// "**…**" (#229), before inline: each of ivWordingStrongChars outside a
// code span is backslash-escaped, so no "**" or other delimiter in the
// text can close the App's bold early, or open something that swallows
// its close. A code span, a backtick run that the next run of the same
// length in the text closes, as CommonMark reads it, is kept as it is:
// its text is literal, and it ends before the App's "**". Any other
// backtick run is escaped, so it can't open a span that runs past them.
// A bare URL outside a code span (ivWordingURL) keeps its
// ivWordingURLChars unescaped, so GitHub links it whole (#399).
// The text reads as typed: only its own emphasis and links don't render.
// Each U+FEFF is dropped first, as text drops it (normalize), so a URL is
// judged as it's posted, and as GitHub reads it.
func ivWordingStrong(s string) string {
	s = strings.ReplaceAll(s, "\ufeff", "")
	var b strings.Builder
	url := 0 // the end of the bare URL that s[i] is in, while i is below it
	for i := 0; i < len(s); {
		if s[i] != '`' {
			if i >= url {
				url = ivWordingURL(s, i)
			}
			if strings.IndexByte(ivWordingStrongChars, s[i]) >= 0 && (i >= url || strings.IndexByte(ivWordingURLChars, s[i]) < 0) {
				b.WriteByte('\\')
			}
			b.WriteByte(s[i])
			i++
			continue
		}
		n, end := ivWordingTicks(s, i), -1
		for j := i + n; j < len(s); {
			if s[j] != '`' {
				j++
				continue
			}
			m := ivWordingTicks(s, j)
			if m == n {
				end = j + m
				break
			}
			j += m
		}
		if end < 0 {
			b.WriteString(strings.Repeat("\\`", n))
			i += n
			continue
		}
		b.WriteString(s[i:end])
		i = end
	}
	return b.String()
}

// ivWordingURLChars are the characters of ivWordingStrongChars that a bare
// URL keeps unescaped (ivWordingStrong): GitHub would show a backslash
// before one in its link, and neither can close the App's "**". An "_" or
// "~" pairs only with its own kind, and the App's close pairs with its open
// first, which drops any "_" or "~" left open between them. The URL's "*",
// "\", "[" and "]" stay escaped, as an issue title's "[", "]" and "\" are
// (digestRenderTitle): a bare "*" can close the App's bold where a parser
// ends the link before it, and "[" and "]" can make a link or an image
// where a parser reads them before the URL, so GitHub shows those
// backslashes in its link.
const ivWordingURLChars = "_~"

// ivWordingURLRE starts a bare URL that GFM links (its "Autolinks
// (extension)"): "http://" or "https://", in any case, or "www.".
var ivWordingURLRE = regexp.MustCompile(`^(?:(?i:https?://)|www\.)`)

// ivWordingURL returns the end of the bare URL that starts at s[i], as
// GitHub's GFM links it, or 0 if none does. One starts with ivWordingURLRE:
// "http://" or "https://" where no ASCII letter is before it, and "www."
// at the start of s, or after a space, a control character, "*", "_", "~"
// or "(". Its domain must be one GFM accepts (ivWordingDomain). It runs to
// the next space, control character or "<", past any other character,
// non-ASCII spaces and DEL included: text is posted with its control
// characters as spaces (normalize), and GitHub ends a link at no other
// space. GFM then leaves trailing punctuation out of the link: each "?",
// "!", ".", ",", ":", "*", "_", "~", "'" and "\"" at the end, a ")" with
// more ")" than "(" before it, and a ";", with an "&" and the letters
// between them, if it ends those, as it ends an entity such as "&amp;". A
// URL with nothing left after its start is none.
func ivWordingURL(s string, i int) int {
	m := ivWordingURLRE.FindStringIndex(s[i:])
	if m == nil {
		return 0
	}
	start, end := i+m[1], i+m[1]
	host := start // where the domain starts: after the scheme, or at "www."
	if www := s[i] == 'w'; www {
		host = i
		if i > 0 && s[i-1] > ' ' && strings.IndexByte("*_~(", s[i-1]) < 0 {
			return 0
		}
	} else if i > 0 && ivWordingLetter(s[i-1]) {
		return 0
	}
	if !ivWordingDomain(s[host:]) {
		return 0
	}
	for end < len(s) && s[end] > ' ' && s[end] != '<' {
		end++
	}
	for end > start {
		c := s[end-1]
		switch {
		case strings.IndexByte(`?!.,:*_~'"`, c) >= 0:
			end--
			continue
		case c == ')' && strings.Count(s[i:end], ")") > strings.Count(s[i:end], "("):
			end--
			continue
		case c == ';':
			j := end - 1
			for j > start && ivWordingLetter(s[j-1]) {
				j--
			}
			if j < end-1 && j > start && s[j-1] == '&' {
				end = j - 1
			} else {
				end--
			}
			continue
		}
		break
	}
	if end == start {
		return 0
	}
	return end
}

// ivWordingDomain reports whether d starts with a domain that GitHub's GFM
// accepts in a bare URL (ivWordingURL), as ivWordingStrong posts it. Its
// first character is an ASCII letter or digit, or one that isn't ASCII, a
// space or punctuation (text posts an invalid byte as U+FFFD, which
// counts). The domain then runs over ASCII letters, digits, "-", "_", "."
// and DEL, and no "_" may be in its last two parts, split at ".". Any
// other character ends it, as one that isn't ASCII does right after the
// first. GitHub reads a "\" in a domain with the character after it, so
// the "\\" ivWordingStrong posts for a "\" ends it too, and an escaped "_"
// still counts as one.
func ivWordingDomain(d string) bool {
	if d == "" {
		return false
	}
	if r, _ := utf8.DecodeRuneInString(d); r < utf8.RuneSelf && !ivWordingAlnum(d[0]) || unicode.IsSpace(r) || unicode.IsPunct(r) {
		return false
	}
	last, prev := false, false // an "_" in the domain's last part, and in the one before it
	for _, c := range []byte(d[1:]) {
		switch {
		case c == '_':
			last = true
		case c == '.':
			prev, last = last, false
		case c == '-' || c == 0x7f || ivWordingAlnum(c):
		default:
			return !prev && !last
		}
	}
	return !prev && !last
}

// ivWordingLetter reports whether c is an ASCII letter.
func ivWordingLetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// ivWordingAlnum reports whether c is an ASCII letter or digit.
func ivWordingAlnum(c byte) bool {
	return ivWordingLetter(c) || c >= '0' && c <= '9'
}

// ivWordingTicks is the length of the backtick run that starts at s[i].
func ivWordingTicks(s string, i int) int {
	n := 0
	for i+n < len(s) && s[i+n] == '`' {
		n++
	}
	return n
}

// inline is agent text for the middle of a line: text, with its task list
// boxes escaped.
func inline(s string) string {
	return escapeBoxes(text(s))
}

// block is agent Markdown for a section, with its line breaks made "\n"
// and the rest normalized, keeping tabs. Only a fence fenceRE
// matches is kept as one, and it ends where CommonMark ends it: at a line
// of at most 3 spaces, then at least as many of its characters, then only
// spaces or tabs. A fence left open is closed, so it can't swallow what
// follows. A line inside a kept fence is code, which GitHub never
// mentions on, so it's kept as it is, apart from github.Escape. Every
// other line is defused, and cleaned as clean says.
func block(text string) string {
	var out []string
	fence := ""
	text = normalize(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text), "\t\n")
	for _, line := range strings.Split(text, "\n") {
		switch {
		case fence != "":
			if closesFence(line, fence) {
				fence = ""
			}
		case fenceRE.MatchString(line):
			m := fenceRE.FindStringSubmatch(line)
			fence, line = m[1]+m[2], defuse(line)
		default:
			line = clean(defuse(line))
		}
		out = append(out, line)
	}
	if fence != "" {
		out = append(out, fence)
	}
	return orNone(strings.TrimLeft(strings.TrimRight(strings.Join(out, "\n"), " \t\n"), "\n"))
}

// closesFence reports whether line closes a fence opened by fence, by
// CommonMark's rule. A tab counts as 4 spaces of indent, so it never does.
func closesFence(line, fence string) bool {
	t := strings.TrimLeft(line, " ")
	if len(line)-len(t) > 3 {
		return false
	}
	t = strings.TrimRight(t, " \t")
	return len(t) >= len(fence) && strings.Trim(t, fence[:1]) == ""
}

// bullets renders items as a plain "- " list, never a task list: a box
// the item starts with is stripped, and clean escapes any other.
func bullets(items []string) string {
	lines := make([]string, len(items))
	for i, s := range items {
		lines[i] = clean("- " + text(s))
	}
	return orNone(strings.Join(lines, "\n"))
}

// clean makes a line of agent Markdown outside a kept fence safe: HTML
// tags escaped, # and ## headings demoted to ###, and task list boxes
// after the line's markers stripped, until there are none. Every other
// box is escaped (escapeBoxes), wherever it is. Then a line that could be
// a fence or a setext underline gets its first such character
// backslash-escaped, so no parser reads a fence block doesn't track, or a
// heading.
func clean(line string) string {
	line = tagRE.ReplaceAllString(line, "&lt;${1}")
	for {
		next := taskRE.ReplaceAllString(headingRE.ReplaceAllString(line, "${1}###${2}"), "${1}")
		if next == line {
			break
		}
		line = next
	}
	line = escapeBoxes(line)
	if m := breakRE.FindStringSubmatchIndex(line); m != nil {
		line = line[:m[4]] + `\` + line[m[4]:]
	}
	return line
}

// lowerWords are the first words lowerFirst lowercases. Any other word may
// be a name, such as "Alice" or "GitHub", so it keeps its case.
var lowerWords = []string{"A", "An", "The", "It", "It's", "Its", "This", "That", "These", "Those", "There", "They", "Each", "Every", "Some", "Most", "All", "No", "One"}

// lowerFirst lowercases text's first word if it's one of lowerWords, so a
// reason reads on after "because".
func lowerFirst(text string) string {
	word, _, _ := strings.Cut(text, " ")
	if !slices.Contains(lowerWords, word) {
		return text
	}
	return strings.ToLower(word) + text[len(word):]
}
