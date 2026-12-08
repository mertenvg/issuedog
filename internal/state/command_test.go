package state

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
)

// The commands that would move the issue wait while it's held, or at the
// clarifying after a hold, whose latest transition carries an origin
// (SPEC §6.4). /resume, and the commands that move nothing,
// never wait, nor does anything at any other stage, or at a clarifying
// reached otherwise.
func TestCommandWaits(t *testing.T) {
	app := github.Author{Login: "issuedog[bot]", Type: "Bot"}
	at := func(markers ...string) Issue {
		s := &github.Snapshot{}
		for i, m := range markers {
			s.Comments = append(s.Comments, github.Comment{ID: int64(10 + i), Author: app, Body: "<!-- issuedog:transition " + m + " -->"})
		}
		return Derive(s, "issuedog", func(int64) bool { return false })
	}
	const review = "from=clarifying to=spec-review run=a"
	all := []string{"approve", "revise", "done", "track", "ignore"}
	for _, tc := range []struct {
		name  string
		is    Issue
		waits []string
	}{
		{"held", at(review, "from=spec-review to=held at=spec-review origin=spec-review reason=discussion event=c9"), all},
		{"at the clarifying after a hold", at(review, "from=spec-review to=held at=spec-review reason=owner cmd=5",
			"from=held to=clarifying at=spec-review origin=spec-review cmd=6"), all},
		{"after a question round there, which carries the origin", at(review, "from=held to=clarifying at=spec-review origin=spec-review event=h11",
			"from=clarifying to=clarifying round=1 run=b origin=spec-review questions=2"), all},
		{"at spec-review", at(review), nil},
		{"at a clarifying /revise reached", at(review, "from=spec-review to=clarifying cmd=7 seen=7"), nil},
		{"at a clarifying whose origin is no stage to go back to", at(review, "from=held to=clarifying at=spec-review origin=held event=h11"), nil},
		{"after a question round there that lost the origin", at(review, "from=held to=clarifying at=spec-review origin=spec-review event=h11",
			"from=clarifying to=clarifying round=1 run=b questions=2"), nil},
	} {
		var got []string
		for _, name := range []string{"approve", "revise", "done", "track", "ignore", "resume", "hold", "priority", "model", "effort"} {
			if (Command{Name: name}).Waits(tc.is) {
				got = append(got, name)
			}
		}
		if !slices.Equal(got, tc.waits) {
			t.Errorf("%s: %q wait; want %q", tc.name, got, tc.waits)
		}
		if want := tc.is.Stage == Clarifying && len(tc.waits) > 0; tc.is.AfterHold() != want {
			t.Errorf("%s: AfterHold = %t; want %t", tc.name, !want, want)
		}
	}
}

func TestParseCommand(t *testing.T) {
	for _, tc := range []struct {
		body string
		want Command
		ok   bool
	}{
		{"/approve", Command{Name: "approve"}, true},
		{"  /HOLD \r\nwaiting on a vendor", Command{Name: "hold", Text: "waiting on a vendor"}, true},
		{"/revise make it shorter\nand clearer", Command{Name: "revise", Arg: "make it shorter", Text: "make it shorter\nand clearer"}, true},
		{"/priority p1", Command{Name: "priority", Arg: "p1", Text: "p1"}, true},
		{"/frob it", Command{Name: "frob", Arg: "it", Text: "it"}, true},
		{"/approve.", Command{Name: "approve", Arg: ".", Text: ".", glued: true}, true},
		{"/frob.", Command{}, false},
		{"approve", Command{}, false},
		{"/usr/bin is missing", Command{}, false},
		{"1a 2c\n/hold", Command{}, false},
		{"/1", Command{}, false},
		{"/", Command{}, false},
	} {
		if got, ok := ParseCommand(tc.body); got != tc.want || ok != tc.ok {
			t.Errorf("ParseCommand(%q) = %+v, %v; want %+v, %v", tc.body, got, ok, tc.want, tc.ok)
		}
	}
}

