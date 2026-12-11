package converse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/node"
)

// inReview sets up olga's approved leaf with a pull request the work loop
// opened, and returns the node's and the pull request's numbers.
func inReview(t *testing.T, w *world) (int, int) {
	t.Helper()
	n := w.f.Open("olga", "Sign in", "x")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	w.pass()
	ctx := context.Background()
	pr, err := w.f.OpenPR(ctx, "issuedog/1-sign-in", "main", "feat: add sign-in", "b")
	is.NoErr(t, err)
	nd := w.node(n)
	nd.Summary.Record.PR, nd.Summary.Record.Step = pr, node.Review
	body, err := nd.Summary.Render()
	is.NoErr(t, err)
	is.NoErr(t, w.f.EditComment(ctx, nd.SummaryID, body))
	is.Equal(t, 0, w.pass())
	return n, pr
}

// writes counts the fake's log lines that are line.
func writes(w *world, line string) int {
	return len(slices.DeleteFunc(slices.Clone(w.f.Log), func(l string) bool { return l != line }))
}

// Each comment Claude is given carries the daemon's 👀 while Claude runs,
// and its 👍 instead once the turn is written: on the issue, on the pull
// request's conversation and on a line. The issue's body and a review get
// none.
func TestCommentsAreEyedThenThumbedUp(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	n, pr := inReview(t, w)
	body, err := w.f.BodyReactions(ctx, n)
	is.NoErr(t, err)
	is.Len(t, 0, body, "the issue's body gets no reaction")

	said := w.f.Say(n, "olga", "Use the new session store.")
	review := w.f.Review(pr, "olga", forge.ChangesRequested, "Rename the handler.")
	note := w.f.Note(pr, "carl", "", "Looks close.")
	line := w.f.Note(pr, "carl", "login.go", "Why a global?")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Len(t, 4, turn.Events)
		is.Equal(t, []string{"eyes"}, w.f.AppReactions(said, false), "an issue comment is eyed before Claude runs")
		is.Equal(t, []string{"eyes"}, w.f.AppReactions(note, false), "so is a pull request comment")
		is.Equal(t, []string{"eyes"}, w.f.AppReactions(line, true), "and a comment on a line")
		is.Len(t, 0, w.f.AppReactions(review, false))
		is.Len(t, 0, w.f.AppReactions(review, true))
		return interpret.Decision{Decision: interpret.Build, Agreement: leafPlan(), BasedOn: turn.EventIDs()}
	})
	is.Equal(t, 1, w.pass())
	is.Equal(t, []string{"+1"}, w.f.AppReactions(said, false))
	is.Equal(t, []string{"+1"}, w.f.AppReactions(note, false))
	is.Equal(t, []string{"+1"}, w.f.AppReactions(line, true))
	is.Len(t, 0, w.f.AppReactions(review, false), "a review gets no reaction")
	is.Len(t, 0, w.f.AppReactions(review, true))
	body, err = w.f.BodyReactions(ctx, n)
	is.NoErr(t, err)
	is.Len(t, 0, body)
	is.Equal(t, 0, w.pass(), "the daemon's 👍 is no event")

	// The pull request's closing gets none either.
	w.f.Log = nil
	closedAt := w.f.Now().Add(time.Second)
	w.f.SetPR(pr, func(p *forge.PR) { p.Open, p.ClosedAt = false, closedAt })
	w.script(n, interpret.Decision{Decision: interpret.Ask, Questions: []string{"Should I open a new pull request?"}})
	is.Equal(t, 1, w.pass())
	is.NotContains(t, strings.Join(w.f.Log, "\n"), "react")
}

// A run that fails leaves the 👀 and adds no 👍; the turn that then
// handles the comment swaps them, without eyeing it again.
func TestAFailedTurnLeavesTheEyes(t *testing.T) {
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "x")
	w.script(n, interpret.Decision{Decision: interpret.Ask, Questions: []string{"Which provider?"}})
	w.pass()

	said := w.f.Say(n, "olga", "GitHub.")
	w.script(n, errors.New("boom"))
	w.pass()
	is.Equal(t, 1, w.rec(n).Fails)
	is.Equal(t, []string{"eyes"}, w.f.AppReactions(said, false))

	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	is.Equal(t, 1, w.pass())
	is.Equal(t, []string{"+1"}, w.f.AppReactions(said, false))
	is.Equal(t, 1, writes(w, fmt.Sprintf("react eyes to comment %d", said)), "eyed once")
}

