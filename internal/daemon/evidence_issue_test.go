package daemon_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// The evidence issue, which the evidence comments go on, closed, not the
// digest (SPEC §9.4, "Evidence comments", #1104).

// evidenceReplayPass is a Replay pass: a new daemon, as on a restart, that
// observes squash-tree, then iterates.
func evidenceReplayPass(t *testing.T, o *origin) func(*githubtest.Fake) error {
	return func(f *githubtest.Fake) error {
		d, rec := evidenceDaemon(t, f, o)
		rec.Observe("squash-tree", true, "same tree")
		return d.Iterate(context.Background())
	}
}

// The first record's writes, the evidence issue's create, its close as
// completed and the evidence comment on it, are each safe to replay after
// a crash: none is made twice, and there's one evidence issue, closed,
// with one comment, and none on the digest.
func TestEvidenceIssueCreateReplay(t *testing.T) {
	t.Parallel()
	o := evidenceOrigin(t)
	githubtest.Replay(t, digestPinned, evidenceReplayPass(t, o))
	f := digestPinned(t)
	if err := evidenceReplayPass(t, o)(f); err != nil {
		t.Fatal(err)
	}
	if got, want := digestWrites(f, 0), []string{"POST /issues", "PATCH /issues/2", "POST /issues/2/comments"}; !reflect.DeepEqual(got, want) {
		t.Errorf("writes = %q; want %q", got, want)
	}
	if _, bodies := evidenceComments(t, f); len(bodies) != 1 || !f.State().Issues[1].Closed {
		t.Errorf("evidence comments %q, evidence issue %+v; want one comment, on it closed", bodies, f.State().Issues[1])
	}
}

// A post on an evidence issue found closed is safe to replay, and leaves it
// closed.
func TestEvidenceIssuePostReplay(t *testing.T) {
	t.Parallel()
	o := evidenceOrigin(t)
	githubtest.Replay(t, func(t testing.TB) *githubtest.Fake {
		f := digestPinned(t)
		evidenceFiled(f)
		return f
	}, evidenceReplayPass(t, o))
}

// A create whose answer was lost, as on a crash just after it, leaves the
// evidence issue open with no comment: the next start finds it by its
// identity marker, creates no second one, closes it and posts on it. A
// restart after that posts nothing, and an unchanged pass makes no request
// about it.
func TestEvidenceIssueCrashAfterCreate(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceOrigin(t)
	d, rec := evidenceDaemon(t, f, o)
	iterate(t, d)
	rec.Observe("squash-tree", true, "same tree")
	f.FailWriteAfter(len(f.Writes()) + 1)
	if err := d.Iterate(context.Background()); err == nil || !strings.Contains(err.Error(), "create the evidence issue") {
		t.Fatalf("Iterate = %v; want the create's error", err)
	}
	if is := f.State().Issues; len(is) != 2 || is[1].Closed || len(is[1].Comments) != 0 {
		t.Fatalf("issues = %+v; want the evidence issue, open, with no comment", is)
	}
	d2, rec2 := evidenceDaemon(t, f, o)
	rec2.Observe("squash-tree", true, "same tree")
	if got, want := digestPass(t, f, d2), []string{"PATCH /issues/2", "POST /issues/2/comments"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %q; want %q", got, want)
	}
	if _, bodies := evidenceComments(t, f); len(bodies) != 1 || !f.State().Issues[1].Closed || evidenceIssueOf(t, f) != 2 {
		t.Errorf("evidence comments %q, issues %+v; want one comment, on #2 closed", bodies, f.State().Issues)
	}
	d3, rec3 := evidenceDaemon(t, f, o)
	rec3.Observe("squash-tree", true, "same tree")
	if got := digestPass(t, f, d3); len(got) != 0 {
		t.Errorf("a restart wrote %q; want nothing", got)
	}
	from := len(f.Requests())
	if got := digestPass(t, f, d3); len(got) != 0 || len(digestRequests(f, from)) != 0 {
		t.Errorf("an unchanged pass wrote %q, requested %+v; want nothing", got, digestRequests(f, from))
	}
	for _, r := range f.Requests()[from:] {
		if strings.HasPrefix(r.Path, "/issues/2") {
			t.Errorf("an unchanged pass requested %+v; want nothing about the evidence issue", r)
		}
	}
}

