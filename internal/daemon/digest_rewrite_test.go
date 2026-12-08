package daemon_test

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// The digest's rewrite and its mentions (SPEC §9.4, #160, #1301).

// digestNotifyOrigin is newOrigin with notify set to owner, on main.
func digestNotifyOrigin(t testing.TB) *origin {
	t.Helper()
	o := newOrigin(t)
	o.commit(config.Path, "types: labels\nnotify: [owner]\nloop:\n  idle_sleep: 7s\n")
	return o
}

// digestPinned is a fake whose issue 1 is the pinned digest, with nothing
// listed.
func digestPinned(t testing.TB) *githubtest.Fake {
	f := newFake(t)
	f.SetPinned(f.AddIssue(app, "issuedog digest", digestList), true)
	return f
}

// digestError files an issue at ready, as the App set it, with an open
// state error keyed key, a disagreement, which only a later transition or
// an ack ends, and returns its number.
func digestError(f *githubtest.Fake, title, key string) int {
	n := f.AddIssue("owner", title, "do it")
	f.AddLabel(n, app, "stage:ready")
	f.AddComment(n, app, "<!-- issuedog:transition from=intake to=ready run=rready -->")
	digestErrorOn(f, n, key)
	return n
}

// digestErrorOn posts an open disagreement keyed key on issue n.
func digestErrorOn(f *githubtest.Fake, n int, key string) {
	f.AddComment(n, app, "The stage label disagreed with the marker, so I put it back.\n\n<!-- issuedog:error kind=disagreement key="+key+" -->")
}

// digestRound files an issue at clarifying with the App's round 1 of one
// question, unanswered, and returns its number.
func digestRound(f *githubtest.Fake) int {
	n := f.AddIssue("owner", "Rounds", "an idea")
	f.AddLabel(n, app, "stage:clarifying")
	f.AddComment(n, app, "<!-- issuedog:transition from=intake to=clarifying run=rc -->")
	f.AddComment(n, app, fmt.Sprintf("### Questions for #%d (round 1)\n\n**1. Where?** Blocks: #%d\n   a. Here (recommended): close\n   b. There\n\n"+
		"Reply in plain words, in one comment, or react 👍 to this comment to take every recommended option.\n\ncc @owner\n\n"+
		"<!-- issuedog:transition from=clarifying to=clarifying run=r1 round=1 questions=1 -->", n, n))
	return n
}

// digestComments returns the bodies of the comments on issue n.
func digestComments(f *githubtest.Fake, n int) []string {
	var bodies []string
	for _, c := range f.State().Issues[n-1].Comments {
		bodies = append(bodies, c.Body)
	}
	return bodies
}

// digestRewriteMentioned maps the title of each entry in body, a digest's
// body, as its heading shows it, to whether a cc line follows its link.
func digestRewriteMentioned(body string) map[string]bool {
	got := map[string]bool{}
	for _, e := range strings.Split(body, "\n\n### ")[1:] {
		heading, _, _ := strings.Cut(e, "\n")
		_, title, _ := strings.Cut(heading, ": ")
		got[title] = strings.Contains(e, "\n\ncc @")
	}
	return got
}

// digestPass iterates d and returns the writes it made, as "METHOD /path".
func digestPass(t *testing.T, f *githubtest.Fake, d *daemon.Daemon) []string {
	t.Helper()
	from := len(f.Writes())
	iterate(t, d)
	return digestWrites(f, from)
}

