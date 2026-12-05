package daemon

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file posts a task's question round on its story (SPEC §9.1): the
// implementer and the verifier ask only direction questions, and only on a
// task with a story, so its round is the story's, numbered with the story's
// rounds, and only that story's tasks wait for the answer. The task's own move to
// clarifying links the round and carries none of its own.

// The marker fields of a task's round on its story (SPEC §5): the story's
// move names the task that asked and the stage whose run did, and the
// task's move names the story it waits on.
const (
	fieldTask  = "task"
	fieldAsker = "asker"
	fieldStory = "story"
)

// storyRoundMove reports whether m is a task's question round on its
// story: a run's move, keyed by run=, from planned to planned, naming the
// task by task=. Nothing else moves a story from planned to planned.
func storyRoundMove(m github.Marker) bool {
	return roundMoveAt(m, state.Planned) && m.Fields[fieldTask] != ""
}

// storyRoundOpen returns the round a task asked on the story in state is,
// and true, while it waits: while the story's latest transition, looking
// through a hold it went back from (ivHoldLatest), is that round's move
// (storyRoundMove). Once the answer's move is written (storyAnsweredMove),
// that move is the latest, so the round is no longer open.
func storyRoundOpen(is state.Issue) (github.Marker, bool) {
	m := ivHoldLatest(is, true)
	return m, storyRoundMove(m)
}

// renderStoryRound renders questions as round round on story, as
// renderQuestions does with the 👍 reply line, as a 👍 answers it too
// (StoryAnswerVisit), then a line naming task, whose asker's run asked
// them, then the cc line for notify.
func renderStoryRound(questions []interviewQuestion, story, round, task int, asker string, notify []string) string {
	lines := append([]string{fmt.Sprintf("Asked by the %s working on #%d; only this story's tasks wait for the answer.", asker, task)}, ccLines(notify)...)
	return renderQuestions(interviewOutput{Questions: questions}, story, round, roundReplyThumb, nil) + "\n\n" +
		github.Escape(strings.Join(lines, "\n\n"))
}

// renderTaskAsked is the comment on the task's move to clarifying when its
// asker's round is round round on story: it links the story's round and
// asks nothing itself, so it has no cc line.
func renderTaskAsked(story, round int, asker string) string {
	return fmt.Sprintf("The %s's questions are round %d on story #%d, and this task waits there for the answer.", asker, round, story)
}

// askOnStory posts questions, asked by asker's run r on task r.S, as a
// round on story, whose dirty content is storyDirt, and returns its
// number. Its move is planned → planned on task-question, keyed by r's
// run, with round=, the next of the story's rounds (nextRound), and
// questions=, task= and asker=, and its comment renderStoryRound's, with
// the cc line for notify. It has no seen=, so the round's answers are the
// comments after it. A story that has a transition keyed by the run
// already, as after a crash, gets nothing written, and the round is that
// move's (SPEC §5.2).
func askOnStory(ctx context.Context, a *Applier, story *github.Snapshot, storyDirt Dirt, r Result, questions []interviewQuestion, asker string, notify []string) (int, error) {
	is := state.Derive(story, a.AppSlug, storyDirt.Has)
	for _, m := range is.Markers {
		if m.Kind == "transition" && m.Fields["run"] == r.RunID {
			round, err := strconv.Atoi(m.Fields["round"])
			if err != nil {
				return 0, fmt.Errorf("run %s's move on story #%d has no round: %w", r.RunID, story.Number, err)
			}
			return round, nil
		}
	}
	round := nextRound(allRounds(story, a.AppSlug, storyDirt.Has))
	m := Move{To: state.Planned, Trigger: state.TriggerTaskQuestion, Key: state.Key{Field: "run", ID: r.RunID},
		Fields: map[string]string{
			"round": strconv.Itoa(round), "questions": strconv.Itoa(len(questions)),
			fieldTask: strconv.Itoa(r.S.Number), fieldAsker: asker,
		},
		Text: renderStoryRound(questions, story.Number, round, r.S.Number, asker, notify)}
	logr.Infof("%s/%s#%d: run %s on #%d asks round %d, of %d questions, on its story", a.Owner, a.Repo, story.Number, r.RunID, r.S.Number, round, len(questions))
	if err := a.Transition(ctx, story, storyDirt.Has, m); err != nil {
		return 0, err
	}
	return round, nil
}

// taskStory returns task s's story, as storyOf finds it among the
// snapshots step 1 left, and its dirty content (Applier.Dirty, kept from
// step 1), or nil with none, as for a task with no parent.
func (d *Daemon) taskStory(ctx context.Context, s *github.Snapshot) (*github.Snapshot, Dirt, error) {
	a := d.Step.Applier
	dirt := Dirt{}
	if p := d.snaps[s.Parent]; p != nil && s.Parent != 0 && s.ParentRepo == "" {
		var err error
		if dirt, err = a.Dirty(ctx, p, d.Step.Trust); err != nil {
			return nil, Dirt{}, fmt.Errorf("#%d's story #%d: %w", s.Number, s.Parent, err)
		}
	}
	story, ok, err := storyOf(d.snaps, s, a.AppSlug, dirt.Has)
	if err != nil || !ok {
		return nil, Dirt{}, err
	}
	return story, dirt, nil
}

// storyAnsweredMove reports whether m is the move that answers a task's
// round on its story (Step.StoryAnswerVisit): planned → planned, keyed by
// the first answer's comment or a 👍, cmd=, by no run, naming the task by
// task=. A round's move is keyed by the run that asked it instead
// (storyRoundMove).
func storyAnsweredMove(m github.Marker) bool {
	return m.Kind == "transition" && m.Fields["cmd"] != "" && m.Fields["run"] == "" && m.Fields[fieldTask] != "" &&
		state.Stage(m.Fields["from"]) == state.Planned && state.Stage(m.Fields["to"]) == state.Planned
}

// storyRoundTask returns the task that m, a story's round or its answer,
// names by task=, and true, or false when it names none.
func storyRoundTask(m github.Marker) (int, bool) {
	n, err := strconv.Atoi(m.Fields[fieldTask])
	return n, err == nil && n > 0
}

// renderStoryAnswered is the comment on a story's move that answers
// round, asked for task: who answered, the logins by, in code, and how,
// in words or by a 👍 and the options it took, then that the decisions are
// recorded and the task goes back to ready. It has no cc line.
func renderStoryAnswered(round, task int, by []string, how string) string {
	who := make([]string, len(by))
	for i, l := range by {
		who[i] = "`" + defuse(l) + "`"
	}
	return fmt.Sprintf("%s answered round %d, asked for #%d, %s. The decision is recorded under the Decisions heading, and #%d goes back to `ready`.",
		strings.Join(who, " and "), round, task, how, task)
}

// renderTaskAnswered is the comment on a task's move back to ready once
// round on story is answered.
func renderTaskAnswered(story int, round string) string {
	return fmt.Sprintf("Round %s on story #%d has an answer, so the task goes back to `ready`.", round, story)
}
