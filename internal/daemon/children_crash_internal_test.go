package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// childrenCrashTimed is s with its comments posted a minute apart, in
// order, from a fixed time.
func childrenCrashTimed(s *github.Snapshot) *github.Snapshot {
	for i := range s.Comments {
		s.Comments[i].CreatedAt = time.Date(2026, 10, 1, 12, i, 0, 0, time.UTC)
	}
	return s
}

// childrenCrashPlan is comment id, the golden epic plan on issue 7 as plan
// revision rev, as the planner posts it: the move from planning to
// planned, with rev=, the plan-data and the plan revision marker.
func childrenCrashPlan(t *testing.T, id int64, rev int) github.Comment {
	t.Helper()
	body, err := planCommentBody(goldenPlan(t, "epic-plan"), planFacts{Issue: 7, Rev: rev, MaxTasks: 10, Priority: "p2"})
	if err != nil {
		t.Fatal(err)
	}
	return github.Comment{ID: id, Author: planTestApp, Body: body}
}

// childrenCrashPlanned is epic 7 at planning by its spec's approval (101),
// then planned by plan revision 1's comment (102), itself the move into
// planned, then after, as for planTestIssue, from 103 on.
func childrenCrashPlanned(t *testing.T, after ...string) *github.Snapshot {
	t.Helper()
	s := planTestIssue(7, "epic", false, append([]string{planTestApproval, "app: plan"}, after...)...)
	s.Comments[1] = childrenCrashPlan(t, 102, 1)
	return childrenCrashTimed(s)
}

// childrenCrashRevised is childrenCrashPlanned sent back to planning by
// the owner (103), then planned again by plan revision 2's comment (104),
// so its plan first moved it into planned at revision 1 (102), and again
// at revision 2. Then after, from 105 on.
func childrenCrashRevised(t *testing.T, after ...string) *github.Snapshot {
	t.Helper()
	s := childrenCrashPlanned(t, append([]string{"app: from=planned to=planning event=11 by=owner", "app: plan"}, after...)...)
	s.Comments[3] = childrenCrashPlan(t, 104, 2)
	return childrenCrashTimed(s)
}

// childrenCrashLegacy is epic 7 planned as before plan review ended: plan
// revision 1's comment moved it to plan-review (102), and the owner's 👍
// approved it into planned (103), its body naming the revision's hash.
// Then the owner sent it back to planning (104), and plan revision 2's
// comment moved it into planned (105).
func childrenCrashLegacy(t *testing.T) *github.Snapshot {
	t.Helper()
	s := planTestIssue(7, "epic", false, planTestApproval, "app: plan", "app: approval",
		"app: from=planned to=planning event=11 by=owner", "app: plan")
	plan := childrenCrashPlan(t, 102, 1).Body
	plan, err := planRevision(strings.Replace(plan[:strings.LastIndex(plan, "\n")], "to=planned", "to=plan-review", 1), 1)
	if err != nil {
		t.Fatal(err)
	}
	ms := github.ParseMarkers(plan)
	s.Comments[1].Body = plan
	s.Comments[2].Body = fmt.Sprintf("Approved.\n\n<!-- issuedog:transition from=plan-review to=planned cmd=r9 rev=1 body=%s seen=102 -->",
		ms[len(ms)-1].Fields["body"])
	s.Comments[4] = childrenCrashPlan(t, 105, 2)
	return childrenCrashTimed(s)
}

// childrenCrashComment is s's comment id, or fails t.
func childrenCrashComment(t *testing.T, s *github.Snapshot, id int64) github.Comment {
	t.Helper()
	i := slices.IndexFunc(s.Comments, func(c github.Comment) bool { return c.ID == id })
	if i < 0 {
		t.Fatalf("#%d has no comment %d", s.Number, id)
	}
	return s.Comments[i]
}

