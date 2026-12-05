package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
)

// A finished story's item after story verification (SPEC §9.4, §10.3):
// before any verdict it waits for the daemon's story verification, after a
// pass on a branch with commits main lacks it waits for its PR to main,
// and a findings verdict's open tasks keep it out (digestDoneStands).

// doneVerdictTip is the story branch's tip a verdict names.
var doneVerdictTip = strings.Repeat("ab", 20)

// doneVerdict adds the App's comment on a story verifier run's verdict to
// s, built as the story verifier's apply builds it (renderStoryVerdict,
// storyVerdictEnding, storyVerifyMarker, storyVerdictMarkers), on
// doneVerdictTip with the sub-issue list children, by author.
func doneVerdict(t *testing.T, s *github.Snapshot, author github.Author, verdict, children string) {
	t.Helper()
	out := storyVerifierOutput{Verdict: verdict, Notes: "It holds.", TitleType: "feat"}
	if verdict == verdictFindings {
		out.TitleType, out.Findings = "", []storyFinding{{Title: "Quotes never expire", Criterion: "Quotes expire", Class: "regression", Scope: "booking", Detail: "They don't."}}
	}
	p := storyPass{Tip: doneVerdictTip, Branch: "issuedog/30-quotes", Children: children}
	ms, err := storyVerdictMarkers(out)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := markerLines(append([]github.Marker{storyVerifyMarker(out, "sv1", p, nil)}, ms...))
	if err != nil {
		t.Fatal(err)
	}
	body := renderStoryVerdict(p.Tip, p.Branch, out) + "\n\n"
	if ending := storyVerdictEnding(out, false); ending != "" {
		body += ending + "\n\n"
	}
	id := s.Number*100 + len(s.Comments) + 1
	s.Comments = append(s.Comments, github.Comment{ID: int64(id), Author: author, Body: body + lines})
}

// donePassedWant is the first line of a finished story whose latest
// verdict is a pass on doneVerdictTip.
var donePassedWant = "Every child of this story is closed, and story verification passed on `" + doneVerdictTip +
	"`, the tip of its story branch, so it waits for its PR to `main`. issuedog doesn't open that PR yet: open it by hand, and close this story once it merges."

// The item's first line follows the story's latest clean verdict: with
// none, or with findings latest, it waits for story verification, which
// the daemon runs, and never says it runs by hand; with a pass latest, it
// names the tip and waits for the story's PR. A pass someone else posted
// isn't the App's, so it counts for nothing. The children line stays.
func TestWaitFindDoneVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		verdicts []string
		someone  bool
		want     string
	}{
		{"no verdict", nil, false, doneLinesWant[0]},
		{"a pass", []string{verdictPass}, false, donePassedWant},
		{"findings", []string{verdictFindings}, false, doneLinesWant[0]},
		{"findings, then a pass", []string{verdictFindings, verdictPass}, false, donePassedWant},
		{"a pass, then findings", []string{verdictPass, verdictFindings}, false, doneLinesWant[0]},
		{"someone else's pass", []string{verdictPass}, true, doneLinesWant[0]},
	} {
		s := doneSnap(t, 30, "story", "story-plan", 12, 13)
		for _, v := range tc.verdicts {
			author := waitApp
			if tc.someone {
				author = waitOwner
			}
			doneVerdict(t, s, author, v, "12,13,14")
		}
		got := waitFindOne(t, waitIn(s, Dirt{}))
		if got.Kind != waitDone || got.Key != "done-30" || len(got.Lines) != 2 || got.Lines[0].Text != tc.want || got.Lines[1].Text != doneLinesWant[1] {
			t.Errorf("%s: got %s %s %q; want done-30 with %q and %q", tc.name, got.Kind, got.Key, waitTexts(got.Lines), tc.want, doneLinesWant[1])
		}
		if strings.Contains(got.Lines[0].Text, "by hand for now") {
			t.Errorf("%s: %q still says story verification runs by hand", tc.name, got.Lines[0].Text)
		}
	}
}

// The digest renders a finished story after a pass on its branch's tip as
// waiting for its PR, against the done-passed golden.
func TestWaitDoneDigestPassedGolden(t *testing.T) {
	t.Parallel()
	s := doneSnap(t, 50, "story", "story-plan", 12, 13)
	s.Title = "Quotes expire @eve <b>[x](https://evil.example)</b>"
	doneVerdict(t, s, waitApp, verdictPass, "12,13")
	items, err := waitFind(waitIn(s, Dirt{}))
	if err != nil {
		t.Fatal(err)
	}
	body := digestRenderBody("", items)
	digestRenderGolden(t, "done-passed", body)
	digestRenderCheck(t, body)
}

// After findings, the tasks filed for them below the story keep its item
// out while one is open, whatever its verdict says, and once they're all
// listed closed, it's back, waiting for story verification again.
func TestDigestDoneFindingsOpen(t *testing.T) {
	t.Parallel()
	s := doneSnap(t, 30, "story", "story-plan", 12, 13)
	doneVerdict(t, s, waitApp, verdictFindings, "12,13")
	items, err := waitFind(waitIn(s, Dirt{}))
	if err != nil {
		t.Fatal(err)
	}
	d := doneStoryDaemon(12, 13)
	d.digestCache[30] = items
	d.snaps[80] = &github.Snapshot{Number: 80, Parent: 30}
	if got := doneKeys(d.digestCacheRanked()); slices.Contains(got, "done-30") {
		t.Errorf("with the findings task #80 open, the digest lists %q; want no done-30", got)
	}
	d.snaps[80].Closed, d.closedListed[80] = true, true
	got := d.digestCacheOf(30)
	if len(got) != 1 || got[0].Key != "done-30" || got[0].Lines[0].Text != doneLinesWant[0] {
		t.Errorf("with #80 listed closed, #30's items are %+v; want done-30 waiting for story verification", got)
	}
}
