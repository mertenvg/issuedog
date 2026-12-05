package daemon_test

import (
	"cmp"
	"context"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/trust"
)

// A client's Observer does nothing until daemon.New wires one recorder
// into it and step 1, so the step's recorder holds what the client
// reports.
func TestNewWiresEvidence(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	c := f.Client(t)
	if _, ok := c.Observer.(evidence.Nop); !ok {
		t.Fatalf("a new client's Observer is %T; want evidence.Nop", c.Observer)
	}
	if st := (daemon.Step{}); st.Evidence != nil {
		t.Fatalf("a Step's Evidence is %v; want none", st.Evidence)
	}
	a := &daemon.Applier{Client: c, Owner: "o", Repo: "r", AppSlug: "issuedog"}
	clone := repo.New(filepath.Join(t.TempDir(), "none"), filepath.Join(t.TempDir(), "r.git"))
	d := daemon.New(a, clone, config.Defaults(), nil)
	if d.Step.Evidence == nil || c.Observer != evidence.Observer(d.Step.Evidence) {
		t.Fatalf("client's Observer %v, step's Evidence %v; want one recorder", c.Observer, d.Step.Evidence)
	}
	c.Observer.Observe("squash-tree", true, "same tree")
	if got := d.Step.Evidence.Records(); len(got) != 1 || got[0].Key != "squash-tree" || got[0].Result != evidence.Confirmed {
		t.Errorf("step's records = %+v; want the client's squash-tree confirmed", got)
	}
}

// The digest's evidence comments (SPEC §9.4, "Evidence comments", #998).

// evidenceDay is the time evidenceDaemon's recorder gives a record.
var evidenceDay = time.Date(2026, 12, 4, 23, 30, 0, 0, time.UTC)

// evidenceOrigin is digestNotifyOrigin with a SPEC.md on main that has a
// section 16, which shows squash-tree as checked live, so it files no spec
// task for it.
func evidenceOrigin(t testing.TB) *origin {
	t.Helper()
	o := digestNotifyOrigin(t)
	o.commit("SPEC.md", "# Spec\n\n## 15. Before\n\n## 16. Open items to confirm\n\nObservation `squash-tree`: checked live (2026-12-01, confirmed): same tree.\n")
	return o
}

// evidenceDaemon is digestDaemon with a recorder of its own, whose
// records are made at evidenceDay.
func evidenceDaemon(t testing.TB, f *githubtest.Fake, o *origin) (*daemon.Daemon, *evidence.Recorder) {
	t.Helper()
	d := digestDaemon(t, f, o, nil)
	rec := &evidence.Recorder{Now: func() time.Time { return evidenceDay }}
	d.Step.Evidence = rec
	return d, rec
}

// evidenceIssueBody is the evidence issue's body.
const evidenceIssueBody = "issuedog posts here, one comment per pass, what it first observes of the open items in SPEC.md's section 16. " +
	"It keeps this issue closed, and each comment's cc line notifies you.\n\n<!-- issuedog:evidence-issue -->"

// evidenceIssueOf returns the number of f's evidence issues, the App's
// titled "issuedog evidence" with the identity marker, failing the test
// unless there's one at most: 0 for none.
func evidenceIssueOf(t *testing.T, f *githubtest.Fake) int {
	t.Helper()
	var nums []int
	for _, is := range f.State().Issues {
		if is.Author == app && is.Title == "issuedog evidence" && strings.HasSuffix(is.Body, "<!-- issuedog:evidence-issue -->") {
			nums = append(nums, is.Number)
		}
	}
	if len(nums) > 1 {
		t.Fatalf("evidence issues %v; want one at most", nums)
	}
	return slices.Max(append(nums, 0))
}

// evidenceFiled adds to f the App's evidence issue, closed, as an earlier
// run left it, and returns its number.
func evidenceFiled(f *githubtest.Fake) int {
	n := f.AddIssue(app, "issuedog evidence", evidenceIssueBody)
	f.Close(n)
	return n
}