// The children are listed since the plan's first move into planned: the
// earliest clean App comment holding a move into planned that names a
// plan revision, any of them, or the latest one's, if that's earlier
// (SPEC §5.2, "Finding a child, without search"). A plan comment is that
// move, as plan review is no longer a stage, and an earlier revision's
// counts, so a revision's kept child that someone unlinked by hand is
// still found (#362). An approval from plan-review, from before plan
// review ended, counts too, though its plan comment moved to plan-review.
// A dirty comment, a person's marker, and a move into planned that names
// no revision, as from a hold, or a rev that isn't one, don't count. A
// revision is planned against the children listed since then too.
func TestChildrenSinceFirstApproval(t *testing.T) {
	t.Parallel()
	clean := func(int64) bool { return false }
	revised := childrenCrashRevised(t)
	before := func(c github.Comment) *github.Snapshot {
		s := childrenCrashRevised(t)
		s.Comments = slices.Insert(s.Comments, 0, c)
		return childrenCrashTimed(s)
	}
	held := github.Comment{ID: 99, Author: planTestApp, Body: "Resumed.\n\n<!-- issuedog:transition from=held to=planned cmd=98 -->"}
	byOwner := github.Comment{ID: 99, Author: github.Author{Login: "owner", Type: "User"},
		Body: "<!-- issuedog:transition from=planning to=planned rev=1 run=p8 -->"}
	noRev := github.Comment{ID: 99, Author: planTestApp, Body: "Planned.\n\n<!-- issuedog:transition from=planning to=planned rev=x run=p8 -->"}
	legacy := childrenCrashLegacy(t)
	for _, tc := range []struct {
		name         string
		s            *github.Snapshot
		dirty        func(int64) bool
		move, wantID int64 // the latest move into planned's comment, and the one since which the children are listed
	}{
		{"one plan", childrenCrashPlanned(t), clean, 102, 102},
		{"a revision", revised, clean, 104, 102},
		{"the first plan dirty", revised, func(id int64) bool { return id == 102 }, 104, 104},
		{"a move with no revision before it", before(held), clean, 104, 102},
		{"a person's marker before it", before(byOwner), clean, 104, 102},
		{"a move whose rev isn't a revision before it", before(noRev), clean, 104, 102},
		{"an approval from plan-review before it", legacy, clean, 105, 103},
		{"an approval from plan-review dirty", legacy, func(id int64) bool { return id == 103 }, 105, 105},
	} {
		if m, ok := state.ApprovedPlanMove(tc.s, "issuedog", tc.dirty); !ok || m.ID != tc.move {
			t.Errorf("%s: the latest move into planned is comment %d, found %t; want %d", tc.name, m.ID, ok, tc.move)
		}
		got := childrenSince(tc.s, "issuedog", tc.dirty, childrenCrashComment(t, tc.s, tc.move))
		if want := childrenCrashComment(t, tc.s, tc.wantID).CreatedAt; !got.Equal(want) {
			t.Errorf("%s: since %s, want %s, comment %d's", tc.name, got, want, tc.wantID)
		}
	}

	// Sent back to planning after revision 1, the plan is a revision of
	// revision 1, moved by its plan comment, with the children listed
	// since then.
	back := childrenCrashPlanned(t, "app: from=planned to=planning event=11 by=owner")
	pr, err := planPriorOf(back, "issuedog", state.Derive(back, "issuedog", clean), clean)
	if err != nil || pr == nil {
		t.Fatalf("planPriorOf: %+v, %v; want a revision's prior", pr, err)
	}
	first := childrenCrashComment(t, back, 102).CreatedAt
	if pr.Rev != 1 || pr.move.ID != 102 || !pr.since.Equal(first) {
		t.Errorf("planPriorOf: revision %d, moved by comment %d, the children listed since %s; want revision 1, moved by 102, since %s",
			pr.Rev, pr.move.ID, pr.since, first)
	}
	// Sent back again after revision 2, it's a revision of revision 2,
	// moved by its plan comment, with the children listed since revision
	// 1's.
	again := childrenCrashRevised(t, "app: from=planned to=planning event=12 by=owner")
	pr2, err := planPriorOf(again, "issuedog", state.Derive(again, "issuedog", clean), clean)
	if err != nil || pr2 == nil {
		t.Fatalf("planPriorOf after revision 2: %+v, %v; want a revision's prior", pr2, err)
	}
	if pr2.Rev != 2 || pr2.move.ID != 104 || !pr2.since.Equal(first) {
		t.Errorf("planPriorOf after revision 2: revision %d, moved by comment %d, the children listed since %s; "+
			"want revision 2, moved by 104, since %s, revision 1's plan comment", pr2.Rev, pr2.move.ID, pr2.since, first)
	}
	f := githubtest.New(t, "o/r", "issuedog")
	f.AddIssue("owner", "Plan me", "body")
	st := &Step{Applier: &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}}
	if err := pr2.read(context.Background(), st, &github.Snapshot{Number: 1}); err != nil {
		t.Fatal(err)
	}
	since := "since=" + url.QueryEscape(first.UTC().Format(time.RFC3339))
	if !slices.ContainsFunc(f.Requests(), func(r githubtest.Request) bool {
		return r.Method == http.MethodGet && r.Path == "/issues" && strings.Contains(r.Query, since)
	}) {
		t.Errorf("planPrior.read listed no issues since the plan's first move into planned, %s: %+v", first, f.Requests())
	}
}

