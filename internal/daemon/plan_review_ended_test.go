package daemon_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// Plan review is no longer a stage (SPEC §7.2, No plan review): an open
// epic or story found at plan-review, left there from before, is moved on
// once by PlanReviewEndedVisit, to planned with its clean plan revision,
// or else to planning for a new plan.

// planLeftAtReview is issue 1 left at plan-review from before plan review
// ended, with k's plan in comment 1002, posted with the planner's move to
// plan-review as it was written then (legacyPlanMove), then more.
func planLeftAtReview(k childPlan, more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return atPlanning(k, func(t testing.TB, f *githubtest.Fake) {
		planOfK(t, f, k, state.PlanReview)
		more(t, f)
	})
}

// endedPass reads issue 1 and runs step 1, then PlanReviewEndedVisit, then
// ChildrenVisit, on it, as Iterate's visit does.
func endedPass(t *testing.T, k childPlan) func(*githubtest.Fake) error {
	return func(f *githubtest.Fake) error {
		st := childrenStep(t, f, k)
		s, err := st.Client.Snapshot(context.Background(), "o", "r", 1)
		if err != nil {
			return err
		}
		if _, err := st.Run(context.Background(), s); err != nil {
			return err
		}
		if err := st.PlanReviewEndedVisit(context.Background(), s); err != nil {
			return err
		}
		return st.ChildrenVisit(context.Background(), s)
	}
}

