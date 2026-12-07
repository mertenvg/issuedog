package daemon

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file ends a task's question round on its story (SPEC §7.2, §9.1):
// the owner answers on the story, in plain words or by a 👍 on the round,
// the story records the decision, and the task that asked goes back to
// ready in the same visit, so the pass's pick can take it.

// StoryAnswerVisit ends a visit to an open story at planned whose round a
// task asked is open (storyRoundOpen): the loop calls it after
// AnswerVisit. The answer is the story's trusted, clean comments that
// aren't commands (storyAnswers): those under an open round, after it and
// before the next round a task asked, the newest round's first, or above
// the latest bound, which answer the newest open round; or with none, the
// earliest trusted 👍 on an open round's clean comment, not a bot's, the
// newest round's first, as a 👍 answers an interviewer's or a planner's
// round (roundThumb), taking each question's recommended option
// (thumbTaken). With neither, it writes nothing. With two rounds open
// (storyRoundsOpen), a reply in words answers the newer, and the next
// reply, after that answer's seen, the older, while a reply posted under
// the older before the newer was asked answers the older (#1238), with
// any reply above the latest bound once the older is the newest open
// (#1270).
//
// It records the decision under the story's Decisions heading
// (RecordDecisions): a line for each answer in words (answerLine), or for
// each question the 👍 answered (thumbLine). Then it moves the story
// planned → planned on task-answered, keyed cmd=<the first answer's ID>,
// or cmd=r<reaction id> for a 👍, with task=, round= and seen=, the newest
// answer, or the latest bound when that's higher, as for answers under an
// older round, or for a 👍 the newest comment read, so the round is no
// longer open. Then the asking task moves clarifying → ready
// (storyTaskReady).
// Each write is checked first, so a replay after a crash writes none of
// them twice, and one whose story's move is written finishes the task's.
func (st *Step) StoryAnswerVisit(ctx context.Context, s *github.Snapshot) error {
	wrap := func(err error) error {
		if err == nil {
			return nil
		}
		return fmt.Errorf("story answer on %s/%s#%d: %w", st.Owner, st.Repo, s.Number, err)
	}
	if s.Closed {
		return nil
	}
	d, err := st.Dirty(ctx, s, st.trustOnceTrust())
	if err != nil {
		return wrap(err)
	}
	is := state.Derive(s, st.AppSlug, d.Has)
	if is.Stage != state.Planned {
		return nil
	}
	if latest := ivHoldLatest(is, true); storyAnsweredMove(latest) {
		if err := st.storyTaskReady(ctx, s.Number, latest); err != nil {
			return wrap(err)
		}
	}
	open := storyRoundsOpen(is)
	if len(open) == 0 {
		return nil
	}
	counts, err := st.counted(ctx, s, d)
	if err != nil {
		return wrap(err)
	}
	var round, task int
	var key state.Key
	var lines, by []string
	var how string
	var seen int64
	if m, answers := storyAnswers(s, st.AppSlug, d.Has, is, open, counts); len(answers) > 0 {
		round, _, task, _ = storyRoundRead(s, st.AppSlug, d.Has, m)
		var ids []string
		for _, c := range answers {
			lines = append(lines, answerLine(round, task, c))
			by = withLogins(by, []string{c.Author.Login})
			ids = append(ids, strconv.FormatInt(c.ID, 10))
		}
		key, seen = state.CmdKey(answers[0].ID), max(answers[len(answers)-1].ID, is.Round)
		how = "in words, in comment " + strings.Join(ids, ", ")
	} else {
		// A 👍 answers the round it's on, so each open round's is read,
		// the newest first.
		for _, m := range slices.Backward(open) {
			r, n, t, comment := storyRoundRead(s, st.AppSlug, d.Has, m)
			if comment == 0 {
				continue
			}
			first, err := roundThumb(ctx, st.Applier, st.trustOnceTrust(), s, r, comment)
			if err != nil {
				return err
			}
			if first == nil {
				continue
			}
			thumbs, taken, ok := thumbTaken(s, comment, r, n, first.User.Login)
			if !ok {
				logr.Infof("%s/%s#%d: ignoring %s's 👍 on round %d: its questions don't read back from comment %d",
					st.Owner, st.Repo, s.Number, first.User.Login, r, comment)
				continue
			}
			round, task, lines, by = r, t, thumbs, []string{first.User.Login}
			key, seen = state.ReactionKey(first.ID), newestRead(s, st.AppSlug, comment)
			how = "with a 👍, taking the recommended option of each question: " + strings.Join(taken, "; ")
			break
		}
		if round == 0 {
			return nil
		}
	}
	if !is.Moved(key) {
		if err := st.RecordDecisions(ctx, s, lines); err != nil {
			return wrap(err)
		}
	}
	m := Move{To: state.Planned, Trigger: state.TriggerTaskAnswered, Key: key,
		Fields: map[string]string{fieldTask: strconv.Itoa(task), "round": strconv.Itoa(round), state.FieldSeen: strconv.FormatInt(seen, 10)},
		Text:   renderStoryAnswered(round, task, by, how)}
	err = st.Transition(ctx, s, d.Has, m)
	switch {
	case StateError(err):
		return nil // reported once by Transition
	case err != nil:
		return wrap(err)
	}
	logr.Infof("%s/%s#%d: round %d, asked for #%d, is answered, keyed %s=%s", st.Owner, st.Repo, s.Number, round, task, key.Field, key.ID)
	latest := ivHoldLatest(state.Derive(s, st.AppSlug, d.Has), true)
	if !storyAnsweredMove(latest) {
		return nil
	}
	return wrap(st.storyTaskReady(ctx, s.Number, latest))
}