// A new state error gives one body edit that lists it, with the cc line
// after its link, and no comment. Repeating the pass, or a new daemon's
// first pass, which reads the item and its cc line back from the body,
// writes nothing.
func TestDigestRewriteNewError(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), digestNotifyOrigin(t)
	n := digestError(f, "Broken [x](https://evil.example)", "77")
	d := digestDaemon(t, f, o, nil)
	if got, want := digestPass(t, f, d), []string{"PATCH /issues/1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %q, want %q", got, want)
	}
	if comments := digestComments(f, 1); len(comments) != 0 {
		t.Errorf("comments = %q; want none", comments)
	}
	body := f.State().Issues[0].Body
	link := fmt.Sprintf("- Answer here: https://github.com/o/r/issues/%d#issuecomment-1002\n\ncc @owner\n\n<!-- issuedog:digest -->", n)
	if !strings.Contains(body, fmt.Sprintf("### 1. #%d: Broken \\[x\\](https://evil.example)\n", n)) || !strings.HasSuffix(body, link) ||
		strings.Count(body, "@owner") != 1 || !f.State().Issues[0].Pinned {
		t.Errorf("body = %q; want the error listed, its title escaped, its link followed by the cc line, the only mention, and the marker", body)
	}
	if got := digestPass(t, f, d); len(got) != 0 {
		t.Errorf("the next pass wrote %q; want nothing", got)
	}
	if got := digestPass(t, f, digestDaemon(t, f, o, nil)); len(got) != 0 {
		t.Errorf("a new daemon wrote %q; want nothing", got)
	}
}

// An answered round gives a body edit and no comment. So does a new round,
// whose entry has no cc line, as the round's own comment mentions the owner
// already (SPEC §9.4), however many passes it stays new.
func TestDigestRewriteRound(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	n := digestRound(f)
	d := digestDaemon(t, f, digestNotifyOrigin(t), nil)
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) {
		t.Fatalf("writes = %q; want the body edit alone", got)
	}
	if body := f.State().Issues[0].Body; !strings.Contains(body, "**Question round**") || !strings.Contains(body, "**Question 1:** Where?") ||
		strings.Contains(body, "cc @") {
		t.Errorf("body = %q; want the round listed, with no cc line", body)
	}
	for range 2 {
		if got := digestPass(t, f, d); len(got) != 0 {
			t.Errorf("a pass with the round still new wrote %q; want nothing", got)
		}
	}
	f.AddComment(n, "owner", "1a")
	// Step 1 takes the answer, with its own 👍; the digest only edits.
	if got := digestPass(t, f, d); !slices.Contains(got, "PATCH /issues/1") || slices.Contains(got, "POST /issues/1/comments") {
		t.Errorf("writes on the answer = %q; want the body edit, and no comment", got)
	}
	if body := f.State().Issues[0].Body; body != digestList || len(f.State().Issues[0].Comments) != 0 {
		t.Errorf("body %q, comments %+v; want nothing listed, and no comment", body, f.State().Issues[0].Comments)
	}
}

// Two new items in one pass give one body edit, with a cc line under each,
// and no comment: one notification per pass (SPEC §9.4). A round new in the
// same pass is listed with no cc line, as its own comment mentions the owner
// (SPEC §9.4).
func TestDigestRewriteTwoNew(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	digestError(f, "A", "5")
	digestError(f, "B", "6")
	digestRound(f)
	if got := digestPass(t, f, digestDaemon(t, f, digestNotifyOrigin(t), nil)); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) {
		t.Fatalf("writes = %q; want one edit", got)
	}
	if comments := digestComments(f, 1); len(comments) != 0 {
		t.Errorf("comments = %q; want none", comments)
	}
	body := f.State().Issues[0].Body
	want := map[string]bool{"A": true, "B": true, "Rounds": false}
	if got := digestRewriteMentioned(body); !strings.HasPrefix(body, "3 items wait on you") || !reflect.DeepEqual(got, want) {
		t.Errorf("body = %q, entries mentioned %v; want all three listed, mentioned %v", body, got, want)
	}
}

