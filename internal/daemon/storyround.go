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

// storyRoundOpen returns the newest of the rounds tasks asked on the story
// in state is that wait (storyRoundsOpen), and true, or false with none.
// A reply in words answers it first (Step.StoryAnswerVisit).
func storyRoundOpen(is state.Issue) (github.Marker, bool) {
	open := storyRoundsOpen(is)
	if len(open) == 0 {
		return github.Marker{}, false
	}
	return open[len(open)-1], true
}

// storyRoundsOpen returns the rounds tasks asked on the story in state is
// that wait, oldest first: the round moves (storyRoundMove) among the
// story's latest transitions, looking through a hold it went back from
// (ivHoldTrail), that are all rounds and their answers (storyAnsweredMove),
// less those an answer's move names by round=, and those a later round
// for the same task replaced. Any other move, as a new plan, ends them
// all, as it did when only the latest transition was read. So two tasks
// that each asked before either round was answered both wait, each till
// its own answer's move.
func storyRoundsOpen(is state.Issue) []github.Marker {
	var open []github.Marker
	for _, m := range ivHoldTrail(is, true) {
		switch {
		case storyRoundMove(m):
			open = slices.DeleteFunc(open, func(r github.Marker) bool { return r.Fields[fieldTask] == m.Fields[fieldTask] })
			open = append(open, m)
		case storyAnsweredMove(m):
			open = slices.DeleteFunc(open, func(r github.Marker) bool { return r.Fields["round"] == m.Fields["round"] })
		default:
			open = nil
		}
	}
	return open
}

