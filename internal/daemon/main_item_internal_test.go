package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// A failing main's item on the digest (#936, SPEC §7.5, §9.4), from what
// the daemon holds, at no request: waitFind on the bug filed for it, its
// rank, its name, how it renders and is announced, and mainItemStands.
// main_item_test.go runs it end to end.

// mainItemBug is mainTestBug n at ready, titled, opened at waitT0, with
// an open labels state error.
func mainItemBug(n int) *github.Snapshot {
	return mainTestBug(n, func(s *github.Snapshot) {
		s.Title, s.CreatedAt, s.Labels = "Fix main @eve <b>", waitT0, []string{"priority:p0", "stage:ready", "type:bug"}
		s.Comments = []github.Comment{{ID: 501, Author: waitApp, Body: "Open.\n\n<!-- issuedog:error kind=labels key=0 -->"}}
	})
}

// mainItemLines are the lines of the failing main's item on its bug.
var mainItemLines = []string{
	"`main` fails its checks at `" + failureTestMain + "`, and this bug is its fix.",
	"Every other task with no parent waits for it, with no run and no checks, and it's picked first.",
	"Once a tip of `main` passes its checks, this item goes.",
}

// The bug filed for main's failing tip has one failing main's item, keyed
// main-<n>, naming the tip its origin names and the bug as its fix,
// linking the bug, beside its state error. A closed one has none, and so
// has a person's bug with the same marker, a story branch failure's bug
// and a conflict bug.
func TestWaitFindMain(t *testing.T) {
	t.Parallel()
	items, err := waitFind(waitIn(mainItemBug(5), Dirt{}))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, it := range items {
		keys = append(keys, it.Key)
	}
	if want := []string{"err-5-labels-0", "main-5"}; !slices.Equal(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
	it := items[1]
	if it.Kind != waitMain || it.Issue != 5 || it.Link != "https://github.com/o/r/issues/5" || it.Comment != state.BodyID || it.Priority != 0 || it.Title != "Fix main @eve <b>" {
		t.Errorf("the item = %+v; want a failing main on #5, p0, linking the issue", it)
	}
	if got := waitTexts(it.Lines); !slices.Equal(got, mainItemLines) {
		t.Errorf("lines =\n%q\nwant\n%q", got, mainItemLines)
	}
	for _, l := range it.Lines {
		if l.Copied || l.PR != 0 || l.Hold != nil {
			t.Errorf("line %+v; want the App's own words", l)
		}
	}
	for name, mod := range map[string]func(s *github.Snapshot){
		"a closed one":                 func(s *github.Snapshot) { s.Closed = true },
		"a person's":                   func(s *github.Snapshot) { s.Author = waitOwner },
		"a story branch failure's bug": func(s *github.Snapshot) { s.Body = failureTestOrigin(failureTestTip) },
		"a conflict bug": func(s *github.Snapshot) {
			s.Body = "<!-- issuedog:origin main=" + failureTestMain + " story=#1 tip=" + failureTestTip + " -->"
		},
	} {
		s := mainItemBug(5)
		mod(s)
		items, err := waitFind(waitIn(s, Dirt{}))
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(items, func(it waitItem) bool { return it.Kind == waitMain }) {
			t.Errorf("%s: items %+v; want no failing main", name, items)
		}
	}
}

// A failing main ranks right after a state error, and before every other
// kind, whatever their priorities, and is named for the owner.
func TestWaitMainRank(t *testing.T) {
	t.Parallel()
	items := []waitItem{
		{Issue: 3, Kind: waitHold, Key: "hold-3-c1", Priority: 0, Created: waitT0},
		{Issue: 4, Kind: waitApproval, Key: "rev-4-1", Priority: 0, Created: waitT0, Comment: 1},
		{Issue: 5, Kind: waitMain, Key: "main-5", Priority: 3, Created: waitT0},
		{Issue: 6, Kind: waitError, Key: "err-6-labels-0", Priority: 3, Created: waitT0, Comment: 1},
	}
	snaps := map[int]*github.Snapshot{}
	for _, it := range items {
		snaps[it.Issue] = &github.Snapshot{Number: it.Issue}
	}
	waitRank(items, snaps)
	var keys []string
	for _, it := range items {
		keys = append(keys, it.Key)
	}
	if want := []string{"err-6-labels-0", "main-5", "hold-3-c1", "rev-4-1"}; !slices.Equal(keys, want) {
		t.Errorf("ranked %v; want %v", keys, want)
	}
	if waitMain.String() != "main" || waitKeyPrefix[waitMain] != "main" || digestRenderKindName(waitMain) != "Failing main" {
		t.Errorf("a failing main's name is %q, its key prefix %q, and its kind's name %q; want main, main and Failing main",
			waitMain, waitKeyPrefix[waitMain], digestRenderKindName(waitMain))
	}
	if k, ok := digestKeptKind("Failing main"); !ok || k != waitMain {
		t.Errorf("digestKeptKind(Failing main) = %s, %t; want main", k, ok)
	}
}

// A failing main's item renders in the digest's body with its kind, its
// lines and its link, its title escaped, and is announced once, by its
// key, with the mention, its title escaped too.
func TestWaitMainRender(t *testing.T) {
	t.Parallel()
	items, err := waitFind(waitIn(mainItemBug(5), Dirt{}))
	if err != nil {
		t.Fatal(err)
	}
	it := items[1]
	it.Unblocks = 1
	want := "### 1. #5: Fix main @\u200beve &lt;b>\n\n**Failing main**, priority p0, unblocks 1 open issue (itself included)\n\n- " +
		strings.Join(mainItemLines, "\n- ") + "\n- Answer here: https://github.com/o/r/issues/5"
	if got := digestRenderItem(1, it); got != want {
		t.Errorf("digestRenderItem =\n%s\nwant\n%s", got, want)
	}
	if fresh := digestRenderNew([]waitItem{it}, map[string]bool{"main-5": true}); len(fresh) != 0 {
		t.Errorf("an announced failing main is new again: %+v", fresh)
	}
	news, err := digestRenderNews(digestRenderNew([]waitItem{it}, nil), []string{"owner"})
	if err != nil {
		t.Fatal(err)
	}
	wantNews := "New on the digest, waiting on you:\n\n" +
		"- **Failing main** on #5: Fix main @\u200beve &lt;b>. Answer here: https://github.com/o/r/issues/5\n\n" +
		"cc @owner\n\n<!-- issuedog:digest-new items=main-5 -->"
	if news != wantNews {
		t.Errorf("digestRenderNews =\n%s\nwant\n%s", news, wantNews)
	}
}

// The digest and assignment keep a failing main's item while main's tip
// is judged failure, or isn't judged yet, as on a restart's first pass,
// and drop it once a tip of main is judged success, leaving the bug's
// other items as they are.
func TestMainItemStands(t *testing.T) {
	t.Parallel()
	bug := mainItemBug(5)
	items, err := waitFind(waitIn(bug, Dirt{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		conclusion string
		want       []string
	}{
		{checkFailure, []string{"err-5-labels-0", "main-5"}},
		{"", []string{"err-5-labels-0", "main-5"}},
		{"success", []string{"err-5-labels-0"}},
	} {
		d := mainTestDaemon(tt.conclusion, bug)
		d.digestCache = map[int][]waitItem{5: items}
		var keys []string
		for _, it := range d.digestCacheOf(5) {
			keys = append(keys, it.Key)
		}
		if !slices.Equal(keys, tt.want) {
			t.Errorf("main judged %q: the items that stand are %v; want %v", tt.conclusion, keys, tt.want)
		}
	}
}