// The digest-new comments the App posted on the digest before #1301 are
// ignored, edited or not: one that names an item doesn't keep its cc line
// out of the body, and none is posted, edited back or answered. A later
// item gets its own cc line in the next edit.
func TestDigestRewriteOldAnnouncementIgnored(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), digestNotifyOrigin(t)
	n := digestError(f, "A", "5")
	old := fmt.Sprintf("New on the digest, waiting on you:\n\n- #%d: A\n\ncc @owner\n\n<!-- issuedog:digest-new items=err-%d-disagreement-5 -->", n, n)
	f.AddComment(1, app, old)
	edited := f.AddComment(1, app, old)
	f.EditComment(edited, "mallory", fmt.Sprintf("Gone quiet. <!-- issuedog:digest-new items=err-%d-disagreement-5,err-9-x-1 -->", n))
	before := digestComments(f, 1)
	d := digestDaemon(t, f, o, nil)
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) {
		t.Fatalf("writes = %q; want the edit alone", got)
	}
	if got, want := digestRewriteMentioned(f.State().Issues[0].Body), map[string]bool{"A": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("entries mentioned %v; want %v", got, want)
	}
	if got := digestPass(t, f, d); len(got) != 0 {
		t.Errorf("the next pass wrote %q; want nothing", got)
	}
	digestErrorOn(f, n, "6")
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) {
		t.Fatalf("writes on the second error = %q; want the edit alone", got)
	}
	if body := f.State().Issues[0].Body; !strings.HasPrefix(body, "2 items wait on you") || strings.Count(body, "\n\ncc @owner\n\n") != 2 {
		t.Errorf("body = %q; want both errors listed, each with its cc line", body)
	}
	if got := digestComments(f, 1); !reflect.DeepEqual(got, before) {
		t.Errorf("comments = %q; want them as they were, %q", got, before)
	}
}

// With notify empty, the body is edited, with no cc line, and no comment
// is posted.
func TestDigestRewriteNoNotify(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	digestError(f, "A", "5")
	d := digestDaemon(t, f, newOrigin(t), nil)
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) {
		t.Errorf("writes = %q; want the body edit alone", got)
	}
	if body := f.State().Issues[0].Body; !strings.HasPrefix(body, "1 item waits on you") || strings.Contains(body, "@owner") {
		t.Errorf("body = %q; want the item listed, and no mention", body)
	}
	if got := digestPass(t, f, d); len(got) != 0 {
		t.Errorf("the next pass wrote %q; want nothing", got)
	}
}

// A failed body edit is the pass's error, and Work runs anyway. The body
// is as it was, and the next pass writes the edit again, so the item's
// mention comes with the edit that lists it, and no comment is posted.
func TestDigestRewriteWriteFails(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	digestError(f, "A", "5")
	d := digestDaemon(t, f, digestNotifyOrigin(t), nil)
	worked := 0
	d.Work = func(context.Context, []daemon.Ready) error { worked++; return nil }
	f.FailWrite(1)
	const want = "edit the body of the digest, o/r#1: "
	if err := d.Iterate(context.Background()); err == nil || !strings.Contains(err.Error(), want) || worked != 1 {
		t.Fatalf("Iterate = %v, Work ran %d times; want %q, and Work run", err, worked, want)
	}
	if got := digestWrites(f, 0); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) || f.State().Issues[0].Body != digestList {
		t.Errorf("writes = %q, body %q; want the failed edit alone, and the body as it was", got, f.State().Issues[0].Body)
	}
	f.FailWrite(0)
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) {
		t.Errorf("the next pass wrote %q; want the edit", got)
	}
	if got, want := digestRewriteMentioned(f.State().Issues[0].Body), map[string]bool{"A": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("entries mentioned %v; want %v", got, want)
	}
	if comments := digestComments(f, 1); len(comments) != 0 || worked != 2 {
		t.Errorf("comments = %q, Work ran %d times; want none, and Work run each pass", comments, worked)
	}
}

// Replay passes with one new item: the body edit that lists it, with its
// cc line.
func TestDigestRewriteReplay(t *testing.T) {
	t.Parallel()
	o := digestNotifyOrigin(t)
	githubtest.Replay(t, func(t testing.TB) *githubtest.Fake {
		f := digestPinned(t)
		digestError(f, "A", "5")
		return f
	}, func(f *githubtest.Fake) error { return digestDaemon(t, f, o, nil).Iterate(context.Background()) })
}

