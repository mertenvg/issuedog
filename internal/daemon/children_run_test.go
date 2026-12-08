package daemon_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file is #249's whole run (#279): a run against the fakes, from
// an epic's plan to its stories, a story's plan to its tasks, and the
// story finished once its tasks close. The daemon is built as startDaemon
// builds it, daemon.New, so step 1 is daemon.NewStep's, the Applier reads
// main from the daemon's clone, and the digest and assignment are on. The
// stages are registered as registerStages registers them,
// daemon.RegisterStages, the config's labels exist, as startDaemon creates
// them, and Daemon.Iterate is the loop. Config and trust come from main on
// the origin: mertenvg owns CODEOWNERS and is notify, the scopes are the
// golden plans', and models.allowed is opus and sonnet. plan.review is
// the default, true, but no plan waits for review: plan review is no
// longer a stage, so each valid plan moves its issue straight to planned,
// and the next pass creates its children.

// The run's owner and the epic's body.
const (
	childrenRunOwner = "mertenvg"
	childrenRunBody  = "Quotes should expire."
)

// childrenRunConfig is .issuedog/config.yaml on main, typing by types:
// labels, or issue-types.
func childrenRunConfig(types string) string {
	return "types: " + types + "\nnotify: [" + childrenRunOwner + "]\nscopes: [booking, infra, docs]\nmodels: {allowed: [opus, sonnet]}\n"
}

// childrenRunLoop is a whole run's loop on f: a rig on the state
// directory root, rebuilt by start as a restart builds the daemon, with
// main's config cfg. seen is each issue's comment count before the last
// pass, for added.
type childrenRunLoop struct {
	t    *testing.T
	f    *githubtest.Fake
	o    *origin
	root string
	cfg  string
	g    *rig
	seen map[int]int
}

// newChildrenRunLoop starts a loop on f, on a new origin, with main's
// config typing by types, and a new state directory.
func newChildrenRunLoop(t *testing.T, f *githubtest.Fake, types string) *childrenRunLoop {
	t.Helper()
	l := &childrenRunLoop{t: t, f: f, o: newOrigin(t), root: t.TempDir(), cfg: childrenRunConfig(types)}
	l.o.commit(".github/CODEOWNERS", "* @"+childrenRunOwner+"\n")
	l.o.commit(config.Path, l.cfg)
	l.start()
	return l
}

// start starts a daemon on l's fake, as a start of the issuedog binary
// does: a new client, with no ETags, a new daemon, with no snapshots, and
// the same state directory, which outlives a restart. As startDaemon does,
// it loads the config and creates its labels before the loop, and builds
// the daemon with daemon.New (rig.wireAsMain). The Stages are
// registerStages', daemon.RegisterStages. Iterate loads the trust from
// main.
func (l *childrenRunLoop) start() {
	l.t.Helper()
	g := newRig(l.t, l.f, l.o, l.root)
	cfg, err := config.Parse([]byte(l.cfg))
	if err != nil {
		l.t.Fatal(err)
	}
	if _, err := github.EnsureLabels(context.Background(), l.f.Client(l.t), "o", "r", daemon.LabelOptions(cfg)); err != nil {
		l.t.Fatal(err)
	}
	// wholeRunClaude keeps each run's context and prints out.<n>, and fails
	// a run it has no output for, so an unexpected run shows.
	if err := os.WriteFile(g.path("claude", "claude"), []byte(wholeRunClaude), 0o755); err != nil {
		l.t.Fatal(err)
	}
	// Run IDs go on across a restart, as the daemon's random ones never
	// repeat: run<k> is the fake claude's run k.
	g.r.NewID = func() string { return "run" + strconv.Itoa(g.runs()+1) }
	g.wireAsMain(cfg)
	l.g = g
}

// outs sets what the fake claude prints on its next runs, one each, from
// the run after the last it ran.
func (l *childrenRunLoop) outs(outs ...map[string]any) {
	l.t.Helper()
	for i, out := range outs {
		if err := os.WriteFile(l.g.path("claude", "out."+strconv.Itoa(l.g.runs()+1+i)), []byte(ivResult(l.t, out)), 0o644); err != nil {
			l.t.Fatal(err)
		}
	}
}

// step runs one Iterate, which must succeed, and checks that it wrote
// want, as "METHOD /path" in order, and that the fake claude has run runs
// times in all.
func (l *childrenRunLoop) step(name string, runs int, want ...string) {
	l.t.Helper()
	if err := l.iterate(name, runs, want...); err != nil {
		l.t.Fatalf("%s: Iterate: %v", name, err)
	}
}

