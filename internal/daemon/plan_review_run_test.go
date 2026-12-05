package daemon_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"reflect"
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

// This file is #272: a whole run of plan review against
// the fakes, through the real Planner at planning, with the stages
// registered as registerStages registers them, the daemon built as
// startDaemon builds it, daemon.New, so step 1 is daemon.NewStep's and the
// digest and assignment are on, and Daemon.Iterate as the loop. Config and trust come from main on
// the origin: mertenvg owns CODEOWNERS and is notify, mallory is a write
// collaborator CODEOWNERS doesn't trust, and helper[bot] is another App.
// Then the cases #268's verify left to this run (on #272), each on a loop
// of its own. Plan review is no longer a stage: the planner's plan moves
// its issue straight to planned, and an issue left at plan-review from
// before (legacyPlanMove) is moved on by PlanReviewEndedVisit, after step
// 1, which still handles its commands and reactions there.

// The run's people and text.
const (
	planReviewRunOwner = "mertenvg"
	planReviewRunBot   = "helper[bot]"
	planReviewRunBody  = "Quotes should expire."
	planReviewRunNotes = "Split S1: refuse expired quotes in the API first, then show it in the PWA."
)

// planReviewRunLoop is a whole run's loop on f: a rig on the state
// directory root, rebuilt by start as a restart builds the daemon. seen is
// each issue's comment count before the last step, for added.
type planReviewRunLoop struct {
	t    *testing.T
	f    *githubtest.Fake
	o    *origin
	root string
	g    *rig
	seen map[int]int
}

// planReviewRunOrigin is main with mertenvg in CODEOWNERS and as notify,
// typing by label, with the scopes the golden plans use.
func planReviewRunOrigin(t testing.TB) *origin {
	t.Helper()
	o := newOrigin(t)
	o.commit(".github/CODEOWNERS", "* @"+planReviewRunOwner+"\n")
	o.commit(config.Path, "types: labels\nnotify: ["+planReviewRunOwner+"]\nscopes: [booking, infra, docs]\n")
	return o
}

// newPlanReviewRunLoop starts a loop on f, on a new origin and state
// directory, whose fake claude prints outs, in order, one a run.
func newPlanReviewRunLoop(t *testing.T, f *githubtest.Fake, outs ...map[string]any) *planReviewRunLoop {
	t.Helper()
	l := &planReviewRunLoop{t: t, f: f, o: planReviewRunOrigin(t), root: t.TempDir()}
	l.start()
	l.outs(outs...)
	return l
}

// start starts a daemon on l's fake, as a restart does: a new client, with
// no ETags, a new daemon, with no snapshots, and the same state directory,
// which outlives a restart. The stages are registered as registerStages
// registers them: the Interviewer at clarifying, the Planner at planning,
// and Triage as the Unlabeled stage, daemon.RegisterStages'. The daemon is
// built as startDaemon builds it, daemon.New (rig.wireAsMain), so step 1
// is daemon.NewStep's: every command handler, and the reaction triggers in
// its order, the end of a discussion hold first. Iterate loads the trust
// from main.
func (l *planReviewRunLoop) start() {
	l.t.Helper()
	g := newRig(l.t, l.f, l.o, l.root)
	// wholeRunClaude keeps each run's context and prints out.<n>, and fails
	// a run it has no output for, so an unexpected run shows.
	if err := os.WriteFile(g.path("claude", "claude"), []byte(wholeRunClaude), 0o755); err != nil {
		l.t.Fatal(err)
	}
	g.wireAsMain(g.d.Config)
	l.g = g
}

// outs sets what the fake claude prints on its next runs, one each, from
// the run after the last it has an output for.
func (l *planReviewRunLoop) outs(outs ...map[string]any) {
	l.t.Helper()
	n := 1
	for {
		if _, err := os.Stat(l.g.path("claude", "out."+strconv.Itoa(n))); err != nil {
			break
		}
		n++
	}
	for i, out := range outs {
		if err := os.WriteFile(l.g.path("claude", "out."+strconv.Itoa(n+i)), []byte(ivResult(l.t, out)), 0o644); err != nil {
			l.t.Fatal(err)
		}
	}
}

// mark keeps each issue's comment count, for added.
func (l *planReviewRunLoop) mark() {
	l.seen = map[int]int{}
	for _, is := range l.f.State().Issues {
		l.seen[is.Number] = len(is.Comments)
	}
}

// added is the bodies of the comments on issue n since the last step began.
func (l *planReviewRunLoop) added(n int) []string {
	var bodies []string
	for _, c := range l.f.State().Issues[n-1].Comments[l.seen[n]:] {
		bodies = append(bodies, c.Body)
	}
	return bodies
}

// step runs one Iterate, which must succeed, and checks that it wrote
// want, as "METHOD /path" in order, and that the fake claude has run runs
// times in all.
func (l *planReviewRunLoop) step(name string, runs int, want ...string) {
	l.t.Helper()
	l.mark()
	from := len(l.f.Writes())
	if err := l.g.d.Iterate(context.Background()); err != nil {
		l.t.Fatalf("%s: Iterate: %v", name, err)
	}
	if got := digestWrites(l.f, from); !slices.Equal(got, want) {
		l.t.Errorf("%s: %d writes %q; want %d: %q", name, len(got), got, len(want), want)
	}
	if got := l.g.runs(); got != runs {
		l.t.Fatalf("%s: %d claude runs in all; want %d", name, got, runs)
	}
}

// quiet runs two Iterates that must write nothing and start no run: the
// first reads back the App's own writes of the step before, and the
// second, an unchanged pass, must ask only conditional GETs that GitHub
// answers 304, so it costs no rate limit.
func (l *planReviewRunLoop) quiet(name string) {
	l.t.Helper()
	runs := l.g.runs()
	l.step(name+", then an extra pass", runs)
	from := len(l.f.Requests())
	l.step(name+", unchanged", runs)
	for _, r := range l.f.Requests()[from:] {
		if r.Method != http.MethodGet || !r.Conditional || r.Status != http.StatusNotModified {
			l.t.Errorf("%s: an unchanged pass sent %+v; want only conditional GETs answered 304", name, r)
		}
	}
	if l.f.NotModified() == 0 {
		l.t.Errorf("%s: an unchanged pass got no 304", name)
	}
}