// Replay passes for a digest created and pinned at once, listing a new
// item with its cc line.
func TestDigestRewriteCreateReplay(t *testing.T) {
	t.Parallel()
	o := digestNotifyOrigin(t)
	githubtest.Replay(t, func(t testing.TB) *githubtest.Fake {
		f := newFake(t)
		digestError(f, "A", "5")
		return f
	}, func(f *githubtest.Fake) error { return digestDaemon(t, f, o, nil).Iterate(context.Background()) })
}

// A new digest is created with its items listed, a new one's cc line
// included, so the create mentions it, and the pin's edit keeps them: no
// edit follows to put the list in, and no comment is posted.
func TestDigestRewriteCreate(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	digestError(f, "A", "5")
	if got, want := digestPass(t, f, digestDaemon(t, f, digestNotifyOrigin(t), nil)),
		[]string{"POST /issues", "POST /graphql", "PATCH /issues/2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %q; want %q", got, want)
	}
	// The create's body is its JSON request, so its line breaks are escaped.
	if created := f.Writes()[0].Body; !strings.Contains(created, "1 item waits on you.") || !strings.Contains(created, `\n\ncc @owner\n\n`) {
		t.Errorf("the create's body = %s; want the item listed, with its cc line", created)
	}
	if body := f.State().Issues[1].Body; !strings.HasPrefix(body, "1 item waits on you.") || !strings.HasSuffix(body, "\n\ncc @owner\n\n<!-- issuedog:digest -->") {
		t.Errorf("body = %q; want the item listed, with its cc line, and no pin note", body)
	}
	if comments := digestComments(f, 2); len(comments) != 0 {
		t.Errorf("comments = %q; want none", comments)
	}
}

// digestRequestSet is the requests from the from'th on, as
// "METHOD path conditional", sorted. The query is left out: the cursors
// in it differ with the digest's writes.
func digestRequestSet(f *githubtest.Fake, from int) []string {
	var got []string
	for _, r := range f.Requests()[from:] {
		got = append(got, fmt.Sprintf("%s %s %t", r.Method, r.Path, r.Conditional))
	}
	slices.Sort(got)
	return got
}

// An unchanged pass with items listed makes no digest write, and no request
// a daemon without the digest doesn't make too: the digest adds no reads.
func TestDigestRewriteUnchangedPass(t *testing.T) {
	t.Parallel()
	o := digestNotifyOrigin(t)
	var passes [2][]string
	for i, keep := range []bool{false, true} {
		f := digestPinned(t)
		digestError(f, "A", "5")
		digestRound(f)
		d := digestDaemon(t, f, o, nil)
		d.Digest = keep
		iterate(t, d)
		iterate(t, d)
		from, reqs := len(f.Writes()), len(f.Requests())
		iterate(t, d)
		if w := digestWrites(f, from); len(w) != 0 {
			t.Errorf("digest %t: the unchanged pass wrote %q; want nothing", keep, w)
		}
		if got := digestRequests(f, reqs); len(got) != 0 {
			t.Errorf("digest %t: the unchanged pass sent %+v about the digest; want none", keep, got)
		}
		passes[i] = digestRequestSet(f, reqs)
	}
	if !slices.Equal(passes[0], passes[1]) {
		t.Errorf("the unchanged pass sent\n%q\nwith the digest, and\n%q\nwithout; want the same", passes[1], passes[0])
	}
}

