package daemon

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file sends a task back to ready once the owner answers the
// implementer's or the verifier's question round (SPEC §7.2, §9.1), and
// finds those answers again for the implementer's next run
// (implementerAnswers). The verifier's next run reads them in its
// conversation.md, on the head that run commits.

// AnswerVisit ends a visit to an open task at clarifying whose round is
// the implementer's or the verifier's: the loop calls it after FlagVisit.
// The latest transition, looking through a hold the task went back from by
// /resume (ivHoldLatest), as the digest's question item does, is that
// question round (taskRoundMove), and one asked on the task itself: a round
// on its story, whose move names the story by story= (askOnStory), waits
// for the story's answer, not the task's: one the story has written
// already, while the task was held, sends it to ready here
// (storyAnsweredReady). Then the task's answers are its trusted,
// clean comments above the round bound that aren't commands, as step 1
// gives them (state.Issue.Inputs): no App comment, no other bot's and no
// untrusted one counts. With any, it moves the task clarifying → ready on
// answered, keyed cmd=<the first answer's ID>, with seen= the newest
// answer's ID, so the next round's input starts after them. Step 1 has
// 👍'd each answer already (Step.handle), and 👍s one a marker names that
// it hasn't, so the move adds none (NoAck).
//
// At any other stage, or with no answer, it writes nothing. A move the
// table lacks, as for an issue retyped from a task since its round, is
// reported once by Transition, and the issue stays. Once the move is
// written, the task is at ready, so a crash before its labels leaves an
// Unfinished disagreement, which CheckLabels finishes (SPEC §5.2).
func (st *Step) AnswerVisit(ctx context.Context, s *github.Snapshot) error {
	wrap := func(err error) error { return fmt.Errorf("answer on %s/%s#%d: %w", st.Owner, st.Repo, s.Number, err) }
	if s.Closed {
		return nil
	}
	d, err := st.Dirty(ctx, s, st.trustOnceTrust())
	if err != nil {
		return wrap(err)
	}
	is := state.Derive(s, st.AppSlug, d.Has)
	round := ivHoldLatest(is, true)
	if is.Stage != state.Clarifying || !taskRoundMove(round) {
		return nil
	}
	if round.Fields[fieldStory] != "" {
		if err := st.storyAnsweredReady(ctx, round); err != nil {
			return wrap(err)
		}
		return nil
	}
	counts, err := st.counted(ctx, s, d)
	if err != nil {
		return wrap(err)
	}
	answers := is.Inputs(s, func(c github.Comment) bool { return counts[c.ID] })
	if len(answers) == 0 {
		return nil
	}
	first, newest := answers[0], answers[len(answers)-1]
	m := Move{To: state.Ready, Trigger: state.TriggerAnswered, Key: state.CmdKey(first.ID),
		Fields: map[string]string{state.FieldSeen: strconv.FormatInt(newest.ID, 10)},
		Text:   taskAnswerText(round.Fields["round"], len(answers)), NoAck: true}
	err = st.Transition(ctx, s, d.Has, m)
	switch {
	case StateError(err):
		return nil // reported once by Transition
	case err != nil:
		return wrap(err)
	}
	logr.Infof("%s/%s#%d: round %s has %d answers, so the task goes back to %s, keyed cmd=%d", st.Owner, st.Repo, s.Number,
		round.Fields["round"], len(answers), state.Ready, first.ID)
	return nil
}

