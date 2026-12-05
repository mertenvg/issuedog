package daemon

import (
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// storyAnswerSnap is story 1 at planned, by its label and its App
// comments' bodies.
func storyAnswerSnap(bodies ...string) *github.Snapshot {
	s := &github.Snapshot{Number: 1, Labels: []string{"stage:planned"}}
	for i, b := range bodies {
		s.Comments = append(s.Comments, github.Comment{ID: int64(100 + i), Body: b, Author: github.Author{Login: "issuedog[bot]", Type: "Bot"}})
	}
	return s
}

const (
	storyAnswerPlanned = "<!-- issuedog:transition from=plan-review to=planned run=rp -->"
	storyAnswerRound   = "<!-- issuedog:transition from=planned to=planned round=3 run=rq asker=implementer questions=1 task=2 -->"
	storyAnswerMove    = "<!-- issuedog:transition from=planned to=planned round=3 cmd=r7 seen=101 task=2 -->"
)

// A task's round on its story is open while its move is the story's latest
// transition, and the story is visited every pass for its 👍s; once the
// answer's move is the latest, the round is no longer open, so the hold
// on the story's tasks lifts and the story waits no more.
func TestStoryRoundOpenAfterAnswer(t *testing.T) {
	t.Parallel()
	noDirt := func(int64) bool { return false }
	for _, tc := range []struct {
		name   string
		s      *github.Snapshot
		open   bool
		answer bool
	}{
		{"the round", storyAnswerSnap(storyAnswerPlanned, storyAnswerRound), true, false},
		{"the answer", storyAnswerSnap(storyAnswerPlanned, storyAnswerRound, storyAnswerMove), false, true},
		{"no round", storyAnswerSnap(storyAnswerPlanned), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			is := state.Derive(tc.s, "issuedog", noDirt)
			m, open := storyRoundOpen(is)
			if open != tc.open || storyRoundWaits(tc.s, "issuedog") != tc.open {
				t.Errorf("storyRoundOpen = %v, storyRoundWaits = %v; want %v", open, storyRoundWaits(tc.s, "issuedog"), tc.open)
			}
			if got := storyAnsweredMove(m); got != tc.answer {
				t.Errorf("storyAnsweredMove(%v) = %v; want %v", m.Fields, got, tc.answer)
			}
			if n, ok := storyRoundTask(m); (tc.open || tc.answer) && (!ok || n != 2) {
				t.Errorf("storyRoundTask(%v) = %d, %v; want 2, true", m.Fields, n, ok)
			}
		})
	}
	closed := storyAnswerSnap(storyAnswerPlanned, storyAnswerRound)
	closed.Closed = true
	if storyRoundWaits(closed, "issuedog") {
		t.Error("storyRoundWaits on a closed story = true; want false")
	}
}

// An answer's decision line takes its first non-empty line, escaped and
// defused, as the choice, and names who answered and the round.
func TestAnswerLine(t *testing.T) {
	t.Parallel()
	c := github.Comment{ID: 55, Body: "\n\nRefuse it, ask @alice <!-- issuedog:x -->\nmore", Author: github.Author{Login: "owner"}}
	got := answerLine(3, 2, c)
	want := "Round 3 for #2 → Refuse it, ask @\u200balice &lt;!-- issuedog:x -->: answered in words in comment 55 (owner, answer to round 3)"
	if got != want {
		t.Errorf("answerLine =\n%q\nwant\n%q", got, want)
	}
}