// Once the digest was closed and reopened, the App's own writes to it don't
// make the next pass read its timeline again (#159's verify); someone
// else's close still does, and is reverted.
func TestDigestRewriteNoTimelineAfterOwnWrites(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	n := digestError(f, "A", "5")
	d := digestDaemon(t, f, digestNotifyOrigin(t), nil)
	f.CloseBy(1, "owner")
	iterate(t, d)
	f.ReopenBy(1, "owner")
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) {
		t.Fatalf("writes after the owner's reopen = %q; want the edit", got)
	}
	timeline := func(from int) int {
		reads := 0
		for _, r := range f.Requests()[from:] {
			if r.Path == "/issues/1/timeline" {
				reads++
			}
		}
		return reads
	}
	for range 2 {
		reqs := len(f.Requests())
		digestErrorOn(f, n, fmt.Sprint(reqs)) // a new item each pass, so the digest is written each pass
		if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) {
			t.Errorf("writes = %q; want the edit", got)
		}
		if got := timeline(reqs); got != 0 {
			t.Errorf("the pass after the App's writes read the digest's timeline %d times; want none", got)
		}
	}
	reqs := len(f.Requests())
	iterate(t, d)
	if got := digestRequests(f, reqs); len(got) != 0 {
		t.Errorf("the pass after the last writes sent %+v about the digest; want none", got)
	}
	f.CloseBy(1, "mallory")
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) || f.State().Issues[0].Closed {
		t.Errorf("writes on mallory's close = %q; want the reopen", got)
	}
}

// A digest deleted while the daemon runs fails the write with a 404, and is
// dropped. The next pass lists every issue again and, finding no digest,
// creates one, which lists the items, each with its cc line.
func TestDigestRewriteDeleted(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := digestError(f, "A", "5")
	f.AddIssue(app, "issuedog digest", digestPending) // its pin note makes this start check its pin
	d := digestDaemon(t, f, digestNotifyOrigin(t), nil)
	iterate(t, d)
	if !f.State().Issues[1].Pinned {
		t.Fatalf("issue %+v; want the digest pinned", f.State().Issues[1])
	}
	f.DeleteIssue() // the digest, issue 2, the last
	digestErrorOn(f, n, "6")
	err := d.Iterate(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the digest is gone, deleted or transferred") {
		t.Fatalf("Iterate = %v; want the digest gone", err)
	}
	// As on GitHub, which never reuses a number, the new digest gets 3.
	from, reqs := len(f.Writes()), len(f.Requests())
	iterate(t, d)
	if got, want := digestWrites(f, from), []string{"POST /issues", "POST /graphql", "PATCH /issues/3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("writes after the drop = %q; want %q", got, want)
	}
	listed := false
	for _, r := range f.Requests()[reqs:] {
		listed = listed || r.Path == "/issues" && r.Method == http.MethodGet && !strings.Contains(r.Query, "since=")
	}
	if !listed {
		t.Errorf("the pass after the drop didn't list every issue again: %+v", f.Requests()[reqs:])
	}
	is := f.State().Issues
	if len(is) != 2 || is[1].Number != 3 || is[1].Title != "issuedog digest" || !is[1].Pinned ||
		!strings.HasPrefix(is[1].Body, "2 items wait on you") || len(is[1].Comments) != 0 {
		t.Fatalf("issues = %+v; want a new pinned digest, 3, listing both errors, with no comment", is)
	}
	// The old digest's mentions went with it: the new one mentions both.
	if got := strings.Count(is[1].Body, "\n\ncc @owner\n\n"); got != 2 {
		t.Errorf("the new digest's body = %q, with %d cc lines; want one under each error", is[1].Body, got)
	}
	if got := digestPass(t, f, d); len(got) != 0 {
		t.Errorf("the next pass wrote %q; want nothing", got)
	}
}

