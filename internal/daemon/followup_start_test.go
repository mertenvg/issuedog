package daemon_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// A follow-up enters the pipeline by its first move, intake → ready keyed
// run=<run> by the verifier run its origin names, which filing writes
// (SPEC §6.2, §10.2). One left at intake with no first move, as one filed
// before filing wrote it, gets it on its next visit (FollowUpStart). Each
// test here files one as the App did then: an App-authored task at
// stage:intake, with priority:p3, whose body asks for a 👍 and ends in its
// origin marker, naming verify #7's run run3 and its first candidate.

// followOrigin is the follow-up's origin marker, as the App writes it.
const followOrigin = "<!-- issuedog:origin verify=#7 run=run3 item=F1 -->"

// followBody is the follow-up's body as the App filed it before its first
// move was written, its origin last.
const followBody = "**Scenario:** A quote that expires mid-booking is booked at its old price.\n" +
	"**Likelihood:** rare\n**Impact:** one booking at a stale price\n\n" +
	"It waits for your approval: react 👍 to approve it, or close it to drop it.\n\ncc @owner\n\n" + followOrigin

// followFiled is newFake with issue 1 a follow-up the App filed, a task
// at stage:intake with priority:p3 and no first move. Then it runs more.
func followFiled(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return func(t testing.TB) *githubtest.Fake {
		f := newFake(t)
		f.AddIssue(app, "Refuse a quote that expires mid-booking", followBody)
		f.SetType(1, "task")
		f.AddLabel(1, app, "priority:p3")
		f.AddLabel(1, app, "stage:intake")
		more(t, f)
		return f
	}
}

// followDaemon is newDaemon with the /track and /ignore handlers, and the
// follow-up's first move as its only reaction trigger.
func followDaemon(t testing.TB, f *githubtest.Fake, o *origin) *daemon.Daemon {
	d := newDaemon(t, f, o, nil)
	for name, h := range daemon.FlagCommands() {
		d.Step.Commands[name] = h
	}
	d.Step.Reactions = daemon.FollowUpStart(d.Step)
	return d
}

// followPass is a fresh followDaemon's pass over f, as after a restart.
func followPass(t testing.TB, o *origin) func(*githubtest.Fake) error {
	return func(f *githubtest.Fake) error { return followDaemon(t, f, o).Iterate(context.Background()) }
}

// startMove is the App's comment carrying the first move of the follow-up
// of candidate item of #task's pass in run, keyed run=<run>.
func startMove(task int, item, run string) string {
	return fmt.Sprintf("Filed from #%d's verification, as %s of run %s's pass. It starts at `stage:ready`.\n\n"+
		"<!-- issuedog:transition from=intake to=ready run=%s -->", task, item, run, run)
}

// followState checks issue 1's labels and its comments, all of them.
func followState(t *testing.T, f *githubtest.Fake, labels, comments []string) {
	t.Helper()
	is := f.State().Issues[0]
	if got := closingComments(f, 1, 0); !slices.Equal(is.Labels, labels) || is.Closed || !slices.Equal(got, comments) {
		t.Errorf("labels %q, closed %t and comments\n%q\nwant %q, open and\n%q", is.Labels, is.Closed, got, labels, comments)
	}
}

// A follow-up at intake with no first move, filed under an older record,
// gets it on its visit: intake → ready, keyed run=run3 by the run its
// origin names, once, though a crash may come between any two writes.
// Trusted 👍s on it, which once approved it, aren't read. Once it's at
// ready, a pass where nothing changed visits it no more, and writes
// nothing.
func TestFollowUpStartOlder(t *testing.T) {
	t.Parallel()
	o := newOrigin(t)
	setup := followFiled(func(t testing.TB, f *githubtest.Fake) {
		f.AddIssueReaction(1, "owner", "+1")
	})
	githubtest.Replay(t, setup, followPass(t, o))

	f := setup(t)
	d := followDaemon(t, f, o)
	iterate(t, d)
	followState(t, f, []string{"priority:p3", "stage:ready"}, []string{startMove(7, "F1", "run3")})
	if got, want := writesOf(f), []string{"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:intake"}; !slices.Equal(got, want) {
		t.Errorf("writes %q, want %q", got, want)
	}
	if n := thumbReads(f, 0); n != 0 {
		t.Errorf("read the follow-up's reactions %d times, want none", n)
	}
	iterate(t, d)
	from, writes := len(f.Requests()), len(f.Writes())
	iterate(t, d)
	if got := f.Writes()[writes:]; len(got) != 0 {
		t.Errorf("the passes after wrote %+v, want nothing", got)
	}
	for _, r := range f.Requests()[from:] {
		if r.Method != http.MethodGet || !r.Conditional || r.Status != http.StatusNotModified {
			t.Errorf("a pass where nothing changed sent %+v; want only conditional GETs answered 304", r)
		}
		if strings.HasPrefix(r.Path, "/issues/1/") {
			t.Errorf("a pass where nothing changed sent %s %s; want no visit to the follow-up", r.Method, r.Path)
		}
	}
}