// storyAnsweredReady sends a task at clarifying back to ready when the
// round it waits on, whose move on the task names its story by story=,
// is answered on the story already: the story's answer to that round
// (storyAnsweredMove) is written, but the task's move isn't, as the task
// was held when the story wrote it, and storyTaskReady writes none on a
// task off clarifying (#1145). The story no longer waits on the round, so
// no visit to it writes the move again; the task's visit, as its /resume
// makes, does. The story is the snapshot the daemon holds (Step.HeldSnap):
// with none, a closed one, or no answer to the round, it writes nothing.
// storyTaskReady writes the move, checked first, keyed as the answer is.
func (st *Step) storyAnsweredReady(ctx context.Context, round github.Marker) error {
	n, err := strconv.Atoi(round.Fields[fieldStory])
	story := st.HeldSnap(n)
	if err != nil || story == nil || story.Closed {
		return nil
	}
	d, err := st.Dirty(ctx, story, st.trustOnceTrust())
	if err != nil {
		return fmt.Errorf("story #%d's answer: %w", n, err)
	}
	for _, m := range slices.Backward(state.Derive(story, st.AppSlug, d.Has).Markers) {
		if storyAnsweredMove(m) && m.Fields["round"] == round.Fields["round"] {
			return st.storyTaskReady(ctx, n, m)
		}
	}
	return nil
}

// taskAnswerText is the comment on a task's move back to ready, for n
// answers to round, the round= of the round's move (taskRoundMove), which
// the App wrote, or a round with no number if it isn't one. The next run is
// the implementer's, whichever stage asked, and the verifier's after it
// reads them too.
func taskAnswerText(round string, n int) string {
	what, them := "an answer", "it"
	if n > 1 {
		what, them = "answers", "them"
	}
	if _, err := strconv.Atoi(round); err != nil {
		return fmt.Sprintf("The question round has %s, so the task goes back to `ready`. The next run gets %s.", what, them)
	}
	return fmt.Sprintf("Round %s has %s, so the task goes back to `ready`. The next run gets %s.", round, what, them)
}

// answerMove reports whether m is the move AnswerVisit writes: clarifying
// → ready, keyed by a comment's cmd=, and by no run.
func answerMove(m github.Marker) bool {
	_, keyed := state.Key{Field: "cmd", ID: m.Fields["cmd"]}.Comment()
	return m.Kind == "transition" && keyed && m.Fields["run"] == "" &&
		state.Stage(m.Fields["from"]) == state.Clarifying && state.Stage(m.Fields["to"]) == state.Ready
}

// taskAnswer is an answer the implementer's next run gets
// (implementerAnswers): a comment on the task, or with Story set, on that
// story, answering its round Round.
type taskAnswer struct {
	github.Comment
	Story, Round int
}

// taskStoryAnswerMove reports whether m is the move storyTaskReady writes on
// a task: clarifying → ready, keyed by cmd=, the key of the story's move
// that answered its round there, a comment's or a 👍's, by no run, naming
// the story by story=.
func taskStoryAnswerMove(m github.Marker) bool {
	return m.Kind == "transition" && m.Fields["cmd"] != "" && m.Fields["run"] == "" && m.Fields[fieldStory] != "" &&
		state.Stage(m.Fields["from"]) == state.Clarifying && state.Stage(m.Fields["to"]) == state.Ready
}

// implementerAnswers returns the answers the task in state is went back
// to ready on, for the implementer's next run (SPEC §12): when the latest
// move to ready was an answer's (answerMove, taskStoryAnswerMove), and no
// implementer run has moved the task since, the comments on s from that
// move's key, the first answer, to its seen, the newest, that are clean,
// trusted and not commands, as AnswerVisit counted them, or for a round
// on its story, the story's answers (storyTaskAnswers). Otherwise, as on a
// task the scheduler picked or the owner moved with no question, it's
// none. A move out of held back to ready, as /resume makes for a task held
// at ready or at in-progress (resumeTo), is looked through, as a hold
// doesn't end a round (SPEC §9.1): no run used the answers, as the hold
// dropped any that was under way, so the next run still gets them. story
// is the task's story, if any (Daemon.taskStory), and storyDirt its dirty
// content. Trust is tc's, so it reads no more than the trust of their
// authors.
func implementerAnswers(ctx context.Context, s *github.Snapshot, d Dirt, tc trustCache, is state.Issue,
	story *github.Snapshot, storyDirt Dirt, appSlug string) ([]taskAnswer, error) {
	var answered github.Marker
	for _, m := range is.Markers {
		switch {
		case answerMove(m) || taskStoryAnswerMove(m):
			answered = m
		case m.Kind == "transition" && state.Stage(m.Fields["from"]) == state.Held && state.Stage(m.Fields["to"]) == state.Ready:
			// Back from a hold: the answers still wait for a run.
		case m.Kind == "transition" && (state.Stage(m.Fields["to"]) == state.Ready ||
			m.Fields["run"] != "" && state.Stage(m.Fields["from"]) == state.InProgress):
			answered = github.Marker{}
		}
	}
	if answered.Fields[fieldStory] != "" {
		return storyTaskAnswers(ctx, s.Number, answered, story, storyDirt, tc, appSlug)
	}
	first, ok := state.Key{Field: "cmd", ID: answered.Fields["cmd"]}.Comment()
	if !ok {
		return nil, nil
	}
	comments, err := trustedBetween(ctx, s, first, answered.Fields[state.FieldSeen], d, tc)
	if err != nil {
		return nil, err
	}
	var answers []taskAnswer
	for _, c := range comments {
		answers = append(answers, taskAnswer{Comment: c})
	}
	return answers, nil
}