// restart starts a new daemon on the same fake and state directory, whose
// first pass, which reads every issue, and its second write nothing and
// start no run.
func (l *planReviewRunLoop) restart(name string) {
	l.t.Helper()
	l.start()
	runs := l.g.runs()
	l.step(name+": a restart", runs)
	l.step(name+": the restart's second pass", runs)
}

// digest is the digest's items, as digestRunItems gives them, the digest
// being issue n.
func (l *planReviewRunLoop) digest(n int) []string {
	return digestRunItems(l.f.State().Issues[n-1].Body)
}

// comments are issue n's comments, with their IDs.
func (l *planReviewRunLoop) comments(n int) []github.Comment {
	l.t.Helper()
	s, err := l.f.Client(l.t).Snapshot(context.Background(), "o", "r", n)
	if err != nil {
		l.t.Fatal(err)
	}
	return s.Comments
}

// newest is issue n's newest comment, which must be the App's.
func (l *planReviewRunLoop) newest(step string, n int) github.Comment {
	l.t.Helper()
	cs := l.comments(n)
	c := cs[len(cs)-1]
	if c.Author.Login != app {
		l.t.Fatalf("%s: #%d's newest comment is %s's, not the App's: %q", step, n, c.Author.Login, c.Body)
	}
	return c
}

// context is claude run k's context files, as the run had them, after
// checking that the run was leased on issue n at stage.
func (l *planReviewRunLoop) context(k, n int, stage state.Stage) map[string]string {
	l.t.Helper()
	w := &wholeRun{rig: l.g, n: n}
	return w.context(k, stage)
}

// planReviewRunOutput is internal/agent's golden epic plan, which the fake
// planner returns, with no model on any item, so main allows none, and
// with change, if set, made to it.
func planReviewRunOutput(t testing.TB, change func(plan map[string]any)) map[string]any {
	t.Helper()
	out := plGolden(t, "epic-plan")
	plan, ok := out["plan"].(map[string]any)
	if !ok {
		t.Fatalf("epic-plan.json has no plan: %v", out)
	}
	items, ok := plan["items"].([]any)
	if !ok {
		t.Fatalf("epic-plan.json's plan has no items: %v", plan)
	}
	for i := range items {
		delete(plItem(t, out, i), "model")
	}
	if change != nil {
		change(plan)
	}
	return out
}

// planReviewRunEpic files mertenvg's epic "Quote expiry", typed by his
// label, at planning, as the App moved it there: revision 1 of its spec,
// then its approval. It returns the epic's number and the approval's ID.
func planReviewRunEpic(f *githubtest.Fake) (int, int64) {
	n := f.AddIssue(planReviewRunOwner, "Quote expiry", planReviewRunBody, "type:epic")
	f.AddLabel(n, app, "stage:planning")
	rev := f.AddComment(n, app, revision(1, planReviewRunBody))
	return n, f.AddComment(n, app, fmt.Sprintf("Revision 1 of the spec is approved, by %s's 👍.\n\n"+
		"<!-- issuedog:transition from=spec-review to=planning rev=1 body=%s cmd=r9 seen=%d -->", planReviewRunOwner, state.BodyHash(planReviewRunBody), rev))
}

// planReviewRunParent files mertenvg's epic "Bookings" at planned, as the
// App moved it there before plan review ended, approving its plan, which
// filed the stories. It returns its number.
func planReviewRunParent(f *githubtest.Fake) int {
	n := f.AddIssue(planReviewRunOwner, "Bookings", "Bookings should be simpler.", "type:epic")
	f.AddLabel(n, app, "stage:planned")
	f.AddComment(n, app, "Revision 1 of the plan is approved.\n\n<!-- issuedog:transition from=plan-review to=planned rev=1 body=abcd1234 cmd=r8 -->")
	return n
}

// planReviewRunStory files the App's story "Story <item>" under parent,
// which item of parent's plan revision 1 is, as its origin marker says,
// with priority, if set, at planning, then posts its plan revision 1
// (planText) with the planner's move to plan-review, as the planner
// posted it before plan review ended, so the story is left at
// plan-review. It returns the story's number and its plan comment's ID.
func planReviewRunStory(t testing.TB, f *githubtest.Fake, parent int, item, priority string) (int, int64) {
	t.Helper()
	n := f.AddIssue(app, "Story "+item, fmt.Sprintf("The story.\n\n<!-- issuedog:origin plan=#%d rev=1 item=%s -->", parent, item))
	f.SetParent(n, parent)
	f.AddLabel(n, app, "type:story")
	if priority != "" {
		f.AddLabel(n, app, "priority:"+priority)
	}
	f.AddLabel(n, app, "stage:planning")
	f.AddComment(n, app, fmt.Sprintf("<!-- issuedog:transition from=intake to=planning run=c%d -->", n))
	return n, planReviewRunPlan(t, f, n)
}