// A digest a transient 404 dropped, on its body edit or the read of its
// timeline, is found again by the full listing, and no second digest is
// created. Its body lists the item with its cc line, and no comment is
// posted.
func TestDigestRewriteDroppedFoundAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before func(t *testing.T, f *githubtest.Fake, d *daemon.Daemon)
		method string
		path   string
		next   []string
	}{
		{"the edit", nil, http.MethodPatch, "/issues/1", []string{"PATCH /issues/1"}},
		{"the timeline", func(t *testing.T, f *githubtest.Fake, d *daemon.Daemon) {
			iterate(t, d)
			f.CloseBy(1, "owner")
			iterate(t, d)
			f.ReopenBy(1, "owner")
		}, http.MethodGet, "/issues/1/timeline", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := digestPinned(t)
			digestError(f, "A", "5")
			d := digestDaemon(t, f, digestNotifyOrigin(t), nil)
			if tc.before != nil {
				tc.before(t, f, d)
			}
			f.AnswerOnce(func(r githubtest.Request) bool { return r.Method == tc.method && r.Path == tc.path }, http.StatusNotFound)
			if err := d.Iterate(context.Background()); err == nil || !strings.Contains(err.Error(), "the digest is gone") {
				t.Fatalf("Iterate = %v; want the digest gone", err)
			}
			if got := digestPass(t, f, d); !reflect.DeepEqual(got, tc.next) || len(f.State().Issues) != 2 {
				t.Errorf("writes = %q, issues %+v; want %q on digest 1, found again, and nothing created", got, f.State().Issues, tc.next)
			}
			got, want := digestRewriteMentioned(f.State().Issues[0].Body), map[string]bool{"A": true}
			if comments := digestComments(f, 1); !reflect.DeepEqual(got, want) || len(comments) != 0 {
				t.Errorf("entries mentioned %v, comments %q; want %v, and none", got, comments, want)
			}
		})
	}
}

// A digest a one-off 404 dropped, after it listed an item with its cc
// line, keeps that cc line where it was once it's found again: the edit
// that adds a round, which gets none, adds no mention, and no comment is
// posted, so the item isn't mentioned twice (#160's verify). The pass after
// it writes nothing.
func TestDigestRewriteRefoundMentionsOnce(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	digestError(f, "A", "5")
	d := digestDaemon(t, f, digestNotifyOrigin(t), nil)
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) {
		t.Fatalf("writes = %q; want the edit", got)
	}
	digestRound(f) // the body changes, with no new mention
	f.AnswerOnce(func(r githubtest.Request) bool { return r.Method == http.MethodPatch && r.Path == "/issues/1" }, http.StatusNotFound)
	if err := d.Iterate(context.Background()); err == nil || !strings.Contains(err.Error(), "the digest is gone") {
		t.Fatalf("Iterate = %v; want the digest gone", err)
	}
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) {
		t.Errorf("writes once found again = %q; want the edit alone", got)
	}
	is := f.State().Issues
	if len(is) != 3 || !strings.HasPrefix(is[0].Body, "2 items wait on you") || len(is[0].Comments) != 0 {
		t.Errorf("issues %+v; want no new digest, both items listed, and no comment", is)
	}
	if got, want := digestRewriteMentioned(is[0].Body), map[string]bool{"A": true, "Rounds": false}; !reflect.DeepEqual(got, want) {
		t.Errorf("entries mentioned %v; want %v", got, want)
	}
	if got := digestPass(t, f, d); len(got) != 0 {
		t.Errorf("the next pass wrote %q; want nothing", got)
	}
}