// A trusted 👍 on a follow-up at ready, as one moved by its first move,
// writes nothing, and isn't read.
func TestFollowUpStartThumbIgnored(t *testing.T) {
	t.Parallel()
	f := followFiled(func(testing.TB, *githubtest.Fake) {})(t)
	d := followDaemon(t, f, newOrigin(t))
	iterate(t, d)
	writes := len(f.Writes())
	f.AddIssueReaction(1, "owner", "+1")
	iterate(t, d)
	if got := f.Writes()[writes:]; len(got) != 0 {
		t.Errorf("a 👍 on the follow-up wrote %+v, want nothing", got)
	}
	if n := thumbReads(f, 0); n != 0 {
		t.Errorf("read the follow-up's reactions %d times, want none", n)
	}
	followState(t, f, []string{"priority:p3", "stage:ready"}, []string{startMove(7, "F1", "run3")})
}

// A follow-up an owner set back to intake by hand keeps the stage they
// set: the override stands for its first move, so it gets no second one.
func TestFollowUpStartOverride(t *testing.T) {
	t.Parallel()
	f := followFiled(func(testing.TB, *githubtest.Fake) {})(t)
	d := followDaemon(t, f, newOrigin(t))
	iterate(t, d)
	f.RemoveLabel(1, "owner", "stage:ready")
	f.AddLabel(1, "owner", "stage:intake")
	iterate(t, d)
	writes := len(f.Writes())
	iterate(t, d)
	if got := f.Writes()[writes:]; len(got) != 0 {
		t.Errorf("the pass after the override wrote %+v, want nothing", got)
	}
	is := f.State().Issues[0]
	if last := is.Comments[len(is.Comments)-1].Body; !slices.Equal(is.Labels, []string{"priority:p3", "stage:intake"}) ||
		!strings.Contains(last, "from=ready to=intake") || strings.Count(strings.Join(closingComments(f, 1, 0), "\n"), "run=run3") != 1 {
		t.Errorf("labels %q, comments %q; want intake, the override recorded, and one first move", is.Labels, closingComments(f, 1, 0))
	}
}

// A follow-up held before its first move gets none while it's held. Once
// /resume returns it to intake, it gets its first move in the same pass.
func TestFollowUpStartHeld(t *testing.T) {
	t.Parallel()
	f := followFiled(func(t testing.TB, f *githubtest.Fake) { f.AddComment(1, "owner", "/hold") })(t)
	d := followDaemon(t, f, newOrigin(t))
	iterate(t, d)
	if is := f.State().Issues[0]; !slices.Equal(is.Labels, []string{"priority:p3", "stage:held"}) {
		t.Fatalf("labels %q; want held", is.Labels)
	}
	f.AddComment(1, "owner", "/resume")
	iterate(t, d)
	is := f.State().Issues[0]
	if last := is.Comments[len(is.Comments)-1].Body; !slices.Equal(is.Labels, []string{"priority:p3", "stage:ready"}) || last != startMove(7, "F1", "run3") {
		t.Errorf("labels %q, newest comment %q; want ready, by its first move", is.Labels, last)
	}
}

// /track on a follow-up at intake is rejected, with the App's 👎 and one
// reply saying how to drop it, and no 👍 in it. Its first move then takes
// it to ready.
func TestFollowUpTrack(t *testing.T) {
	t.Parallel()
	o := newOrigin(t)
	setup := followFiled(func(t testing.TB, f *githubtest.Fake) {
		if id := f.AddComment(1, "owner", "/track"); id != 1001 {
			t.Fatalf("/track's comment ID = %d, want 1001", id)
		}
	})
	githubtest.Replay(t, setup, followPass(t, o))

	f := run(t, setup, followPass(t, o))
	followState(t, f, []string{"priority:p3", "stage:ready"}, []string{"/track",
		"> /track\n\nI didn't apply this command: this is a follow-up, which `/track` doesn't admit: its first move puts it at `ready`. " +
			"Close it to drop it.\n\n<!-- issuedog:reply reason=rejected cmd=1001 -->", startMove(7, "F1", "run3")})
	if r := f.State().Issues[0].Comments[0].Reactions; !slices.Equal(r, []string{app + " -1"}) {
		t.Errorf("/track's reactions = %q, want the App's 👎", r)
	}
}