// endedMove is issue 1's App comment holding the move keyed key, which
// must be there once, and its transition marker.
func endedMove(t *testing.T, f *githubtest.Fake, key string) (github.Comment, github.Marker) {
	t.Helper()
	s, err := f.Client(t).Snapshot(context.Background(), "o", "r", 1)
	if err != nil {
		t.Fatal(err)
	}
	var found []github.Comment
	var marker github.Marker
	for _, c := range s.Comments {
		for _, m := range github.TrustedMarkers(c.Author, c.Body, slug) {
			if m.Kind == "transition" && m.Fields["event"] == key {
				found, marker = append(found, c), m
			}
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d moves keyed event=%s in %+v; want one", len(found), key, s.Comments)
	}
	return found[0], marker
}

// An epic, and a story, at plan-review with a clean plan revision, comment
// 1002, move to planned once, on plan-review-ended keyed event=o1002 by the
// comment holding the move to plan-review, with that revision's rev and
// hash, so their children are created from it, keyed by the move's comment
// (checkChildren). The move's comment says plan review is no longer a
// stage. A pass cut short at any write, run again, ends the same, and a
// second pass writes nothing (run).
func TestPlanReviewEndedClean(t *testing.T) {
	t.Parallel()
	for _, k := range []childPlan{twoStories, threeTasks} {
		t.Run(k.golden, func(t *testing.T) {
			t.Parallel()
			setup := planLeftAtReview(k, func(testing.TB, *githubtest.Fake) {})
			githubtest.Replay(t, setup, endedPass(t, k))
			f := run(t, setup, endedPass(t, k))
			checkChildren(t, f, k)
			c, m := endedMove(t, f, "o1002")
			hash, _ := state.PlanHash(f.State().Issues[0].Comments[1].Body)
			if m.Fields["from"] != "plan-review" || m.Fields["to"] != "planned" || m.Fields["rev"] != "1" || m.Fields["body"] != hash || m.Fields["seen"] != "1002" {
				t.Errorf("the move is %v; want plan-review → planned with rev 1, body %s and seen 1002", m.Fields, hash)
			}
			if want := "Plan review is no longer a stage: revision 1 of the plan is being worked, so this issue moves to `planned`."; !strings.HasPrefix(c.Body, want+"\n\n") {
				t.Errorf("the move's comment is\n%s\nwant it to start %q", c.Body, want)
			}
			if got := f.State().Issues[0].Labels; !slices.Contains(got, "stage:planned") {
				t.Errorf("issue 1 is labelled %v, want stage:planned", got)
			}
		})
	}
}

// An epic whose plan comment is dirty, recorded again at plan-review by
// the App before plan review ended, has no clean plan revision: it moves
// to planning once, keyed event=o1003 by the record, with its seen, and nothing is
// created. The move's comment says the planner writes a new plan.
func TestPlanReviewEndedNoCleanPlan(t *testing.T) {
	t.Parallel()
	setup := planLeftAtReview(twoStories, func(t testing.TB, f *githubtest.Fake) {
		f.EditComment(1002, "owner", "Edited.")
		post(t, f, 1003, app, "Recorded again.\n\n<!-- issuedog:transition from=planning to=plan-review event=plan-dirty-1002 seen=1001 -->")
	})
	githubtest.Replay(t, setup, endedPass(t, twoStories))
	f := run(t, setup, endedPass(t, twoStories))
	c, m := endedMove(t, f, "o1003")
	if m.Fields["from"] != "plan-review" || m.Fields["to"] != "planning" || m.Fields["rev"] != "" || m.Fields["body"] != "" || m.Fields["seen"] != "1001" {
		t.Errorf("the move is %v; want plan-review → planning with seen 1001, the round's bound, naming no revision", m.Fields)
	}
	if want := "Plan review is no longer a stage: there's no clean plan revision, so the planner writes a new plan."; !strings.HasPrefix(c.Body, want+"\n\n") {
		t.Errorf("the move's comment is\n%s\nwant it to start %q", c.Body, want)
	}
	st := f.State()
	if got := st.Issues[0].Labels; !slices.Contains(got, "stage:planning") {
		t.Errorf("issue 1 is labelled %v, want stage:planning", got)
	}
	if len(st.Issues) != 1 {
		t.Errorf("%d issues; want only the epic, as nothing is created", len(st.Issues))
	}
}

// A task found at plan-review, where no task can be, is left alone: the
// visit acts only on an epic or a story.
func TestPlanReviewEndedTask(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := f.AddIssue("owner", "Task", "body", "type:task")
	f.AddLabel(n, app, "stage:plan-review")
	f.AddComment(n, app, "<!-- issuedog:transition from=planning to=plan-review run=p1 -->")
	f.ForgetWrites()
	st := childrenStep(t, f, twoStories)
	s, err := st.Client.Snapshot(context.Background(), "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PlanReviewEndedVisit(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if w := f.Writes(); len(w) != 0 {
		t.Errorf("the visit wrote %+v; want nothing", w)
	}
}

// The whole loop: an epic left at plan-review whose plan comment is dirty
// moves to planning in its first pass, the planner runs on it, and its
// plan moves it to planned in the plan comment. The pass after creates
// its three stories, each at planning, keyed by that comment.
func TestPlanReviewEndedRun(t *testing.T) {
	t.Parallel()
	p := newPlanRun(t)
	f := p.f
	p.outputs(plGolden(t, "epic-plan"))
	p.n = f.AddIssue(wholeRunOwner, "Quote expiry", wholeRunBody, "type:epic")
	f.AddLabel(p.n, app, "stage:plan-review")
	f.AddComment(p.n, app, "Approved.\n\n<!-- issuedog:transition "+plEntry+" -->")
	plan := f.AddComment(p.n, app, planComment(p.n, 1))
	f.EditComment(plan, wholeRunOwner, "Edited.")
	record := f.AddComment(p.n, app, fmt.Sprintf("Recorded again.\n\n<!-- issuedog:transition from=planning to=plan-review event=plan-dirty-%d seen=%d -->", plan, plan))
	p.pass()
	_, m := endedMoveOn(t, p, fmt.Sprintf("o%d", record))
	if m.Fields["from"] != "plan-review" || m.Fields["to"] != "planning" {
		t.Errorf("the move is %v; want plan-review → planning", m.Fields)
	}
	if p.runs() != 1 {
		t.Fatalf("%d claude runs; want the planner's one", p.runs())
	}
	cs := p.comments()
	newest := cs[len(cs)-1]
	if newest.Author.Login != app || !strings.Contains(newest.Body, "<!-- issuedog:transition from=planning to=planned rev=1 run=run1 ") {
		t.Fatalf("the newest comment, by %s, is\n%s\nwant the App's plan comment, moving to planned", newest.Author.Login, newest.Body)
	}
	p.labels("the plan", "stage:planned", "type:epic")
	p.pass()
	st := f.State()
	if n := len(st.Issues); n != 5 {
		t.Fatalf("%d issues; want the epic, the digest and the plan's three stories", n)
	}
	for _, is := range st.Issues[2:] {
		if !slices.Contains(is.Labels, "stage:planning") || len(is.Comments) == 0 ||
			!strings.Contains(is.Comments[0].Body, fmt.Sprintf(" event=p%d ", newest.ID)) && !strings.HasSuffix(is.Comments[0].Body, fmt.Sprintf(" event=p%d -->", newest.ID)) {
			t.Errorf("story #%d is labelled %v, with comments %+v; want it at planning, keyed by the plan comment %d", is.Number, is.Labels, is.Comments, newest.ID)
		}
	}
}

// endedMoveOn is endedMove on the planRun's issue.
func endedMoveOn(t *testing.T, p *planRun, key string) (github.Comment, github.Marker) {
	t.Helper()
	for _, c := range p.comments() {
		for _, m := range github.TrustedMarkers(c.Author, c.Body, slug) {
			if m.Kind == "transition" && m.Fields["event"] == key {
				return c, m
			}
		}
	}
	t.Fatalf("no move keyed event=%s", key)
	return github.Comment{}, github.Marker{}
}

// An epic, and a story, at plan-review with a clean plan revision, comment
// 1002, and the owner's plain comment after it, 1003, a revision request
// under the old flow, move to planning, not planned, once, keyed
// event=o1002, with seen 1002, the round's bound at plan-review, so the
// request is the planner's input and not passed over (#1112): the next
// pass's step 1 👍s it as planning's input (requestPass). Nothing is
// created, and the move's comment names the request's author.
func TestPlanReviewEndedRequest(t *testing.T) {
	t.Parallel()
	for _, k := range []childPlan{twoStories, threeTasks} {
		t.Run(k.golden, func(t *testing.T) {
			t.Parallel()
			setup := planLeftAtReview(k, func(t testing.TB, f *githubtest.Fake) {
				post(t, f, 1003, "owner", "Split the second item in two, please.")
			})
			githubtest.Replay(t, setup, requestPass(t, k))
			f := run(t, setup, requestPass(t, k))
			c, m := endedMove(t, f, "o1002")
			if m.Fields["from"] != "plan-review" || m.Fields["to"] != "planning" || m.Fields["rev"] != "" || m.Fields["body"] != "" || m.Fields["seen"] != "1002" {
				t.Errorf("the move is %v; want plan-review → planning with seen 1002, naming no revision", m.Fields)
			}
			if want := "Plan review is no longer a stage: owner's comment after revision 1 of the plan asks for a change to it, so the planner writes a new plan."; !strings.HasPrefix(c.Body, want+"\n\n") {
				t.Errorf("the move's comment is\n%s\nwant it to start %q", c.Body, want)
			}
			st := f.State()
			if got := st.Issues[0].Labels; !slices.Contains(got, "stage:planning") {
				t.Errorf("issue 1 is labelled %v, want stage:planning", got)
			}
			if len(st.Issues) != 1 {
				t.Errorf("%d issues; want only issue 1, as nothing is created", len(st.Issues))
			}
			if got := st.Issues[0].Comments[2].Reactions; !slices.Contains(got, app+" +1") {
				t.Errorf("the request has reactions %v; want the App's 👍, as planning's input", got)
			}
		})
	}
}

// Comments after a clean plan revision that planning wouldn't take as
// input are no revision request: an untrusted user's, and a command, which
// step 1 rejects at plan-review. The epic still moves to planned with its
// revision, its seen the newest comment read.
func TestPlanReviewEndedNoRequest(t *testing.T) {
	t.Parallel()
	setup := planLeftAtReview(twoStories, func(t testing.TB, f *githubtest.Fake) {
		post(t, f, 1003, "eve", "Split the second story, please.")
		post(t, f, 1004, "owner", "/approve")
	})
	githubtest.Replay(t, setup, endedPass(t, twoStories))
	f := run(t, setup, endedPass(t, twoStories))
	checkChildren(t, f, twoStories)
	_, m := endedMove(t, f, "o1002")
	if m.Fields["to"] != "planned" || m.Fields["rev"] != "1" || m.Fields["seen"] != "1004" {
		t.Errorf("the move is %v; want plan-review → planned with rev 1 and seen 1004", m.Fields)
	}
}

// requestPass is endedPass, then step 1 on issue 1 read again, as the next
// pass's step 1 runs it.
func requestPass(t *testing.T, k childPlan) func(*githubtest.Fake) error {
	return func(f *githubtest.Fake) error {
		if err := endedPass(t, k)(f); err != nil {
			return err
		}
		st := childrenStep(t, f, k)
		s, err := st.Client.Snapshot(context.Background(), "o", "r", 1)
		if err != nil {
			return err
		}
		_, err = st.Run(context.Background(), s)
		return err
	}
}

// The whole loop: an epic left at plan-review with a clean plan comment
// and the owner's plain comment after it, a revision request under the old
// flow, moves to planning in its first pass, not planned, and the planner
// runs on it with the request in its input.md (#1112).
func TestPlanReviewEndedRequestRun(t *testing.T) {
	t.Parallel()
	p := newPlanRun(t)
	f := p.f
	p.outputs(plGolden(t, "epic-plan"))
	p.n = f.AddIssue(wholeRunOwner, "Quote expiry", wholeRunBody, "type:epic")
	f.AddLabel(p.n, app, "stage:plan-review")
	f.AddComment(p.n, app, "Approved.\n\n<!-- issuedog:transition "+plEntry+" -->")
	plan := f.AddComment(p.n, app, planComment(p.n, 1))
	request := f.AddComment(p.n, wholeRunOwner, "Split the expiry check from the refund, please.")
	p.pass()
	_, m := endedMoveOn(t, p, fmt.Sprintf("o%d", plan))
	if m.Fields["from"] != "plan-review" || m.Fields["to"] != "planning" || m.Fields["seen"] != strconv.FormatInt(plan, 10) {
		t.Errorf("the move is %v; want plan-review → planning with seen %d", m.Fields, plan)
	}
	if p.runs() != 1 {
		t.Fatalf("%d claude runs; want the planner's one", p.runs())
	}
	files := p.context(1, state.Planning)
	if want := fmt.Sprintf("## Comment %d by %s", request, wholeRunOwner); !strings.Contains(files["input.md"], want) ||
		!strings.Contains(files["input.md"], "Split the expiry check from the refund, please.") {
		t.Errorf("planner run 1: input.md =\n%s\nwant the request, under %q", files["input.md"], want)
	}
}