// A transferred digest, whose edit GitHub answers with a 301 that Go
// follows with a GET of the other repo, is gone, not written: the edit's
// error says so (#160's verify), and the body is as it was.
func TestDigestRewriteTransferred(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	d := digestDaemon(t, f, newOrigin(t), nil)
	iterate(t, d)
	body := f.State().Issues[0].Body
	f.Transfer(1, "elsewhere/r")
	digestError(f, "A", "5")
	err := d.Iterate(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the digest is gone") ||
		!strings.Contains(err.Error(), "transferred: answered by GET /repositories/2/issues/1") {
		t.Errorf("Iterate = %v; want the digest gone, transferred", err)
	}
	if got := f.State().Issues[0].Body; got != body {
		t.Errorf("the digest's body = %q; want it as it was, %q", got, body)
	}
}

// The digest lists items in SPEC §9.4's order, which waitRank gives: an issue
// with an open sub-issue first, though it's newer, with its count.
func TestDigestRewriteRanked(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	older := digestError(f, "Older", "5")
	newer := digestError(f, "Newer", "6")
	child := f.AddIssue("owner", "Child", "")
	f.SetParent(child, newer)
	iterate(t, digestDaemon(t, f, newOrigin(t), nil))
	body := f.State().Issues[0].Body
	first := fmt.Sprintf("### 1. #%d: Newer\n\n**State error**, priority p2, unblocks 2 open issues (itself included)", newer)
	second := fmt.Sprintf("### 2. #%d: Older\n", older)
	if !strings.Contains(body, first) || !strings.Contains(body, second) {
		t.Errorf("body = %q; want #%d first, unblocking 2, then #%d", body, newer, older)
	}
}

// The body lists items priority first (SPEC §9.4, The order): p0, then p1,
// then the p2 issue that unblocks the most, and says so, each with the cc
// line under it, and the digest gets no comment.
func TestDigestRewritePriorityFirst(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	low := digestError(f, "Low", "5")
	child := f.AddIssue("owner", "Child", "")
	f.SetParent(child, low)
	top := digestError(f, "Top", "6")
	f.AddLabel(top, app, "priority:p0")
	mid := digestError(f, "Mid", "7")
	f.AddLabel(mid, app, "priority:p1")
	if got := digestPass(t, f, digestDaemon(t, f, digestNotifyOrigin(t), nil)); !reflect.DeepEqual(got, []string{"PATCH /issues/1"}) {
		t.Fatalf("writes = %q; want one edit", got)
	}
	body := f.State().Issues[0].Body
	want := []string{
		"3 items wait on you, the highest priority first.\n",
		fmt.Sprintf("\n### 1. #%d: Top\n\n**State error**, priority p0, unblocks 1 open issue (itself included)", top),
		fmt.Sprintf("\n### 2. #%d: Mid\n\n**State error**, priority p1, unblocks 1 open issue (itself included)", mid),
		fmt.Sprintf("\n### 3. #%d: Low\n\n**State error**, priority p2, unblocks 2 open issues (itself included)", low),
	}
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("body = %q; want it to hold %q", body, w)
		}
	}
	if strings.Contains(body, "unblock the most first") {
		t.Errorf("body = %q; want the old intro gone", body)
	}
	if n := strings.Count(body, "\n\ncc @owner\n\n"); n != 3 || len(digestComments(f, 1)) != 0 {
		t.Errorf("body = %q, with %d cc lines; want one under each item, and no comment", body, n)
	}
}

// A failed check of the pin stops nothing (#226): the digest isn't pinned
// on a read that failed, nor its note dropped, but the note names the
// failure, and Work runs. An unchanged pass doesn't check again; the next
// pass that changes the body does, and pins it, and its body is the list
// alone (SPEC §9.4).
func TestDigestRewritePinCheckFails(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.AddIssue(app, "issuedog digest", digestPending)
	d := digestDaemon(t, f, newOrigin(t), nil)
	worked := 0
	d.Work = func(context.Context, []daemon.Ready) error { worked++; return nil }
	// The start's first GraphQL request reads the digest's edit history, for
	// its identity marker (SPEC §5.1); the pin check is the second.
	graphql := 0
	f.AnswerOnce(func(r githubtest.Request) bool {
		if r.Path == "/graphql" {
			graphql++
		}
		return graphql == 2
	}, http.StatusInternalServerError)
	if err := d.Iterate(context.Background()); err != nil || worked != 1 {
		t.Fatalf("Iterate = %v, Work ran %d times; want no error, and Work run", err, worked)
	}
	note := "I couldn't pin this issue yet: checking whether it's pinned failed (HTTP 500). I'll try again when the list changes, or pin it by hand.\n\n"
	if w := digestWrites(f, 0); !reflect.DeepEqual(w, []string{"PATCH /issues/1"}) || f.State().Issues[0].Pinned || f.State().Issues[0].Body != note+digestList {
		t.Fatalf("writes %q, issue %+v; want nothing pinned, and the note naming the failure", w, f.State().Issues[0])
	}
	reqs := len(f.Requests())
	iterate(t, d)
	if got := digestRequests(f, reqs); len(got) != 0 {
		t.Errorf("an unchanged pass sent %+v about the digest; want none", got)
	}
	n := digestError(f, "A", "5")
	want := fmt.Sprintf("1 item waits on you.\n\n### 1. #%d: A\n\n**State error**, priority p2, unblocks 1 open issue (itself included)\n\n"+
		"- State error `disagreement`, keyed `5`.\n- The stage label disagreed with the marker, so I put it back.\n"+
		"- React 👍 to the error comment to acknowledge it.\n- Answer here: https://github.com/o/r/issues/%d#issuecomment-1002\n\n"+
		"<!-- issuedog:digest -->", n, n)
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{"POST /graphql", "PATCH /issues/1"}) || !f.State().Issues[0].Pinned ||
		f.State().Issues[0].Body != want {
		t.Errorf("writes %q, issue %+v; want it pinned once the list changed, and the body %q, without the note", got, f.State().Issues[0], want)
	}
}

