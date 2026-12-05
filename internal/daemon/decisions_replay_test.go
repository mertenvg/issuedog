package daemon_test

import (
	"context"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// TestRoundImplementationReplay: an interviewer's and a planner's round
// with an implementation question, whose writes are the body's Decisions
// edit, then the round's comment, are safe to replay after a crash at any
// of them: the decision is recorded once, and the round posted once.
func TestRoundImplementationReplay(t *testing.T) {
	t.Parallel()
	t.Run("the interviewer's", func(t *testing.T) {
		t.Parallel()
		out := ivRound(2, "")
		out["questions"].([]map[string]any)[1] = map[string]any{"kind": "implementation", "text": "Which cache?", "blocks": []int{1},
			"recommended": map[string]any{"text": "An LRU", "why": "it bounds memory"}, "others": []string{"None"}}
		replayRuns(t, func(_ testing.TB, f *githubtest.Fake, _ string) {
			ivFiled(f, "epic", false, "from=intake to=clarifying event=5")
		}, func(g *rig) {
			g.interviewer()
			g.claude(ivResult(t, out), 0)
		})
	})
	t.Run("the planner's", func(t *testing.T) {
		t.Parallel()
		out := plGolden(t, "questions")
		plQuestion(t, out, 0)["kind"] = "implementation"
		replayRuns(t, func(_ testing.TB, f *githubtest.Fake, _ string) {
			plFiled(f, "story", true, plEntry)
		}, func(g *rig) {
			g.planner(true)
			g.claude(ivResult(t, out), 0)
		})
	})
}

// TestAnswerByReactionRestartReplay: a trusted 👍 on the latest round,
// whose writes are the body's Decisions edit, then the move, is safe to
// replay on a restart after a crash at either: the decisions are recorded
// once and the move written once.
func TestAnswerByReactionRestartReplay(t *testing.T) {
	t.Parallel()
	githubtest.Replay(t, func(tb testing.TB) *githubtest.Fake {
		f := newFake(tb)
		f.AddReaction(answerEpic(f, "the idea"), "owner", "+1")
		return f
	}, func(f *githubtest.Fake) error {
		a, s, err := applier(t, f)
		if err != nil {
			return err
		}
		st := &daemon.Step{Applier: a, Trust: ruleTrust, Commands: map[string]daemon.Handler{}, Reactions: daemon.AnswerByReaction(ruleTrust)}
		_, err = st.Run(context.Background(), s)
		return err
	})
}