// An evidence issue found open, as one created but not yet closed, is
// closed on the next pass, with no record to post, and is left alone after.
// Someone else's issue with the identity marker isn't one: a record creates
// the App's own.
func TestEvidenceIssueClosedOpen(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceOrigin(t)
	n := f.AddIssue(app, "issuedog evidence", evidenceIssueBody)
	forged := f.AddIssue("mallory", "issuedog evidence", evidenceIssueBody)
	d, rec := evidenceDaemon(t, f, o)
	if got, want := digestPass(t, f, d), []string{"PATCH /issues/2"}; !reflect.DeepEqual(got, want) || !f.State().Issues[n-1].Closed {
		t.Fatalf("writes = %q, evidence issue %+v; want %q, closing it", got, f.State().Issues[n-1], want)
	}
	if got := digestPass(t, f, d); len(got) != 0 {
		t.Errorf("the next pass wrote %q; want nothing", got)
	}
	rec.Observe("squash-tree", true, "same tree")
	if got, want := digestPass(t, f, d), []string{"POST /issues/2/comments"}; !reflect.DeepEqual(got, want) {
		t.Errorf("writes = %q; want %q", got, want)
	}
	if is := f.State().Issues[forged-1]; is.Closed || len(is.Comments) != 0 {
		t.Errorf("mallory's issue = %+v; want it left alone", is)
	}
}

// Someone else's edit that puts the identity marker into an App issue
// makes no evidence issue of it: it stays in the pipeline, which judges
// the edit, and the record creates an evidence issue of its own.
func TestEvidenceIssueMarkerEdited(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceOrigin(t)
	n := f.AddIssue(app, "issuedog evidence", "A note.")
	f.EditBody(n, "mallory", evidenceIssueBody)
	d, rec := evidenceDaemon(t, f, o)
	rec.Observe("squash-tree", true, "same tree")
	if got := digestPass(t, f, d); len(got) < 3 || !slices.Equal(got[len(got)-3:], []string{"POST /issues", "PATCH /issues/3", "POST /issues/3/comments"}) {
		t.Fatalf("writes = %q; want the evidence issue's create, close and comment last", got)
	}
	if _, bodies := evidenceComments(t, f); len(bodies) != 1 || evidenceIssueOf(t, f) != 3 {
		t.Errorf("evidence comments %q; want one, on #3", bodies)
	}
	posted := func(c githubtest.CommentState) bool { return strings.Contains(c.Body, "issuedog:evidence ") }
	if is := f.State().Issues[n-1]; slices.ContainsFunc(is.Comments, posted) || is.Closed {
		t.Errorf("the edited issue = %+v; want no evidence comment on it, and open", is)
	}
}

// Evidence comments already on the digest, from before the evidence issue,
// are read once on a start: their keys are recorded, and posted on neither
// issue again. An edit to one after the start isn't read, and a new
// record goes on the evidence issue, never the digest.
func TestEvidenceDigestReadOnce(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceOrigin(t)
	old := f.AddComment(1, app, "<!-- issuedog:evidence confirmed=squash-tree -->")
	d, rec := evidenceDaemon(t, f, o)
	iterate(t, d)
	if got := evidenceKeys(rec.Records()); !reflect.DeepEqual(got, []evidence.Key{"squash-tree"}) {
		t.Fatalf("records = %q; want squash-tree, from the digest", got)
	}
	f.EditComment(old, "mallory", "<!-- issuedog:evidence confirmed=lease-push-ff -->")
	rec.Observe("squash-tree", true, "again")
	if got := digestPass(t, f, d); len(got) != 0 {
		t.Fatalf("writes = %q; want nothing, the digest's comment read once", got)
	}
	if got := evidenceKeys(rec.Records()); !reflect.DeepEqual(got, []evidence.Key{"squash-tree"}) {
		t.Fatalf("records after the edit = %q; want squash-tree still", got)
	}
	rec.Observe("lease-push-ff", true, "landed")
	if got, want := digestPass(t, f, d), []string{"POST /issues", "PATCH /issues/2", "POST /issues/2/comments"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %q; want %q", got, want)
	}
	if _, bodies := evidenceComments(t, f, 1); len(bodies) != 1 || !strings.HasSuffix(bodies[0], "<!-- issuedog:evidence confirmed=lease-push-ff -->") {
		t.Errorf("evidence comments = %q; want one for lease-push-ff on the evidence issue", bodies)
	}
}