// planReviewRunPlan posts plan revision 1 (planText) on issue n, with the
// planner's move from planning to plan-review, keyed run=p1, as it was
// written before plan review ended (legacyPlanMove), and returns its
// comment's ID.
func planReviewRunPlan(t testing.TB, f *githubtest.Fake, n int) int64 {
	t.Helper()
	s, err := f.Client(t).Snapshot(context.Background(), "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	m := daemon.Move{To: state.PlanReview, Trigger: state.TriggerPlanValid, Key: state.Key{Field: "run", ID: "p1"}, PlanRev: 1, Text: planText(n, 1)}
	return legacyPlanMove(t, f, s, m)
}

// planComment checks that c, on issue n, is plan revision rev, posted by
// claude run k, run<k>, having seen comment seen: the plan's text, with
// its cc line and the line that it's being worked, asking for no
// approval, then the move's transition marker, straight to planned, the
// plan-data marker, which reads back as out's plan, and the plan revision
// marker, whose hash is of everything above it. It returns the hash.
func (l *planReviewRunLoop) planComment(step string, c github.Comment, n, rev, k int, seen int64, out map[string]any) string {
	l.t.Helper()
	text, rest, ok := strings.Cut(c.Body, "\n\n<!-- issuedog:")
	if !ok || c.Author.Login != app {
		l.t.Fatalf("%s: comment %d, by %s, has no markers, or isn't the App's: %q", step, c.ID, c.Author.Login, c.Body)
	}
	markers := strings.Split("<!-- issuedog:"+rest, "\n")
	worked := fmt.Sprintf("This plan is being worked: #%d moves to `planned`, and its items are created in the next pass. "+
		"To overrule a decision in it, comment on this issue naming the decision. To pause the work, post `/hold`.", n)
	if !strings.HasPrefix(text, fmt.Sprintf("### Plan for #%d (rev %d)\n\n", n, rev)) ||
		!strings.HasSuffix(text, "\n\ncc @"+planReviewRunOwner+"\n\n"+worked) || strings.Contains(text, "To approve this plan") {
		l.t.Errorf("%s: plan revision %d's text =\n%s\nwant its heading, then the plan, ending in the cc line and that it's being worked", step, rev, text)
	}
	if len(markers) != 3 {
		l.t.Fatalf("%s: plan revision %d's markers %q; want the transition, the plan data and the revision", step, rev, markers)
	}
	if want := fmt.Sprintf("<!-- issuedog:transition from=planning to=planned rev=%d run=run%d seen=%d -->", rev, k, seen); markers[0] != want {
		l.t.Errorf("%s: plan revision %d's move = %s; want %s", step, rev, markers[0], want)
	}
	if got := plData(l.t, markers[1]); !reflect.DeepEqual(got, out["plan"]) {
		l.t.Errorf("%s: plan revision %d's data reads back as\n%v\nwant the planner's\n%v", step, rev, got, out["plan"])
	}
	hash := state.BodyHash(c.Body[:strings.LastIndex(c.Body, "\n")])
	if want := fmt.Sprintf("<!-- issuedog:revision kind=plan rev=%d body=%s -->", rev, hash); markers[2] != want {
		l.t.Errorf("%s: plan revision %d's last line = %s; want %s", step, rev, markers[2], want)
	}
	return hash
}

// labels checks issue n's labels, sorted.
func (l *planReviewRunLoop) labels(step string, n int, want ...string) {
	l.t.Helper()
	if got := ivLabels(l.f, n); !slices.Equal(got, want) {
		l.t.Errorf("%s: #%d's labels %v; want %v", step, n, got, want)
	}
}

// reactions checks the reactions on comment id of issue n, as
// "<login> <content>".
func (l *planReviewRunLoop) reactions(step string, n int, id int64, want ...string) {
	l.t.Helper()
	cs := l.f.State().Issues[n-1].Comments
	i := slices.IndexFunc(l.comments(n), func(c github.Comment) bool { return c.ID == id })
	if i < 0 || i >= len(cs) {
		l.t.Fatalf("%s: #%d has no comment %d", step, n, id)
	}
	if !slices.Equal(cs[i].Reactions, want) {
		l.t.Errorf("%s: comment %d's reactions %q; want %q", step, id, cs[i].Reactions, want)
	}
}

// storyRound checks that claude run k was the planner's on story n, at
// planning, with effort as its --effort, "" for none, from the story's
// effort:* label (SPEC §3.3), and no model, as main allows none, and that
// the story's comments are its first move, then the round 1 that run
// asked, having seen it.
func (l *planReviewRunLoop) storyRound(step string, n, k int, effort string) {
	l.t.Helper()
	l.context(k, n, state.Planning)
	cs := l.comments(n)
	if len(cs) != 2 {
		l.t.Fatalf("%s: #%d has %d comments; want its first move, then the planner's round", step, n, len(cs))
	}
	round := cs[1]
	want := storyRoundMarker(k, effort, "", cs[0].ID)
	if round.Author.Login != app || !strings.HasPrefix(round.Body, fmt.Sprintf("### Questions for #%d (round 1)\n\n**1. ", n)) ||
		!strings.HasSuffix(round.Body, "\n\ncc @"+planReviewRunOwner+"\n\n"+want) {
		l.t.Errorf("%s: #%d's newest comment, by %s, =\n%s\nwant the App's round 1 of 2 questions, then the cc line and %s", step, n, round.Author.Login, round.Body, want)
	}
	l.g.checkFlags(k, "", effort, "")
}

// planReviewRunData is the plan the plan-data marker in comment c holds.
func planReviewRunData(t *testing.T, c github.Comment) any {
	t.Helper()
	for _, line := range strings.Split(c.Body, "\n") {
		if strings.HasPrefix(line, "<!-- issuedog:plan-data ") {
			return plData(t, line)
		}
	}
	t.Fatalf("comment %d has no plan-data marker: %q", c.ID, c.Body)
	return nil
}

// TestPlanReviewRun is the whole run (#272's acceptance criteria), now
// that plan review is no longer a stage. The fake holds, by number:
//  1. mertenvg's epic at planning, its spec approved;
//  2. mertenvg's epic "Bookings" at planned, whose plan filed 3 and 4;
//  3. the App's story S2 of 2's plan, at priority:p1, left at plan-review
//     with plan revision 1 from before plan review ended;
//  4. the App's story S1 of 2's plan, with no priority, left there too,
//     with mertenvg's /hold on it.
//
// The first pass visits each issue in turn: PlanReviewEndedVisit moves S2
// on to planned, as its plan revision 1 is clean; step 1 holds S1 from
// plan-review, by the /hold, so PlanReviewEndedVisit leaves it alone. It
// creates the digest, 5, and the planner posts the epic's plan revision
// 1, which moves it
// straight to planned: nothing waits on mertenvg, and nothing is listed.
// 👍s on the plan comment, by mallory, the App and helper[bot], approve
// nothing, as nothing waits for approval. The pass after files the plan's
// three stories, 6 to 8, each linked under the epic and moved to
// planning, keyed by the plan comment (#276), and the planner then asks
// each its round 1, one a pass, which waits in the digest with mertenvg
// assigned. An /approve on S1 during its hold waits, and its /resume
// takes it back to plan-review, where the /approve approves its plan
// revision 1 in step 1, in the same pass, before PlanReviewEndedVisit,
// which then finds it at planned. A restart ends the run. The writes are
// checked at each step, and every unchanged pass costs no rate limit.
func TestPlanReviewRun(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.SetPermission(planReviewRunOwner, "admin")
	epic, entry := planReviewRunEpic(f)
	parent := planReviewRunParent(f)
	s2, plan2 := planReviewRunStory(t, f, parent, "S2", "p1")
	s1, plan1 := planReviewRunStory(t, f, parent, "S1", "")
	if epic != 1 || parent != 2 || s2 != 3 || s1 != 4 {
		t.Fatalf("issues %d, %d, %d and %d; want 1 to 4, which the writes' paths name", epic, parent, s2, s1)
	}
	hold := f.AddComment(s1, planReviewRunOwner, "/hold")
	out := planReviewRunOutput(t, nil)
	l := newPlanReviewRunLoop(t, f, out)
	owner := []string{planReviewRunOwner}

	// 1. The first pass: S2, left at plan-review, moves on to planned with
	// its clean plan revision 1, keyed by the move that left it there.
	// S1's /hold, in step 1, gets a 👍, and holds it from plan-review.
	// The digest is created and pinned, listing nothing, as nothing waits
	// on anyone, and the planner's first run posts the epic's plan
	// revision 1, which moves it straight to planned.
	l.step("the first pass", 1, "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:plan-review",
		"POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:plan-review", discRunReact(hold),
		"POST /issues", "POST /graphql", "PATCH /issues/5",
		"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planning")
	held := fmt.Sprintf("On hold by `/hold`, from `plan-review`.\n\n"+
		"<!-- issuedog:transition from=plan-review to=held at=plan-review reason=owner cmd=%d seen=%d -->", hold, plan1)
	if added := l.added(s1); !slices.Equal(added, []string{held}) {
		t.Errorf("the first pass: S1's added %q; want\n%s", added, held)
	}
	l.labels("the first pass", s1, "stage:held", "type:story")
	ended := fmt.Sprintf("Plan review is no longer a stage: revision 1 of the plan is being worked, so this issue moves to `planned`.\n\n"+
		"<!-- issuedog:transition from=plan-review to=planned rev=1 body=%s event=o%d seen=%d -->", planHash(s2, 1), plan2, plan2)
	if added := l.added(s2); !slices.Equal(added, []string{ended}) {
		t.Errorf("the first pass: S2's added %q; want\n%s", added, ended)
	}
	l.labels("the first pass", s2, "priority:p1", "stage:planned", "type:story")
	if got := l.digest(5); len(got) != 0 || len(digestComments(f, 5)) != 0 {
		t.Errorf("the first pass: items %q, announcements %q; want none", got, digestComments(f, 5))
	}
	assignWant(t, f, "the first pass", nil)
	files := l.context(1, epic, state.Planning)
	if !strings.Contains(files["input.md"], "\nnone: first run\n") {
		t.Errorf("planner run 1: input.md =\n%s\nwant none: the first run", files["input.md"])
	}
	rev1 := l.newest("plan revision 1", epic)
	l.planComment("plan revision 1", rev1, epic, 1, 1, entry, out)
	l.labels("plan revision 1", epic, "stage:planned", "type:epic")

	// 2. 👍s on the plan comment by mallory, whom CODEOWNERS doesn't
	// trust, by the App and by helper[bot] approve nothing, as nothing
	// waits for approval: the pass after files the plan's three stories
	// as #6 to #8, in plan order, each created, linked under the epic and
	// moved to planning, keyed by the plan comment's move into planned
	// (#276). Then S2 and S3, which depend on S1, are blocked by it, and
	// the record of the stories is posted on the epic, last (#277). The
	// epic's body is mertenvg's, so its Decisions aren't written.
	//
	// The stories are at the priority each item names, else the epic's
	// p2, and with the effort:* label of each item's effort (#344), S1's
	// high and S3's medium. The items name no model
	// (planReviewRunOutput), so none has a model:* label.
	epicStories := []wantChild{
		{"S1", "S1. Quotes expire after 24 hours", "", []string{"effort:high", "priority:p1", "stage:planning", "type:story"}, state.Planning},
		{"S2", "S2. Customers see when a quote expires", "", []string{"priority:p2", "stage:planning", "type:story"}, state.Planning},
		{"S3", "S3. Expired quotes in the monthly report", "", []string{"effort:medium", "priority:p2", "stage:planning", "type:story"}, state.Planning},
	}
	f.AddReaction(rev1.ID, "mallory", "+1")
	f.AddReaction(rev1.ID, app, "+1")
	f.AddReaction(rev1.ID, planReviewRunBot, "+1")
	childFrom := len(f.Requests())
	l.step("the stories", 1, slices.Concat(childWrites(epic, 6, 7, 8), blockWrites(7, 8), []string{recordWrite(epic)})...)
	if added, want := l.added(epic), []string{recordOf(1, 6, epicStories)}; !slices.Equal(added, want) {
		t.Errorf("the stories: added %q; want the record alone:\n%q", added, want)
	}
	l.labels("the stories", epic, "stage:planned", "type:epic")
	// The plan that's worked reads back as revision 1, in the plan comment
	// itself, with the plan data the planner gave.
	got, c, ok := state.ApprovedPlan(l.g.snapshot(epic), slug, clean)
	if !ok || got.Rev != 1 || got.Comment != rev1.ID || c.ID != rev1.ID {
		t.Fatalf("ApprovedPlan = %+v in comment %d (found %t); want plan revision 1, in comment %d", got, c.ID, ok, rev1.ID)
	}
	if plan := planReviewRunData(t, c); !reflect.DeepEqual(plan, out["plan"]) {
		t.Errorf("the worked plan's data =\n%v\nwant the planner's\n%v", plan, out["plan"])
	}
	runChildren(t, f, "the stories", epic, 1, rev1.ID, 6, epicStories)
	runRecord(t, f, "the stories", epic, 1, 6, epicStories, map[int][]int{7: {6}, 8: {6}})
	if !childrenLooked(f, childFrom, rev1.CreatedAt) {
		t.Errorf("the stories: the pass didn't look for the epic's children in the issues listed since its move into planned")
	}

	// 3. The planner runs on each new story in turn, one a pass, in plan
	// order, as the stories skipped the rest of the pass that filed them.
	// A story's effort:* label sets its run's --effort (SPEC §3.3): S1's
	// high, S2's none and S3's medium. Each run asks the story's round 1,
	// which the pass after lists in the digest, S1's first, as it blocks S2
	// and S3, assigning mertenvg on the story. The epic, read again as its
	// record changed it, makes no request for creation: its record stands
	// (#277).
	ask := plGolden(t, "questions")
	l.outs(ask, ask, ask)
	from := len(f.Requests())
	l.step("S1's round", 2, "POST /issues/6/comments")
	recordStands(t, f, "S1's round", from, epic, rev1.CreatedAt, []int{7, 8}, true)
	l.storyRound("S1's round", 6, 2, "high")
	l.step("S2's round", 3, "PATCH /issues/5", "POST /issues/6/assignees", "POST /issues/7/comments")
	l.storyRound("S2's round", 7, 3, "")
	l.step("S3's round", 4, "PATCH /issues/5", "POST /issues/7/assignees", "POST /issues/8/comments")
	l.storyRound("S3's round", 8, 4, "medium")
	l.step("S3's round listed", 4, "PATCH /issues/5", "POST /issues/8/assignees")
	// S1, #6, blocks S2 and S3, so it scores 3 and comes first (SPEC
	// §9.4, The order).
	rounds := []string{"#6 Question round p1 3", "#7 Question round p2 1", "#8 Question round p2 1"}
	if got := l.digest(5); !slices.Equal(got, rounds) {
		t.Errorf("the stories' rounds: items %q; want %q", got, rounds)
	}
	assignWant(t, f, "the stories' rounds", map[int][]string{6: owner, 7: owner, 8: owner})
	l.quiet("planned")
	recordStands(t, f, "the stories' rounds", from, epic, rev1.CreatedAt, []int{7, 8}, true)

	// 4. An /approve posted during S1's hold waits: no write, no reaction.
	approve := f.AddComment(s1, planReviewRunOwner, "/approve")
	l.step("the /approve during the hold", 4)
	l.reactions("the /approve during the hold", s1, approve)
	l.labels("the /approve during the hold", s1, "stage:held", "type:story")
	l.quiet("the /approve waits")

	// 5. /resume takes S1 back to plan-review, and the /approve then
	// approves its plan revision 1, in step 1 of the same pass, so
	// PlanReviewEndedVisit finds it at planned, and writes nothing. That
	// revision (planText) holds no plan data, so it files no children.
	resume := f.AddComment(s1, planReviewRunOwner, "/resume")
	l.step("the /resume", 4, "POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:held", discRunReact(resume),
		"POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:plan-review", discRunReact(approve))
	want := []string{
		fmt.Sprintf("Resumed by `/resume`, back to `plan-review`.\n\n<!-- issuedog:transition from=held to=plan-review cmd=%d seen=%d -->", resume, plan1),
		fmt.Sprintf("Revision 1 of the plan is approved, by %s's `/approve`.\n\n"+
			"<!-- issuedog:transition from=plan-review to=planned rev=1 body=%s cmd=%d seen=%d -->", planReviewRunOwner, planHash(s1, 1), approve, approve),
	}
	if added := l.added(s1); !slices.Equal(added, want) {
		t.Errorf("the /resume: added %q; want %q", added, want)
	}
	l.labels("the /resume", s1, "stage:planned", "type:story")
	l.reactions("the /resume", s1, approve, app+" +1")
	if got := l.digest(5); !slices.Equal(got, rounds) {
		t.Errorf("the /resume: items %q; want %q", got, rounds)
	}
	assignWant(t, f, "the /resume", map[int][]string{6: owner, 7: owner, 8: owner})
	l.quiet("resumed")

	// 6. A restart writes nothing, starts no run, announces nothing,
	// creates no other digest and files no story again. No comment moves
	// an issue to plan-review.
	from = len(f.Requests())
	l.restart("the end")
	if n, news := len(f.State().Issues), digestComments(f, 5); n != 8 || len(news) != 0 || l.g.runs() != 4 {
		t.Errorf("%d issues, announcements %q, %d runs; want 8, none, and the planner's 1 on the epic and 3 on its stories", n, news, l.g.runs())
	}
	recordStands(t, f, "the end", from, epic, rev1.CreatedAt, []int{7, 8}, true)
	runChildren(t, f, "the end", epic, 1, rev1.ID, 6, epicStories)
	runRecord(t, f, "the end", epic, 1, 6, epicStories, map[int][]int{7: {6}, 8: {6}})
	for _, n := range []int{epic, 6, 7, 8} {
		for _, c := range l.comments(n) {
			if strings.Contains(c.Body, " to=plan-review ") {
				t.Errorf("the end: #%d has a move to plan-review:\n%s", n, c.Body)
			}
		}
	}
}

// planReviewRunAlone is a loop on a fake holding only mertenvg's epic, 1,
// at planning (planReviewRunEpic), whose fake claude prints the golden
// epic plan (planReviewRunOutput), then more, one a run. Its first pass
// creates the digest, 2, and the planner posts plan revision 1, which
// moves the epic straight to planned, waiting on no one: plan review is
// no longer a stage. The pass after, which the caller runs, files the
// plan's stories from it. It returns the loop, plan revision 1's comment,
// and the ID of the spec's approval, which put the epic at planning.
func planReviewRunAlone(t *testing.T, more ...map[string]any) (*planReviewRunLoop, github.Comment, int64) {
	t.Helper()
	f := newFake(t)
	f.SetPermission(planReviewRunOwner, "admin")
	epic, entry := planReviewRunEpic(f)
	out := planReviewRunOutput(t, nil)
	l := newPlanReviewRunLoop(t, f, append([]map[string]any{out}, more...)...)
	l.step("the first pass", 1, "POST /issues", "POST /graphql", "PATCH /issues/2",
		"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planning")
	rev1 := l.newest("plan revision 1", epic)
	l.planComment("plan revision 1", rev1, epic, 1, 1, entry, out)
	l.labels("plan revision 1", epic, "stage:planned", "type:epic")
	if got := l.digest(2); len(got) != 0 {
		t.Errorf("plan revision 1: items %q; want none", got)
	}
	assignWant(t, f, "plan revision 1", nil)
	return l, rev1, entry
}

// planReviewRunLeft is a loop on a fake holding only mertenvg's epic, 1,
// left at plan-review from before plan review ended: at planning
// (planReviewRunEpic), then plan revision 1 of the golden epic plan, with
// its data, posted with the planner's move to plan-review, as it was
// written then (legacyPlanMove), having seen the spec's approval. Its fake
// claude prints outs, one a run, and it has run no pass yet: the first
// creates the digest, and moves the epic on (PlanReviewEndedVisit) unless
// step 1 moves it first. It returns the loop, plan revision 1's comment,
// and the ID of the spec's approval.
func planReviewRunLeft(t *testing.T, outs ...map[string]any) (*planReviewRunLoop, github.Comment, int64) {
	t.Helper()
	f := newFake(t)
	f.SetPermission(planReviewRunOwner, "admin")
	epic, entry := planReviewRunEpic(f)
	s, err := f.Client(t).Snapshot(context.Background(), "o", "r", epic)
	if err != nil {
		t.Fatal(err)
	}
	legacyPlanMove(t, f, s, daemon.Move{To: state.PlanReview, Trigger: state.TriggerPlanValid, Key: state.Key{Field: "run", ID: "run0"},
		Fields: map[string]string{state.FieldSeen: strconv.FormatInt(entry, 10)}, PlanRev: 1, Text: planText(epic, 1),
		Markers: []github.Marker{planData(t, childPlan{"Epic", "epic-plan", 3, false})}})
	l := newPlanReviewRunLoop(t, f, outs...)
	cs := l.comments(epic)
	return l, cs[len(cs)-1], entry
}

// At spec-review, after a discussion hold from plan-review, a 👍 on the
// old plan comment approves nothing (#268's verify, on #272). The epic is
// left at plan-review from before plan review ended (planReviewRunLeft),
// and mallory's comment holds it from there in the first pass's step 1,
// before PlanReviewEndedVisit, which then leaves the held epic alone.
// mertenvg's 👍 on plan revision 1, given during the hold, waits. His 👍
// on mallory's comment ends the hold for clarifying, where the
// interviewer writes spec revision 2, at spec-review, in the same pass.
// There the 👍 on the plan approves nothing, on any pass, and only his 👍
// on spec revision 2 moves the epic on, to planning, where the planner
// posts plan revision 2, which moves it straight to planned. The pass
// after files the stories of plan revision 2, keyed by its comment, and
// revision 1 is never approved.
func TestPlanReviewRunOldPlanAtSpecReview(t *testing.T) {
	t.Parallel()
	l, rev1, _ := planReviewRunLeft(t, ivSpec(), planReviewRunOutput(t, nil))
	f := l.f
	m := f.AddComment(1, "mallory", "Should S3 wait for S2?")
	// The hold comes first, in step 1, then the digest is created, listing
	// it, and mertenvg is assigned.
	l.step("mallory's comment", 0, "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:plan-review",
		"POST /issues", "POST /graphql", "PATCH /issues/2", "POST /issues/1/assignees")
	l.labels("mallory's comment", 1, "stage:held", "type:epic")
	hold := l.newest("mallory's comment", 1)
	if !strings.Contains(hold.Body, " from=plan-review to=held at=plan-review ") {
		t.Errorf("mallory's comment: the newest comment =\n%s\nwant the hold from plan-review", hold.Body)
	}
	if got, want := l.digest(2), []string{"#1 Discussion hold p2 1"}; !slices.Equal(got, want) {
		t.Errorf("mallory's comment: items %q; want %q", got, want)
	}
	assignWant(t, f, "mallory's comment", map[int][]string{1: {planReviewRunOwner}})
	l.quiet("held")

	f.AddReaction(rev1.ID, planReviewRunOwner, "+1")
	l.step("a 👍 on the plan during the hold", 0)
	l.labels("a 👍 on the plan during the hold", 1, "stage:held", "type:epic")

	f.AddReaction(m, planReviewRunOwner, "+1")
	l.step("the discussion resolved", 1, "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:held",
		"PATCH /issues/2", "PATCH /issues/1", "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:clarifying")
	added := l.added(1)
	if len(added) != 2 || !strings.HasPrefix(added[0], "The discussion is resolved, by `mertenvg`, so this issue leaves its hold from `plan-review` for `clarifying`.") {
		t.Fatalf("the discussion resolved: added %q; want the move to clarifying, then spec revision 2", added)
	}
	l.labels("the discussion resolved", 1, "stage:spec-review", "type:epic")
	cs := l.comments(1)
	leave, spec := cs[len(cs)-2], cs[len(cs)-1]
	hash := state.BodyHash(f.State().Issues[0].Body)
	if want := fmt.Sprintf("<!-- issuedog:transition from=clarifying to=spec-review origin=plan-review rev=2 body=%s run=run1 seen=%d -->\n"+
		"<!-- issuedog:revision rev=2 body=%s -->", hash, leave.ID, hash); !strings.HasSuffix(spec.Body, want) {
		t.Errorf("the discussion resolved: the newest comment =\n%s\nwant spec revision 2, ending\n%s", spec.Body, want)
	}
	if hold.ID >= leave.ID {
		t.Errorf("the hold, %d, isn't before the move out of it, %d", hold.ID, leave.ID)
	}

	l.step("spec revision 2 listed", 1, "PATCH /issues/2")
	if got, want := l.digest(2), []string{"#1 Approval p2 1"}; !slices.Equal(got, want) {
		t.Errorf("spec revision 2 listed: items %q; want %q", got, want)
	}
	l.quiet("spec revision 2")
	l.labels("spec revision 2", 1, "stage:spec-review", "type:epic")

	// The spec's approval moves the epic to planning, where the planner
	// posts plan revision 2, a first plan, as the epic was never planned,
	// which moves it straight to planned: nothing waits on mertenvg, so
	// he's unassigned.
	up := f.AddReaction(spec.ID, planReviewRunOwner, "+1")
	l.step("the spec approved", 2, "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:spec-review",
		"PATCH /issues/2", "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:planning", "DELETE /issues/1/assignees")
	cs = l.comments(1)
	approval, rev2 := cs[len(cs)-2], cs[len(cs)-1]
	if want := fmt.Sprintf("Revision 2 of the spec is approved, by %s's 👍.\n\n"+
		"<!-- issuedog:transition from=spec-review to=planning rev=2 body=%s cmd=r%d seen=%d -->", planReviewRunOwner, hash, up, spec.ID); approval.Body != want {
		t.Errorf("the spec approved: the approval =\n%s\nwant\n%s", approval.Body, want)
	}
	l.planComment("plan revision 2", rev2, 1, 2, 2, approval.ID, planReviewRunOutput(t, nil))
	l.labels("plan revision 2", 1, "stage:planned", "type:epic")
	if got := l.digest(2); len(got) != 0 {
		t.Errorf("plan revision 2: items %q; want none", got)
	}
	assignWant(t, f, "plan revision 2", nil)

	// The 👍 on plan revision 1 approves it no more than the spec: the
	// plan that's worked is revision 2, from its own comment, whose move
	// keys the stories the pass after files, #3 to #5, before it writes
	// the plan's assumptions under the spec's Decisions.
	got, c, ok := state.ApprovedPlan(l.g.snapshot(1), slug, clean)
	if !ok || got.Rev != 2 || c.ID != rev2.ID {
		t.Errorf("ApprovedPlan = %+v in comment %d (found %t); want plan revision 2, in comment %d", got, c.ID, ok, rev2.ID)
	}
	l.step("the stories", 2, slices.Concat(childWrites(1, 3, 4, 5), blockWrites(4, 5), []string{recordWrite(1), "PATCH /issues/1"})...)
	stories := []wantChild{
		{"S1", "S1. Quotes expire after 24 hours", "", []string{"effort:high", "priority:p1", "stage:planning", "type:story"}, state.Planning},
		{"S2", "S2. Customers see when a quote expires", "", []string{"priority:p2", "stage:planning", "type:story"}, state.Planning},
		{"S3", "S3. Expired quotes in the monthly report", "", []string{"effort:medium", "priority:p2", "stage:planning", "type:story"}, state.Planning},
	}
	runChildren(t, f, "the stories", 1, 2, rev2.ID, 3, stories)
	for _, c := range l.comments(1) {
		if strings.Contains(c.Body, " to=planned rev=1 ") {
			t.Errorf("plan revision 1 was approved:\n%s", c.Body)
		}
	}
}

// An /approve rejected while several reasons hold names the first, in
// state.PlanApproval's order (#268's verify, on #272): a hidden revision,
// then a changed one, then a dirty body. mallory's edit of the body holds
// the epic for discussion from plan-review, and, in one case, her edit of
// the App's hold comment, after plan revision 1, hides that revision. The
// App's comment of plan revision 1 changes, so it no longer matches its
// hash, as no one else's edit can make it (a trusted user's edit of an
// App comment makes it dirty). The epic is left at plan-review from
// before plan review ended (planReviewRunLeft), and the hold comes in
// the first pass's step 1, before PlanReviewEndedVisit, which leaves a
// held epic alone. Then mertenvg's /resume takes the epic back to
// plan-review, and his /approve, after it, is rejected there, in step 1,
// naming the first reason, then the dirty body, with what clears it, a
// move to `stage:clarifying`, in place of how to get a new plan, as that
// gets one too (#525). In the same pass, PlanReviewEndedVisit moves the
// epic on from plan-review, to planning, as it has no clean plan revision
// to work, where the planner asks its round 1: the digest lists the round,
// and no plan approval. A restart writes nothing.
func TestPlanReviewRunApproveReasons(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		hide bool
	}{
		{"hidden, changed and a dirty body", true},
		{"changed and a dirty body", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l, rev1, entry := planReviewRunLeft(t, plGolden(t, "questions"))
			f := l.f
			hash := state.BodyHash(rev1.Body[:strings.LastIndex(rev1.Body, "\n")])
			f.EditBody(1, "mallory", planReviewRunBody+" Or never.")
			l.step("mallory's edit of the body", 0, "PATCH /issues/1", "POST /issues/1/comments", "POST /issues/1/labels",
				"DELETE /issues/1/labels/stage:plan-review", "POST /issues", "POST /graphql", "PATCH /issues/2", "POST /issues/1/assignees")
			l.labels("mallory's edit of the body", 1, "stage:held", "type:epic")
			hold := l.newest("mallory's edit of the body", 1)
			if !strings.HasPrefix(hold.Body, "On hold for discussion, from `plan-review`: `mallory` edited the issue description") {
				t.Fatalf("mallory's edit of the body: the newest comment =\n%s\nwant the hold", hold.Body)
			}
			if tt.hide {
				f.EditComment(hold.ID, "mallory", hold.Body+" Or never.")
				l.step("mallory's edit of the hold", 0, "POST /issues/1/comments", fmt.Sprintf("PATCH /issues/comments/%d", hold.ID),
					"POST /issues/2/comments", "PATCH /issues/2")
			}
			f.EditComment(rev1.ID, app, strings.Replace(rev1.Body, "T1. Do it.", "T1. Do it, as agreed.", 1))
			l.step("the App's edit of the plan", 0)

			resume := f.AddComment(1, planReviewRunOwner, "/resume")
			approve := f.AddComment(1, planReviewRunOwner, "/approve")
			l.step("the /resume and the /approve", 1, "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:held",
				discRunReact(resume), discRunReact(approve), "POST /issues/1/comments",
				"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:plan-review", "PATCH /issues/2",
				"POST /issues/1/comments")
			reason := fmt.Sprintf("the comment of plan revision 1 was edited after I posted it, so it no longer matches that revision's hash, `%s`", hash)
			if tt.hide {
				reason = "a comment of mine after plan revision 1 was edited without approval or deleted, so it may hide a newer plan revision"
			}
			reason += ", and the issue description has an edit by `mallory` that wasn't approved. " + planDirtyEpic
			a := strconv.FormatInt(approve, 10)
			cs := l.comments(1)
			resumed := cs[len(cs)-4]
			want := []string{
				fmt.Sprintf("Resumed by `/resume`, back to `plan-review`.\n\n<!-- issuedog:transition from=held to=plan-review cmd=%d seen=%d -->", resume, entry),
				final("/approve", "I didn't apply this command", reason, a),
				"Plan review is no longer a stage: there's no clean plan revision, so the planner writes a new plan.\n\n" +
					fmt.Sprintf("<!-- issuedog:transition from=plan-review to=planning event=o%d -->", resumed.ID),
			}
			// The planner runs at planning in the same pass, and asks its
			// round 1 (the golden questions), last.
			added := l.added(1)
			if len(added) != 4 || !slices.Equal(added[:3], want) || !strings.HasPrefix(added[3], "### Questions for #1 (round 1)\n\n") {
				t.Errorf("the /resume and the /approve: added %q; want %q, then the planner's round 1", added, want)
			}
			l.labels("the /resume and the /approve", 1, "stage:planning", "type:epic")
			l.reactions("the /resume and the /approve", 1, approve, app+" -1")
			// The pass after lists the round, which waits on mertenvg, and no
			// plan approval: nothing waits at plan-review.
			l.step("the round listed", 1, "PATCH /issues/2")
			if got, want := l.digest(2), []string{"#1 Question round p2 1"}; !slices.Equal(got, want) {
				t.Errorf("the round listed: items %q; want %q", got, want)
			}
			assignWant(t, f, "the round listed", map[int][]string{1: {planReviewRunOwner}})
			l.quiet("rejected")
			l.restart("the end")
		})
	}
}

