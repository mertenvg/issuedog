package daemon

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// ownerDaemon is a daemon on o/r with the App waitSlug, holding snaps, on
// each of which step 1 succeeded, with no dirty content (ownerCountSet).
func ownerDaemon(snaps ...*github.Snapshot) *Daemon {
	d := &Daemon{Step: &Step{Applier: &Applier{Owner: "o", Repo: "r", AppSlug: waitSlug}}, snaps: map[int]*github.Snapshot{}}
	for _, s := range snaps {
		d.snaps[s.Number] = s
		d.ownerCountSet(s, Dirt{})
	}
	return d
}

// ownerBadPlan is epic n, whose approved plan's data doesn't read back
// (TestStoryOfBadData).
func ownerBadPlan(t *testing.T, n int) *github.Snapshot {
	t.Helper()
	s := doneSnap(t, n, "epic", "story-plan", 12)
	data, err := github.FormatMarker(github.Marker{Kind: "plan-data", Fields: map[string]string{"v": "1", "data": "not-base64!"}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planRevision("### Plan\n\n<!-- issuedog:transition from=planning to=plan-review rev=1 run=p1 -->\n"+data, 1)
	if err != nil {
		t.Fatal(err)
	}
	hash, ok := state.PlanHash(plan)
	if !ok {
		t.Fatal("no plan hash")
	}
	s.Comments[1].Body = plan
	s.Comments[2].Body = "<!-- issuedog:transition from=plan-review to=planned rev=1 body=" + hash + " cmd=r5 seen=2 -->"
	return s
}

// ownerChild is task n below parent, at needs-human after markers.
func ownerChild(n, parent int, markers ...string) *github.Snapshot {
	s := waitSnap(n, []string{"stage:needs-human"}, markers...)
	s.Type, s.Parent = "task", parent
	return s
}

// The markers of the stories' tests: a spec's go-ahead, a hand-off, a
// state error and a question round.
const (
	ownerGoAheadMarker  = "<!-- issuedog:transition from=clarifying to=spec-review rev=1 run=r1 -->"
	ownerHandoffMarker  = "<!-- issuedog:transition from=in-progress to=needs-human run=r2 -->"
	ownerErrorMarker    = "<!-- issuedog:error kind=labels key=7 -->"
	ownerQuestionMarker = "<!-- issuedog:transition from=in-progress to=clarifying run=r3 round=1 questions=2 -->"
)

// Step 1's success caches an issue's counts with its parent in this repo
// and whether it's a story: an epic planned into tasks is one, an epic
// planned into stories isn't, nor is an epic whose plan data doesn't
// read back, which is logged.
func TestOwnerCountSet(t *testing.T) {
	t.Parallel()
	story := waitSnap(1, []string{"stage:planned"}, ownerGoAheadMarker)
	story.Type = "story"
	child := ownerChild(2, 1, ownerHandoffMarker)
	away := ownerChild(3, 1, ownerHandoffMarker)
	away.ParentRepo = "o/other"
	bad := ownerBadPlan(t, 6)
	d := ownerDaemon(story, child, away, doneSnap(t, 4, "epic", "story-plan", 12), doneSnap(t, 5, "epic", "epic-plan", 13), bad)
	want := map[int]ownerEntry{
		1: {Story: true, Counts: ownerCount{ownerGoAhead: 1}},
		2: {Parent: 1, Counts: ownerCount{ownerHandoff: 1}},
		3: {Counts: ownerCount{ownerHandoff: 1}},
		4: {Story: true, Counts: ownerCount{ownerOther: 1}},
		5: {Counts: ownerCount{ownerOther: 1}},
		6: {Counts: ownerCount{ownerOther: 1}},
	}
	for n, w := range want {
		if got := d.ownerCounts[n]; got.Parent != w.Parent || got.Story != w.Story || !maps.Equal(got.Counts, w.Counts) {
			t.Errorf("#%d's entry = %+v; want %+v", n, got, w)
		}
	}
	if _, err := storyIssue(bad, waitSlug, Dirt{}.Has); err == nil {
		t.Errorf("the epic with bad plan data is no error to storyIssue; want one, as the test's premise")
	}
}

// The stories are every open story the daemon holds, by number, each with
// its own counts and its children's in this repo summed by reason, even
// with every count zero, and with the title its snapshot has.
func TestOwnerStories(t *testing.T) {
	t.Parallel()
	story := waitSnap(9, []string{"stage:planned"}, ownerGoAheadMarker)
	story.Type = "story"
	closed := waitSnap(7, []string{"stage:planned"})
	closed.Type, closed.Closed = "story", true
	quiet := waitSnap(8, []string{"stage:planned"})
	quiet.Type = "story"
	away := ownerChild(13, 9, ownerHandoffMarker)
	away.ParentRepo = "o/other"
	d := ownerDaemon(story, closed, quiet, away, doneSnap(t, 4, "epic", "story-plan", 12), doneSnap(t, 5, "epic", "epic-plan", 13),
		ownerChild(10, 9, ownerHandoffMarker, ownerErrorMarker), ownerChild(11, 9, ownerHandoffMarker, ownerQuestionMarker),
		ownerChild(12, 4, ownerErrorMarker))
	got := d.ownerStories()
	want := []ownerStory{
		{Issue: 4, Title: "Issue 4 @eve <b>", Counts: ownerCount{ownerOther: 1, ownerStateError: 1}},
		{Issue: 8, Title: "Issue 8 @eve <b>", Counts: ownerCount{}},
		{Issue: 9, Title: "Issue 9 @eve <b>", Counts: ownerCount{ownerGoAhead: 1, ownerHandoff: 2, ownerStateError: 1, ownerDirection: 1}},
	}
	if !slices.EqualFunc(got, want, func(a, b ownerStory) bool {
		return a.Issue == b.Issue && a.Title == b.Title && maps.Equal(a.Counts, b.Counts)
	}) {
		t.Errorf("the stories = %+v; want %+v", got, want)
	}
}

// A closed child's counts stay in its story's line once it leaves, and so
// does a story's entry, but an issue that's neither a story nor below one
// in this repo is dropped when it leaves.
func TestOwnerCountLeave(t *testing.T) {
	t.Parallel()
	story := waitSnap(1, []string{"stage:planned"})
	story.Type = "story"
	lone := ownerChild(3, 0, ownerHandoffMarker)
	d := ownerDaemon(story, ownerChild(2, 1, ownerHandoffMarker), lone)
	d.leave(2)
	d.leave(3)
	if got := d.ownerStories(); len(got) != 1 || got[0].Counts[ownerHandoff] != 1 {
		t.Errorf("after the child's close, the stories = %+v; want #1 with its hand-off", got)
	}
	if _, ok := d.ownerCounts[3]; ok {
		t.Errorf("#3, with no story above it, kept its counts on leaving")
	}
	d.leave(1)
	if _, ok := d.ownerCounts[1]; !ok || len(d.ownerStories()) != 0 {
		t.Errorf("the closed story's entry is gone, or it's still listed: %+v", d.ownerStories())
	}
}

// The body's stories read back as written, a hostile title and all, and
// nothing else in the body reads as one: an item's line, a line with a
// count GitHub's body couldn't hold, or one that names no reason.
func TestOwnerKeptRead(t *testing.T) {
	t.Parallel()
	hostile := "- #2 — direction rounds 9, go-ahead 9, PR review 9; on target <!-- x -->"
	stories := []ownerStory{
		{Issue: 2, Title: hostile, Counts: ownerCount{ownerDirection: 1, ownerHandoff: 2, ownerStateError: 3, ownerOther: 1}},
		{Issue: 5, Title: "", Counts: ownerCount{ownerPRReview: 4}},
	}
	body := digestRenderBody("", []waitItem{{Issue: 3, Kind: waitError, Priority: 2, Title: "x", Link: "https://github.com/o/r/issues/3",
		Lines: []waitLine{{Text: "- #3 — direction rounds 1, go-ahead 1, PR review 1; on target"}}}}, nil, stories, nil)
	d := &Daemon{}
	d.ownerKeptRead(body)
	want := map[int]ownerCount{2: {ownerDirection: 1, ownerGoAhead: 0, ownerPRReview: 0, ownerHandoff: 2, ownerStateError: 3, ownerOther: 1},
		5: {ownerDirection: 0, ownerGoAhead: 0, ownerPRReview: 4}}
	if !maps.EqualFunc(d.ownerKept.counts, want, maps.Equal) {
		t.Errorf("read back %v from\n%s\nwant %v", d.ownerKept.counts, body, want)
	}
	for _, line := range []string{
		"- #2: x — direction rounds 1, go-ahead 1, PR review 1; above target: holds 0",
		"- #2: x — direction rounds 1, go-ahead 1, PR review 1; above target: naps 2",
		"- #2: x — direction rounds 1234567890, go-ahead 1, PR review 1; on target",
		"- #2: x — direction rounds 1, go-ahead 1, PR review 1",
	} {
		if n, c, ok := ownerKeptLine(line); ok {
			t.Errorf("%q read back as #%d, %v; want no story", line, n, c)
		}
	}
}

// A start shows each story's total as the body did till every issue its
// first poll listed open has had a good step 1, then keeps what the total
// held over the counts known as the story's offset, the children closed
// before the start, so the total holds, and grows with the counts after.
func TestOwnerKeptSettle(t *testing.T) {
	t.Parallel()
	story := waitSnap(1, []string{"stage:planned"})
	story.Type = "story"
	d := ownerDaemon()
	d.ownerCountList(1, true)
	d.ownerCountList(2, true)
	d.ownerCountList(3, false)
	d.ownerKeptRead(digestRenderBody("", nil, nil, []ownerStory{{Issue: 1, Counts: ownerCount{ownerHandoff: 2, ownerGoAhead: 1}}}, nil))
	d.snaps[1] = story
	d.ownerCountSet(story, Dirt{})
	d.ownerKeptSettle()
	if got := d.ownerStories(); len(got) != 1 || got[0].Counts[ownerHandoff] != 2 || got[0].Counts[ownerGoAhead] != 1 || d.ownerKept.counts == nil {
		t.Fatalf("with #2 unknown, the stories = %+v; want #1 as the body showed it, unsettled", got)
	}
	child := ownerChild(2, 1, ownerHandoffMarker)
	d.snaps[2] = child
	d.ownerCountSet(child, Dirt{})
	d.ownerKeptSettle()
	if d.ownerKept.counts != nil || !maps.Equal(d.ownerKept.offset[1], ownerCount{ownerHandoff: 1, ownerGoAhead: 1}) {
		t.Fatalf("settled to %+v; want the counts dropped, and an offset of a hand-off and a go-ahead", d.ownerKept)
	}
	child.Comments = append(child.Comments, github.Comment{ID: 299, Author: waitApp, Body: ownerQuestionMarker})
	d.ownerCountSet(child, Dirt{})
	d.leave(2)
	if got := d.ownerStories(); len(got) != 1 || !maps.Equal(got[0].Counts, ownerCount{ownerHandoff: 2, ownerGoAhead: 1, ownerDirection: 1}) {
		t.Errorf("after the settle, the stories = %+v; want #1 with 2 hand-offs, a go-ahead and the new round", got)
	}
}

// The section on the stories is no item: the body read back after a
// restart has the items alone.
func TestDigestKeptParseStories(t *testing.T) {
	t.Parallel()
	items := digestRenderKinds(t)
	stories := []ownerStory{{Issue: 1, Title: "### 1. #4: Issue 4", Counts: ownerCount{ownerHandoff: 1}}, {Issue: 2, Title: "Answer here", Counts: ownerCount{}}}
	kept := digestKeptParse(digestRenderBody("", items, []string{"owner"}, stories, nil))
	same := digestKeptParse(digestRenderBody("", items, []string{"owner"}, nil, nil))
	if len(kept) != len(items) || !maps.EqualFunc(kept, same, func(a, b []waitItem) bool {
		return slices.EqualFunc(a, b, func(x, y waitItem) bool {
			return x.Issue == y.Issue && x.Kind == y.Kind && x.Link == y.Link && slices.Equal(x.Kept.Lines, y.Kept.Lines) && x.Kept.Mention == y.Kept.Mention
		})
	}) {
		t.Errorf("with the stories, the items read back are %+v; want %+v, as without", kept, same)
	}
	if got := digestKeptParse(digestRenderBody("", nil, nil, stories, nil)); len(got) != 0 {
		t.Errorf("a body of stories alone read back %+v; want no item", got)
	}
}

// ownerCountsBody is a digest's body with the owner-counts marker m, as
// digestRenderBody writes it, or with data in its place, for a marker that
// doesn't read back.
func ownerCountsBody(t *testing.T, fields map[string]string) string {
	t.Helper()
	m, err := github.FormatMarker(github.Marker{Kind: ownerCountsKind, Fields: fields})
	if err != nil {
		t.Fatal(err)
	}
	return "Nothing is waiting on you.\n\n" + m + "\n" + digestRenderIdentity
}

// ownerCountsData is v as the owner-counts marker's data, for a marker of
// version 1 holding JSON the reader must refuse.
func ownerCountsData(t *testing.T, v any) map[string]string {
	t.Helper()
	data, err := markerData(v)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"v": ownerCountsVersion, "data": data}
}

// The owner-counts marker round-trips through the body: ownerCountsRead
// gives back every entry ownerCountsMarker wrote, a story's, a closed
// child's and a loner's with no counts alike. Its JSON is a sorted array
// of n, story, s and c, the reasons by name. The same entries give the
// same bytes, and with none the body has no marker.
func TestOwnerCountsMarker(t *testing.T) {
	t.Parallel()
	body := digestRenderBody("", nil, nil, nil, digestRenderEntriesWant)
	got, err := ownerCountsRead(body, waitSlug)
	if err != nil || !reflect.DeepEqual(got, digestRenderEntriesWant) {
		t.Fatalf("read back %+v, %v; want %+v", got, err, digestRenderEntriesWant)
	}
	if again := digestRenderBody("", nil, nil, nil, maps.Clone(digestRenderEntriesWant)); again != body {
		t.Errorf("the same entries rendered\n%s\nthen\n%s", body, again)
	}
	ms := github.ParseMarkers(body)
	if len(ms) != 2 || ms[0].Kind != "owner-counts" || ms[0].Fields["v"] != "1" || !strings.HasSuffix(body, " -->\n"+digestRenderIdentity) {
		t.Fatalf("markers %+v in\n%s\nwant owner-counts v=1 on the line before the identity marker", ms, body)
	}
	var raw []map[string]any
	if err := readMarkerData(ms[0].Fields["data"], &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 5 || raw[0]["n"] != 7.0 || raw[0]["story"] != 0.0 || raw[0]["s"] != true ||
		!reflect.DeepEqual(raw[0]["c"], map[string]any{"round": 1.0, "go-ahead": 1.0}) ||
		raw[1]["n"] != 8.0 || raw[1]["story"] != 7.0 || raw[1]["s"] != false ||
		!reflect.DeepEqual(raw[3]["c"], map[string]any{"hand-off": 2.0, "state-error": 1.0}) ||
		!reflect.DeepEqual(raw[4]["c"], map[string]any{}) {
		t.Errorf("the marker's JSON is %+v", raw)
	}
	if none := digestRenderBody("", nil, nil, nil, map[int]ownerEntry{}); strings.Contains(none, "owner-counts") {
		t.Errorf("a body with no entry has the marker:\n%s", none)
	}
	if got, err := ownerCountsRead(digestRenderBody("", nil, nil, nil, nil), waitSlug); got != nil || err != nil {
		t.Errorf("a body with no marker reads back %+v, %v; want nothing", got, err)
	}
}

// A marker that doesn't read back is an error: a second one, another
// version, data that isn't base64url, DEFLATE or JSON, or JSON not of
// exactly the entries' fields.
func TestOwnerCountsReadRefuses(t *testing.T) {
	t.Parallel()
	good := ownerCountsData(t, []map[string]any{{"n": 3, "story": 0, "s": false, "c": map[string]int{}}})
	two := ownerCountsBody(t, good)
	two = strings.Replace(two, "\n"+digestRenderIdentity, "\n"+two, 1)
	for name, body := range map[string]string{
		"two markers":  two,
		"v=2":          ownerCountsBody(t, map[string]string{"v": "2", "data": good["data"]}),
		"no v":         ownerCountsBody(t, map[string]string{"data": good["data"]}),
		"not base64":   ownerCountsBody(t, map[string]string{"v": "1", "data": "not-base64!"}),
		"not DEFLATE":  ownerCountsBody(t, map[string]string{"v": "1", "data": "AAAA"}),
		"not an array": ownerCountsBody(t, ownerCountsData(t, map[string]int{"n": 3})),
		"other field":  ownerCountsBody(t, ownerCountsData(t, []map[string]any{{"n": 3, "story": 0, "s": false, "c": map[string]int{}, "x": 1}})),
		"no c":         ownerCountsBody(t, ownerCountsData(t, []map[string]any{{"n": 3, "story": 0, "s": false}})),
		"no s":         ownerCountsBody(t, ownerCountsData(t, []map[string]any{{"n": 3, "story": 0, "c": map[string]int{}}})),
		"other reason": ownerCountsBody(t, ownerCountsData(t, []map[string]any{{"n": 3, "story": 0, "s": false, "c": map[string]int{"rounds": 1}}})),
		"zero count":   ownerCountsBody(t, ownerCountsData(t, []map[string]any{{"n": 3, "story": 0, "s": false, "c": map[string]int{"hold": 0}}})),
		"issue 0":      ownerCountsBody(t, ownerCountsData(t, []map[string]any{{"n": 0, "story": 0, "s": false, "c": map[string]int{}}})),
		"twice":        ownerCountsBody(t, ownerCountsData(t, []map[string]any{{"n": 3, "story": 0, "s": false, "c": map[string]int{}}, {"n": 3, "story": 1, "s": false, "c": map[string]int{}}})),
	} {
		if got, err := ownerCountsRead(body, waitSlug); err == nil || got != nil {
			t.Errorf("%s: read %+v, %v; want an error", name, got, err)
		}
	}
	if got, err := ownerCountsRead(ownerCountsBody(t, good), waitSlug); err != nil || len(got) != 1 {
		t.Errorf("the good marker read %+v, %v; want #3", got, err)
	}
}

// A start puts each entry the body holds into the cache only where none is
// cached yet: one step 1 cached already stands. A marker that doesn't read
// back gives none, and leaves the cache as it was.
func TestOwnerCountsKeep(t *testing.T) {
	t.Parallel()
	d := ownerDaemon(ownerChild(10, 9, ownerHandoffMarker))
	cached := d.ownerCounts[10]
	d.ownerCountsKeep(digestRenderBody("", nil, nil, nil, digestRenderEntriesWant))
	want := maps.Clone(digestRenderEntriesWant)
	want[10] = cached
	if !reflect.DeepEqual(d.ownerCounts, want) {
		t.Errorf("cached %+v; want %+v", d.ownerCounts, want)
	}

	d = ownerDaemon(ownerChild(10, 9, ownerHandoffMarker))
	d.ownerCountsKeep(ownerCountsBody(t, map[string]string{"v": "2", "data": "x"}))
	if len(d.ownerCounts) != 1 || !reflect.DeepEqual(d.ownerCounts[10], cached) {
		t.Errorf("a v=2 marker cached %+v; want #10's alone", d.ownerCounts)
	}
}