// The children's state error ends at a transition marker in a later
// comment, as a transition error does, so the parent's next move ends it,
// and an ack ends it too (SPEC §5.3, Open).
func TestChildrenErrorOpen(t *testing.T) {
	t.Parallel()
	const toPlanned = "<!-- issuedog:transition from=planning to=planned rev=1 run=p1 -->"
	stuck := openErrMarker(childrenErrKind, "1", "")
	none := func(int64) bool { return false }
	for _, tc := range []struct {
		name string
		s    *github.Snapshot
		want []string // kind/key@comment
	}{
		{"posted at planned", openErrSnap("", toPlanned, stuck), []string{"children/1@2"}},
		{"the parent's next move ends it", openErrSnap("", toPlanned, stuck,
			"<!-- issuedog:transition from=planned to=held at=planned reason=owner cmd=7 -->"), nil},
		{"an ack ends it", openErrSnap("", toPlanned, stuck, openErrMarker(childrenErrKind, "1", "r8")), nil},
	} {
		open, err := openErrors(tc.s, state.Derive(tc.s, openErrSlug, none), func() ([]github.Comment, error) { return nil, nil }, nil, nil)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		var got []string
		for _, e := range open {
			got = append(got, fmt.Sprintf("%s/%s@%d", e.Kind, e.Key, e.Comment))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: open errors = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A first plan's children are listed from its first approval, unless a
// clean App record moved the parent back to planning as its plan comment
// was made dirty before its children were all created: then they're
// listed from the latest clean move before the earliest such record, the
// move into planning the dirty plan's move was from, so a stale child
// filed but never linked, which nothing updated since, is found (#1262).
// With no such record, or one that's dirty or a person's, or one after
// since, the listing is from since.
func TestChildrenStaleSince(t *testing.T) {
	t.Parallel()
	const record = "app: from=planning to=planning event=plan-dirty-102 seen=101"
	again := func(after ...string) *github.Snapshot {
		s := planTestIssue(7, "epic", false, append([]string{planTestApproval, "app: plan", record, "app: plan"}, after...)...)
		s.Comments[1], s.Comments[3] = childrenCrashPlan(t, 102, 1), childrenCrashPlan(t, 104, 1)
		return childrenCrashTimed(s)
	}
	twice := planTestIssue(7, "epic", false, planTestApproval, "app: plan", record, "app: plan",
		"app: from=planning to=planning event=plan-dirty-104 seen=103", "app: plan")
	twice.Comments[1], twice.Comments[3], twice.Comments[5] = childrenCrashPlan(t, 102, 1), childrenCrashPlan(t, 104, 1), childrenCrashPlan(t, 106, 1)
	childrenCrashTimed(twice)
	byOwner := again()
	byOwner.Comments[2].Author = github.Author{Login: "owner", Type: "User"}
	noBefore := again()
	noBefore.Comments = noBefore.Comments[1:]
	dirtyPlan := func(id int64) bool { return id == 102 }
	for _, tc := range []struct {
		name    string
		s       *github.Snapshot
		dirty   func(int64) bool
		sinceID int64 // the comment the first approval is
		wantID  int64 // the comment the children are listed from, or 0 for the body
	}{
		{"written again", again(), dirtyPlan, 104, 101},
		{"written again twice", twice, func(id int64) bool { return id == 102 || id == 104 }, 106, 101},
		{"no record", childrenCrashRevised(t), dirtyPlan, 104, 104},
		{"the record dirty", again(), func(id int64) bool { return id == 102 || id == 103 }, 104, 104},
		{"the record a person's", byOwner, dirtyPlan, 104, 104},
		{"the record after since", again(), func(int64) bool { return false }, 102, 102},
		{"no move before the record", noBefore, dirtyPlan, 104, 0},
	} {
		since := childrenCrashComment(t, tc.s, tc.sinceID).CreatedAt
		got := childrenStaleSince(tc.s, "issuedog", tc.dirty, since)
		want := tc.s.CreatedAt
		if tc.wantID != 0 {
			want = childrenCrashComment(t, tc.s, tc.wantID).CreatedAt
		}
		if !got.Equal(want) {
			t.Errorf("%s: listed from %s, want %s, comment %d's", tc.name, got, want, tc.wantID)
		}
	}
}
