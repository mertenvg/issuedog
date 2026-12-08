package daemon_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// ownerStoriesHeading heads the digest's section on how often each open
// story needed the owner.
const ownerStoriesHeading = "### How often you were needed, by story"

// digestNoStories is body, a digest's, without its section on the stories,
// so a test of its items reads them as the last before the identity marker.
func digestNoStories(body string) string {
	i := strings.Index(body, "\n\n"+ownerStoriesHeading+"\n\n")
	j := strings.LastIndex(body, "\n\n<!-- issuedog:digest -->")
	if i < 0 || j < i {
		return body
	}
	return body[:i] + body[j:]
}

// ownerFake is a story, #1, with two tasks below it: #2, at needs-human,
// whose move there is a hand-off, and #3, at ready, with nothing counted.
func ownerFake(t testing.TB) *githubtest.Fake {
	t.Helper()
	f := newFake(t)
	fileAt(f, "planned", "The story.", "type:story")
	fileAt(f, "needs-human", "The first task.", "type:task")
	fileAt(f, "ready", "The second task.", "type:task")
	f.SetParent(2, 1)
	f.SetParent(3, 1)
	return f
}

// ownerLine is the story's line on the digest, #4, with what's above
// target.
func ownerLine(above string) string {
	return "\n- #1: Issue — direction rounds 0, go-ahead 0, PR review 0; " + above + "\n"
}

// ownerQuiet runs a pass of d, which must write nothing and send nothing
// but conditional GETs answered 304: no request for counting.
func ownerQuiet(t *testing.T, f *githubtest.Fake, d *daemon.Daemon, step string) {
	t.Helper()
	from, writes := len(f.Requests()), len(f.Writes())
	iterate(t, d)
	for _, r := range f.Requests()[from:] {
		if r.Method != http.MethodGet || !r.Conditional || r.Status != http.StatusNotModified {
			t.Errorf("%s: an unchanged pass sent %+v; want only conditional GETs answered 304", step, r)
		}
	}
	if w := digestWrites(f, writes); len(w) != 0 {
		t.Errorf("%s: an unchanged pass wrote %q; want nothing", step, w)
	}
}

// The digest lists the story with its children's counts summed: #2's
// hand-off is above target. A pass where nothing changed writes nothing
// and makes no request beyond the poll. A count that changes, as a state
// error on #3 does, rewrites the body on the pass that reads it. #2's close
// keeps its hand-off in the story's line, and so does a restart, which
// writes nothing: its first pass reads the story's total back from the
// body.
func TestOwnerCountsDigest(t *testing.T) {
	t.Parallel()
	f, o := ownerFake(t), newOrigin(t)
	d := digestDaemon(t, f, o, nil)
	for range 3 {
		iterate(t, d)
	}
	if body := f.State().Issues[3].Body; !strings.Contains(body, ownerStoriesHeading+"\n"+ownerLine("above target: hand-offs 1")) {
		t.Fatalf("the digest =\n%s\nwant the story's line with #2's hand-off", body)
	}
	ownerQuiet(t, f, d, "the story listed")

	digestErrorOn(f, 3, "5")
	writes := len(f.Writes())
	iterate(t, d)
	if body := f.State().Issues[3].Body; !strings.Contains(body, ownerLine("above target: hand-offs 1, state errors 1")) ||
		!slices.Contains(digestWrites(f, writes), "PATCH /issues/4") {
		t.Fatalf("the error's pass wrote %q, and the digest =\n%s\nwant the story's line with the state error, written that pass", digestWrites(f, writes), body)
	}
	iterate(t, d)
	ownerQuiet(t, f, d, "the error counted")

	f.CloseBy(2, "owner")
	for range 3 {
		iterate(t, d)
	}
	want := f.State().Issues[3].Body
	if !f.State().Issues[1].Closed || !strings.Contains(want, ownerLine("above target: hand-offs 1, state errors 1")) {
		t.Fatalf("after #2's close, the digest =\n%s\nwant #2's hand-off still in the story's line", want)
	}
	ownerQuiet(t, f, d, "#2 closed")

	d = digestDaemon(t, f, o, nil)
	writes = len(f.Writes())
	iterate(t, d)
	iterate(t, d)
	if got := f.State().Issues[3].Body; got != want || len(digestWrites(f, writes)) != 0 {
		t.Errorf("the restart wrote %q, and the digest =\n%s\nwant nothing, and\n%s", digestWrites(f, writes), got, want)
	}
	ownerQuiet(t, f, d, "after the restart")
}
