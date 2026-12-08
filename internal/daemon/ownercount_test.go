package daemon_test

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// ownerStoriesHeading heads the digest's section on how often each open
// story needed the owner.
const ownerStoriesHeading = "### How often you were needed, by story"

// digestNoStories is body, a digest's, without its section on the stories
// or its owner-counts marker, so a test of its items reads them as the last
// before the identity marker.
func digestNoStories(body string) string {
	body = digestNoCounts(body)
	i := strings.Index(body, "\n\n"+ownerStoriesHeading+"\n\n")
	j := strings.LastIndex(body, "\n\n<!-- issuedog:digest -->")
	if i < 0 || j < i {
		return body
	}
	return body[:i] + body[j:]
}

// ownerCountsLineRE is the digest's owner-counts marker, on its own line
// before the identity marker.
var ownerCountsLineRE = regexp.MustCompile(`<!-- issuedog:owner-counts [^<>]* -->\n`)

// digestNoCounts is body, a digest's, without its owner-counts marker, for a
// test of what the body shows.
func digestNoCounts(body string) string {
	return ownerCountsLineRE.ReplaceAllString(body, "")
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

// ownerMarker is the entries of body's owner-counts marker, a digest's, by
// issue, as its JSON holds them, or nil with no marker.
func ownerMarker(t *testing.T, body string) map[int]map[string]any {
	t.Helper()
	for _, m := range github.ParseMarkers(body) {
		if m.Kind != "owner-counts" {
			continue
		}
		z, err := base64.RawURLEncoding.DecodeString(m.Fields["data"])
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(flate.NewReader(bytes.NewReader(z)))
		if err != nil {
			t.Fatal(err)
		}
		var list []map[string]any
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatal(err)
		}
		entries := map[int]map[string]any{}
		for _, e := range list {
			entries[int(e["n"].(float64))] = e
		}
		return entries
	}
	return nil
}

// ownerClosed runs TestOwnerCountsDigest's story to #2's close: #2's
// hand-off and #3's state error counted, and #2 closed. It returns the
// digest's body as the daemon last wrote it, with its marker holding #2's
// entry.
func ownerClosed(t *testing.T) (*githubtest.Fake, *origin, string) {
	t.Helper()
	f, o := ownerFake(t), newOrigin(t)
	d := digestDaemon(t, f, o, nil)
	for range 3 {
		iterate(t, d)
	}
	digestErrorOn(f, 3, "5")
	f.CloseBy(2, "owner")
	for range 3 {
		iterate(t, d)
	}
	body := f.State().Issues[3].Body
	m := ownerMarker(t, body)
	if !f.State().Issues[1].Closed || !strings.Contains(body, ownerLine("above target: hand-offs 1, state errors 1")) ||
		!reflect.DeepEqual(m[2]["c"], map[string]any{"hand-off": 1.0}) || m[2]["story"] != 1.0 {
		t.Fatalf("after #2's close, the digest =\n%s\nwant #2's hand-off in the story's line and its marker", body)
	}
	return f, o, body
}

// ownerNoRead fails t if a request from the from'th on read issue n, or
// anything of it.
func ownerNoRead(t *testing.T, f *githubtest.Fake, from, n int) {
	t.Helper()
	path := fmt.Sprintf("/issues/%d", n)
	for _, r := range f.Requests()[from:] {
		if r.Path == path || strings.HasPrefix(r.Path, path+"/") {
			t.Errorf("a request read closed #%d: %+v", n, r)
		}
	}
}

// A restart reads every issue's counts back from the owner-counts marker
// of the body the App wrote, so the story's line still counts #2's
// hand-off, though #2 closed before the start and no request reads it:
// the restart writes nothing. #2's entry stands, as no step 1 caches it
// again, and #3's, read back, gives way to its visit's: another state
// error on #3 rewrites the body with both, and the marker keeps #2's.
func TestOwnerCountsRestart(t *testing.T) {
	t.Parallel()
	f, o, want := ownerClosed(t)
	d := digestDaemon(t, f, o, nil)
	from, writes := len(f.Requests()), len(f.Writes())
	iterate(t, d)
	iterate(t, d)
	if got := f.State().Issues[3].Body; got != want || len(digestWrites(f, writes)) != 0 {
		t.Errorf("the restart wrote %q, and the digest =\n%s\nwant nothing, and\n%s", digestWrites(f, writes), got, want)
	}
	ownerQuiet(t, f, d, "after the restart")

	digestErrorOn(f, 3, "6")
	iterate(t, d)
	body := f.State().Issues[3].Body
	m := ownerMarker(t, body)
	if !strings.Contains(body, ownerLine("above target: hand-offs 1, state errors 2")) ||
		!reflect.DeepEqual(m[2]["c"], map[string]any{"hand-off": 1.0}) || !reflect.DeepEqual(m[3]["c"], map[string]any{"state-error": 2.0}) {
		t.Errorf("after #3's second error, the digest =\n%s\nwant #2's hand-off and #3's two errors, in its line and its marker", body)
	}
	ownerNoRead(t, f, from, 2)
}

// A restart on a body someone else edited reads nothing back, the counts
// no more than the items: #2's hand-off, which closed with #2, drops out
// of the story's line and the marker, and the App writes the body again.
func TestOwnerCountsRestartEdited(t *testing.T) {
	t.Parallel()
	f, o, body := ownerClosed(t)
	f.EditBody(4, "owner", body+"\n\nNoted.")
	d := digestDaemon(t, f, o, nil)
	from := len(f.Requests())
	iterate(t, d)
	iterate(t, d)
	got := f.State().Issues[3].Body
	if m := ownerMarker(t, got); !strings.Contains(got, ownerLine("above target: state errors 1")) || m[2] != nil || m[3] == nil {
		t.Errorf("after the restart, the digest =\n%s\nwant #2's hand-off gone from its line and its marker", got)
	}
	ownerNoRead(t, f, from, 2)
}
