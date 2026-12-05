package daemon_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// No plan is approved by 👍 or /approve any more (#268, until plan review
// ended): the planner's plan comment moves the issue to planned itself
// (SPEC §7.2), so a trusted 👍 on it, or a trusted /approve after it,
// writes no move, and /approve gets the App's 👎 and a reply naming the
// only stage it applies at, spec-review. Plan comments are posted as the
// planner's run posts them, by a move with Move.PlanRev, or, for an issue
// left at plan-review from before, as legacyPlanMove writes them.

// planText is the text of plan revision rev of issue n.
func planText(n, rev int) string {
	return fmt.Sprintf("### Plan for #%d (rev %d)\n\nT1. Do it.", n, rev)
}

// planAbove is plan revision rev's comment above its last line, as a move
// with PlanRev from planning writes it: the text and the transition
// marker, keyed run=p<rev>.
func planAbove(n, rev int) string {
	return fmt.Sprintf("%s\n\n<!-- issuedog:transition from=planning to=plan-review rev=%d run=p%d -->", planText(n, rev), rev, rev)
}

// planHash is plan revision rev's hash (state.PlanHash).
func planHash(n, rev int) string { return state.BodyHash(planAbove(n, rev)) }

// planComment is plan revision rev's whole comment.
func planComment(n, rev int) string {
	return fmt.Sprintf("%s\n<!-- issuedog:revision kind=plan rev=%d body=%s -->", planAbove(n, rev), rev, planHash(n, rev))
}

// moveOn applies m to issue n from a fresh client, as a run's move would,
// or a move to plan-review as before plan review ended (legacyPlanMove),
// and fails t unless its comment's ID is want.
func moveOn(t testing.TB, f *githubtest.Fake, n int, m daemon.Move, want int64) {
	t.Helper()
	c := f.Client(t)
	s, err := c.Snapshot(context.Background(), "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	if m.To == state.PlanReview && m.Trigger == state.TriggerPlanValid {
		if got := legacyPlanMove(t, f, s, m); got != want {
			t.Fatalf("move's comment ID = %d, want %d", got, want)
		}
		return
	}
	a := &daemon.Applier{Client: c, Owner: "o", Repo: "r", AppSlug: slug}
	if err := a.Transition(context.Background(), s, clean, m); err != nil {
		t.Fatal(err)
	}
	if got := s.Comments[len(s.Comments)-1].ID; got != want {
		t.Fatalf("move's comment ID = %d, want %d", got, want)
	}
}

// legacyPlanMove writes m, the planner's move from planning to plan-review,
// on s as Applier.Transition wrote it before plan review ended (SPEC §7.2),
// with its stage label, and returns its comment's ID: no row leads there
// now, so an issue at plan-review is one left there from before.
func legacyPlanMove(t testing.TB, f *githubtest.Fake, s *github.Snapshot, m daemon.Move) int64 {
	t.Helper()
	fields := map[string]string{"from": string(state.Planning), "to": string(state.PlanReview), m.Key.Field: m.Key.ID}
	maps.Copy(fields, m.Fields)
	if m.PlanRev > 0 {
		fields["rev"] = strconv.Itoa(m.PlanRev)
	}
	marker, err := github.FormatMarker(github.Marker{Kind: "transition", Fields: fields})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range m.Markers {
		more, err := github.FormatMarker(x)
		if err != nil {
			t.Fatal(err)
		}
		marker += "\n" + more
	}
	body := github.Escape(m.Text) + "\n\n" + marker
	if m.PlanRev > 0 {
		body += fmt.Sprintf("\n<!-- issuedog:revision kind=plan rev=%d body=%s -->", m.PlanRev, state.BodyHash(body))
	}
	id := f.AddComment(s.Number, app, body)
	for _, l := range s.Labels {
		if strings.HasPrefix(l, "stage:") {
			f.RemoveLabel(s.Number, app, l)
		}
	}
	f.AddLabel(s.Number, app, "stage:plan-review")
	return id
}

