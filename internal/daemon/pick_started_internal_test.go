package daemon

import (
	"context"
	"maps"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// The pick's started story (SPEC §8.1), story 7, from the bare clone as
// the last sync left it and what the poll kept: one with its branch, or
// two by its prefix, is started; one with neither is started once a child
// was listed closed under it, and not under another story; and one with
// no branch and no child listed closed isn't. Another story's branch,
// whose number starts with 7, isn't its.
func TestStoryStarted(t *testing.T) {
	t.Parallel()
	story := &github.Snapshot{Number: 7, Title: "A story", Type: "story"}
	for _, tc := range []struct {
		name         string
		branches     []string
		closedParent map[int]int
		want         bool
	}{
		{"its branch", []string{"issuedog/7-a-story"}, nil, true},
		{"its branch by an old title", []string{"issuedog/7-old-title"}, nil, true},
		{"two branches by its prefix", []string{"issuedog/7-a-story", "issuedog/7-old-title"}, nil, true},
		{"a child listed closed", []string{"issuedog/70-other"}, map[int]int{12: 0, 13: 7}, true},
		{"a child of another story listed closed", []string{"issuedog/70-other"}, map[int]int{12: 0, 13: 70}, false},
		{"neither", []string{"issuedog/70-other", "feature/7-a-story"}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clone, _ := branchRemote(t, tc.branches...)
			d := &Daemon{Clone: clone, closedParent: tc.closedParent}
			got, err := d.storyStarted(context.Background(), story)
			if err != nil || got != tc.want {
				t.Errorf("storyStarted = %t, %v; want %t", got, err, tc.want)
			}
		})
	}
}

// The poll keeps each issue it lists closed with the parent the listing
// names, or 0 with none (Daemon.closedParent), and drops it when it lists
// it open again, so story 1 counts as started while its child is listed
// closed, and stops once the child is reopened and no other is closed.
// Judging that makes no request beyond the poll's.
func TestPollClosedParent(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	story := f.AddIssue("owner", "A story", "")
	child := f.AddIssue("owner", "A child", "")
	f.SetParent(child, story)
	orphan := f.AddIssue("owner", "No parent", "")
	f.Close(orphan)
	clone, _ := branchRemote(t, "issuedog/10-other")
	d := &Daemon{Step: &Step{Applier: &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}},
		Clone: clone, stale: map[int]bool{}}
	snap := &github.Snapshot{Number: story, Title: "A story", Type: "story"}
	ctx := context.Background()
	check := func(when string, want map[int]int, started bool) {
		t.Helper()
		if err := d.poll(ctx); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(d.closedParent, want) {
			t.Errorf("%s, closedParent = %v; want %v", when, d.closedParent, want)
		}
		before := len(f.Requests())
		got, err := d.storyStarted(ctx, snap)
		if err != nil || got != started {
			t.Errorf("%s, storyStarted = %t, %v; want %t", when, got, err, started)
		}
		if n := len(f.Requests()) - before; n != 0 {
			t.Errorf("%s, storyStarted made %d requests; want none", when, n)
		}
	}
	check("with the child open", map[int]int{orphan: 0}, false)
	f.Close(child)
	check("with the child closed", map[int]int{orphan: 0, child: story}, true)
	f.Reopen(child)
	check("with the child open again", map[int]int{orphan: 0}, false)
}