// The evidence issue is never in the pipeline: triage, registered in the
// rig, runs on the user's issue alone, and the evidence issue, open or
// closed, gets no stage label, no comment of the pipeline's, and is closed
// by the App and stays so.
func TestEvidenceIssueNeverTriaged(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", slug)
	f.AddIssue("owner", "A user's issue", "Please do a thing.")
	n := f.AddIssue(app, "issuedog evidence", evidenceIssueBody)
	g := triageRig(t, f, triageOrigin(t), t.TempDir())
	g.d.Digest = true
	g.claude(triageOut("leave", true, triageReason, triageSummary), 0)
	for range 3 {
		g.pass()
	}
	is := f.State().Issues[n-1]
	if !is.Closed || len(is.Labels) != 0 || len(is.Comments) != 0 || is.Body != evidenceIssueBody {
		t.Errorf("evidence issue = %+v; want it closed, as filed, with no label or comment", is)
	}
	if got := g.leaseIssues(); !slices.Equal(got, []int{1}) {
		t.Errorf("runs on %v; want one triage run, on the user's issue 1", got)
	}
}

// An evidence issue deleted keeps its records till a restart (#1061): the
// post that finds it gone drops it, the next pass creates another for the
// pending record alone, and a key recorded on the deleted one is observed
// again with nothing posted.
func TestEvidenceIssueGoneKeepsRecords(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceOrigin(t)
	evidenceFiled(f)
	d, rec := evidenceDaemon(t, f, o)
	rec.Observe("squash-tree", true, "same tree")
	if got, want := digestPass(t, f, d), []string{"POST /issues/2/comments"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %q; want %q", got, want)
	}
	f.DeleteIssue()
	rec.Observe("lease-push-ff", true, "landed")
	if got, want := digestPass(t, f, d), []string{"POST /issues/2/comments"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %q; want %q, which finds it gone", got, want)
	}
	if got, want := digestPass(t, f, d), []string{"POST /issues", "PATCH /issues/3", "POST /issues/3/comments"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %q; want %q", got, want)
	}
	if _, bodies := evidenceComments(t, f); len(bodies) != 1 || !strings.HasSuffix(bodies[0], "<!-- issuedog:evidence confirmed=lease-push-ff -->") {
		t.Fatalf("evidence comments = %q; want one for lease-push-ff alone", bodies)
	}
	if got := evidenceKeys(rec.Records()); !reflect.DeepEqual(got, []evidence.Key{"squash-tree", "lease-push-ff"}) {
		t.Fatalf("records = %q; want squash-tree, from the deleted issue, and lease-push-ff", got)
	}
	rec.Observe("squash-tree", true, "again")
	if got := digestPass(t, f, d); len(got) != 0 || len(rec.Pending()) != 0 {
		t.Errorf("a repeated observation wrote %q, left %+v pending; want nothing", got, rec.Pending())
	}
}

// A digest transferred, and the one created in its place, which holds none
// of its comments, keep the records its evidence comments held (#1061):
// a key recorded there is observed again with nothing posted.
func TestEvidenceDigestGoneKeepsRecords(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceOrigin(t)
	f.AddComment(1, app, "<!-- issuedog:evidence confirmed=squash-tree -->")
	d, rec := evidenceDaemon(t, f, o)
	iterate(t, d)
	f.Transfer(1, "o/elsewhere")
	digestError(f, "A", "5") // so the next pass writes the digest, and finds it gone
	if err := d.Iterate(context.Background()); err == nil || !strings.Contains(err.Error(), "the digest is gone") {
		t.Fatalf("Iterate = %v; want the digest gone", err)
	}
	iterate(t, d)
	if got := f.State().Issues; len(got) != 3 || got[2].Title != "issuedog digest" {
		t.Fatalf("issues = %+v; want a new digest", got)
	}
	rec.Observe("squash-tree", true, "again")
	if got := digestPass(t, f, d); len(got) != 0 || len(rec.Pending()) != 0 || evidenceIssueOf(t, f) != 0 {
		t.Errorf("a repeated observation wrote %q, left %+v pending; want nothing", got, rec.Pending())
	}
	if got := evidenceKeys(rec.Records()); !reflect.DeepEqual(got, []evidence.Key{"squash-tree"}) {
		t.Errorf("records = %q; want squash-tree, from the transferred digest", got)
	}
}
