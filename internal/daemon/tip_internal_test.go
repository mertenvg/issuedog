package daemon

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/workspace"
)

// A pass forgets what the daemon remembers of each closed story and task
// (Runs.pruneClosed): its log keys and its round's kept failures by issue
// number, and its branch's tip as judged, merged onto and backed off. An
// open one's stay, and so does a branch of no issue.
func TestPruneClosed(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	f.SetPermission("owner", "admin")
	closedStory := f.AddIssue("owner", "Closed story", "")
	openStory := f.AddIssue("owner", "Open story", "")
	closedTask := f.AddIssue("owner", "Closed task", "")
	openTask := f.AddIssue("owner", "Open task", "")
	f.Close(closedStory)
	f.Close(closedTask)
	gate, err := agent.NewGate("x")
	if err != nil {
		t.Fatal(err)
	}
	st := &Step{Applier: &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}, Trust: ownerOnly{}}
	d := &Daemon{Step: st, Clone: repo.New(filepath.Join(t.TempDir(), "none"), filepath.Join(t.TempDir(), "r.git")), Config: config.Defaults()}
	r := &Runs{Daemon: d, Runner: &agent.Runner{StateDir: t.TempDir()}, Gate: gate,
		Workspace: &workspace.Workspace{RunsDir: t.TempDir(), ContextDir: t.TempDir()}}
	d.Work = r.Work

	keys := func(ns ...int) map[int]string {
		m := map[int]string{}
		for _, n := range ns {
			m[n] = "key"
		}
		return m
	}
	d.storyWarned = keys(closedStory, openStory, closedTask, openTask)
	d.prMergeLogged = keys(closedTask, openTask)
	r.startWaited = keys(closedTask, openTask)
	r.pickLogged = keys(closedStory, openStory)
	r.kept = map[int]keptFailures{closedTask: {Key: "in-progress-1"}, openTask: {Key: "in-progress-1"}}
	closedBranch, openBranch, other := "issuedog/1-closed-story", "issuedog/2-open-story", "feature/1-x"
	d.tips = map[string]tipJudged{closedBranch: {Tip: "a"}, openBranch: {Tip: "b"}, other: {Tip: "c"}}
	d.tipsMerged = map[string]string{closedBranch: "a", openBranch: "b"}
	d.tipFailed = map[string]tipFailure{closedBranch: {Tip: "a", At: time.Now()}, openBranch: {Tip: "b", At: time.Now()}}

	if err := d.Iterate(context.Background()); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		got, want []int
	}{
		"storyWarned":   {slices.Sorted(maps.Keys(d.storyWarned)), []int{openStory, openTask}},
		"prMergeLogged": {slices.Sorted(maps.Keys(d.prMergeLogged)), []int{openTask}},
		"startWaited":   {slices.Sorted(maps.Keys(r.startWaited)), []int{openTask}},
		"pickLogged":    {slices.Sorted(maps.Keys(r.pickLogged)), []int{openStory}},
		"kept":          {slices.Sorted(maps.Keys(r.kept)), []int{openTask}},
	} {
		if !slices.Equal(tc.got, tc.want) {
			t.Errorf("after the pass, %s holds %v; want %v", name, tc.got, tc.want)
		}
	}
	for name, got := range map[string][]string{
		"tips":       slices.Sorted(maps.Keys(d.tips)),
		"tipsMerged": slices.Sorted(maps.Keys(d.tipsMerged)),
		"tipFailed":  slices.Sorted(maps.Keys(d.tipFailed)),
	} {
		want := []string{openBranch}
		if name == "tips" {
			want = []string{other, openBranch}
		}
		if !slices.Equal(got, want) {
			t.Errorf("after the pass, %s holds %q; want %q", name, got, want)
		}
	}
}

// branchIssue reads the issue from a branch with its prefix, issuedog/<n>-,
// and no other.
func TestBranchIssue(t *testing.T) {
	t.Parallel()
	for branch, want := range map[string]int{"issuedog/12-quote-expiry": 12, "issuedog/7-": 7} {
		if n, ok := branchIssue(branch); !ok || n != want {
			t.Errorf("branchIssue(%q) = %d, %t; want %d", branch, n, ok, want)
		}
	}
	for _, branch := range []string{"main", "issuedog/12", "issuedog/x-y", "issuedog/0-z", "other/12-x", "issuedog/-1-x"} {
		if n, ok := branchIssue(branch); ok {
			t.Errorf("branchIssue(%q) = %d; want none", branch, n)
		}
	}
}

// A tip whose checks failed is backed off for tipBackoff, by the clock
// it's given, and then no more; a new tip on the branch isn't, nor is
// another branch's; and a judgment of the tip ends the back-off.
func TestTipBackedOff(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := &Daemon{}
	d.tipFail("issuedog/1-a", "a", t0)
	for _, tc := range []struct {
		branch, tip string
		at          time.Duration
		want        bool
	}{
		{"issuedog/1-a", "a", 0, true},
		{"issuedog/1-a", "a", tipBackoff - time.Second, true},
		{"issuedog/2-b", "a", time.Minute, false},
		{"issuedog/1-a", "a", tipBackoff, false},
	} {
		if at, got := d.tipBackedOff(tc.branch, tc.tip, t0.Add(tc.at)); got != tc.want || got && !at.Equal(t0) {
			t.Errorf("tipBackedOff(%s, %s) %s on = %s, %t; want %t", tc.branch, tc.tip, tc.at, at, got, tc.want)
		}
	}
	if _, ok := d.tipFailed["issuedog/1-a"]; ok {
		t.Errorf("after the back-off ended, tipFailed = %+v; want it forgotten", d.tipFailed)
	}

	d.tipFail("issuedog/1-a", "a", t0)
	if _, got := d.tipBackedOff("issuedog/1-a", "b", t0.Add(time.Minute)); got {
		t.Error("a new tip is backed off; want it checked")
	}
	if _, got := d.tipBackedOff("issuedog/1-a", "a", t0.Add(2*time.Minute)); got {
		t.Error("the old tip is backed off after a new one; want it forgotten")
	}

	d.tipFail("issuedog/1-a", "a", t0)
	d.tipJudge("issuedog/1-a", "a", checkSuccess)
	if _, got := d.tipBackedOff("issuedog/1-a", "a", t0.Add(time.Minute)); got || len(d.tipFailed) != 0 {
		t.Errorf("after a judgment, the tip is backed off: %t, tipFailed = %+v; want neither", got, d.tipFailed)
	}
}
