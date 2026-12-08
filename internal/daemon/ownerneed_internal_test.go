package daemon

import (
	"fmt"
	"slices"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
)

func TestOwnerReason(t *testing.T) {
	want := []struct {
		name   string
		within bool
	}{
		{"direction round", true}, {"go-ahead", true}, {"PR review", true}, {"hand-off", false},
		{"hold", false}, {"overrule", false}, {"state error", false}, {"other", false},
	}
	var got []ownerReason
	for r := ownerDirection; r <= ownerOther; r++ {
		got = append(got, r)
	}
	if len(got) != len(want) {
		t.Fatalf("got %d reasons, want %d", len(got), len(want))
	}
	for i, r := range got {
		if r.String() != want[i].name || r.withinTarget() != want[i].within {
			t.Errorf("reason %d is %q, within target %v, want %q, %v", i, r, r.withinTarget(), want[i].name, want[i].within)
		}
	}
}

func TestOwnerCountOf(t *testing.T) {
	c := ownerCountOf([]ownerNeed{{ownerDirection, "q-1"}, {ownerDirection, "q-2"}, {ownerHold, "hold-1"}})
	if c[ownerDirection] != 2 || c[ownerHold] != 1 || c[ownerGoAhead] != 0 || c.total() != 3 {
		t.Errorf("got %v, total %d", c, c.total())
	}
	if n := ownerCountOf(nil).total(); n != 0 {
		t.Errorf("no needs total %d", n)
	}
}

// ownerMarker is a transition marker with fields.
func ownerMarker(fields string) string {
	return "<!-- issuedog:transition " + fields + " -->"
}