// While a build holds the node, a comment is eyed once over several passes,
// and a later one is eyed on its own; both get their 👍 once the build ends
// and the turn is written.
func TestAHeldNodeIsEyedOnce(t *testing.T) {
	w := newWorld(t)
	n, _ := inReview(t, w)
	is.True(t, w.locks.TryLock(n, func() {}))

	first := w.f.Say(n, "olga", "Make it blue.")
	w.script(n, interpret.Decision{Decision: interpret.None, Reply: "Will do."})
	w.pass()
	w.pass()
	w.pass()
	is.Equal(t, []string{"eyes"}, w.f.AppReactions(first, false))
	is.Equal(t, 1, writes(w, fmt.Sprintf("react eyes to comment %d", first)))

	second := w.f.Say(n, "olga", "And round.")
	w.script(n, interpret.Decision{Decision: interpret.None})
	w.pass()
	w.pass()
	is.Equal(t, []string{"eyes"}, w.f.AppReactions(second, false))
	is.Equal(t, 1, writes(w, fmt.Sprintf("react eyes to comment %d", first)), "the first isn't eyed again")
	is.Equal(t, 1, writes(w, fmt.Sprintf("react eyes to comment %d", second)))

	w.locks.Unlock(n)
	w.script(n, basedOnAll(interpret.None))
	is.Equal(t, 1, w.pass())
	is.Equal(t, []string{"+1"}, w.f.AppReactions(first, false))
	is.Equal(t, []string{"+1"}, w.f.AppReactions(second, false))
	is.Equal(t, 1, writes(w, fmt.Sprintf("react eyes to comment %d", first)))
}

// A 👀 the cache lost, as after a restart, is found again: by eyeing the
// comment again, which gives the one there, or, when that fails, by looking
// for it on the comment. A reaction that fails fails no turn.
func TestALostEyeIsFoundAndAFailedReactionFailsNoTurn(t *testing.T) {
	w := newWorld(t)
	n, pr := inReview(t, w)
	said := w.f.Note(pr, "olga", "", "Rename it.")
	line := w.f.Note(pr, "olga", "login.go", "Here.")
	w.script(n, errors.New("boom"))
	w.pass()
	is.Equal(t, []string{"eyes"}, w.f.AppReactions(said, false))
	is.Equal(t, []string{"eyes"}, w.f.AppReactions(line, true))

	w.loop.eyes = nil
	w.f.Fail = func(write string) error {
		if strings.HasPrefix(write, "react eyes to comment") {
			return errors.New("no")
		}
		return nil
	}
	w.script(n, basedOnAll(interpret.None))
	is.Equal(t, 1, w.pass())
	is.Equal(t, []string{"+1"}, w.f.AppReactions(said, false))
	is.Equal(t, []string{"+1"}, w.f.AppReactions(line, true))

	other := w.f.Say(n, "olga", "Thanks.")
	w.f.Fail = func(write string) error {
		if strings.HasPrefix(write, "react") || strings.HasPrefix(write, "unreact") {
			return errors.New("no")
		}
		return nil
	}
	w.script(n, basedOnAll(interpret.None))
	is.Equal(t, 1, w.pass())
	is.Len(t, 0, w.f.AppReactions(other, false))
	is.Equal(t, 0, w.pass(), "the turn was written, so the comment isn't new")
}

// The daemon's own 👍s are an App's, so they never approve or adopt: not on
// the summary, not on a waiting node's body, and not on a collaborator's
// comment it handled.
func TestTheDaemonsThumbsApproveAndAdoptNothing(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	n := w.f.Open("olga", "Sign in", "x")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()
	_, err := w.f.React(ctx, w.node(n).SummaryID, false, "+1")
	is.NoErr(t, err)
	is.Equal(t, 0, w.pass())
	is.False(t, w.rec(n).IsApproved())

	waiting := w.f.Open("wes", "Dark mode", "Would be nice.")
	w.script(waiting, interpret.Decision{Decision: interpret.Revise, Agreement: &node.Agreement{Outcome: "The UI has a dark mode."}})
	w.pass()
	is.True(t, w.rec(waiting).Waiting)
	w.f.ThumbBodyAsApp(waiting)
	is.Equal(t, 0, w.pass())
	is.True(t, w.rec(waiting).Waiting)

	said := w.f.Say(waiting, "wes", "Dark grey, please.")
	w.script(waiting, basedOnAll(interpret.None))
	is.Equal(t, 1, w.pass())
	is.Equal(t, []string{"+1"}, w.f.AppReactions(said, false))
	is.Equal(t, 0, w.pass())
	r := w.rec(waiting)
	is.True(t, r.Waiting)
	is.Equal(t, "", r.Adopted)
}
