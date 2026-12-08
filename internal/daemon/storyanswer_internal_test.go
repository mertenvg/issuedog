package daemon

import (
	"fmt"
	"slices"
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
			if !open {
				m = ivHoldLatest(is, true)
			}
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

// The rounds open on a story are each task's round no answer's move
// names: two tasks that both asked before either was answered both wait,
// the newer first by storyRoundOpen, and the older alone once the newer's
// answer is written; a task's newer round replaces its older one; a hold
// it went back from keeps them, and any other move ends them.
func TestStoryRoundsOpen(t *testing.T) {
	t.Parallel()
	const (
		round4    = "<!-- issuedog:transition from=planned to=planned round=4 run=rq4 asker=verifier questions=2 task=5 -->"
		answer4   = "<!-- issuedog:transition from=planned to=planned round=4 cmd=110 seen=110 task=5 -->"
		round4For = "<!-- issuedog:transition from=planned to=planned round=4 run=rq4 asker=verifier questions=2 task=2 -->"
		replanned = "<!-- issuedog:transition from=planned to=planning cmd=111 -->"
		planned   = "<!-- issuedog:transition from=plan-review to=planned cmd=112 -->"
	)
	noDirt := func(int64) bool { return false }
	for _, tc := range []struct {
		name string
		s    *github.Snapshot
		want []string
	}{
		{"two tasks' rounds", storyAnswerSnap(storyAnswerPlanned, storyAnswerRound, round4), []string{"3", "4"}},
		{"the newer answered", storyAnswerSnap(storyAnswerPlanned, storyAnswerRound, round4, answer4), []string{"3"}},
		{"the older answered", storyAnswerSnap(storyAnswerPlanned, storyAnswerRound, round4, storyAnswerMove), []string{"4"}},
		{"both answered", storyAnswerSnap(storyAnswerPlanned, storyAnswerRound, round4, answer4, storyAnswerMove), nil},
		{"one task's two rounds", storyAnswerSnap(storyAnswerPlanned, storyAnswerRound, round4For), []string{"4"}},
		{"through a hold", storyAnswerSnap(storyAnswerPlanned, storyAnswerRound, round4,
			"<!-- issuedog:transition from=planned to=held at=planned reason=owner cmd=5 -->",
			"<!-- issuedog:transition from=held to=planned cmd=6 seen=102 -->"), []string{"3", "4"}},
		{"a new plan after", storyAnswerSnap(storyAnswerPlanned, storyAnswerRound, round4, replanned, planned), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			is := state.Derive(tc.s, "issuedog", noDirt)
			var got []string
			for _, m := range storyRoundsOpen(is) {
				got = append(got, m.Fields["round"])
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("storyRoundsOpen's rounds = %v; want %v", got, tc.want)
			}
			m, open := storyRoundOpen(is)
			if open != (len(tc.want) > 0) || open && m.Fields["round"] != tc.want[len(tc.want)-1] || storyRoundWaits(tc.s, "issuedog") != open {
				t.Errorf("storyRoundOpen = round %q, %v, storyRoundWaits = %v; want the newest of %v", m.Fields["round"], open, storyRoundWaits(tc.s, "issuedog"), tc.want)
			}
		})
	}
}

// The answers in words a story's move read stop before the next round a
// task asked after its key: round 3's answer, under it, keeps the bound
// above it as its seen, past round 4 and round 4's answer, yet reads only
// its own reply, and round 4's reads its own (#1238).
func TestStoryWordAnswersUnderOlderRound(t *testing.T) {
	t.Parallel()
	const round4 = "<!-- issuedog:transition from=planned to=planned round=4 run=rq4 asker=verifier questions=1 task=3 -->"
	s := storyAnswerSnap(storyAnswerPlanned, storyAnswerRound, "", round4, "",
		"<!-- issuedog:transition from=planned to=planned round=4 cmd=104 seen=104 task=3 -->",
		"<!-- issuedog:transition from=planned to=planned round=3 cmd=102 seen=104 task=2 -->")
	for _, i := range []int{2, 4} {
		s.Comments[i].Author = github.Author{Login: "owner"}
		s.Comments[i].Body = fmt.Sprintf("reply %d", s.Comments[i].ID)
	}
	is := state.Derive(s, "issuedog", func(int64) bool { return false })
	if got := storyRoundAfter(is, 102); got != 103 {
		t.Errorf("storyRoundAfter(102) = %d; want 103, round 4's", got)
	}
	tc := trustCache{st: &Step{Trust: ivHoldTestTrust{"owner": true}}, verdicts: map[string]bool{}}
	for _, c := range []struct {
		move int
		want []int64
	}{{5, []int64{104}}, {6, []int64{102}}} {
		m := github.ParseMarkers(s.Comments[c.move].Body)[0]
		answers, err := storyWordAnswers(t.Context(), s, "issuedog", m, Dirt{}, tc)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, a := range answers {
			ids = append(ids, a.ID)
		}
		if !slices.Equal(ids, c.want) {
			t.Errorf("storyWordAnswers(%v) = %v; want %v", m.Fields, ids, c.want)
		}
	}
}

// Round 3's answer, written once round 4's was, reads the reply under it
// and the one above round 4's answer's bound, and not round 4's reply
// between them, which round 4's answer reads alone (#1270).
func TestStoryWordAnswersUnderAndAboveBound(t *testing.T) {
	t.Parallel()
	const round4 = "<!-- issuedog:transition from=planned to=planned round=4 run=rq4 asker=verifier questions=1 task=3 -->"
	s := storyAnswerSnap(storyAnswerPlanned, storyAnswerRound, "", round4, "",
		"<!-- issuedog:transition from=planned to=planned round=4 cmd=104 seen=104 task=3 -->", "",
		"<!-- issuedog:transition from=planned to=planned round=3 cmd=102 seen=106 task=2 -->")
	for _, i := range []int{2, 4, 6} {
		s.Comments[i].Author = github.Author{Login: "owner"}
		s.Comments[i].Body = fmt.Sprintf("reply %d", s.Comments[i].ID)
	}
	is := state.Derive(s, "issuedog", func(int64) bool { return false })
	if got, ok := storyBoundBefore(is, github.ParseMarkers(s.Comments[7].Body)[0]); !ok || got != 104 {
		t.Errorf("storyBoundBefore(round 3's answer) = %d, %v; want 104, true, round 4's answer's seen", got, ok)
	}
	tc := trustCache{st: &Step{Trust: ivHoldTestTrust{"owner": true}}, verdicts: map[string]bool{}}
	for _, c := range []struct {
		move int
		want []int64
	}{{5, []int64{104}}, {7, []int64{102, 106}}} {
		m := github.ParseMarkers(s.Comments[c.move].Body)[0]
		answers, err := storyWordAnswers(t.Context(), s, "issuedog", m, Dirt{}, tc)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, a := range answers {
			ids = append(ids, a.ID)
		}
		if !slices.Equal(ids, c.want) {
			t.Errorf("storyWordAnswers(%v) = %v; want %v", m.Fields, ids, c.want)
		}
	}
}