func TestCommandCheck(t *testing.T) {
	for _, tc := range []struct {
		body  string
		stage Stage
		want  error
	}{
		{"/approve", SpecReview, nil},
		{"/approve", Ready, ErrWrongStage},
		{"/revise\nshorter", SpecReview, nil},
		{"/revise\nshorter", PlanReview, ErrWrongStage},
		{"/revise\nshorter", Planned, ErrWrongStage},
		{"/approve", PlanReview, ErrWrongStage},
		{"/approve", Planned, ErrWrongStage},
		{"/revise", SpecReview, ErrBadArgument},
		{"/revise.notes", SpecReview, ErrBadArgument},
		{"/priority p3", Held, nil},
		{"/priority p9", Ready, ErrBadArgument},
		{"/hold now", Ready, ErrBadArgument},
		{"/done", NeedsHuman, nil},
		{"/done", Ready, ErrWrongStage},
		{"/frob", Ready, ErrUnknownCommand},
		{"/track", Intake, nil},
		{"/TRACK", Intake, nil},
		{"/track", Clarifying, ErrWrongStage},
		{"/track", Held, ErrWrongStage},
		{"/track it", Intake, ErrBadArgument},
		{"/ignore", Intake, nil},
		{"/ignore", Clarifying, ErrWrongStage},
		{"/ignore.", Intake, ErrBadArgument},
	} {
		c, ok := ParseCommand(tc.body)
		if !ok {
			t.Fatalf("%q isn't a command", tc.body)
		}
		if err := c.Check(tc.stage); !errors.Is(err, tc.want) {
			t.Errorf("%q at %s: Check = %v, want %v", tc.body, tc.stage, err, tc.want)
		}
	}
}

// /model and /effort take a value, or "verifier" and a value, at any stage.
// Check leaves the value itself to the daemon's handlers.
func TestCommandSetting(t *testing.T) {
	for _, tc := range []struct {
		body     string
		value    string
		verifier bool
		check    error
	}{
		{"/model opus", "opus", false, nil},
		{"/MODEL Verifier claude-opus-5-5", "claude-opus-5-5", true, nil},
		{"/model VERIFIER opus", "opus", true, nil},
		{"/effort VERIFIER", "", false, ErrBadArgument},
		{"/effort verifier max\nnotes below", "max", true, nil},
		{"/effort \thigh ", "high", false, nil},
		{"/model gpt", "gpt", false, nil},
		{"/effort extreme", "extreme", false, nil},
		{"/model", "", false, ErrBadArgument},
		{"/model verifier", "", false, ErrBadArgument},
		{"/model opus sonnet", "", false, ErrBadArgument},
		{"/effort verifier max now", "", false, ErrBadArgument},
		{"/effort", "", false, ErrBadArgument},
		{"/model.opus", "", false, ErrBadArgument},
	} {
		c, ok := ParseCommand(tc.body)
		if !ok {
			t.Fatalf("%q isn't a command", tc.body)
		}
		if v, verifier := c.Setting(); v != tc.value || verifier != tc.verifier {
			t.Errorf("%q: Setting = %q, %t; want %q, %t", tc.body, v, verifier, tc.value, tc.verifier)
		}
		for _, stage := range []Stage{Ready, Held, SpecReview} {
			if err := c.Check(stage); !errors.Is(err, tc.check) {
				t.Errorf("%q at %s: Check = %v, want %v", tc.body, stage, err, tc.check)
			}
		}
	}
}

// /approve and /revise apply only at spec-review, and their rejection
// anywhere else names spec-review alone as the stage they apply at: there's
// no plan review.
func TestReviewCommandsOnlyAtSpecReview(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"/approve", "/revise shorter"} {
		c, _ := ParseCommand(body)
		for _, stage := range []Stage{PlanReview, Planned, Planning} {
			err := c.Check(stage)
			if !errors.Is(err, ErrWrongStage) || !strings.Contains(err.Error(), "applies only at `spec-review`, and this issue is at `"+string(stage)+"`") ||
				strings.Contains(err.Error(), "or `") {
				t.Errorf("%q at %s: Check = %v, want it to apply only at spec-review", body, stage, err)
			}
		}
	}
}

