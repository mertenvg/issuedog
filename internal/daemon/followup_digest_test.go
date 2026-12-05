package daemon_test

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// A follow-up in the digest and in assignment against the fakes (SPEC
// §9.4, §9.6, §10.2), through the digest's whole pass: it's no item, so
// it's never listed or assigned, whether it waits at intake for its first
// move or that move took it to ready. Its first move, which main wires,
// isn't wired till a test wires it (FollowUpStart), so it waits at intake,
// as one filed before filing wrote that move would if its visit failed.
// Each follow-up is filed as the App files it (followFiled,
// storyFollowUp): its body ends in its cc line for owner, then its origin
// marker, naming verify #7.

// followUpDigestDaemon is followDaemon with the digest and assignment on,
// and no reaction trigger, so no first move.
func followUpDigestDaemon(t testing.TB, f *githubtest.Fake, o *origin) *daemon.Daemon {
	d := followDaemon(t, f, o)
	d.Step.Reactions = nil
	d.Digest, d.Assign = true, true
	return d
}

// followUpDigestNone fails t if the body of the digest, issue n, lists
// follow-up #1 or names a follow-up, or anyone is assigned to #1.
func followUpDigestNone(t *testing.T, f *githubtest.Fake, n int, when string) {
	t.Helper()
	body := f.State().Issues[n-1].Body
	if items := digestRunItems(body); slices.ContainsFunc(items, func(s string) bool { return strings.HasPrefix(s, "#1 ") }) {
		t.Errorf("%s, the digest lists %q; want nothing for the follow-up", when, items)
	}
	if strings.Contains(body, "Follow-up") || strings.Contains(body, "follow-up") {
		t.Errorf("%s, the digest =\n%s\nwant no follow-up named", when, body)
	}
	if got := assignees(f, 1); len(got) != 0 {
		t.Errorf("%s, the follow-up's assignees = %q; want none", when, got)
	}
}

// followUpDigestQuiet runs a pass of d, in which nothing changed, and
// fails t unless it wrote nothing and sent want, every request counted,
// whatever its answer, each a conditional GET answered 304: the poll, the
// visit's read of the follow-up's timeline, as any visited issue's, but
// none for a 👍, the digest or an issue's assignees.
func followUpDigestQuiet(t *testing.T, f *githubtest.Fake, d *daemon.Daemon, want ...string) {
	t.Helper()
	from, writes := len(f.Requests()), len(f.Writes())
	iterate(t, d)
	if w := f.Writes()[writes:]; len(w) != 0 {
		t.Errorf("a pass where nothing changed wrote %+v; want nothing", w)
	}
	var sent []string
	for _, r := range f.Requests()[from:] {
		if r.Method != http.MethodGet || !r.Conditional || r.Status != http.StatusNotModified {
			t.Errorf("a pass where nothing changed sent %+v; want only conditional GETs answered 304", r)
		}
		sent = append(sent, r.Method+" "+r.Path)
	}
	if !slices.Equal(sent, want) {
		t.Errorf("a pass where nothing changed sent %q; want %q", sent, want)
	}
}

// A follow-up at intake before its first move, with no parent or in a
// story, is no digest item and gets no assignment: the digest omits it,
// and notify isn't assigned to it. A pass where nothing changed sends only
// 304s, and a restart writes nothing. Then its first move takes it to
// ready, and that pass writes the move alone: nothing to the digest or to
// any assignees. At ready it's no item either.
func TestFollowUpDigestNone(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(testing.TB) *githubtest.Fake{
		"no parent": followFiled(func(testing.TB, *githubtest.Fake) {}),
		"in story":  storyFollowUp(func(testing.TB, *githubtest.Fake) {}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, o := setup(t), digestNotifyOrigin(t)
			d := followUpDigestDaemon(t, f, o)
			iterate(t, d)
			digestN := doneDigest(t, f)
			followUpDigestNone(t, f, digestN, "at intake")
			if n := digestRunNews(f, digestN); n != 0 {
				t.Errorf("the digest has %d digest-new comments; want none", n)
			}
			assignStep(t, f, d, "the pass that reads the issues written to again")
			followUpDigestQuiet(t, f, d, "GET /issues", "GET /issues/comments", "GET /issues/1/timeline")
			if w := digestPass(t, f, followUpDigestDaemon(t, f, o)); len(w) != 0 {
				t.Errorf("a restart wrote %q; want nothing", w)
			}

			d.Step.Reactions = daemon.FollowUpStart(d.Step)
			from := len(f.Writes())
			iterate(t, d)
			want := []string{"POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:intake"}
			if got := writesOf(f)[from:]; !slices.Equal(got, want) {
				t.Errorf("the first move's pass wrote %q; want %q", got, want)
			}
			followState(t, f, []string{"priority:p3", "stage:ready"}, []string{startMove(7, "F1", "run3")})
			followUpDigestNone(t, f, digestN, "at ready")
			assignStep(t, f, d, "the pass after the first move")
			followUpDigestNone(t, f, digestN, "at ready, a pass later")
		})
	}
}

