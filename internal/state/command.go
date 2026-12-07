package state

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/mertenvg/issuedog/internal/github"
)

// Command is a comment whose first line is a command (SPEC §9.2), such as
// "/priority p1".
type Command struct {
	// Name is the word after the slash, in lower case. It may name no
	// command; see Check.
	Name string
	// Arg is the rest of the first line, trimmed.
	Arg string
	// Text is everything after the name, later lines included, trimmed:
	// /revise's notes.
	Text string
}

var commandRE = regexp.MustCompile(`^/([A-Za-z][A-Za-z0-9_-]*)(.*)$`)

// ParseCommand reads body's first line as a command: a slash, a word, and
// any argument, else it reports false. A word glued to more text, as in
// "/approve." or "/usr/bin", is plain words, and so is a known command that
// takes no argument followed by more words, as in "/hold this for now"
// (SPEC §9.2). An unknown word followed by a space, as in "/frobnicate x",
// is a command that Check rejects.
func ParseCommand(body string) (Command, bool) {
	line, rest, _ := strings.Cut(strings.TrimSpace(body), "\n")
	m := commandRE.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil || m[2] != "" && m[2][0] != ' ' && m[2][0] != '\t' {
		return Command{}, false
	}
	name := strings.ToLower(m[1])
	arg := strings.TrimSpace(m[2])
	if _, known := commands[name]; known && arg != "" && !slices.Contains(takesArg, name) {
		return Command{}, false
	}
	return Command{Name: name, Arg: arg, Text: strings.TrimSpace(arg + "\n" + rest)}, true
}

// OpensWithCommand returns the command name body's first word is, ignoring
// case and the punctuation around it, as in "/approve, thanks" or
// "Approve, thanks", and whether it is one. A path such as "/usr/bin" names
// none.
func OpensWithCommand(body string) (name string, ok bool) {
	line, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	f := strings.Fields(line)
	if len(f) == 0 {
		return "", false
	}
	word := strings.ToLower(strings.TrimFunc(f[0], func(r rune) bool { return !unicode.IsLetter(r) }))
	if _, known := commands[word]; !known {
		return "", false
	}
	return word, true
}

// Why Check rejects a command.
var (
	ErrUnknownCommand = errors.New("unknown command")
	ErrBadArgument    = errors.New("bad argument")
	ErrWrongStage     = errors.New("wrong stage")
)

// commands are the known commands, each with the stages it applies at. Nil
// means any stage.
var commands = map[string][]Stage{
	"approve": {SpecReview, PlanReview}, "revise": {SpecReview, PlanReview}, "done": {NeedsHuman},
	"hold": nil, "resume": nil, "priority": nil, "model": nil, "effort": nil,
	// A code owner's answer to a flag, or a way past triage (SPEC §6.2,
	// §9.2): /track admits the issue, and /ignore leaves it to people.
	"track": {Intake}, "ignore": {Intake},
}

// CommandStages returns the stages the command name applies at, nil for
// any stage, and whether name is one of the known commands, as the
// reader's list of them gives them (SPEC §9.2).
func CommandStages(name string) ([]Stage, bool) {
	stages, known := commands[name]
	return slices.Clone(stages), known
}

// waits are the commands that would move the issue (SPEC §6.4). Posted while
// the issue is held, they wait (Waits). /resume isn't one: it applies at
// once, and so do /hold, which moves only an issue that isn't held, and the
// commands that set a label. A 👍 on a revision waits too, as only an issue at
// spec-review reads it.
var waits = []string{"approve", "revise", "done", "track", "ignore"}

// Waits reports whether c waits on an issue in state is: it would move the
// issue (waits), which is held, or at the clarifying after a hold
// (AfterHold). Such a command is neither applied nor rejected then: once
// the issue is at another stage, it goes through its usual checks, such as
// a revision's hash (SPEC §7.4). One posted before the hold waits too, as
// step 1 holds the issue before it handles commands. A command the
// interviewer handled at the clarifying after a hold is named by its
// marker's cmd (#189), so it's processed, and never reaches this.
func (c Command) Waits(is Issue) bool {
	return slices.Contains(waits, c.Name) && (is.Stage == Held || is.AfterHold())
}

// AfterHold reports whether is is at the clarifying after a hold (SPEC
// §6.4): its latest transition, the one that put it at clarifying, carries
// an origin, an open stage other than held. The move out of the hold
// carries it, and so does every marker written at that clarifying (SPEC
// §5), so it holds until the issue moves on. A move to
// clarifying for any other reason, such as /revise, carries none.
func (is Issue) AfterHold() bool {
	if is.Stage != Clarifying {
		return false
	}
	for i := len(is.Markers) - 1; i >= 0; i-- {
		m := is.Markers[i]
		if _, bounds := RoundBound(m, 0); !bounds {
			continue
		}
		o := Stage(m.Fields["origin"])
		return o.Open() && o != Held
	}
	return false
}

// takesArg are the commands that take an argument.
var takesArg = []string{"revise", "priority", "model", "effort"}

var priorityRE = regexp.MustCompile(`^p[0-3]$`)