// Another bot's 👍 on the latest plan revision of an epic left at
// plan-review from before plan review ended (planReviewRunPlan) is ignored
// because it's a bot, not only because it isn't trusted (#268's verify, on
// #272): step 1 alone, with no PlanReviewEndedVisit after it, so the epic
// waits at plan-review between the passes. With
// the daemon built as startDaemon builds it, daemon.New, and a Trust that
// trusts helper[bot] by name, its 👍, the earliest, approves nothing, and
// mertenvg's after it approves. The loop's trust, loaded from main, never
// trusts a bot, so this Trust is set on step 1 alone.
func TestPlanReviewRunBotThumb(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	epic, _ := planReviewRunEpic(f)
	plan := planReviewRunPlan(t, f, epic)
	base := newDaemon(t, f, newOrigin(t), nil)
	d := daemon.New(base.Step.Applier, base.Clone, base.Config, trusted{planReviewRunOwner: true, planReviewRunBot: true})
	pass := func(step string) []string {
		t.Helper()
		s, err := f.Client(t).Snapshot(context.Background(), "o", "r", epic)
		if err != nil {
			t.Fatal(err)
		}
		from := len(f.Writes())
		if _, err := d.Step.Run(context.Background(), s); err != nil {
			t.Fatalf("%s: step 1: %v", step, err)
		}
		return digestWrites(f, from)
	}
	f.AddReaction(plan, planReviewRunBot, "+1")
	if w := pass("helper[bot]'s 👍"); len(w) != 0 {
		t.Errorf("helper[bot]'s 👍: writes %q; want none", w)
	}
	if l := ivLabels(f, epic); !slices.Equal(l, []string{"stage:plan-review", "type:epic"}) {
		t.Errorf("helper[bot]'s 👍: labels %q; want plan-review", l)
	}
	up := f.AddReaction(plan, planReviewRunOwner, "+1")
	if w, want := pass("mertenvg's 👍"), []string{"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:plan-review"}; !slices.Equal(w, want) {
		t.Errorf("mertenvg's 👍: writes %q; want %q", w, want)
	}
	if got, want := newestComment(f, epic), fmt.Sprintf("Revision 1 of the plan is approved, by %s's 👍.\n\n"+
		"<!-- issuedog:transition from=plan-review to=planned rev=1 body=%s cmd=r%d seen=%d -->", planReviewRunOwner, planHash(epic, 1), up, plan); got != want {
		t.Errorf("mertenvg's 👍: the newest comment =\n%s\nwant\n%s", got, want)
	}
}