// An issue whose read fails keeps its items, so the digest isn't edited;
// once it closes, its items go.
func TestDigestRewriteCache(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	n := digestError(f, "A", "5")
	d := digestDaemon(t, f, newOrigin(t), nil)
	iterate(t, d)
	listed := f.State().Issues[0].Body
	f.AddComment(n, "owner", "hello") // it's read again
	f.AnswerOnce(func(r githubtest.Request) bool { return r.Path == fmt.Sprintf("/issues/%d", n) }, http.StatusInternalServerError)
	from := len(f.Writes())
	if err := d.Iterate(context.Background()); err == nil {
		t.Fatal("Iterate = nil; want the failed read's error")
	}
	if got := digestWrites(f, from); len(got) != 0 || f.State().Issues[0].Body != listed {
		t.Errorf("writes %q after the failed read; want none, and the item kept", got)
	}
	f.CloseBy(n, "owner") // the owner's close stands, so it gets its closed stage (#190)
	if got := digestPass(t, f, d); !reflect.DeepEqual(got, []string{fmt.Sprintf("POST /issues/%d/labels", n),
		fmt.Sprintf("DELETE /issues/%d/labels/stage:ready", n), "PATCH /issues/1"}) || f.State().Issues[0].Body != digestList {
		t.Errorf("writes %q, body %q once it closed; want the edit that lists nothing", got, f.State().Issues[0].Body)
	}
}

// An error whose comment eve edited isn't open, once step 1 has noted
// the dirty content: its issue isn't visited on every pass, and the digest
// doesn't list it.
func TestDigestRewriteDirtyError(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	n := f.AddIssue("owner", "A", "do it")
	f.AddLabel(n, app, "stage:ready")
	f.AddComment(n, app, "<!-- issuedog:transition from=intake to=ready run=rready -->")
	id := f.AddComment(n, app, "Put back.\n\n<!-- issuedog:error kind=disagreement key=5 -->")
	f.EditComment(id, "eve", "Put back.\n\n<!-- issuedog:error kind=disagreement key=5 -->") // no write access, so no hold
	var visits []int
	d := digestDaemon(t, f, newOrigin(t), &visits)
	var passes [][]int
	for range 4 {
		visits = nil
		iterate(t, d)
		passes = append(passes, visits)
	}
	if w := digestWrites(f, 0); slices.Contains(w, "PATCH /issues/1") || len(passes[3]) != 0 {
		t.Errorf("writes %q, visits by pass %v; want the digest never edited, and no visit once settled", w, passes)
	}
}

// The digest's items are found with the issue's dirty content: on the
// first pass, a spec whose body eve edited is listed as one that can't
// be approved yet, for that edit.
func TestDigestRewriteDirtyBody(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	n := f.AddIssue("owner", "Spec", "the spec")
	f.AddLabel(n, app, "stage:spec-review")
	f.AddComment(n, app, revision(1, "the spec"))
	f.EditBody(n, "eve", "the spec, edited") // no write access, so no hold
	iterate(t, digestDaemon(t, f, newOrigin(t), nil))
	if body := f.State().Issues[0].Body; !strings.Contains(body, "It can't be approved yet: the issue description has an edit that wasn't approved") {
		t.Errorf("body = %q; want the approval held back for the dirty description", body)
	}
}
