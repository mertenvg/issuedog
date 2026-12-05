package daemon

import (
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// replanMove is a task's move to planning from in-progress or verifying
// with replan=1, and nothing else: not the interviewer's plan move, which
// carries replan=1 too, nor a move to planning without it, nor the cap's
// hand-off. replannedBefore is whether any of an issue's markers is one.
func TestReplanMove(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		marker string
		want   bool
	}{
		{"from in-progress", "<!-- issuedog:transition from=in-progress to=planning event=ain-progress-5 replan=1 seen=6 -->", true},
		{"from verifying", "<!-- issuedog:transition from=verifying to=planning event=v7 head=abc replan=1 -->", true},
		{"the verifier's", "<!-- issuedog:transition from=verifying to=planning run=r1 head=abc replan=1 -->", true},
		{"with no replan", "<!-- issuedog:transition from=in-progress to=planning event=ain-progress-5 -->", false},
		{"with replan=0", "<!-- issuedog:transition from=verifying to=planning event=v7 replan=0 -->", false},
		{"the interviewer's plan move", "<!-- issuedog:transition from=clarifying to=planning run=r2 replan=1 origin=planning -->", false},
		{"the cap's hand-off", "<!-- issuedog:transition from=in-progress to=needs-human event=ain-progress-5 replan=1 -->", false},
		{"not a transition", "<!-- issuedog:error kind=attempts from=in-progress to=planning replan=1 key=1 -->", false},
	} {
		ms := github.ParseMarkers(tt.marker)
		if len(ms) != 1 {
			t.Fatalf("%s: %d markers in %s", tt.name, len(ms), tt.marker)
		}
		if got := replanMove(ms[0]); got != tt.want {
			t.Errorf("%s: replanMove = %t, want %t", tt.name, got, tt.want)
		}
		is := state.Issue{Markers: append(github.ParseMarkers("<!-- issuedog:transition from=ready to=in-progress event=p5 -->"), ms[0])}
		if got := replannedBefore(is); got != tt.want {
			t.Errorf("%s: replannedBefore = %t, want %t", tt.name, got, tt.want)
		}
	}
	if replannedBefore(state.Issue{}) {
		t.Error("replannedBefore with no markers = true, want false")
	}
}

// The notice is the App's opening, the account as given, and its closing,
// naming nobody and with no cc line; with no account, the two alone.
func TestRenderReplanNotice(t *testing.T) {
	t.Parallel()
	opening := "This task's 3 attempts in this round failed. Before I hand it to the owner, I'm re-planning it once, " +
		"with a narrower scope or a different approach. If the re-planned task reaches its attempt cap too, I'll hand it off."
	closing := "The rewritten task starts a new round at `ready`."
	if got, want := renderReplanNotice(3, "- Attempt 1: the account."), opening+"\n\n- Attempt 1: the account.\n\n"+closing; got != want {
		t.Errorf("renderReplanNotice =\n%s\nwant\n%s", got, want)
	}
	got := renderReplanNotice(3, "")
	if want := opening + "\n\n" + closing; got != want {
		t.Errorf("renderReplanNotice with no account =\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(got, "@") || strings.Contains(got, "cc ") {
		t.Errorf("renderReplanNotice =\n%s\nwant no mention, and no cc line", got)
	}
}

// A task at planning after its re-plan has no hand-off waiting, and
// waitFind gives it no item: the re-plan's move is no hand-off, and no
// planner round.
func TestReplanAtPlanningWaitsOnNobody(t *testing.T) {
	t.Parallel()
	s := waitSnap(9, []string{"stage:planning"},
		"<!-- issuedog:transition from=ready to=in-progress event=p5 -->",
		"The task's attempts failed.\n\n<!-- issuedog:transition from=in-progress to=planning event=ain-progress-901 replan=1 seen=901 -->")
	s.Type = "task"
	for _, from := range []string{"in-progress", "verifying"} {
		if from == "verifying" {
			s.Comments[1].Body = "The task's attempts failed.\n\n<!-- issuedog:transition from=verifying to=planning event=v901 head=abc replan=1 seen=901 -->"
		}
		if id, ok := latestHandoff(s, waitSlug, Dirt{}.Has); ok {
			t.Errorf("from %s: latestHandoff = %d, true; want none", from, id)
		}
		items, err := waitFind(waitIn(s, Dirt{}))
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 0 {
			t.Errorf("from %s: waitFind = %+v; want no item", from, items)
		}
	}
}