// A trusted close of a follow-up at intake, whatever its reason, sets its
// closed stage and writes nothing else: no assignee write, as it had no
// item, and none to the digest. Someone assigned by hand stays, as on any
// closed issue (SPEC §9.6).
func TestFollowUpDigestClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason, stage string
	}{
		{"not_planned", "stage:discarded"},
		{"completed", "stage:completed"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			f := followFiled(func(testing.TB, *githubtest.Fake) {})(t)
			d := followUpDigestDaemon(t, f, digestNotifyOrigin(t))
			iterate(t, d)
			digestN := doneDigest(t, f)
			iterate(t, d)
			// owner, assigned by hand just before the close, which no
			// pass judges while the follow-up is open.
			f.SetAssignees(1, "owner")
			f.CloseAs(1, "owner", tc.reason)
			from := len(f.Writes())
			iterate(t, d)
			want := []string{"POST /issues/1/labels", "DELETE /issues/1/labels/stage:intake"}
			if got := writesOf(f)[from:]; !slices.Equal(got, want) {
				t.Errorf("the pass that judges the close wrote %q; want %q", got, want)
			}
			is := f.State().Issues[0]
			if !is.Closed || !slices.Equal(is.Labels, []string{"priority:p3", tc.stage}) || !slices.Equal(is.Assignees, []string{"owner"}) {
				t.Errorf("the follow-up is closed %t, with labels %q and assignees %q; want closed, at %s, with owner kept", is.Closed, is.Labels, is.Assignees, tc.stage)
			}
			if body := f.State().Issues[digestN-1].Body; strings.Contains(body, "ollow-up") {
				t.Errorf("after the close, the digest =\n%s\nwant no follow-up named", body)
			}
			assignStep(t, f, d, "the pass after the close")
		})
	}
}

// An untrusted close is reverted, as for any issue (SPEC §6.4): the
// follow-up is reopened, with the App's comment, still unlisted and
// unassigned, with no assignee write and no digest write.
func TestFollowUpDigestUntrustedClose(t *testing.T) {
	t.Parallel()
	f := followFiled(func(testing.TB, *githubtest.Fake) {})(t)
	d := followUpDigestDaemon(t, f, digestNotifyOrigin(t))
	iterate(t, d)
	digestN := doneDigest(t, f)
	iterate(t, d)
	before := f.State().Issues[digestN-1].Body
	event := f.CloseBy(1, "eve")
	from := len(f.Writes())
	iterate(t, d)
	iterate(t, d)
	if got := assignWrites(f, from); len(got) != 0 {
		t.Errorf("after eve's close, the assignee writes %q; want none", got)
	}
	followState(t, f, []string{"priority:p3", "stage:intake"}, []string{closingReverted("`eve`", event)})
	followUpDigestNone(t, f, digestN, "after eve's close")
	if got := f.State().Issues[digestN-1].Body; got != before {
		t.Errorf("after eve's close, the digest =\n%s\nwant it as before\n%s", got, before)
	}
}

