package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
)

// storyBlocksChild is story n under epic 60, the child of item id of its
// plan by the App's origin marker.
func storyBlocksChild(n int, id string) *github.Snapshot {
	return &github.Snapshot{Number: n, Title: "Story " + id, Type: "story", Parent: 60, Author: waitApp,
		Body: "The story.\n\n<!-- issuedog:origin plan=#60 rev=1 item=" + id + " -->"}
}

// A story's blocks count (SPEC §8.1) is the open children of its parent's
// approved plan that depend on it, directly or through other open
// children, each once, as the plan's graph has them: in epic 60's plan, S2
// and S3 depend on S1, S4 on S3, and S5 on nothing. A closed child, or one
// no snapshot holds, is neither counted nor walked through. A story with
// no parent, or whose parent's snapshot is closed, counts 0, and so does one whose parent's plan data doesn't
// read back, which is logged at debug. It makes no request. It reads logr,
// so it isn't parallel.
func TestStoryBlocks(t *testing.T) {
	plan := planBody{Kind: planStories, Items: []planItem{
		{ID: "S1", Title: "One"},
		{ID: "S2", Title: "Two", DependsOn: []string{"S1"}},
		{ID: "S3", Title: "Three", DependsOn: []string{"S1"}},
		{ID: "S4", Title: "Four", DependsOn: []string{"S3"}},
		{ID: "S5", Title: "Five"},
	}}
	f := githubtest.New(t, "o/r", waitSlug)
	ctx := context.Background()
	newDaemon := func(snaps ...*github.Snapshot) *Daemon {
		d := &Daemon{Step: &Step{Applier: &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: waitSlug}},
			snaps: map[int]*github.Snapshot{}}
		for _, s := range snaps {
			d.snaps[s.Number] = s
		}
		return d
	}
	epic := planSnap(t, 60, "epic", plan)
	children := map[string]*github.Snapshot{}
	for i, id := range []string{"S1", "S2", "S3", "S4", "S5"} {
		children[id] = storyBlocksChild(61+i, id)
	}
	all := []*github.Snapshot{epic, children["S1"], children["S2"], children["S3"], children["S4"], children["S5"]}
	closedS3 := storyBlocksChild(63, "S3")
	closedS3.Closed = true
	closedEpic := planSnap(t, 60, "epic", plan)
	closedEpic.Closed = true
	from := len(f.Requests())
	for _, tc := range []struct {
		name  string
		d     *Daemon
		story *github.Snapshot
		want  int
	}{
		{"S1, which S2, S3 and through S3 S4 depend on", newDaemon(all...), children["S1"], 3},
		{"S3, which S4 depends on", newDaemon(all...), children["S3"], 1},
		{"S4, which nothing depends on", newDaemon(all...), children["S4"], 0},
		{"S5, which nothing depends on", newDaemon(all...), children["S5"], 0},
		{"S1 with no snapshot of S3", newDaemon(epic, children["S1"], children["S2"], children["S4"], children["S5"]), children["S1"], 1},
		{"S1 with S3 closed", newDaemon(epic, children["S1"], children["S2"], closedS3, children["S4"], children["S5"]), children["S1"], 1},
		{"a story with no parent", newDaemon(all...), &github.Snapshot{Number: 70, Type: "story"}, 0},
		{"S1 under an epic whose snapshot is closed", newDaemon(closedEpic, children["S1"], children["S2"], children["S3"], children["S4"], children["S5"]), children["S1"], 0},
		{"a story whose parent no snapshot holds", newDaemon(children["S1"], children["S2"]), children["S1"], 0},
		{"a story of no item", newDaemon(all...), &github.Snapshot{Number: 71, Type: "story", Parent: 60, Body: "No origin."}, 0},
	} {
		got, err := tc.d.storyBlocks(ctx, tc.story)
		if err != nil || got != tc.want {
			t.Errorf("%s: storyBlocks gave %d, %v; want %d", tc.name, got, err, tc.want)
		}
	}
	bad := pickBadEpic(t, 60)
	stop := logtest.Capture(t, logr.D)
	got, err := newDaemon(bad, children["S1"], children["S2"]).storyBlocks(ctx, children["S1"])
	logs := stop()
	if err != nil || got != 0 {
		t.Errorf("an epic whose plan data doesn't read back: storyBlocks gave %d, %v; want 0, no error", got, err)
	}
	if !strings.Contains(logs, "o/r#61 blocks no story by its plan, as its parent's plan doesn't read back") {
		t.Errorf("the unreadable plan wasn't logged at debug, in\n%s", logs)
	}
	if reqs := f.Requests()[from:]; len(reqs) != 0 {
		t.Errorf("storyBlocks sent %+v; want no request", reqs)
	}
}
