package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file is the 👍 on the latest interviewer or planner round, which
// answers it with each question's recommended option (SPEC §9.1, §9.2).

// roundAnswerMove reports whether m is a round's answer by 👍
// (AnswerByReaction): a transition from a stage to itself, keyed by a
// reaction, cmd=r<reaction id>, carrying answered=<round>.
func roundAnswerMove(m github.Marker) bool {
	return m.Kind == "transition" && strings.HasPrefix(m.Fields["cmd"], "r") && m.Fields["answered"] != "" &&
		m.Fields["from"] != "" && m.Fields["from"] == m.Fields["to"]
}

// roundAnswerLogins returns the by= of s's clean round answers by 👍
// (roundAnswerMove), each once, ignoring case: the people a decision may
// name for the questions their 👍 answered, though they posted no comment.
// dirty is as for state.Derive.
func roundAnswerLogins(s *github.Snapshot, appSlug string, dirty func(int64) bool) []string {
	var logins []string
	for _, c := range s.Comments {
		if dirty(c.ID) {
			continue
		}
		for _, m := range github.TrustedMarkers(c.Author, c.Body, appSlug) {
			if by := m.Fields["by"]; roundAnswerMove(m) && by != "" {
				logins = withLogins(logins, []string{by})
			}
		}
	}
	return logins
}

// withLogins is logins with each of more it doesn't have, ignoring case,
// added in order.
func withLogins(logins, more []string) []string {
	for _, l := range more {
		if !slices.ContainsFunc(logins, func(x string) bool { return strings.EqualFold(x, l) }) {
			logins = append(logins, l)
		}
	}
	return logins
}

// roundAnswerOf returns is's latest transition, looking through holds the
// issue went back from (ivHoldLatest), and its comment's text with the
// App's markers stripped, if it's a round's answer by 👍
// (roundAnswerMove), and false otherwise.
func roundAnswerOf(s *github.Snapshot, is state.Issue) (github.Marker, string, bool) {
	m := ivHoldLatest(is, false)
	if !roundAnswerMove(m) {
		return github.Marker{}, "", false
	}
	for i, x := range is.Markers {
		if x.Kind == "transition" && x.Fields["cmd"] == m.Fields["cmd"] {
			id, _ := is.MarkerComment(i)
			return m, ivStripMarkers(waitBody(s, id)), true
		}
	}
	return m, "", true
}

// roundAnswerSection is input.md's first section when the latest move is
// a round's answer by 👍 (roundAnswerOf): who answered which round, and
// that move's comment, which names each option taken. It's "" otherwise.
func roundAnswerSection(s *github.Snapshot, is state.Issue) string {
	m, text, ok := roundAnswerOf(s, is)
	if !ok {
		return ""
	}
	// Not ivSection, which would capitalise the login.
	return fmt.Sprintf("## %s's 👍 on round %s took every recommended option\n\n%s", ivLogin(m.Fields["by"]), m.Fields["answered"], ivFenced(text))
}

// roundAnswerLabel is the label of an input posted after the latest move,
// m, a round's answer by 👍, during a hold the issue left if during is
// set.
func roundAnswerLabel(m github.Marker, during bool) string {
	label := fmt.Sprintf("posted after %s's 👍 answered round %s", ivLogin(m.Fields["by"]), m.Fields["answered"])
	if during {
		label += ", while the issue was on hold"
	}
	return label
}