// storyRoundRead reads m, a round open on story s (storyRoundsOpen), whose
// dirty content dirty reports: its number, its question count, the task
// that asked it and its clean comment, or 0 for each when its round=,
// questions= or task= doesn't read, and a comment of 0 when it has no clean
// one.
func storyRoundRead(s *github.Snapshot, appSlug string, dirty func(int64) bool, m github.Marker) (round, n, task int, comment int64) {
	round, rerr := strconv.Atoi(m.Fields["round"])
	n, nerr := strconv.Atoi(m.Fields["questions"])
	task, tok := storyRoundTask(m)
	if rerr != nil || nerr != nil || !tok || round < 1 || n < 1 {
		return 0, 0, 0, 0
	}
	for _, r := range questionRounds(s, appSlug, dirty, storyRoundMove) {
		if r.Number == round {
			comment = r.Comment
		}
	}
	return round, n, task, comment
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

// questionStory reads story n again, as the task is, before r's question
// round on it (askOnStory), and returns it and its dirty content, with
// trust for Dirty. A story with a transition keyed by r's run already, as
// after a crash, is returned as it is. Otherwise, one that has left
// planned for good, closed or held for a PR as a revision dropped it
// (droppedHeld), is an error wrapping a *ruleError of rule question-story,
// as for a task with no story, so the run is a failed attempt instead of a
// wait no pass ends; and one not at planned for now, as while held or
// being planned again, is an error wrapping errApplyWaits.
func questionStory(ctx context.Context, a *Applier, trust github.Trust, n int, r Result) (*github.Snapshot, Dirt, error) {
	story, err := a.Client.Snapshot(ctx, a.Owner, a.Repo, n)
	if err != nil {
		return nil, Dirt{}, err
	}
	dirt, err := a.Dirty(ctx, story, trust)
	if err != nil {
		return nil, Dirt{}, err
	}
	sis := state.Derive(story, a.AppSlug, dirt.Has)
	if sis.Moved(state.Key{Field: "run", ID: r.RunID}) {
		return story, dirt, nil
	}
	_, dropped := droppedHeld(sis)
	switch {
	case story.Closed || dropped:
		logr.Infof("%s/%s#%d: run %s's question can't be asked on its story #%d, which is closed or dropped", a.Owner, a.Repo, r.S.Number, r.RunID, story.Number)
		return nil, Dirt{}, &ruleError{Rule: ruleQuestionStory, Detail: fmt.Sprintf("the task's story #%d is closed or dropped, so the task asks no question", story.Number)}
	case sis.Stage != state.Planned:
		logr.Infof("%s/%s#%d: run %s's question waits for its story #%d, at %s, to be at %s", a.Owner, a.Repo, r.S.Number, r.RunID, story.Number, sis.Stage, state.Planned)
		return nil, Dirt{}, fmt.Errorf("story #%d is at %s, not %s: %w", story.Number, sis.Stage, state.Planned, errApplyWaits)
	}
	return story, dirt, nil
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

// storyRoundSections are the sections of a task's conversation.md that
// its story gives (SPEC §12): each of story's question rounds that task
// asked (storyRoundMove, naming it by task=), the round's clean comment
// with its markers left out, headed with the story, the stage that asked
// and the round's number and questions, then the round's answer, once its
// move is written (storyAnsweredMove): the trusted, clean comments that
// aren't commands from that move's key to its seen, or for a 👍, the
// move's own comment, which records the decision. Oldest first. A round
// asked for another task, and the story's other comments, are left out.
// dirty is the story's dirty content; trust is tc's.
func storyRoundSections(ctx context.Context, story *github.Snapshot, task int, appSlug string, dirty Dirt, tc trustCache) ([]string, error) {
	if story == nil {
		return nil, nil
	}
	mine := func(m github.Marker) bool { n, ok := storyRoundTask(m); return ok && n == task }
	rounds := questionRounds(story, appSlug, dirty.Has, func(m github.Marker) bool { return storyRoundMove(m) && mine(m) })
	var sections []string
	for _, c := range story.Comments {
		for _, r := range rounds {
			if r.Comment == c.ID {
				sections = append(sections, ivSection(fmt.Sprintf("comment %d on story #%d, asked by the %s for this task: Round %d, %s",
					c.ID, story.Number, r.Asker, r.Number, ivQuestionRange(r)), ivStripMarkers(c.Body)))
			}
		}
		if dirty.Has(c.ID) {
			continue
		}
		for _, m := range github.TrustedMarkers(c.Author, c.Body, appSlug) {
			if !storyAnsweredMove(m) || !mine(m) {
				continue
			}
			round := m.Fields["round"]
			if _, words := (state.Key{Field: "cmd", ID: m.Fields["cmd"]}).Comment(); !words {
				sections = append(sections, ivSection(storyCommentAt(c, story.Number, appSlug)+", the answer to round "+round+" by a 👍", ivStripMarkers(c.Body)))
				continue
			}
			answers, err := storyWordAnswers(ctx, story, appSlug, m, dirty, tc)
			if err != nil {
				return nil, err
			}
			for _, a := range answers {
				sections = append(sections, ivSection(storyCommentAt(a, story.Number, appSlug)+", an answer to round "+round, a.Body))
			}
		}
	}
	return sections, nil
}

// storyWordAnswers are the answers in words that m, a move on story that
// answers a task's round (storyAnsweredMove), keyed by a comment, read:
// story's comments from that key to its seen, or the key alone with no
// seen, that are clean, trusted and not commands, as StoryAnswerVisit
// counted them. Those after the next round a task asked after the key
// (storyRoundAfter) count only above the bound m was written over
// (storyBoundBefore), as answers under an older round keep the bound
// above them as their seen, and those above it answer the round too once
// it's the newest open (storyAnswers, #1270), while those between are the
// newer rounds'. Trust is tc's. A move keyed by a 👍 reads none.
func storyWordAnswers(ctx context.Context, story *github.Snapshot, appSlug string, m github.Marker, dirty Dirt, tc trustCache) ([]github.Comment, error) {
	first, ok := state.Key{Field: "cmd", ID: m.Fields["cmd"]}.Comment()
	if !ok {
		return nil, nil
	}
	answers, err := trustedBetween(ctx, story, first, m.Fields[state.FieldSeen], dirty, tc)
	if err != nil {
		return nil, err
	}
	is := state.Derive(story, appSlug, dirty.Has)
	if next := storyRoundAfter(is, first); next > 0 {
		bound, ok := storyBoundBefore(is, m)
		answers = slices.DeleteFunc(answers, func(c github.Comment) bool { return c.ID > next && (!ok || c.ID <= bound) })
	}
	return answers, nil
}

// storyBoundBefore returns the bound (state.RoundBound) of the latest
// transition on the story in state is before the first move keyed as m,
// a story's answer, is, and true, or false with no such move after one.
func storyBoundBefore(is state.Issue, m github.Marker) (int64, bool) {
	var bound int64
	for i, x := range is.Markers {
		id, _ := is.MarkerComment(i)
		if x.Kind == "transition" && x.Fields["cmd"] == m.Fields["cmd"] {
			return bound, bound > 0
		}
		if b, ok := state.RoundBound(x, id); ok {
			bound = b
		}
	}
	return 0, false
}

// storyRoundAfter returns the comment holding the first round a task asked
// on the story in state is (storyRoundMove) after comment id, or 0 with
// none, so a reply between the two is under the round before id.
func storyRoundAfter(is state.Issue, id int64) int64 {
	for i, m := range is.Markers {
		if c, ok := is.MarkerComment(i); ok && c > id && storyRoundMove(m) {
			return c
		}
	}
	return 0
}

// storyCommentAt names comment c on story in a heading, as contextAt names
// one on the issue itself: its ID, the story, and its author's login
// (ivLogin), or issuedog for the App's.
func storyCommentAt(c github.Comment, story int, appSlug string) string {
	by := ivLogin(c.Author.Login)
	if state.IsApp(c.Author, appSlug) {
		by = "issuedog"
	}
	return fmt.Sprintf("comment %d on story #%d by %s", c.ID, story, by)
}

// storyRoundsIntro is the line of a task's conversation.md introduction
// on its story's sections (storyRoundSections).
const storyRoundsIntro = "Then come the question rounds asked for this task on its story, each naming the story and the stage that asked, " +
	"and the answers to them, oldest first."