// postPlan posts plan revision rev on issue n, with the planner's move from
// planning to plan-review, as comment want.
func postPlan(t testing.TB, f *githubtest.Fake, n, rev int, want int64) {
	t.Helper()
	moveOn(t, f, n, daemon.Move{To: state.PlanReview, Trigger: state.TriggerPlanValid,
		Key: state.Key{Field: "run", ID: fmt.Sprintf("p%d", rev)}, PlanRev: rev, Text: planText(n, rev)}, want)
}

// replan sends issue 1 back to planning, comment back, and posts plan
// revision rev, comment back+1.
func replan(t testing.TB, f *githubtest.Fake, rev int, back int64) {
	t.Helper()
	moveOn(t, f, 1, daemon.Move{To: state.Planning, Trigger: state.TriggerPlanReviewEnded, Key: state.Key{Field: "run", ID: fmt.Sprintf("b%d", rev)}}, back)
	postPlan(t, f, 1, rev, back+1)
}

// planReview files issue 1, an epic with body "body", at planning, set by
// the App: label event 9001, comment 1001, revision 1 of its spec, and
// comment 1002, its approval. Comment 1003 is plan revision 1, posted with
// the planner's move to plan-review. Then it runs more, and forgets the
// writes, so a pass's are counted from 1.
func planReview(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return filed(nil, func(t testing.TB, f *githubtest.Fake) {
		f.SetType(1, "Epic")
		labelEvent(t, f.AddLabel(1, app, "stage:planning"), 9001)
		post(t, f, 1001, app, revision(1, "body"))
		post(t, f, 1002, app, approvedRev(1, "owner's 👍", "r9", "1001"))
		postPlan(t, f, 1, 1, 1003)
		more(t, f)
		f.ForgetWrites()
	})
}

// planApproved is the comment approving plan revision rev of issue 1, by
// key, with seen, as an approval at plan-review wrote it before plan review
// ended. Nothing writes one now, but state.ApprovedPlan still reads one
// back.
func planApproved(rev int, by, key, seen string) string {
	return fmt.Sprintf("Revision %d of the plan is approved, by %s.\n\n"+
		"<!-- issuedog:transition from=plan-review to=planned rev=%d body=%s cmd=%s seen=%s -->", rev, by, rev, planHash(1, rev), key, seen)
}

// replanHint is how a reply about a plan revision that couldn't be
// approved said to get a new plan, before plan review ended.
const replanHint = "To get a new plan, post `/revise`, or any other comment"

// planWrongStage is /approve's reason at stage, where it doesn't apply: it
// names spec-review only, as no plan is approved.
func planWrongStage(stage state.Stage) string {
	return fmt.Sprintf("wrong stage: `/approve` applies only at `spec-review`, and this issue is at `%s`", stage)
}