// evidenceComments returns the App's comments on the evidence issue with
// an evidence marker, by ID, oldest first. It fails the test if one is on
// the digest, issue 1, but for those added there before the daemon ran,
// the first skip.
func evidenceComments(t *testing.T, f *githubtest.Fake, skip ...int) (ids []int64, bodies []string) {
	t.Helper()
	cs, err := f.Client(t).CommentsSince(context.Background(), "o", "r", 0, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(cs, func(a, b *gogithub.IssueComment) int { return cmp.Compare(a.GetID(), b.GetID()) })
	ev, onDigest := evidenceIssueOf(t, f), 0
	for _, c := range cs {
		markers := github.TrustedMarkers(github.Author{Login: c.GetUser().GetLogin(), Type: c.GetUser().GetType()}, c.GetBody(), slug)
		if !slices.ContainsFunc(markers, func(m github.Marker) bool { return m.Kind == "evidence" }) {
			continue
		}
		switch n, _ := strconv.Atoi(path.Base(c.GetIssueURL())); n {
		case 1:
			onDigest++
		case ev:
			ids, bodies = append(ids, c.GetID()), append(bodies, c.GetBody())
		}
	}
	if want := append(skip, 0)[0]; onDigest != want {
		t.Fatalf("evidence comments on the digest = %d; want %d", onDigest, want)
	}
	return ids, bodies
}

// evidenceKeys is the keys of records, in order.
func evidenceKeys(records []evidence.Record) []evidence.Key {
	var keys []evidence.Key
	for _, r := range records {
		keys = append(keys, r.Key)
	}
	return keys
}

// Two observations in a pass, with no evidence issue yet, create it with
// its identity marker, close it as completed, and post on it one comment
// with a line for each, the cc line and a marker naming the keys by
// result, and none on the digest. The next pass makes no request about the
// evidence issue and writes nothing, and a restart's first poll loads the records, so a repeated
// observation is recorded and posted no more.
func TestEvidencePostOneComment(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceOrigin(t)
	d, rec := evidenceDaemon(t, f, o)
	rec.Observe("squash-tree", true, "the squash's tree matched the head's")
	rec.Observe("closer-forbidden", false, "a 403 named no closer")
	if got, want := digestPass(t, f, d), []string{"POST /issues", "PATCH /issues/2", "POST /issues/2/comments"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %q; want %q", got, want)
	}
	if is := f.State().Issues[1]; is.Author != app || is.Title != "issuedog evidence" || is.Body != evidenceIssueBody || !is.Closed || len(is.Labels) != 0 {
		t.Errorf("evidence issue = %+v; want the App's, closed, with its identity marker", is)
	}
	if w := f.Writes()[1].Body; !strings.Contains(w, `"state_reason":"completed"`) {
		t.Errorf("close = %s; want it as completed", w)
	}
	_, bodies := evidenceComments(t, f)
	if len(bodies) != 1 {
		t.Fatalf("evidence comments = %q; want one", bodies)
	}
	want := "First observed of the open items in SPEC.md's section 16:\n\n" +
		"- **Story branches**, `squash-tree`: Confirmed. the squash's tree matched the head's (2026-12-04)\n" +
		"- **Closes and merges**, `closer-forbidden`: Refuted. a 403 named no closer (2026-12-04)\n\n" +
		"cc @owner\n\n" +
		"<!-- issuedog:evidence confirmed=squash-tree refuted=closer-forbidden -->"
	if bodies[0] != want {
		t.Errorf("comment =\n%s\nwant\n%s", bodies[0], want)
	}
	if got := rec.Pending(); len(got) != 0 {
		t.Errorf("Pending() = %+v; want none", got)
	}
	from := len(f.Requests())
	if got := digestPass(t, f, d); len(got) != 0 {
		t.Errorf("the next pass wrote %q; want nothing", got)
	}
	for _, r := range f.Requests()[from:] {
		if strings.HasPrefix(r.Path, "/issues/2") {
			t.Errorf("the next pass requested %+v; want nothing about the evidence issue", r)
		}
	}

	d2, rec2 := evidenceDaemon(t, f, o)
	iterate(t, d2)
	if got := evidenceKeys(rec2.Records()); !reflect.DeepEqual(got, []evidence.Key{"squash-tree", "closer-forbidden"}) {
		t.Errorf("a restart's records = %q; want squash-tree and closer-forbidden", got)
	}
	if got := rec2.Records(); got[1].Result != evidence.Refuted || got[0].Summary != "the squash's tree matched the head's" || got[0].At.IsZero() {
		t.Errorf("a restart's records = %+v; want closer-forbidden refuted, with the comment's time and its line's summary", got)
	}
	rec2.Observe("squash-tree", true, "again")
	if got := digestPass(t, f, d2); len(got) != 0 || len(rec2.Pending()) != 0 {
		t.Errorf("a repeated observation wrote %q, left %+v pending; want nothing", got, rec2.Pending())
	}
}

// An evidence comment someone edited counts for nothing: the poll after
// the edit drops its records, and the item's next observation is recorded
// and posted again. A comment of the App's on another issue counts for
// nothing either.
func TestEvidenceEditedIgnored(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceOrigin(t)
	other := f.AddIssue("owner", "Elsewhere", "body")
	f.AddComment(other, app, "<!-- issuedog:evidence confirmed=merge-sha-409 -->")
	d, rec := evidenceDaemon(t, f, o)
	rec.Observe("squash-tree", true, "same tree")
	digestPass(t, f, d)
	ids, _ := evidenceComments(t, f)
	if len(ids) != 1 {
		t.Fatalf("evidence comments %v; want one", ids)
	}
	if got := evidenceKeys(rec.Records()); !reflect.DeepEqual(got, []evidence.Key{"squash-tree"}) {
		t.Fatalf("records = %q; want squash-tree alone, not the other issue's", got)
	}
	f.EditComment(ids[0], "mallory", "<!-- issuedog:evidence confirmed=squash-tree,lease-push-ff -->")
	iterate(t, d)
	if got := rec.Records(); len(got) != 0 {
		t.Fatalf("records after the edit = %+v; want none", got)
	}
	rec.Observe("squash-tree", true, "same tree again")
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"POST /issues/3/comments"}) {
		t.Fatalf("writes = %q; want the item posted again", got)
	}
	if _, bodies := evidenceComments(t, f); len(bodies) != 2 || !strings.HasSuffix(bodies[1], "<!-- issuedog:evidence confirmed=squash-tree -->") {
		t.Errorf("evidence comments = %q; want a second for squash-tree", bodies)
	}
}