// storyAnswers returns the answers in words on story s, whose dirty
// content dirty reports, and the round of open (storyRoundsOpen) they
// answer: story s's comments that counts accepts as trusted input, clean
// and by no bot (Step.counted), that aren't commands, and that no cmd or
// reply marker names, oldest first, as state.Issue.Inputs reads a round's
// answers at clarifying. They're those of the first open round, the
// newest first, with a clean comment that has any under it: after its
// comment and before the next round a task asked (storyRoundAfter), as
// a reply posted before a newer round answers the round it's under
// (#1238); and for the newest, those above is's latest bound too, as a
// reply after a newer round's answer answers it, so a reply under it and
// one above the bound answer it in one move, and neither is left unread
// (#1270). Answers under an older round are below the latest bound, so
// their move keeps that bound as its seen, and the bound never goes back.
func storyAnswers(s *github.Snapshot, appSlug string, dirty func(int64) bool, is state.Issue, open []github.Marker, counts map[int64]bool) (github.Marker, []github.Comment) {
	answers := func(in func(id int64) bool) []github.Comment {
		var out []github.Comment
		for _, c := range s.Comments {
			if _, cmd := state.ParseCommand(c.Body); counts[c.ID] && in(c.ID) && !cmd && !is.Keys[state.CmdKey(c.ID)] {
				out = append(out, c)
			}
		}
		return out
	}
	for i, m := range slices.Backward(open) {
		_, _, _, comment := storyRoundRead(s, appSlug, dirty, m)
		if comment == 0 {
			continue
		}
		next := storyRoundAfter(is, comment)
		newest := i == len(open)-1
		if in := answers(func(id int64) bool {
			return id > comment && (next == 0 || id < next) || newest && id > max(comment, is.Round)
		}); len(in) > 0 {
			return m, in
		}
	}
	return github.Marker{}, nil
}

// answerLine is the decision answer c, in words, makes on round, asked for
// task (SPEC §11.1), for RecordDecisions: "Round <r> for #<task> → <its
// first line>: answered in words in comment <id> (<login>, answer to round
// <r>)", escaped as renderDecision escapes it, its login defused.
func answerLine(round, task int, c github.Comment) string {
	lines := strings.Split(strings.ReplaceAll(c.Body, "\r\n", "\n"), "\n")
	first := lines[max(0, slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) != "" }))]
	return renderDecision(decision{Kind: decisionAnswer, Choice: fmt.Sprintf("Round %d for #%d → %s", round, task, first),
		Reason: "answered in words in comment " + strconv.FormatInt(c.ID, 10), By: defuse(c.Author.Login), Where: fmt.Sprintf("answer to round %d", round)})
}

// storyTaskReady moves the task that m, the move answering its round on
// story, names back to ready: clarifying → ready on answered, keyed as m
// is, with story= and round=, NoAck, as m's key is on the story. The
// task's snapshot is the one the daemon holds (Step.HeldSnap), which the
// move updates, so the pass's pick sees it at ready. It writes nothing on
// a task it doesn't hold, a closed one, one moved by that key already, or
// one no longer waiting on that round: at clarifying, its latest
// transition, looking through a hold it went back from, the round's move
// naming story and round (taskRoundMove).
func (st *Step) storyTaskReady(ctx context.Context, story int, m github.Marker) error {
	n, ok := storyRoundTask(m)
	t := st.HeldSnap(n)
	if !ok || t == nil || t.Closed {
		logr.Debugf("%s/%s#%d: the task round %s asked for, #%d, isn't held open", st.Owner, st.Repo, story, m.Fields["round"], n)
		return nil
	}
	d, err := st.Dirty(ctx, t, st.trustOnceTrust())
	if err != nil {
		return err
	}
	is := state.Derive(t, st.AppSlug, d.Has)
	key := state.Key{Field: "cmd", ID: m.Fields["cmd"]}
	w := ivHoldLatest(is, true)
	if is.Moved(key) || is.Stage != state.Clarifying || !taskRoundMove(w) ||
		w.Fields[fieldStory] != strconv.Itoa(story) || w.Fields["round"] != m.Fields["round"] {
		return nil
	}
	err = st.Transition(ctx, t, d.Has, Move{To: state.Ready, Trigger: state.TriggerAnswered, Key: key,
		Fields: map[string]string{fieldStory: strconv.Itoa(story), "round": m.Fields["round"]},
		Text:   renderTaskAnswered(story, m.Fields["round"]), NoAck: true})
	switch {
	case StateError(err):
		return nil // reported once by Transition
	case err != nil:
		// The move may be half written, and the task's held snapshot
		// lacks it, so its own visit this pass, which finds the story's
		// answer too (storyAnsweredReady), would write it again.
		st.touch(n)
		return err
	}
	logr.Infof("%s/%s#%d: round %s on story #%d is answered, so the task goes back to %s", st.Owner, st.Repo, n, m.Fields["round"], story, state.Ready)
	return nil
}

// storyRoundWaits reports whether s may be a story waiting at planned on a
// round a task asked: open, with the stage label of planned, and its
// latest transition, as the markers in s give it, taking no content as
// dirty, such a round (storyRoundOpen). It reads only s, so it costs no
// request: Iterate visits such a story on every pass, as a 👍 on its round
// changes no updated_at, as roundWaits does an interviewer's round.
func storyRoundWaits(s *github.Snapshot, appSlug string) bool {
	if s.Closed || !slices.ContainsFunc(s.Labels, func(l string) bool { st, ok := state.ParseLabel(l); return ok && st == state.Planned }) {
		return false
	}
	_, open := storyRoundOpen(state.Derive(s, appSlug, func(int64) bool { return false }))
	return open
}