// An edit by someone else that hides the follow-up's origin, here the
// owner's, which is trusted, so there's no hold, gets the marker reposted
// in an App comment, worded for a follow-up, once (SPEC §6.4). The issue
// stays a follow-up, so it gets its first move, keyed by the run the
// reposted marker names, in the same pass.
func TestFollowUpOriginReposted(t *testing.T) {
	t.Parallel()
	o := newOrigin(t)
	setup := followFiled(func(t testing.TB, f *githubtest.Fake) {
		f.EditBody(1, "owner", "A quote that expires mid-booking is booked at its old price.")
	})
	githubtest.Replay(t, setup, followPass(t, o))

	f := setup(t)
	d := followDaemon(t, f, o)
	iterate(t, d)
	repost := "This issue's description was edited, so I've copied its `origin` marker here to keep tracking it as a follow-up.\n\n" +
		"<!-- issuedog:origin verify=#7 run=run3 item=F1 -->"
	followState(t, f, []string{"priority:p3", "stage:ready"}, []string{repost, startMove(7, "F1", "run3")})
	writes := len(f.Writes())
	iterate(t, d)
	if got := f.Writes()[writes:]; len(got) != 0 {
		t.Errorf("the pass after wrote %+v, want nothing", got)
	}
}

// A person's issue with a follow-up's origin marker is no follow-up: its
// marker isn't the App's. It's a task the owner filed, which the "issue is
// trusted" row moves to clarifying.
func TestFollowUpPersonsIssue(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.AddIssue("owner", "Refuse a quote that expires mid-booking", followBody)
	f.SetType(1, "task")
	f.AddLabel(1, "owner", "stage:intake")
	iterate(t, followDaemon(t, f, newOrigin(t)))
	is := f.State().Issues[0]
	if len(is.Comments) != 1 || !strings.Contains(is.Comments[0].Body, "<!-- issuedog:transition from=intake to=clarifying event=") ||
		!slices.Equal(is.Labels, []string{"stage:clarifying"}) {
		t.Errorf("labels %q, comments %q; want the trusted row's move to clarifying", is.Labels, closingComments(f, 1, 0))
	}
}

// With step 1 as NewStep builds it, every trigger wired, a follow-up at
// intake with no first move gets it, and a 👍 on it is never read.
func TestFollowUpNewStep(t *testing.T) {
	t.Parallel()
	f := followFiled(func(t testing.TB, f *githubtest.Fake) { f.AddIssueReaction(1, "owner", "+1") })(t)
	iterate(t, newStepDaemon(t, f))
	followState(t, f, []string{"priority:p3", "stage:ready"}, []string{startMove(7, "F1", "run3")})
	if n := thumbReads(f, 0); n != 0 {
		t.Errorf("read the follow-up's reactions %d times, want none", n)
	}
}

// A plan's task the App filed, at intake before its first move, as after a
// crash between filing it and its move (SPEC §5.2), is no follow-up, though
// it's in the same class and visited on every pass: it gets no follow-up's
// first move. Nothing is written.
func TestFollowUpPlanTaskAtIntake(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.AddIssue(app, "Refuse an expired quote", "Refuse it.\n\n<!-- issuedog:origin plan=#9 rev=1 item=T1 -->")
	f.SetType(1, "task")
	f.AddLabel(1, app, "stage:intake")
	d := followDaemon(t, f, newOrigin(t))
	iterate(t, d)
	iterate(t, d)
	if w := f.Writes(); len(w) != 0 {
		t.Errorf("writes %+v, want none", w)
	}
}

// A follow-up someone retyped as a bug isn't a task the daemon filed any
// more, so it gets no first move: the type check (SPEC §5.3) is what
// speaks to a type change. Nothing is written, and it stays at intake.
func TestFollowUpRetyped(t *testing.T) {
	t.Parallel()
	f := followFiled(func(t testing.TB, f *githubtest.Fake) { f.SetType(1, "bug") })(t)
	d := followDaemon(t, f, newOrigin(t))
	iterate(t, d)
	iterate(t, d)
	if w := f.Writes(); len(w) != 0 {
		t.Errorf("writes %+v, want none", w)
	}
	followState(t, f, []string{"priority:p3", "stage:intake"}, nil)
}
