package converse

import (
	"testing"

	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/node"
)

// turnsOn counts the turns Claude was given on node n.
func (w *world) turnsOn(n int) int {
	count := 0
	for _, t := range w.claude.turns {
		if t.Node.Number == n {
			count++
		}
	}
	return count
}

// lastTurn is the node of the last turn Claude was given.
func (w *world) lastTurn() int {
	w.t.Helper()
	if len(w.claude.turns) == 0 {
		w.t.Fatal("Claude was given no turn")
	}
	return w.claude.turns[len(w.claude.turns)-1].Node.Number
}

func TestAPassTakesOneTurn(t *testing.T) {
	w := newWorld(t)
	a := w.f.Open("olga", "Sign in", "Please add sign-in.")
	b := w.f.Open("olga", "Dark mode", "Please add dark mode.")
	w.script(a, interpret.Decision{Decision: interpret.None})
	w.script(b, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass(), "one turn a pass")
	is.Equal(t, 1, w.turnsOn(a), "the older body goes first")
	is.Equal(t, 0, w.turnsOn(b))

	// A comment that lands between passes is read before the next turn.
	w.f.Say(a, "olga", "Use GitHub.")
	w.script(a, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass())
	is.Equal(t, a, w.lastTurn(), "the reply goes before the first turn")
	is.Equal(t, 1, w.pass())
	is.Equal(t, b, w.lastTurn())
	is.Equal(t, 0, w.pass())

	// A held node whose event Claude was already asked about is passed
	// over within the pass, and a pass with nothing else reports nothing.
	is.True(t, w.locks.TryLock(a, func() {}))
	w.f.Say(a, "olga", "Make it blue.")
	w.script(a, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass(), "Claude is asked about the held node's event")
	is.Equal(t, a, w.lastTurn())
	w.f.Say(b, "olga", "Make it dark.")
	w.script(b, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass())
	is.Equal(t, b, w.lastTurn(), "the held node is passed over")
	is.Equal(t, 0, w.pass())
	is.Len(t, 5, w.claude.turns, "no turn without something to do")
}

func TestARepliesGoBeforeFirstTurns(t *testing.T) {
	w := newWorld(t)
	a := w.f.Open("olga", "Sign in", "Please add sign-in.")
	w.script(a, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan("internal/web/**")})
	w.pass()
	is.Equal(t, node.Plan, w.rec(a).Step)

	// A 👍 approval newer than an untouched issue's body goes first, and
	// takes no run of Claude.
	b := w.f.Open("olga", "Dark mode", "Please add dark mode.")
	w.f.ThumbComment(w.node(a).SummaryID, "olga")
	is.Equal(t, 1, w.pass())
	is.True(t, w.rec(a).IsApproved())
	is.Len(t, 1, w.claude.turns, "a 👍 needs no turn")

	// So does a human comment on a node that has a summary.
	w.f.Say(a, "olga", "Thanks.")
	w.script(a, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass())
	is.Equal(t, a, w.lastTurn())
	is.Equal(t, 0, w.turnsOn(b))

	w.script(b, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass())
	is.Equal(t, b, w.lastTurn())
	is.Equal(t, 0, w.pass())
}

func TestAnOwedTurnAndAnOutcomeCheckGoBeforeFirstTurns(t *testing.T) {
	w := newWorld(t)
	p := w.f.Open("olga", "Accounts", "People need accounts.")
	plan := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}}}}
	w.script(p, interpret.Decision{Decision: interpret.Split, Agreement: plan})
	w.pass()

	x := w.f.Open("olga", "Dark mode", "Please add dark mode.")
	w.f.ThumbComment(w.node(p).SummaryID, "olga")
	is.Equal(t, 1, w.pass())
	child := w.node(p).Summary.Agreement.Children[0].Number
	is.True(t, child > x, "the sub-issue is newer than the untouched issue")

	// The sub-issue's first turn is owed, so it goes first.
	w.script(child, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	is.Equal(t, 1, w.pass())
	is.Equal(t, child, w.lastTurn())
	is.Equal(t, node.Build, w.rec(child).Step)

	// So does the parent's outcome check once its sub-issues are closed.
	w.f.SetClosed(child, true)
	w.script(p, func(turn interpret.Turn) interpret.Decision {
		is.Equal(t, interpret.CheckOutcome, turn.Task)
		return interpret.Decision{Decision: interpret.Met}
	})
	is.Equal(t, 1, w.pass())
	is.Equal(t, p, w.lastTurn())
	is.True(t, w.f.Issue(p).Closed)
	is.Equal(t, 0, w.turnsOn(x))

	w.script(x, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass())
	is.Equal(t, x, w.lastTurn())
	is.Equal(t, 0, w.pass())
}

func TestAFirstTurnGoesAfterThreeRepliesInARow(t *testing.T) {
	w := newWorld(t)
	a := w.f.Open("olga", "Sign in", "Please add sign-in.")
	w.script(a, interpret.Decision{Decision: interpret.None})
	w.pass()
	b := w.f.Open("olga", "Dark mode", "Please add dark mode.")
	reply := func() {
		t.Helper()
		w.f.Say(a, "olga", "One more thing.")
		w.script(a, interpret.Decision{Decision: interpret.None})
	}

	for range RepliesInARow {
		reply()
		is.Equal(t, 1, w.pass())
		is.Equal(t, a, w.lastTurn())
	}
	// A reply still waits, but the first turn goes next, and the count
	// starts over.
	reply()
	w.script(b, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass())
	is.Equal(t, b, w.lastTurn())
	is.Equal(t, 1, w.pass())
	is.Equal(t, a, w.lastTurn())

	// The count resets when no reply waits.
	for range RepliesInARow - 1 {
		reply()
		is.Equal(t, 1, w.pass())
	}
	is.Equal(t, 0, w.pass())
	c := w.f.Open("olga", "Search", "Please add search.")
	reply()
	is.Equal(t, 1, w.pass())
	is.Equal(t, a, w.lastTurn(), "the count started over")
	w.script(c, interpret.Decision{Decision: interpret.None})
	is.Equal(t, 1, w.pass())
	is.Equal(t, c, w.lastTurn())
	is.Equal(t, 0, w.pass())
}

func TestTheOldestGoesFirstWithinEachClass(t *testing.T) {
	w := newWorld(t)
	a := w.f.Open("olga", "Sign in", "Please add sign-in.")
	b := w.f.Open("olga", "Dark mode", "Please add dark mode.")
	w.script(a, interpret.Decision{Decision: interpret.None})
	w.script(b, interpret.Decision{Decision: interpret.None})
	w.pass()
	is.Equal(t, a, w.lastTurn())
	w.pass()
	is.Equal(t, b, w.lastTurn())

	w.f.Say(b, "olga", "First.")
	w.f.Say(a, "olga", "Second.")
	w.script(a, interpret.Decision{Decision: interpret.None})
	w.script(b, interpret.Decision{Decision: interpret.None})
	w.pass()
	is.Equal(t, b, w.lastTurn())
	w.pass()
	is.Equal(t, a, w.lastTurn())
	is.Equal(t, 0, w.pass())
}
