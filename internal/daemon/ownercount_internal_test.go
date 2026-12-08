package daemon

import (
	"maps"
	"slices"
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
		Lines: []waitLine{{Text: "- #3 — direction rounds 1, go-ahead 1, PR review 1; on target"}}}}, nil, stories)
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
	d.ownerKeptRead(digestRenderBody("", nil, nil, []ownerStory{{Issue: 1, Counts: ownerCount{ownerHandoff: 2, ownerGoAhead: 1}}}))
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
	kept := digestKeptParse(digestRenderBody("", items, []string{"owner"}, stories))
	same := digestKeptParse(digestRenderBody("", items, []string{"owner"}, nil))
	if len(kept) != len(items) || !maps.EqualFunc(kept, same, func(a, b []waitItem) bool {
		return slices.EqualFunc(a, b, func(x, y waitItem) bool {
			return x.Issue == y.Issue && x.Kind == y.Kind && x.Link == y.Link && slices.Equal(x.Kept.Lines, y.Kept.Lines) && x.Kept.Mention == y.Kept.Mention
		})
	}) {
		t.Errorf("with the stories, the items read back are %+v; want %+v, as without", kept, same)
	}
	if got := digestKeptParse(digestRenderBody("", nil, nil, stories)); len(got) != 0 {
		t.Errorf("a body of stories alone read back %+v; want no item", got)
	}
}