// AnswerByReaction returns the reaction trigger for Step.Reactions that
// answers the latest interviewer or planner round by 👍 (SPEC §9.1, §9.2),
// taking each question's recommended option, a. It acts only on an open
// issue at clarifying whose latest transition, looking through a hold the
// issue went back from (ivHoldLatest), is an interviewer round, or at
// planning a planner round, with a round and a question count: the 👍s on
// that round's clean comment are read, and the earliest by a user trust
// trusts, not a bot (firstTrustedThumb), is taken. Until then, and at any
// other stage, nothing is read, so a 👍 on an earlier round, or one
// removed once it was applied, changes nothing.
//
// A trusted answer in words already above the round's bound, the next
// run's input (trustedInputs), answers the round instead: read in the same
// pass as the 👍, or while that answer's run is under way. The 👍 then
// writes nothing, as its move's seen would put the answer below the bound,
// out of the run's input, and its decisions could contradict it. Once the
// run's result is applied, the round is no longer the latest transition.
//
// The round's questions are read back from its comment (waitQuestions):
// one that doesn't read back, as after a format change, is logged and
// nothing is written. Otherwise each question's answer is recorded under
// the body's Decisions heading (RecordDecisions, thumbLine), then the
// issue moves from its stage to itself on round-answered, keyed by the
// 👍, cmd=r<reaction id>, with answered=<round>, by=<login> and seen the
// newest comment read (newestRead), and the round move's origin, if any,
// so the clarifying after a hold stays one (ivHoldOrigin). The move is an
// entry, so the interviewer or the planner runs next. Each write is checked
// first, so a replay after a crash between the two writes the move alone.
// A 👍 the table can't apply is reported once by Transition (SPEC §5.3),
// then only logged; an issue of a type ClassOf doesn't know is only
// logged: the §4 type error will report it.
func AnswerByReaction(trust github.Trust) func(ctx context.Context, a *Applier, s *github.Snapshot, d Dirt) error {
	return func(ctx context.Context, a *Applier, s *github.Snapshot, d Dirt) error {
		if s.Closed {
			return nil
		}
		is := state.Derive(s, a.AppSlug, d.Has)
		round, n, ok := roundAsked(is)
		if !ok {
			return nil
		}
		isRound, asker := ivRoundMove, interviewerAgent
		if is.Stage == state.Planning {
			isRound, asker = planRoundMove, plannerAgent
		}
		m := ivHoldLatest(is, true)
		var comment int64
		for _, r := range questionRounds(s, a.AppSlug, d.Has, isRound) {
			if r.Number == round {
				comment = r.Comment
			}
		}
		if comment == 0 {
			return nil
		}
		if _, err := state.ClassOf(is.Item); err != nil {
			logr.Debugf("%s/%s#%d: no answer by 👍: %v", a.Owner, a.Repo, s.Number, err)
			return nil
		}
		first, err := roundThumb(ctx, a, trust, s, round, comment)
		if err != nil || first == nil {
			return err
		}
		replies, err := trustedInputs(ctx, trust, s, is, d)
		if err != nil {
			return fmt.Errorf("the answers to round %d of %s/%s#%d: %w", round, a.Owner, a.Repo, s.Number, err)
		}
		if len(replies) > 0 {
			logr.Debugf("%s/%s#%d: ignoring %s's 👍 on round %d: comment %d answers it in words",
				a.Owner, a.Repo, s.Number, first.User.Login, round, replies[0].ID)
			return nil
		}
		lines, taken, ok := thumbTaken(s, comment, round, n, first.User.Login)
		if !ok {
			logr.Infof("%s/%s#%d: ignoring %s's 👍 on round %d: its questions don't read back from comment %d",
				a.Owner, a.Repo, s.Number, first.User.Login, round, comment)
			return nil
		}
		key := state.ReactionKey(first.ID)
		if !is.Moved(key) {
			if err := a.RecordDecisions(ctx, s, lines); err != nil {
				return fmt.Errorf("the answer by 👍 to round %d: %w", round, err)
			}
		}
		fields := map[string]string{"answered": strconv.Itoa(round), "by": first.User.Login,
			state.FieldSeen: strconv.FormatInt(newestRead(s, a.AppSlug, comment), 10)}
		if o := m.Fields["origin"]; o != "" {
			fields["origin"] = o
		}
		move := Move{To: is.Stage, Trigger: state.TriggerRoundAnswered, Key: key, Fields: fields,
			Text: fmt.Sprintf("`%s` answered round %d with a 👍, taking the recommended option of each question: %s. The %s runs next.",
				defuse(first.User.Login), round, strings.Join(taken, "; "), asker)}
		err = a.Transition(ctx, s, d.Has, move)
		if errors.Is(err, state.ErrNoTransition) {
			logr.Debugf("%s/%s#%d: ignoring the 👍 on round %d: %v", a.Owner, a.Repo, s.Number, round, err)
			return nil
		}
		if err != nil {
			return fmt.Errorf("the answer by 👍 to round %d: %w", round, err)
		}
		return nil
	}
}