// Check returns why c doesn't apply at stage, or nil. The error wraps
// ErrUnknownCommand, ErrBadArgument or ErrWrongStage, and reads as the reason
// in a rejection reply.
func (c Command) Check(stage Stage) error {
	stages, known := commands[c.Name]
	switch {
	case !known:
		return fmt.Errorf("%w `/%s`: the commands are `/approve`, `/revise <text>`, `/hold`, `/resume`, `/priority pN`, "+
			"`/model [verifier] <name>`, `/effort [verifier] <level>`, `/done`, `/track` and `/ignore`", ErrUnknownCommand, c.Name)
	case c.Name == "revise" && c.Text == "":
		return fmt.Errorf("%w: `/revise` needs the notes to send back", ErrBadArgument)
	case c.Name == "priority" && !priorityRE.MatchString(c.Arg):
		return fmt.Errorf("%w: `/priority` takes p0, p1, p2 or p3", ErrBadArgument)
	case c.Name == "model" && !c.setting():
		return fmt.Errorf("%w: `/model` takes a model name, or `verifier` and a model name", ErrBadArgument)
	case c.Name == "effort" && !c.setting():
		return fmt.Errorf("%w: `/effort` takes an effort level, or `verifier` and an effort level", ErrBadArgument)
	case stages != nil && !slices.Contains(stages, stage):
		names := make([]string, len(stages))
		for i, s := range stages {
			names[i] = "`" + string(s) + "`"
		}
		return fmt.Errorf("%w: `/%s` applies only at %s, and this issue is at `%s`", ErrWrongStage, c.Name, strings.Join(names, " or "), stage)
	}
	return nil
}

// Setting returns the value a /model or /effort command sets, and whether it
// sets it for the verifier's runs: "/model verifier opus" sets opus for them,
// and "/model opus" for the others (SPEC §9.2). "verifier" is
// matched in any case. For an argument of any other shape, which Check
// rejects, value is "".
func (c Command) Setting() (value string, verifier bool) {
	switch f := strings.Fields(c.Arg); {
	case len(f) == 1 && !strings.EqualFold(f[0], "verifier"):
		return f[0], false
	case len(f) == 2 && strings.EqualFold(f[0], "verifier"):
		return f[1], true
	}
	return "", false
}

// setting reports whether c's argument is a value, or "verifier" and a value.
func (c Command) setting() bool {
	v, _ := c.Setting()
	return v != ""
}

// Inputs are s's input to the next stage run, oldest first: comments that
// counts accepts as trusted input, posted above is.Round, that aren't
// commands, that no cmd or reply marker names, and that no reading found
// only a command or ambiguous (ReadNoInput). At clarifying, those are
// this round's answers (SPEC §9.2), after the revision
// request that sent the spec back, if one did, as the notes (SPEC §7.4). At
// planning, they are comments posted after the approval, or after the
// revision request that sent the plan back, if one did, as the notes, first
// (SPEC §7.4), and the answers to the planner's round. A hold keeps the
// round it came in (HeldStack.Seen), so after one they include what was
// posted while the issue was held, and the notes (Notes). It's only right
// after a successful daemon Step.Run on s, which posts a lost reply again:
// without it, a 👎'd command edited into plain text would be listed.
func (is Issue) Inputs(s *github.Snapshot, counts func(github.Comment) bool) []github.Comment {
	if is.Stage != Clarifying && is.Stage != Planning {
		return nil
	}
	notes := is.Notes()
	var in []github.Comment
	for _, c := range s.Comments {
		if _, cmd := ParseCommand(c.Body); counts(c) && (c.ID == notes || c.ID > is.Round && !cmd && !is.Keys[CmdKey(c.ID)] && !is.ReadNoInput(c.ID)) {
			in = append(in, c)
		}
	}
	return in
}

// Notes returns the ID of the comment whose revision request sent the spec or
// the plan back, if the latest transition did so, keyed by the comment: from
// spec-review to clarifying, read at clarifying, or from plan-review to
// planning, read at planning (SPEC §7.4). It looks through a hold at that
// stage, which keeps the round (SPEC §5): through the move into held, any
// held → held marker, and the move back to the stage that keeps the round
// (heldStackThrough). A reply marker naming the comment, as for an edit made
// after it was used, drops it. Otherwise, or while the issue is at any other
// stage, as while held, it returns 0.
func (is Issue) Notes() int64 {
	var last github.Marker
	for _, m := range is.Markers {
		if _, sets := RoundBound(m, 0); sets && !heldStackThrough(last, m) {
			last = m
		}
	}
	key := last.Fields["cmd"]
	id, ok := Key{"cmd", key}.Comment()
	if !ok || Stage(last.Fields["to"]) != is.Stage || !sendsBack(Stage(last.Fields["from"]), Stage(last.Fields["to"])) {
		return 0
	}
	for _, m := range is.Markers {
		if m.Kind == "reply" && m.Fields["cmd"] == key {
			return 0
		}
	}
	return id
}

// sendsBack reports whether a move from from to to sends a revision back
// (SPEC §7.4): the spec from spec-review to clarifying, or the plan from
// plan-review to planning.
func sendsBack(from, to Stage) bool {
	return (from == SpecReview && to == Clarifying) || (from == PlanReview && to == Planning)
}