// storyTaskAnswers are implementerAnswers' answers when task went back to
// ready on answered, a move naming its story by story= (taskStoryAnswerMove):
// on story, which must be that story, whose dirty content is storyDirt,
// the answers its clean move with the same key read, the one that
// answered the task's round (storyWordAnswers), or for a 👍, that move's
// comment, which records the decision, its markers left out, each tagged
// with the story and the round. With no such story or move, they're none.
func storyTaskAnswers(ctx context.Context, task int, answered github.Marker, story *github.Snapshot, storyDirt Dirt, tc trustCache, appSlug string) ([]taskAnswer, error) {
	round, err := strconv.Atoi(answered.Fields["round"])
	if story == nil || err != nil || strconv.Itoa(story.Number) != answered.Fields[fieldStory] {
		return nil, nil
	}
	is := state.Derive(story, appSlug, storyDirt.Has)
	for i, m := range is.Markers {
		n, ok := storyRoundTask(m)
		id, found := is.MarkerComment(i)
		if !found || !ok || n != task || !storyAnsweredMove(m) ||
			m.Fields["cmd"] != answered.Fields["cmd"] || m.Fields["round"] != answered.Fields["round"] {
			continue
		}
		var comments []github.Comment
		if _, words := (state.Key{Field: "cmd", ID: m.Fields["cmd"]}).Comment(); words {
			if comments, err = storyWordAnswers(ctx, story, appSlug, m, storyDirt, tc); err != nil {
				return nil, err
			}
		} else {
			for _, c := range story.Comments {
				if c.ID == id {
					c.Body = ivStripMarkers(c.Body)
					comments = append(comments, c)
				}
			}
		}
		answers := make([]taskAnswer, len(comments))
		for j, c := range comments {
			answers[j] = taskAnswer{Comment: c, Story: story.Number, Round: round}
		}
		return answers, nil
	}
	return nil, nil
}

// trustedBetween are the comments on s from first to seen, the ID of the
// newest, or first alone when seen is none, as for a move written with no
// seen=, that are clean, trusted and not commands. Trust is tc's.
func trustedBetween(ctx context.Context, s *github.Snapshot, first int64, seen string, d Dirt, tc trustCache) ([]github.Comment, error) {
	newest, err := strconv.ParseInt(seen, 10, 64)
	if err != nil {
		newest = first // a move written with no seen= read only its key
	}
	var answers []github.Comment
	for _, c := range s.Comments {
		if c.ID < first || c.ID > newest || d.Has(c.ID) {
			continue
		}
		if _, cmd := state.ParseCommand(c.Body); cmd {
			continue
		}
		trusted, err := tc.trusted(ctx, c.Author)
		if err != nil {
			return nil, fmt.Errorf("the answers' trust, comment %d: %w", c.ID, err)
		}
		if trusted {
			answers = append(answers, c)
		}
	}
	return answers, nil
}