// crash is step for a pass whose write number fail since the pass began,
// 1-based, takes effect but loses its answer, as when the daemon dies just
// after GitHub applied it: the pass must fail with that write's error.
func (l *childrenRunLoop) crash(name string, fail, runs int, want ...string) {
	l.t.Helper()
	l.f.FailWriteAfter(len(l.f.Writes()) + fail)
	err := l.iterate(name, runs, want...)
	l.f.FailWriteAfter(0)
	if err == nil || !strings.Contains(err.Error(), "FailWriteAfter") {
		l.t.Fatalf("%s: Iterate = %v; want write %d's lost answer", name, err, fail)
	}
}

// iterate runs one Iterate, checks its writes and runs as step does, and
// returns its error.
func (l *childrenRunLoop) iterate(name string, runs int, want ...string) error {
	l.t.Helper()
	l.seen = map[int]int{}
	for _, is := range l.f.State().Issues {
		l.seen[is.Number] = len(is.Comments)
	}
	from := len(l.f.Writes())
	err := l.g.d.Iterate(context.Background())
	if got := digestWrites(l.f, from); !slices.Equal(got, want) {
		l.t.Errorf("%s: %d writes %q; want %d: %q", name, len(got), got, len(want), want)
	}
	if got := l.g.runs(); got != runs {
		l.t.Fatalf("%s: %d claude runs in all; want %d", name, got, runs)
	}
	return err
}

// quiet runs two Iterates that must write nothing and start no run: the
// first reads back the App's own writes of the step before, and the
// second, an unchanged pass, must send only conditional GETs that GitHub
// answers 304, so it costs no rate limit.
func (l *childrenRunLoop) quiet(name string) {
	l.t.Helper()
	runs := l.g.runs()
	l.step(name+", then an extra pass", runs)
	from, notModified := len(l.f.Requests()), l.f.NotModified()
	l.step(name+", unchanged", runs)
	for _, r := range l.f.Requests()[from:] {
		if r.Method != http.MethodGet || !r.Conditional || r.Status != http.StatusNotModified {
			l.t.Errorf("%s: an unchanged pass sent %+v; want only conditional GETs answered 304", name, r)
		}
	}
	if l.f.NotModified() == notModified {
		l.t.Errorf("%s: an unchanged pass got no 304", name)
	}
}

// restart starts a new daemon on the same fake and state directory, whose
// first pass, which reads every issue, and its second write nothing and
// start no run.
func (l *childrenRunLoop) restart(name string) {
	l.t.Helper()
	l.start()
	runs := l.g.runs()
	l.step(name+": a restart", runs)
	l.step(name+": the restart's second pass", runs)
}

// added is the bodies of the comments on issue n since the last pass began.
func (l *childrenRunLoop) added(n int) []string {
	var bodies []string
	for _, c := range l.f.State().Issues[n-1].Comments[l.seen[n]:] {
		bodies = append(bodies, c.Body)
	}
	return bodies
}

// comments are issue n's comments, with their IDs.
func (l *childrenRunLoop) comments(n int) []github.Comment {
	l.t.Helper()
	s, err := l.f.Client(l.t).Snapshot(context.Background(), "o", "r", n)
	if err != nil {
		l.t.Fatal(err)
	}
	return s.Comments
}

// labels checks issue n's labels, sorted, and whether it's closed.
func (l *childrenRunLoop) labels(step string, n int, closed bool, want ...string) {
	l.t.Helper()
	if got, is := ivLabels(l.f, n), l.f.State().Issues[n-1]; !slices.Equal(got, want) || is.Closed != closed {
		l.t.Errorf("%s: #%d is labelled %v, closed %t; want %v, closed %t", step, n, got, is.Closed, want, closed)
	}
}

// digest checks the digest's items, issue d, as digestRunItems gives them,
// that only a finished story's has the cc line under it, as a plan's own
// comment mentions notify already (SPEC §9.4, "Announcing new items"),
// and who is assigned, by issue: an issue assigned leaves out has no one.
func (l *childrenRunLoop) digest(step string, d int, items []string, assigned ...int) {
	l.t.Helper()
	body := l.f.State().Issues[d-1].Body
	if got := digestRunItems(body); !slices.Equal(got, items) {
		l.t.Errorf("%s: the digest's items %q; want %q", step, got, items)
	}
	finished := 0
	for _, it := range items {
		if strings.Contains(it, " Finished story ") {
			finished++
		}
	}
	if got := strings.Count(body, "cc @"); got != finished || strings.Count(body, "\n\ncc @"+childrenRunOwner+"\n\n") != finished {
		l.t.Errorf("%s: the digest has %d cc lines; want %d, one under each finished story\n%s", step, got, finished, body)
	}
	want := map[int][]string{}
	for _, n := range assigned {
		want[n] = []string{childrenRunOwner}
	}
	assignWant(l.t, l.f, step, want)
}