// At planned, which the planner's plan comment moved the issue to, a
// trusted 👍 on that comment, or on the spec revision, and a trusted
// /approve write no move: the /approve gets the App's 👎 and a reply naming
// spec-review only, whatever the issue's type, and whether its body is
// dirty or not. So does one at plan-review, on an issue left there from
// before, where a 👍 on its plan comment approves nothing either.
func TestApprovePlan(t *testing.T) {
	t.Parallel()
	planned := []string{"stage:planned"}
	for _, tt := range []struct {
		name  string
		setup func(testing.TB) *githubtest.Fake
		want  outcome
	}{
		{"a trusted 👍 on the plan comment writes no move",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) { f.AddReaction(1003, "owner", "+1") }),
			outcome{labels: planned}},
		{"nor does any other 👍 on it: another bot's, an untrusted one, a 👎, or a second trusted one",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				f.AddReaction(1003, "helper[bot]", "+1")
				f.AddReaction(1003, "mallory", "+1")
				f.AddReaction(1003, "owner", "-1")
				f.AddReaction(1003, "owner2", "+1")
				f.AddReaction(1003, "owner", "+1")
			}),
			outcome{labels: planned}},
		{"a trusted 👍 on the spec revision writes no move",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) { f.AddReaction(1001, "owner", "+1") }),
			outcome{labels: planned}},
		{"a trusted /approve after the plan comment gets the 👎 and a reply naming spec-review only",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) { post(t, f, 1004, "owner", "/approve") }),
			outcome{comments: []string{rejected("/approve", planWrongStage(state.Planned), "1004")}, labels: planned, downs: []string{"/approve"}}},
		{"so does one after a trusted 👍, which still writes no move",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				f.AddReaction(1003, "owner", "+1")
				post(t, f, 1005, "owner", "/approve")
			}),
			outcome{comments: []string{rejected("/approve", planWrongStage(state.Planned), "1005")}, labels: planned, downs: []string{"/approve"}}},
		{"an untrusted /approve is ignored",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) { post(t, f, 1004, "mallory", "/approve") }),
			outcome{labels: planned}},
		{"while the body is dirty, a 👍 writes no move and /approve gets the same reply",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				f.EditBody(1, "mallory", noted("body"))
				f.AddReaction(1003, "owner", "+1")
				post(t, f, 1005, "owner", "/approve")
			}),
			outcome{comments: []string{rejected("/approve", planWrongStage(state.Planned), "1005")}, labels: planned, downs: []string{"/approve"}}},
		{"on a new-bug issue, a 👍 is reported nowhere and /approve gets the same reply",
			planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
				f.SetType(1, "Bug")
				f.AddReaction(1003, "owner", "+1")
				post(t, f, 1005, "owner", "/approve")
			}),
			outcome{comments: []string{rejected("/approve", planWrongStage(state.Planned), "1005")}, labels: planned, downs: []string{"/approve"}}},
		{"at plan-review, left from before, a 👍 approves nothing and /approve gets a reply naming spec-review only",
			planReview(func(t testing.TB, f *githubtest.Fake) {
				f.AddReaction(1003, "owner", "+1")
				post(t, f, 1005, "owner", "/approve")
			}),
			outcome{comments: []string{rejected("/approve", planWrongStage(state.PlanReview), "1005")},
				labels: []string{"stage:plan-review"}, downs: []string{"/approve"}}},
	} {
		t.Run(tt.name, func(t *testing.T) { check(t, tt.setup, approvePass(t), tt.want) })
	}
}

// planDirtyEpic is the advice /approve's reply at plan-review gave, before
// plan review ended, for a dirty body on an epic or a story with no
// parent: a move to `stage:clarifying`, whose spec replaces the edit
// (#331). No reply gives it now.
const planDirtyEpic = "Nothing at `planning` or `plan-review` rewrites the description, so sending the plan back won't clear the edit. " +
	"To clear it, move the issue to `stage:clarifying`: that gets a new spec from the interviewer, which replaces the edit, and then a new plan"