// A post on the evidence issue, which is closed, that fails leaves the
// records pending, and the next pass posts them, with the issue left
// closed. A post that's written but answered with a failure leaves them
// pending too, and the next poll finds the comment, so nothing is posted
// twice.
func TestEvidencePostFails(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceOrigin(t)
	ev := evidenceFiled(f)
	d, rec := evidenceDaemon(t, f, o)
	iterate(t, d)
	rec.Observe("squash-tree", true, "same tree")
	f.FailWrite(len(f.Writes()) + 1)
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"POST /issues/2/comments"}) {
		t.Fatalf("writes = %q; want the failed post", got)
	}
	if _, bodies := evidenceComments(t, f); len(bodies) != 0 || len(rec.Pending()) != 1 {
		t.Fatalf("comments %q, pending %+v; want none posted and squash-tree pending", bodies, rec.Pending())
	}
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"POST /issues/2/comments"}) || len(rec.Pending()) != 0 {
		t.Fatalf("writes = %q, pending %+v; want the post again, and none pending", got, rec.Pending())
	}

	rec.Observe("lease-push-ff", true, "landed")
	f.FailWriteAfter(len(f.Writes()) + 1)
	digestPass(t, f, d)
	if len(rec.Pending()) != 1 {
		t.Fatalf("pending after a lost answer = %+v; want lease-push-ff", rec.Pending())
	}
	if got := digestPass(t, f, d); len(got) != 0 || len(rec.Pending()) != 0 {
		t.Errorf("the replay wrote %q, left %+v pending; want nothing", got, rec.Pending())
	}
	if _, bodies := evidenceComments(t, f); len(bodies) != 2 {
		t.Errorf("evidence comments = %q; want two", bodies)
	}
	if !f.State().Issues[ev-1].Closed {
		t.Errorf("the evidence issue is open; want it closed still")
	}
}