// planned checks that issue n's newest comment is the App's plan
// revision 1, posted by claude run k as the move from planning to planned
// (plannedRev), and returns it.
func (l *childrenRunLoop) planned(step string, n, k int) github.Comment {
	l.t.Helper()
	return l.plannedRev(step, n, 1, k)
}

// plannedRev checks that issue n's newest comment is the App's plan
// revision rev, posted by claude run k as the move from planning to
// planned, which says the plan is being worked and asks for no review,
// and returns it.
func (l *childrenRunLoop) plannedRev(step string, n, rev, k int) github.Comment {
	l.t.Helper()
	cs := l.comments(n)
	c := cs[len(cs)-1]
	move := fmt.Sprintf("\n\n<!-- issuedog:transition from=planning to=planned rev=%d run=run%d ", rev, k)
	worked := fmt.Sprintf("\n\nThis plan is being worked: #%d moves to `planned`, and its items are created in the next pass. ", n)
	if c.Author.Login != app || !strings.HasPrefix(c.Body, fmt.Sprintf("### Plan for #%d (rev %d)\n\n", n, rev)) || !strings.Contains(c.Body, move) ||
		!strings.Contains(c.Body, worked) || strings.Contains(c.Body, "To approve this plan") || !strings.Contains(c.Body, "\n<!-- issuedog:plan-data ") ||
		!strings.HasSuffix(c.Body, fmt.Sprintf("\n<!-- issuedog:revision kind=plan rev=%d body=%s -->", rev, childrenRunPlanHash(c.Body))) {
		l.t.Errorf("%s: #%d's newest comment, by %s, =\n%s\nwant the App's plan revision %d from run %d, moving it to planned",
			step, n, c.Author.Login, c.Body, rev, k)
	}
	return c
}

// childrenRunPlanHash is the hash of a plan comment's text above its last line.
func childrenRunPlanHash(body string) string {
	return state.BodyHash(body[:max(strings.LastIndex(body, "\n"), 0)])
}

// childrenRunEpicPlan is internal/agent's golden epic plan, cut to its
// first two stories: S1, at p1, with model opus and effort high, and S2,
// which depends on S1.
func childrenRunEpicPlan(t *testing.T) map[string]any {
	t.Helper()
	out := plGolden(t, "epic-plan")
	plan := childrenRunPlanOf(t, out)
	plan["items"] = []any{plItem(t, out, 0), plItem(t, out, 1)}
	plan["order"] = "S1, then S2"
	plan["summary"] = "**Today** a quote never expires.\n\nThis plan adds expiry at booking (S1), then the expiry time on every quote a customer sees (S2)."
	return out
}

// childrenRunStoryPlan is internal/agent's golden story plan, cut to T1, a
// task with model sonnet and effort medium, and its human task, T3,
// renumbered T2, which depends on T1.
func childrenRunStoryPlan(t *testing.T) map[string]any {
	t.Helper()
	out := plGolden(t, "story-plan")
	plan := childrenRunPlanOf(t, out)
	human := plItem(t, out, 2)
	human["id"], human["depends_on"] = "T2", []any{"T1"}
	plan["items"] = []any{plItem(t, out, 0), human}
	plan["order"] = "T1, then T2"
	plan["summary"] = "**Today** nothing reads a quote's age.\n\nThis plan adds each quote's expiry time (T1), then the lifetime set in production (T2)."
	return out
}

// childrenRunPlanOf is out's plan.
func childrenRunPlanOf(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	plan, ok := out["plan"].(map[string]any)
	if !ok {
		t.Fatalf("output %v has no plan", out)
	}
	return plan
}

// childrenRunAtPlanning files mertenvg's issue "Quote expiry" with
// labels, at planning, as the App moved it there: revision 1 of its spec,
// then its approval. It returns its number.
func childrenRunAtPlanning(f *githubtest.Fake, labels ...string) int {
	n := f.AddIssue(childrenRunOwner, "Quote expiry", childrenRunBody, labels...)
	f.AddLabel(n, app, "stage:planning")
	rev := f.AddComment(n, app, revision(1, childrenRunBody))
	f.AddComment(n, app, fmt.Sprintf("Revision 1 of the spec is approved, by %s's 👍.\n\n"+
		"<!-- issuedog:transition from=spec-review to=planning rev=1 body=%s cmd=r9 seen=%d -->", childrenRunOwner, state.BodyHash(childrenRunBody), rev))
	return n
}