// Nothing sends a plan back (SPEC §7.4): only a move from spec-review to
// clarifying does, and a plan-review → planning move from before plan
// review ended carries no notes into planning.
func TestSendsBack(t *testing.T) {
	t.Parallel()
	if !sendsBack(SpecReview, Clarifying) {
		t.Error("sendsBack(spec-review, clarifying) = false, want true")
	}
	if sendsBack(PlanReview, Planning) {
		t.Error("sendsBack(plan-review, planning) = true, want false")
	}
}

// At planning, no comment is the notes (SPEC §7.4): not even one whose
// revision request moved the issue from plan-review to planning before
// plan review ended, through a hold or not.
func TestNotesAtPlanning(t *testing.T) {
	t.Parallel()
	const (
		back   = "from=plan-review to=planning cmd=5 seen=5"
		hold   = "from=planning to=held at=planning reason=owner cmd=6 seen=5"
		resume = "from=held to=planning cmd=7 seen=5"
	)
	for _, tt := range []struct {
		name    string
		markers []string
	}{
		{"sent back", []string{back}},
		{"through a hold", []string{back, hold, resume}},
		{"through a hand-set planning", []string{back, hold, "from=held to=planning by=owner event=8 seen=5"}},
		{"a spec approval", []string{"from=spec-review to=planning rev=1 body=aaaaaaaa cmd=5 seen=5"}},
	} {
		if got := Derive(heldStackSnap(tt.markers...), slug, clean).Notes(); got != 0 {
			t.Errorf("%s: notes = %d, want 0", tt.name, got)
		}
	}
}

// At planning after a plan-review → planning move from before plan review
// ended, the request that made it isn't among Inputs, as nothing sends a plan
// back (SPEC §7.4): only what came after it, or while held, is.
func TestInputsAtPlanning(t *testing.T) {
	t.Parallel()
	const (
		plan   = "from=planning to=plan-review rev=1 run=p1 seen=1"
		back   = "from=plan-review to=planning cmd=2 seen=2"
		hold   = "from=planning to=held at=planning reason=owner cmd=4 seen=2"
		resume = "from=held to=planning cmd=7 seen=2"
	)
	inputs := func(s *github.Snapshot) []int64 {
		var ids []int64
		is := Derive(s, slug, clean)
		for _, c := range is.Inputs(s, func(c github.Comment) bool { return c.Author == owner }) {
			ids = append(ids, c.ID)
		}
		return ids
	}
	// Unheld, 1: the plan comment's move; 2: the request; 3: its move; 4: a
	// comment after it. Held, 4 is /hold; 5: the hold; 6: a comment while
	// held; 7: /resume. Then markers.
	snap := func(request string, held bool, markers ...string) *github.Snapshot {
		s := heldStackSnap(plan, "", back, "")
		s.Comments[1].Body, s.Comments[3].Body = request, "and add X"
		if held {
			s = heldStackSnap(plan, "", back, "", hold, "", "")
			s.Comments[1].Body, s.Comments[3].Body, s.Comments[6].Body = request, "/hold", "/resume"
		}
		for _, m := range markers {
			s.Comments = append(s.Comments, github.Comment{ID: int64(len(s.Comments) + 1), Author: appBot, Body: "<!-- issuedog:transition " + m + " -->"})
		}
		return s
	}
	for _, tt := range []struct {
		name string
		s    *github.Snapshot
		want []int64
	}{
		{"what came after the request", snap("too long", false), []int64{4}},
		{"nor is a /revise", snap("/revise shorter", false), []int64{4}},
		{"while held, there's none", snap("too long", true), nil},
		{"after /resume, what came while held", snap("too long", true, resume), []int64{6}},
		{"nor is a /revise after a hold", snap("/revise shorter", true, resume), []int64{6}},
		{"after a move out of held to plan-review, there's none", snap("too long", true, "from=held to=plan-review by=owner event=9 seen=2"), nil},
		{"after the planner's round, the notes are gone", snap("too long", false, "from=planning to=planning round=1 questions=2 run=b seen=4"), nil},
	} {
		if got := inputs(tt.s); !slices.Equal(got, tt.want) {
			t.Errorf("%s: inputs = %v, want %v", tt.name, got, tt.want)
		}
	}
}