// On a repo whose main has no SPEC.md with a section 16, a record is
// logged and written, and nothing is posted.
func TestEvidenceNoSpec(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	for name, spec := range map[string]string{"no SPEC.md": "", "no section 16": "# Spec\n\n## 15. Last\n\n### 16. Not a section\n"} {
		t.Run(name, func(t *testing.T) {
			f, o := digestPinned(t), digestNotifyOrigin(t)
			if spec != "" {
				o.commit("SPEC.md", spec)
			}
			d, rec := evidenceDaemon(t, f, o)
			rec.Observe("squash-tree", true, "same tree")
			stop := logtest.Capture(t, logr.I)
			got := digestPass(t, f, d)
			logs := stop()
			if len(got) != 0 {
				t.Errorf("writes = %q; want none", got)
			}
			if !strings.Contains(logs, "o/r: evidence: squash-tree confirmed, not posted, as main's SPEC.md has no section 16: same tree") {
				t.Errorf("logs = %q; want squash-tree logged", logs)
			}
			if len(rec.Pending()) != 0 || len(rec.Records()) != 1 {
				t.Errorf("pending %+v, records %+v; want squash-tree written", rec.Pending(), rec.Records())
			}
			if got := digestPass(t, f, d); len(got) != 0 || len(rec.Records()) != 1 {
				t.Errorf("the next pass wrote %q, left records %+v; want nothing, and squash-tree kept", got, rec.Records())
			}
		})
	}
}

// A summary is escaped as agent text: a marker in it is no marker, and it
// mentions no one.
func TestEvidenceSummaryEscaped(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceOrigin(t)
	d, rec := evidenceDaemon(t, f, o)
	rec.Observe("squash-tree", true, "saw <!-- issuedog:evidence refuted=lease-push-ff --> from @mallory")
	digestPass(t, f, d)
	_, bodies := evidenceComments(t, f)
	if len(bodies) != 1 {
		t.Fatalf("evidence comments = %q; want one", bodies)
	}
	if ms := github.ParseMarkers(bodies[0]); len(ms) != 1 || !reflect.DeepEqual(ms[0].Fields, map[string]string{"confirmed": "squash-tree"}) {
		t.Errorf("markers = %+v; want the App's alone", ms)
	}
	if !strings.Contains(bodies[0], "&lt;!-- issuedog:evidence") || strings.Contains(bodies[0], " @mallory") {
		t.Errorf("comment = %q; want the summary's marker escaped and no mention of mallory", bodies[0])
	}
	d2, rec2 := evidenceDaemon(t, f, o)
	iterate(t, d2)
	if got := evidenceKeys(rec2.Records()); !reflect.DeepEqual(got, []evidence.Key{"squash-tree"}) {
		t.Errorf("a restart's records = %q; want squash-tree alone", got)
	}
}

// The recorder's status is logged after the start's load and after each
// comment written, and on no other pass.
func TestEvidenceStatusLogged(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	f, o := digestPinned(t), evidenceOrigin(t)
	f.AddComment(1, app, "<!-- issuedog:evidence confirmed=squash-tree -->")
	d, rec := evidenceDaemon(t, f, o)
	prefix := "o/r: evidence: "
	total := strconv.Itoa(len(evidence.Catalogue))
	pass := func(want string) {
		t.Helper()
		stop := logtest.Capture(t, logr.I)
		iterate(t, d)
		logs := stop()
		if n := strings.Count(logs, prefix); want == "" && n != 0 || want != "" && (n != 1 || !strings.Contains(logs, prefix+want)) {
			t.Errorf("logs = %q; want %d status line %q", logs, min(len(want), 1), want)
		}
	}
	pass("1 of " + total + " items observed; unobserved: sub-issue-removed-graphql, ")
	pass("")
	rec.Observe("lease-push-ff", true, "landed")
	pass("2 of " + total + " items observed; ")
	pass("")
	rec.Observe("squash-tree", true, "again")
	pass("")
}

// The trust each pass loads from main tells the client's Observer, so the
// permission endpoint's observations reach the recorder (Daemon.reload).
func TestReloadedTrustObserves(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), digestNotifyOrigin(t)
	d := digestDaemon(t, f, o, nil)
	rec := &evidence.Recorder{}
	d.Step.Client.Observer = rec
	iterate(t, d)
	if tr, ok := d.Step.Trust.(*trust.Set); !ok || tr.Observer != evidence.Observer(rec) {
		t.Errorf("the pass's trust is %T, observing %v; want a *trust.Set observing the client's recorder", d.Step.Trust, d.Step.Trust)
	}
}