// childrenRunStoryRevision is the planner's revision of
// childrenRunStoryPlan: T1 changed, so the lifetime has a default, and
// the human task T2, which set it in production, dropped.
func childrenRunStoryRevision(t *testing.T) map[string]any {
	t.Helper()
	out := childrenRunStoryPlan(t)
	plan := childrenRunPlanOf(t, out)
	t1 := plItem(t, out, 0)
	t1["status"], t1["title"] = "changed", "Record when each quote expires, with a default lifetime"
	t1["outcome"] = "Every quote knows its expiry time, from the lifetime in the booking service's settings, 24 hours if they set none."
	plan["items"] = []any{t1, map[string]any{"id": "T2", "title": "Set the quote lifetime in production", "status": "dropped"}}
	plan["order"] = "T1"
	plan["assumptions"] = []any{"A default of 24 hours is right for every environment that sets none."}
	plan["summary"] = "**Today** the plan records each quote's expiry time (T1), and sets the lifetime in production (T2).\n\n" +
		"This revision:\n- changes T1, so the lifetime has a default;\n- drops T2, as production needs no setting."
	plan["message"] = "The lifetime gets a default, so production needs no setting."
	return out
}

// TestChildrenRun is the whole run (#279's acceptance criteria). The fake
// holds mertenvg's epic, #1, at planning, its spec approved. The first
// pass creates the digest, #2, and the planner posts the epic's plan of
// two stories, S2 depending on S1, as the move to planned: plan review is
// no longer a stage, so nothing waits on mertenvg. Then:
//   - the next pass files the stories as #3 and #4, each keyed by the plan
//     comment, through two crashes: just after S1's create, and just after
//     its link, each followed by a restart that writes only what was
//     missing;
//   - the planner runs on S1, whose plan of two tasks moves it to planned,
//     then on S2, while the same pass files S1's tasks from its plan
//     comment: T1 at ready, with its model and effort, and the human task
//     T2 at needs-human, blocked by T1. The pass after files S2's;
//   - mertenvg sets S2 back to planning by hand, and the planner's
//     revision, posted as the move to planned, is applied in the pass
//     after: T1's child is rewritten, and T2's closed as not planned;
//   - mertenvg closes S1's tasks, and S1 is listed as a finished story,
//     and assigned, till he closes it.
//
// The writes are checked after every pass, every unchanged pass costs no
// rate limit, and a restart at the end writes nothing.
func TestChildrenRun(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.SetPermission(childrenRunOwner, "admin")
	epic := childrenRunAtPlanning(f, "type:epic")
	l := newChildrenRunLoop(t, f, "labels")
	l.outs(childrenRunEpicPlan(t))

	// 1. The first pass creates and pins the digest, and the planner posts
	// the epic's plan revision 1, which moves it to planned. The digest
	// lists nothing, and no one is assigned: the epic waits on no one.
	l.step("the epic's plan", 1, "POST /issues", "POST /graphql", "PATCH /issues/2",
		"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planning")
	plan := l.planned("the epic's plan", epic, 1)
	l.labels("the epic's plan", epic, false, "stage:planned", "type:epic")
	l.digest("the epic's plan", 2, nil)

	// 2. The next pass files S1, #3, from the plan comment, but dies just
	// after its create: the issue is there, unlinked, with no first move.
	from := len(f.Requests())
	l.crash("the epic's children, crashing after S1's create", 1, 1, "POST /issues")
	if st := f.State(); len(st.Issues) != 3 || st.Issues[2].Parent != 0 || len(st.Issues[2].Comments) != 0 || len(st.Issues[0].SubIssues) != 0 {
		t.Fatalf("the epic's children: %d issues, #3 under #%d with comments %+v; want S1 alone, unlinked, with none", len(st.Issues), st.Issues[2].Parent, st.Issues[2].Comments)
	}

	// 3. A restart finds S1 in the issues listed since the plan comment,
	// and links it, but dies just after the link: S1 is under the epic,
	// with no first move, and no second issue was filed.
	l.start()
	l.crash("the first restart, crashing after S1's link", 1, 1, "POST /issues/1/sub_issues")
	if st := f.State(); len(st.Issues) != 3 || st.Issues[2].Parent != epic || len(st.Issues[2].Comments) != 0 {
		t.Fatalf("the first restart: %d issues, #3 under #%d with comments %+v; want S1 alone, linked, with none", len(st.Issues), st.Issues[2].Parent, st.Issues[2].Comments)
	}

	// 4. A second restart finds S1 among the epic's sub-issues, and writes
	// only what's missing: S1's first move, then S2, #4, filed, linked and
	// moved, S2's blocked-by link to S1 and the record, last. Each first
	// move is keyed by the plan comment, the epic's move into planned.
	l.start()
	l.step("the second restart", 1, slices.Concat([]string{"POST /issues/3/comments"}, childWrites(epic, 4), blockWrites(4),
		[]string{recordWrite(epic)})...)
	stories := []wantChild{
		{"S1", "S1. Quotes expire after 24 hours", "", []string{"effort:high", "model:opus", "priority:p1", "stage:planning", "type:story"}, state.Planning},
		{"S2", "S2. Customers see when a quote expires", "", []string{"priority:p2", "stage:planning", "type:story"}, state.Planning},
	}
	runChildren(t, f, "the second restart", epic, 1, plan.ID, 3, stories)
	runRecord(t, f, "the second restart", epic, 1, 3, stories, map[int][]int{4: {3}})
	if !childrenLooked(f, from, plan.CreatedAt) {
		t.Errorf("the restarts didn't look for the epic's children in the issues listed since its plan comment")
	}
	for _, r := range f.Requests() {
		if strings.HasPrefix(r.Path, "/search") {
			t.Errorf("a pass searched: %+v", r)
		}
	}
	s2Body := "**Parent:** #1   **Priority:** p2\n\n## Outcome\n\nEvery quote a customer sees shows the time it expires.\n\n" +
		"## Acceptance criteria\n\n- A new quote in the PWA shows its expiry time in the customer's time zone.\n" +
		"- A quote from the MCP server includes its expiry time.\n- A quote shown after it expired says it has expired and offers a new quote.\n\n" +
		"Depends on: S1.\n\n<!-- issuedog:origin plan=#1 rev=1 item=S2 -->"
	if got := f.State().Issues[3].Body; got != s2Body {
		t.Errorf("the second restart: S2's body =\n%s\nwant\n%s", got, s2Body)
	}
	l.labels("the second restart", epic, false, "stage:planned", "type:epic")
	l.digest("the second restart", 2, nil)

	// 5. The planner runs on each story in turn, one a pass, as the stories
	// skipped the rest of the pass that filed them. S1's model:* and
	// effort:* labels set its run's --model and --effort (SPEC §3.3). Its
	// plan of two tasks moves it to planned.
	storyPlan := childrenRunStoryPlan(t)
	l.outs(storyPlan, storyPlan)
	from = len(f.Requests())
	l.step("S1's plan", 2, "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:planning")
	s1Plan := l.planned("S1's plan", 3, 2)
	l.g.checkFlags(2, "opus", "high", "")
	l.labels("S1's plan", 3, false, "effort:high", "model:opus", "priority:p1", "stage:planned", "type:story")

	// 6. The next pass files S1's tasks as #5 and #6, in plan order, each
	// created, linked under S1 and moved, keyed by S1's plan comment: T1 at
	// ready, with its item's model:* and effort:* labels, and the human
	// task T2 at needs-human, with its §9.3 body and cc line. Then T2 is
	// blocked by T1, and the record goes on S1, last, and S1's plan's
	// assumptions go under its Decisions (#896). The planner runs on S2,
	// which has no override labels, in the same pass. T2, blocked, isn't
	// listed.
	tasks := []wantChild{
		{"T1", "Record when each quote expires", "", []string{"effort:medium", "model:sonnet", "priority:p1", "scope:booking", "stage:ready", "type:task"}, state.Ready},
		{"T2", "Set the quote lifetime in production", "", []string{"priority:p1", "scope:infra", "stage:needs-human", "type:task"}, state.NeedsHuman},
	}
	tasksFrom := len(f.Requests())
	l.step("S1's tasks", 3, slices.Concat(childWrites(3, 5, 6), blockWrites(6), []string{recordWrite(3), "PATCH /issues/3",
		"POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:planning"})...)
	if added, want := l.added(3), []string{recordOf(1, 5, tasks)}; !slices.Equal(added, want) {
		t.Errorf("S1's tasks: added %q; want the record:\n%q", added, want)
	}
	runChildren(t, f, "S1's tasks", 3, 1, s1Plan.ID, 5, tasks)
	runRecord(t, f, "S1's tasks", 3, 1, 5, tasks, map[int][]int{6: {5}})
	if !childrenLooked(f, tasksFrom, s1Plan.CreatedAt) {
		t.Errorf("S1's tasks: the pass didn't look for S1's children in the issues listed since its plan comment")
	}
	if got := f.State().Issues[4].Body; !strings.HasPrefix(got, "**Parent:** #3   **Scope:** scope:booking   **Priority:** p1\n\n## Context\n\n- `internal/booking/quote.go`: ") {
		t.Errorf("S1's tasks: T1's body =\n%s\nwant the §11.2 task, naming its files in its Context", got)
	}
	t2Body := "**Parent:** #3   **Scope:** scope:infra   **Priority:** p1\n\n" +
		"**Goal:** Set the quote lifetime to 24 hours in production's settings.\n" +
		"**Kind:** settings\n" +
		"**Why it blocks:** #3 can't proceed until production has a quote lifetime, because the booking service won't start without one, and the deploy settings are a path only the owner can change.\n" +
		"**Steps:**\n1. On a new branch, open `deploy/production.env`.\n2. Add the line `QUOTE_TTL=24h`.\n3. Open a PR, check its diff is only that line, and merge it into `main`.\n\n" +
		"**Links:**\n- https://github.com/acme/booking/blob/main/deploy/production.env\n\n" +
		"**Done when:** The file `deploy/production.env` on `main` contains `QUOTE_TTL=24h`. I check this when you reply `/done` or react 👍 to this issue.\n" +
		"**Estimated time:** 5 min\n\ncc @" + childrenRunOwner + "\n\n<!-- issuedog:origin plan=#3 rev=1 item=T2" + planRunHumanOrigin + " -->"
	if got := f.State().Issues[5].Body; got != t2Body {
		t.Errorf("S1's tasks: T2's body =\n%s\nwant\n%s", got, t2Body)
	}
	if body := f.State().Issues[2].Body; !strings.Contains(body, "\n## Decisions\n\n- D1. The lifetime has no default, so the service refuses "+
		"to start without it and production can't run without expiry by mistake. (issuedog, plan rev 1)\n") {
		t.Errorf("S1's tasks: S1's body =\n%s\nwant its plan's assumptions under its Decisions", body)
	}
	s2Plan := l.planned("S1's tasks", 4, 3)
	l.g.checkFlags(3, "", "", "")
	l.labels("S1's tasks", 3, false, "effort:high", "model:opus", "priority:p1", "stage:planned", "type:story")
	l.labels("S1's tasks", 4, false, "priority:p2", "stage:planned", "type:story")

	// 7. The pass after files S2's tasks, #7 and #8, keyed by its plan
	// comment, at S2's p2, and S2's plan's assumptions go under its
	// Decisions. The epic makes no request for creation since its stories
	// were filed, nor S1 since its tasks were: their records stand (#277).
	s2Tasks := []wantChild{
		{"T1", "Record when each quote expires", "", []string{"effort:medium", "model:sonnet", "priority:p2", "scope:booking", "stage:ready", "type:task"}, state.Ready},
		{"T2", "Set the quote lifetime in production", "", []string{"priority:p2", "scope:infra", "stage:needs-human", "type:task"}, state.NeedsHuman},
	}
	s1Done := len(f.Requests())
	l.step("S2's tasks", 3, slices.Concat(childWrites(4, 7, 8), blockWrites(8), []string{recordWrite(4), "PATCH /issues/4"})...)
	runChildren(t, f, "S2's tasks", 4, 1, s2Plan.ID, 7, s2Tasks)
	runRecord(t, f, "S2's tasks", 4, 1, 7, s2Tasks, map[int][]int{8: {7}})
	if childrenLooked(f, from, plan.CreatedAt) || childrenLooked(f, s1Done, s1Plan.CreatedAt) {
		t.Errorf("S2's tasks: a pass looked for the epic's children, or S1's, again, with its record standing")
	}
	l.digest("S2's tasks", 2, nil)
	quiet := len(f.Requests())
	l.quiet("the tasks")
	recordStands(t, f, "the tasks", quiet, epic, plan.CreatedAt, nil, false)

	// 8. mertenvg sets S2 back to planning by hand, which the next pass
	// records, and the planner revises S2's plan, as a revision of
	// revision 1, whatever plan.review says: T1 changed, T2 dropped. Its
	// revision 2 is the move to planned, which the pass after applies,
	// keyed by its comment: T1's child, #7, is rewritten from the revision
	// and sent back to ready, and T2's, #8, closed as not planned, its
	// blocked-by link to #7 removed. The record of the revision goes on
	// S2, and the revision's assumption under its Decisions. The pass after
	// that judges #8's close sets stage:discarded on it.
	f.RemoveLabel(4, childrenRunOwner, "stage:planned")
	f.AddLabel(4, childrenRunOwner, "stage:planning")
	l.outs(childrenRunStoryRevision(t))
	l.step("S2 sent back", 4, "POST /issues/4/comments", "POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:planning")
	s2Rev := l.plannedRev("S2 sent back", 4, 2, 4)
	l.labels("S2 sent back", 4, false, "priority:p2", "stage:planned", "type:story")
	l.step("S2's revision", 4, "PATCH /issues/7", "POST /issues/7/comments", "POST /issues/8/comments", "PATCH /issues/8",
		"DELETE /issues/8/dependencies/blocked_by/700007", recordWrite(4), "PATCH /issues/4")
	t1 := f.State().Issues[6]
	if t1.Title != "Record when each quote expires, with a default lifetime" || !strings.HasSuffix(t1.Body, "\n\n<!-- issuedog:origin plan=#4 rev=2 item=T1 -->") {
		t.Errorf("S2's revision: T1's child is %q, with body\n%s\nwant it rewritten from revision 2", t1.Title, t1.Body)
	}
	if got := t1.Comments[len(t1.Comments)-1].Body; !strings.HasSuffix(got, fmt.Sprintf("\n\n<!-- issuedog:transition from=ready to=ready event=p%d -->", s2Rev.ID)) {
		t.Errorf("S2's revision: T1's child's newest comment is\n%s\nwant its move back to ready, keyed by revision 2's plan comment", got)
	}
	l.labels("S2's revision", 7, false, "effort:medium", "model:sonnet", "priority:p2", "scope:booking", "stage:ready", "type:task")
	if t2 := f.State().Issues[7]; !t2.Closed || droppedReason(t, f, 8) != "not_planned" ||
		!strings.HasPrefix(t2.Comments[len(t2.Comments)-1].Body, fmt.Sprintf("Closed as not planned, since #4's plan, rev 2, drops T2 ([the plan](https://github.com/o/r/issues/4#issuecomment-%d)).", s2Rev.ID)) {
		t.Errorf("S2's revision: T2's child is closed %t, as %q, with comments %+v; want it closed as not planned, by revision 2", t2.Closed, droppedReason(t, f, 8), t2.Comments)
	}
	wantRec := "I've applied plan rev 2 to the children, which are now:\n- T1 #7: Record when each quote expires, with a default lifetime\n\n" +
		"<!-- issuedog:created rev=2 children=7 -->"
	if got := records(f.State().Issues[3]); !slices.Equal(got, []string{recordOf(1, 7, s2Tasks), wantRec}) {
		t.Errorf("S2's revision: S2's records are\n%q\nwant revision 1's, then\n%q", got, wantRec)
	}
	if body := f.State().Issues[3].Body; !strings.Contains(body, "A default of 24 hours is right for every environment that sets none. (issuedog, plan rev 2)\n") {
		t.Errorf("S2's revision: S2's body =\n%s\nwant revision 2's assumption under its Decisions", body)
	}
	l.step("T2's close judged", 4, "POST /issues/8/labels", "DELETE /issues/8/labels/stage:needs-human")
	l.labels("T2's close judged", 8, true, "priority:p2", "scope:infra", "stage:discarded", "type:task")
	l.quiet("S2's revision")

	// 9. mertenvg closes S1's T1 and T2. The pass that judges the closes,
	// the newest first, sets stage:completed on each, and, as every child
	// S1's record names has closed, lists S1 as a finished story, keyed
	// done-3, ranked after every other kind of item of the same score, but
	// first here, as it blocks S2, with the cc line under it, as the edit
	// that adds it is the mention (#1301), and assigns mertenvg on it
	// (#278). The digest gets no comment. S1 says so itself too, in a
	// comment that ends in the cc line (#1103).
	f.CloseBy(5, childrenRunOwner)
	f.CloseBy(6, childrenRunOwner)
	l.step("the tasks closed", 4, "POST /issues/6/labels", "DELETE /issues/6/labels/stage:needs-human",
		"POST /issues/5/labels", "DELETE /issues/5/labels/stage:ready", "POST /issues/3/comments", "PATCH /issues/2", "POST /issues/3/assignees")
	l.labels("the tasks closed", 5, true, "effort:medium", "model:sonnet", "priority:p1", "scope:booking", "stage:completed", "type:task")
	l.labels("the tasks closed", 6, true, "priority:p1", "scope:infra", "stage:completed", "type:task")
	if added := l.added(2); len(added) != 0 {
		t.Errorf("the tasks closed: the digest's new comments %q; want none", added)
	}
	finished := "**Finished story**, priority p1, unblocks 2 open issues (itself included)\n\n" +
		"- Every child of this story is closed, so it waits for story verification, which runs by hand for now. Close it once that passes.\n" +
		"- Its children: #5, #6.\n" +
		"- Answer here: https://github.com/o/r/issues/3\n\n" +
		"cc @" + childrenRunOwner + "\n\n<!-- issuedog:digest -->"
	if body := f.State().Issues[1].Body; !strings.Contains(body, finished) {
		t.Errorf("the tasks closed: the digest =\n%s\nwant S1's item alone, its cc line under it\n%s", body, finished)
	}
	done := []string{"#3 Finished story p1 2"}
	l.digest("the tasks closed", 2, done, 3)
	l.quiet("S1 finished")
	l.restart("S1 finished")
	l.digest("S1 finished: the restart", 2, done, 3)

	// 10. mertenvg closes S1, as its item asks once story verification
	// passes. The close judge sets stage:completed, and S1's item ends. Its
	// assignee stays, as on any closed issue (SPEC §9.6).
	f.CloseBy(3, childrenRunOwner)
	l.step("S1 closed", 4, "POST /issues/3/labels", "DELETE /issues/3/labels/stage:planned", "PATCH /issues/2")
	l.labels("S1 closed", 3, true, "effort:high", "model:opus", "priority:p1", "stage:completed", "type:story")
	l.digest("S1 closed", 2, nil, 3)
	l.quiet("S1 closed")

	// 11. A restart writes nothing and starts no run. Each child was filed
	// once, and the digest has no comment, as its body carried the mention.
	l.restart("the end")
	if n, news := len(f.State().Issues), digestComments(f, 2); n != 8 || len(news) != 0 {
		t.Errorf("the end: %d issues, the digest's comments %q; want the epic, the digest, 2 stories and 4 tasks, and no comment", n, news)
	}
	for i := range tasks { // closed, as T1 and T2 are now
		tasks[i].labels = slices.Concat(slices.DeleteFunc(slices.Clone(tasks[i].labels), func(l string) bool { return strings.HasPrefix(l, "stage:") }), []string{"stage:completed"})
		slices.Sort(tasks[i].labels)
	}
	runRecord(t, f, "the end", 3, 1, 5, tasks, map[int][]int{6: {5}})
	runRecord(t, f, "the end", epic, 1, 3, stories, map[int][]int{4: {3}})
}