// followUpDigestReplayFake returns a setup for Replay: o/r with the pinned
// digest, #1, listing nothing, then follow-up #2, as the App files it,
// then more.
func followUpDigestReplayFake(more func(f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return func(t testing.TB) *githubtest.Fake {
		t.Helper()
		f := digestPinned(t)
		n := f.AddIssue(app, "Refuse a quote that expires mid-booking", followBody)
		f.SetType(n, "task")
		f.AddLabel(n, app, "priority:p3")
		f.AddLabel(n, app, "stage:intake")
		more(f)
		return f
	}
}

// Replay passes whatever write a crash comes at: a follow-up given its
// first move, and one closed, each with no write to the digest or to any
// assignees.
func TestFollowUpDigestReplay(t *testing.T) {
	t.Parallel()
	o := digestNotifyOrigin(t)
	for _, tc := range []struct {
		name  string
		setup func(testing.TB) *githubtest.Fake
		want  []string
		start bool
	}{
		{"started", followUpDigestReplayFake(func(*githubtest.Fake) {}),
			[]string{"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:intake"}, true},
		{"closed", followUpDigestReplayFake(func(f *githubtest.Fake) { f.CloseAs(2, "owner", "not_planned") }),
			[]string{"POST /issues/2/labels", "DELETE /issues/2/labels/stage:intake"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pass := func(f *githubtest.Fake) error {
				d := followUpDigestDaemon(t, f, o)
				if tc.start {
					d.Step.Reactions = daemon.FollowUpStart(d.Step)
				}
				return d.Iterate(t.Context())
			}
			clean := tc.setup(t)
			if err := pass(clean); err != nil {
				t.Fatal(err)
			}
			if got := writesOf(clean); !slices.Equal(got, tc.want) {
				t.Errorf("the clean pass wrote %q; want %q", got, tc.want)
			}
			if got := assignees(clean, 2); len(got) != 0 {
				t.Errorf("after the clean pass, the follow-up's assignees = %q; want none", got)
			}
			githubtest.Replay(t, tc.setup, pass)
		})
	}
}

// A story with an open follow-up below it isn't finished (SPEC §7.3,
// §9.4), whether the follow-up waits at intake or its first move took it
// to ready: as for any open child, the story isn't listed or assigned
// while every child its record names is closed, and the follow-up isn't
// listed or assigned either. Once the owner closes the follow-up as not
// planned, which drops it, it holds nothing: the pass that judges that
// close lists the story and assigns notify to it.
func TestFollowUpDigestHoldsStory(t *testing.T) {
	t.Parallel()
	for _, started := range []bool{false, true} {
		t.Run("started "+strconv.FormatBool(started), func(t *testing.T) {
			t.Parallel()
			f, o := newFake(t), digestNotifyOrigin(t)
			doneParent(t, f, "story", storyTasks)
			d := doneStoryDaemon(t, f, o)
			d.Step.Reactions = nil
			if started {
				d.Step.Reactions = daemon.FollowUpStart(d.Step)
			}
			doneStep(t, f, d, "the pass that creates the children")
			digestN := doneDigest(t, f)
			fu := f.AddIssue(app, "Refuse a quote that expires mid-booking",
				"Refuse it.\n\ncc @owner\n\n<!-- issuedog:origin verify=#2 run=run3 item=F1 -->")
			f.SetType(fu, "task")
			f.SetParent(fu, 1)
			f.AddLabel(fu, app, "priority:p3")
			f.AddLabel(fu, app, "stage:intake")
			for _, c := range []int{2, 3, 4} {
				f.CloseBy(c, "owner")
			}
			doneStep(t, f, d, "every child closed")
			doneStep(t, f, d, "the pass after")
			if got := doneListed(f, digestN); len(got) != 0 {
				t.Errorf("with the follow-up open, the digest lists %q; want no finished story", got)
			}
			if got := digestRunItems(f.State().Issues[digestN-1].Body); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, fmt.Sprintf("#%d ", fu)) }) {
				t.Errorf("with the follow-up open, the digest lists %q; want nothing for the follow-up", got)
			}
			if got := assignees(f, fu); len(got) != 0 {
				t.Errorf("the follow-up's assignees = %q; want none", got)
			}
			if want, got := "stage:intake", pickStage(f, fu); started && got != "stage:ready" || !started && got != want {
				t.Errorf("the follow-up is at %s; want ready if started, and else intake", got)
			}
			f.CloseAs(fu, "owner", "not_planned")
			doneStep(t, f, d, "the follow-up closed as not planned", assignAdd(1, "owner"))
			if got, want := doneListed(f, digestN), []string{"#1 Finished story p2 1"}; !slices.Equal(got, want) {
				t.Errorf("after the follow-up's close, the digest lists %q; want %q", got, want)
			}
		})
	}
}
