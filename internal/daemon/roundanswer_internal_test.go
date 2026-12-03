package daemon

import (
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// answerMarker is a transition marker with fields.
func answerMarker(fields map[string]string) github.Marker {
	return github.Marker{Kind: "transition", Fields: fields}
}

// A round's answer by 👍 is a move from a stage to itself, keyed by a
// reaction, with answered=. Nothing else is.
func TestRoundAnswerMove(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		fields map[string]string
		want   bool
	}{
		{"at clarifying", map[string]string{"from": "clarifying", "to": "clarifying", "cmd": "r9", "answered": "1", "by": "owner"}, true},
		{"at planning", map[string]string{"from": "planning", "to": "planning", "cmd": "r9", "answered": "2", "by": "owner"}, true},
		{"a round", map[string]string{"from": "clarifying", "to": "clarifying", "run": "iv1", "round": "1", "questions": "2"}, false},
		{"no answered", map[string]string{"from": "clarifying", "to": "clarifying", "cmd": "r9"}, false},
		{"keyed by a comment", map[string]string{"from": "clarifying", "to": "clarifying", "cmd": "9", "answered": "1"}, false},
		{"to another stage", map[string]string{"from": "clarifying", "to": "spec-review", "cmd": "r9", "answered": "1"}, false},
	} {
		if got := roundAnswerMove(answerMarker(tt.fields)); got != tt.want {
			t.Errorf("%s: roundAnswerMove = %v, want %v", tt.name, got, tt.want)
		}
	}
	if roundAnswerMove(github.Marker{Kind: "revision", Fields: map[string]string{"from": "planning", "to": "planning", "cmd": "r9", "answered": "1"}}) {
		t.Error("a revision marker is a round's answer")
	}
}

// planEntry looks through a planner round and its answer by 👍 to the move
// that put the issue at planning, so a plan after a hold's origin still
// waits for review (planSkipsReview).
func TestPlanEntryThroughRoundAnswer(t *testing.T) {
	t.Parallel()
	entry := answerMarker(map[string]string{"from": "clarifying", "to": "planning", "origin": "planning", "run": "iv2", "replan": "1"})
	is := state.Issue{Stage: state.Planning, Markers: []github.Marker{
		answerMarker(map[string]string{"from": "intake", "to": "clarifying", "event": "5"}),
		entry,
		answerMarker(map[string]string{"from": "planning", "to": "planning", "run": "pl1", "round": "1", "questions": "2", "seen": "1003"}),
		answerMarker(map[string]string{"from": "planning", "to": "planning", "cmd": "r9", "answered": "1", "by": "owner", "seen": "1004"}),
	}}
	if got := planEntry(is); got.Fields["run"] != "iv2" {
		t.Errorf("planEntry = %v, want %v", got, entry)
	}
	if planSkipsReview(false, state.ClassStory, is) {
		t.Error("a plan after a hold skips review once a 👍 answered its round")
	}
}