// state.ApprovedPlan reads back the plan comment that the latest move into
// planned names: the planner's plan comment, which is that move itself,
// after a 👍 and an /approve that wrote nothing; or, for an issue left at
// plan-review from before, the plan revision its approval named, revision
// 2 here, not the first.
func TestApprovePlanReadsBack(t *testing.T) {
	t.Parallel()
	t.Run("the planner's move", func(t *testing.T) {
		t.Parallel()
		f := run(t, planAtPlanned(func(t testing.TB, f *githubtest.Fake) {
			f.AddReaction(1003, "owner", "+1")
			post(t, f, 1005, "owner", "/approve")
		}), approvePass(t))
		_, s, err := applier(t, f)
		if err != nil {
			t.Fatal(err)
		}
		if got := state.Derive(s, slug, clean).Stage; got != state.Planned {
			t.Errorf("stage = %s, want planned", got)
		}
		want, ok := state.LatestRevision(s, slug, state.PlanRevision, clean)
		if !ok || want.Rev != 1 || want.Comment != 1003 {
			t.Fatalf("LatestRevision = %+v, %v; want plan revision 1 in comment 1003", want, ok)
		}
		if rev, c, ok := state.ApprovedPlan(s, slug, clean); !ok || rev != want || c.ID != 1003 {
			t.Errorf("ApprovedPlan = %+v, comment %d, %v; want %+v in comment 1003", rev, c.ID, ok, want)
		}
	})
	t.Run("an approval from plan-review", func(t *testing.T) {
		t.Parallel()
		f := run(t, planReview(func(t testing.TB, f *githubtest.Fake) {
			replan(t, f, 2, 1004)
			post(t, f, 1006, app, planApproved(2, "owner's 👍", "r9", "1005"))
			f.RemoveLabel(1, app, "stage:plan-review")
			f.AddLabel(1, app, "stage:planned")
		}), approvePass(t))
		_, s, err := applier(t, f)
		if err != nil {
			t.Fatal(err)
		}
		if got := state.Derive(s, slug, clean).Stage; got != state.Planned {
			t.Errorf("stage = %s, want planned", got)
		}
		rev, c, ok := state.ApprovedPlan(s, slug, clean)
		if want := (state.Revision{Kind: state.PlanRevision, Rev: 2, Hash: planHash(1, 2), Comment: 1005}); !ok || rev != want || c.Body != planComment(1, 2) {
			t.Errorf("ApprovedPlan = %+v, %q, %v; want %+v in comment %q", rev, c.Body, ok, want, planComment(1, 2))
		}
	})
}

// Through the loop too, a 👍 on the plan comment of an issue the planner's
// plan comment moved to planned approves nothing. With the approval
// handlers wired as main wires them, an unchanged pass over it asks only
// conditional GETs that GitHub answers 304, so it costs no rate limit, and
// the pass after the owner's 👍 writes nothing.
func TestIterateIgnoresPlanThumb(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := f.AddIssue("owner", "Epic", "body")
	f.SetType(n, "Epic")
	f.AddLabel(n, app, "stage:planning")
	f.AddComment(n, app, revision(1, "body"))
	f.AddComment(n, app, "<!-- issuedog:transition from=spec-review to=planning rev=1 body="+state.BodyHash("body")+" cmd=r9 seen=1001 -->")
	moveOn(t, f, n, daemon.Move{To: state.Planned, Trigger: state.TriggerPlanValid, Key: state.Key{Field: "run", ID: "p1"},
		PlanRev: 1, Text: planText(n, 1)}, 1003)
	o := newOrigin(t)
	o.commit(".github/CODEOWNERS", "* @owner @owner2\n")
	d := newDaemon(t, f, o, nil)
	iterate(t, d)
	// Wired as main wires it, once trust has loaded.
	d.Step.Commands["approve"] = daemon.ApproveCommand()
	d.Step.Reactions = daemon.ApproveByReaction(d.Step.CurrentTrust())
	iterate(t, d)

	from := len(f.Requests())
	iterate(t, d)
	for _, r := range f.Requests()[from:] {
		if r.Method != http.MethodGet || !r.Conditional || r.Status != http.StatusNotModified {
			t.Errorf("an unchanged pass sent %+v; want only conditional GETs answered 304", r)
		}
	}
	if f.NotModified() == 0 {
		t.Error("an unchanged pass got no 304")
	}

	f.AddReaction(1003, "owner", "+1")
	writes := len(f.Writes())
	iterate(t, d)
	if w := f.Writes()[writes:]; len(w) != 0 {
		t.Errorf("the pass after owner's 👍 wrote %+v, want nothing", w)
	}
	if got := f.State().Issues[0].Labels; !reflect.DeepEqual(got, []string{"stage:planned"}) {
		t.Errorf("labels after owner's 👍 = %v, want stage:planned", got)
	}
}