// roundThumb is the earliest 👍 on round's comment, comment, on s, by a
// user trust trusts, not a bot (firstTrustedThumb), or nil with none. It
// reads the comment's reactions once.
func roundThumb(ctx context.Context, a *Applier, trust github.Trust, s *github.Snapshot, round int, comment int64) (*github.Reaction, error) {
	reactions, err := a.Client.Reactions(ctx, a.Owner, a.Repo, comment)
	if err != nil {
		return nil, fmt.Errorf("the 👍s on round %d of %s/%s#%d: %w", round, a.Owner, a.Repo, s.Number, err)
	}
	first, err := firstTrustedThumb(ctx, trust, reactions, nil)
	if err != nil {
		return nil, fmt.Errorf("the 👍s on round %d of %s/%s#%d: %w", round, a.Owner, a.Repo, s.Number, err)
	}
	return first, nil
}

// thumbTaken reads round's n questions back from its comment, comment, on
// s (waitQuestions), and returns, for login's 👍 on it, each question's
// decision, its recommended option, a, as RecordDecisions records it
// (thumbLine), and each option taken, "Q<r>.<n> → a. <option>", for the
// move's comment. It reports false when they don't read back, as after a
// format change.
func thumbTaken(s *github.Snapshot, comment int64, round, n int, login string) (lines, taken []string, ok bool) {
	heading := fmt.Sprintf("### Questions for #%d (round %d)", s.Number, round)
	q := 0
	for _, l := range waitQuestions(waitBody(s, comment), heading, n, "") {
		switch {
		case l.Question > 0:
			q = l.Question
		case l.Recommended && q > 0:
			option, why, _ := strings.Cut(l.Text, recommendedSep)
			id := questionID{round, q}
			lines = append(lines, thumbLine(id, 'a', option, why, login, round))
			taken = append(taken, fmt.Sprintf("%s → a. %s", id, option))
		}
	}
	return lines, taken, len(lines) == n
}

// withRoundAnswer is input.md's sections, with roundAnswerSection first
// when the latest move is a round's answer by 👍.
func withRoundAnswer(s *github.Snapshot, is state.Issue, sections []string) []string {
	if first := roundAnswerSection(s, is); first != "" {
		return append([]string{first}, sections...)
	}
	return sections
}

// roundWaits reports whether s may be waiting at clarifying or planning on
// the latest interviewer or planner round (roundAsked): open, with the
// stage label of either (isRoundStage), and its latest transition, as the
// markers in s give it, taking no content as dirty, such a round. It reads
// only s, so it costs no request: Iterate visits such an issue on every
// pass, as a 👍 on its round changes no updated_at (SPEC §8.1). Whether the
// round still waits, with the issue's dirty content, is AnswerByReaction's
// to judge.
func roundWaits(s *github.Snapshot, appSlug string) bool {
	if s.Closed || !slices.ContainsFunc(s.Labels, isRoundStage) {
		return false
	}
	is := state.Derive(s, appSlug, func(int64) bool { return false })
	_, _, ok := roundAsked(is)
	return ok
}

// roundAsked returns the number and question count of the round is's
// latest transition asked, looking through a hold the issue went back from
// (ivHoldLatest), and true, when it's an interviewer round at clarifying
// or a planner round at planning, with a round and a question count, both
// above 0, and else false.
func roundAsked(is state.Issue) (int, int, bool) {
	isRound := ivRoundMove
	switch is.Stage {
	case state.Clarifying:
	case state.Planning:
		isRound = planRoundMove
	default:
		return 0, 0, false
	}
	m := ivHoldLatest(is, true)
	round, rerr := strconv.Atoi(m.Fields["round"])
	n, nerr := strconv.Atoi(m.Fields["questions"])
	if !isRound(m) || rerr != nil || nerr != nil || round < 1 || n < 1 {
		return 0, 0, false
	}
	return round, n, true
}