// TestChildrenRunIssueTypes is the shorter run on an origin whose main
// types by issue type (types: issue-types): mertenvg's story, #1, typed
// Story by him, at planning, its spec approved, gets its plan from the
// planner, as the move to planned, and the next pass files its tasks, #3
// and #4, keyed by the plan comment, with the issue type Task and no type
// label, linked under it and moved, T2 blocked by T1, and the record. A
// restart writes nothing.
func TestChildrenRunIssueTypes(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.SetPermission(childrenRunOwner, "admin")
	story := childrenRunAtPlanning(f)
	f.SetTypeBy(story, childrenRunOwner, "Story")
	f.IssueTypeID("Task")
	l := newChildrenRunLoop(t, f, "issue-types")
	l.outs(childrenRunStoryPlan(t))

	// 1. The first pass creates the digest, #2, and the planner posts the
	// story's plan, which moves it to planned. Nothing waits on mertenvg,
	// so the digest lists nothing.
	l.step("the story's plan", 1, "POST /issues", "POST /graphql", "PATCH /issues/2",
		"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planning")
	plan := l.planned("the story's plan", story, 1)
	l.labels("the story's plan", story, false, "stage:planned")
	l.digest("the story's plan", 2, nil)

	// 2. The next pass files T1 and T2, each of type Task, with no type
	// label, at the story's p2, then T2's blocked-by link to T1 and the
	// record, and the plan's assumptions go under the story's Decisions.
	l.step("the story's tasks", 1, slices.Concat(childWrites(story, 3, 4), blockWrites(4), []string{recordWrite(story)})...)
	tasks := []wantChild{
		{"T1", "Record when each quote expires", "Task", []string{"effort:medium", "model:sonnet", "priority:p2", "scope:booking", "stage:ready"}, state.Ready},
		{"T2", "Set the quote lifetime in production", "Task", []string{"priority:p2", "scope:infra", "stage:needs-human"}, state.NeedsHuman},
	}
	if added, want := l.added(story), []string{recordOf(1, 3, tasks)}; !slices.Equal(added, want) {
		t.Errorf("the story's tasks: added %q; want the record:\n%q", added, want)
	}
	runChildren(t, f, "the story's tasks", story, 1, plan.ID, 3, tasks)
	runRecord(t, f, "the story's tasks", story, 1, 3, tasks, map[int][]int{4: {3}})
	l.labels("the story's tasks", story, false, "stage:planned")
	l.digest("the story's tasks", 2, nil)
	l.quiet("the tasks")
	l.restart("the end")
	runChildren(t, f, "the end", story, 1, plan.ID, 3, tasks)
}