func TestOwnerNeedsOf(t *testing.T) {
	// Comment IDs are n*100+1, n*100+2, ... (waitSnap).
	byOwner := waitSnap(9, nil)
	byOwner.Comments = append(byOwner.Comments, github.Comment{ID: 901, Author: waitOwner, Body: waitRoundMarker(1, 2)})
	cases := []struct {
		name string
		s    *github.Snapshot
		d    Dirt
		want []ownerNeed
	}{
		{"interviewer rounds", waitSnap(1, nil, waitRoundMarker(1, 2), waitRoundMarker(1, 2), waitRoundMarker(2, 1),
			ownerMarker("from=clarifying to=clarifying run=t typed=bug")), nil,
			[]ownerNeed{{ownerDirection, "q-1"}, {ownerDirection, "q-2"}}},
		{"planner round", waitSnap(1, nil, ownerMarker("from=planning to=planning run=p round=3 questions=1")), nil,
			[]ownerNeed{{ownerDirection, "q-3"}}},
		{"implementer round", waitSnap(1, nil, ownerMarker("from=in-progress to=clarifying run=i round=1 questions=2"),
			ownerMarker("from=in-progress to=clarifying run=j round=0 questions=0")), nil,
			[]ownerNeed{{ownerDirection, "q-1"}}},
		{"go-aheads", waitSnap(1, nil, waitRevision(1, "a"), waitRevision(2, "b"), waitRevision(2, "b")), Dirt{102: "x"},
			[]ownerNeed{{ownerGoAhead, "rev-1"}, {ownerGoAhead, "rev-2"}}},
		{"go-ahead with no rev", waitSnap(1, nil, ownerMarker("from=clarifying to=spec-review run=s"),
			ownerMarker("from=held to=spec-review cmd=5")), nil,
			[]ownerNeed{{ownerGoAhead, "rev-c101"}}},
		{"PR reviews", waitSnap(1, nil, ownerMarker("from=planned to=pr-open run=a pr=5"),
			ownerMarker("from=pr-open to=in-progress event=7"), ownerMarker("from=verifying to=pr-open run=b pr=5"),
			ownerMarker("from=pr-open to=held reason=owner at=pr-open cmd=50"), ownerMarker("from=held to=pr-open cmd=51")), nil,
			[]ownerNeed{{ownerPRReview, "pr-c101"}, {ownerPRReview, "pr-c103"}, {ownerHold, "hold-50"}}},
		{"hand-offs", waitSnap(1, nil, ownerMarker("from=intake to=needs-human event=p3"),
			ownerMarker("from=in-progress to=needs-human run=x"), ownerMarker("from=verifying to=needs-human event=v5"),
			ownerMarker("from=needs-human to=needs-human event=g7"), ownerMarker("from=ready to=needs-human by=owner event=99"),
			ownerMarker("from=needs-human to=held reason=owner at=needs-human cmd=60"), ownerMarker("from=held to=needs-human cmd=61")), nil,
			[]ownerNeed{{ownerHandoff, "handoff-c101"}, {ownerHandoff, "handoff-c102"}, {ownerHandoff, "handoff-c103"},
				{ownerHandoff, "handoff-c104"}, {ownerHold, "hold-60"}}},
		{"hand-off through a discussion", waitSnap(1, nil, ownerMarker("from=in-progress to=needs-human run=x"),
			ownerMarker("from=needs-human to=held reason=discussion at=needs-human origin=needs-human event=e1"),
			ownerMarker("from=held to=clarifying origin=needs-human cmd=8"),
			ownerMarker("from=clarifying to=needs-human origin=needs-human run=u")), nil,
			[]ownerNeed{{ownerHandoff, "handoff-c101"}, {ownerHold, "hold-e1"}}},
		{"holds", waitSnap(1, nil, ownerMarker("from=ready to=held reason=owner at=ready cmd=11"),
			ownerMarker("from=held to=ready cmd=12"),
			ownerMarker("from=ready to=held reason=discussion at=ready event=e1")+"\n<!-- issuedog:notice key=e1 -->",
			"<!-- issuedog:notice key=e2 -->", "<!-- issuedog:notice key=e2 -->",
			ownerMarker("from=held to=held reason=dropped at=ready event=p5"), ownerMarker("from=held to=held at=ready event=p6"),
			ownerMarker("from=held to=ready cmd=13"), ownerMarker("from=ready to=held at=ready reason=owner by=owner event=14"),
			ownerMarker("from=held to=ready by=owner event=15")), nil,
			[]ownerNeed{{ownerHold, "hold-11"}, {ownerHold, "hold-e1"}, {ownerHold, "notice-e2"}, {ownerHold, "hold-p5"}}},
		{"state errors", waitSnap(1, nil, "<!-- issuedog:error kind=a key=k1 -->", "<!-- issuedog:error kind=b key=k2 -->",
			"<!-- issuedog:error kind=a key=k1 ack=1 -->", "<!-- issuedog:error kind=a key=k1 -->"), nil,
			[]ownerNeed{{ownerStateError, "err-a-k1"}, {ownerStateError, "err-b-k2"}}},
		{"others", waitSnap(1, nil, "<!-- issuedog:origin verify=#7 run=v1 item=F1 -->", waitFlagMarker("handle"),
			ownerMarker("from=intake to=ready cmd=r55"), ownerMarker("from=planning to=plan-review run=p rev=1"),
			ownerMarker("from=held to=plan-review cmd=9 rev=1")), nil,
			[]ownerNeed{{ownerOther, "flag-102"}, {ownerOther, "followup-r55"}, {ownerOther, "plan-1"}}},
		{"not a follow-up", waitSnap(1, nil, ownerMarker("from=intake to=ready cmd=55")), nil, nil},
		{"dirty", waitSnap(1, nil, waitRoundMarker(1, 2), waitFlagMarker("handle")), Dirt{101: "x", 102: "x"}, nil},
		{"by another author", byOwner, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ownerNeedsOf(c.s, waitSlug, c.d.Has)
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
			c.s.Closed = true
			if closed := ownerNeedsOf(c.s, waitSlug, c.d.Has); !slices.Equal(closed, got) {
				t.Errorf("closed got %v, want %v", closed, got)
			}
		})
	}
}

// TestOwnerNeedsOfTestPlan counts the test plan's snapshots by reason.
func TestOwnerNeedsOfTestPlan(t *testing.T) {
	s := waitSnap(1, nil, waitRevision(1, "a"), waitRevision(2, "b"),
		"<!-- issuedog:error kind=a key=k1 -->", "<!-- issuedog:error kind=a key=k2 -->", "<!-- issuedog:error kind=a key=k1 ack=1 -->",
		waitRoundMarker(1, 1))
	got := ownerCountOf(ownerNeedsOf(s, waitSlug, Dirt{}.Has))
	want := ownerCount{ownerGoAhead: 2, ownerStateError: 2, ownerDirection: 1}
	if fmt.Sprint(got) != fmt.Sprint(want) || got.total() != 5 {
		t.Errorf("got %v, want %v", got, want)
	}
}
