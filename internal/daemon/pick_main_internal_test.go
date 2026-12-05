package daemon

import (
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/logtest"
)

// What holds the pick and step 2's merge of main while main's tip is
// judged failure (SPEC §7.5, §8.1), from what the daemon holds, at no
// request: mainBugHeld, mainAside, pickAside and workerFree past a holder,
// and pickMainHeld. pick_main_test.go runs them end to end.

// mainTestBug is bug n, with no parent, filed by the App for main's
// failing tip failureTestMain, then changed by mod.
func mainTestBug(n int, mod func(s *github.Snapshot)) *github.Snapshot {
	s := &github.Snapshot{Number: n, Author: github.Author{Login: "issuedog[bot]", Type: "Bot"},
		Body: "Fix main.\n\n<!-- issuedog:origin main=" + failureTestMain + " -->", Type: "bug"}
	if mod != nil {
		mod(s)
	}
	return s
}

// mainTestDaemon is a Daemon holding snaps, by number, with main's tip
// judged with conclusion, or not judged for "".
func mainTestDaemon(conclusion string, snaps ...*github.Snapshot) *Daemon {
	d := &Daemon{Step: &Step{Applier: &Applier{Owner: "o", Repo: "r", AppSlug: "issuedog"}}, snaps: map[int]*github.Snapshot{}}
	for _, s := range snaps {
		d.snaps[s.Number] = s
	}
	if conclusion != "" {
		d.mainTip = tipJudged{Tip: failureTestMain, Conclusion: conclusion}
	}
	return d
}

// A bug filed for main's failure is an open bug with no parent whose App
// origin names main's failing tip, whatever its type's case. A closed one,
// one with a parent, a task, a story branch failure's bug, a conflict
// bug, and a person's bug with the same marker aren't.
func TestMainBugHeld(t *testing.T) {
	t.Parallel()
	d := mainTestDaemon("")
	for _, tt := range []struct {
		name string
		s    *github.Snapshot
		want bool
	}{
		{"main's bug", mainTestBug(5, nil), true},
		{"a Bug", mainTestBug(5, func(s *github.Snapshot) { s.Type = "Bug" }), true},
		{"a closed one", mainTestBug(5, func(s *github.Snapshot) { s.Closed = true }), false},
		{"one with a parent", mainTestBug(5, func(s *github.Snapshot) { s.Parent = 1 }), false},
		{"a task", mainTestBug(5, func(s *github.Snapshot) { s.Type = "task" }), false},
		{"a story branch failure's bug", mainTestBug(5, func(s *github.Snapshot) { s.Body = failureTestOrigin(failureTestTip) }), false},
		{"a conflict bug", mainTestBug(5, func(s *github.Snapshot) {
			s.Body = "<!-- issuedog:origin main=" + failureTestMain + " story=#1 tip=" + failureTestTip + " -->"
		}), false},
		{"a person's", mainTestBug(5, func(s *github.Snapshot) { s.Author = github.Author{Login: "owner", Type: "User"} }), false},
		{"none", nil, false},
	} {
		if got := d.mainBugHeld(tt.s); got != tt.want {
			t.Errorf("%s: mainBugHeld = %t; want %t", tt.name, got, tt.want)
		}
	}
}

// While main's tip is judged failure, a task with no parent holding the
// worker steps aside for main's bug, and for nothing else: not for a
// closed bug, a task, or a story branch failure's bug; and neither does a
// task in a story, main's bug itself, or another bug of main's. Once
// main's tip is judged success, or before it's judged, nothing steps
// aside for main's bug (SPEC §8.1's One task at a time).
func TestMainAside(t *testing.T) {
	t.Parallel()
	holder := &github.Snapshot{Number: 2, Type: "task", Labels: []string{"stage:in-progress"}}
	for _, tt := range []struct {
		name          string
		conclusion    string
		holder, taker *github.Snapshot
		want          bool
	}{
		{"a task with no parent, for main's bug", checkFailure, holder, mainTestBug(5, nil), true},
		{"a task with no parent, for a closed bug", checkFailure, holder, mainTestBug(5, func(s *github.Snapshot) { s.Closed = true }), false},
		{"a task with no parent, for a task", checkFailure, holder, &github.Snapshot{Number: 5, Type: "task"}, false},
		{"a task with no parent, for a story branch failure's bug", checkFailure, holder,
			mainTestBug(5, func(s *github.Snapshot) { s.Parent, s.Body = 1, failureTestOrigin(failureTestTip) }), false},
		{"a task in a story, for main's bug", checkFailure, &github.Snapshot{Number: 2, Type: "task", Parent: 1}, mainTestBug(5, nil), false},
		{"main's bug, for itself", checkFailure, mainTestBug(5, nil), mainTestBug(5, nil), false},
		{"another bug of main's, for main's bug", checkFailure, mainTestBug(4, nil), mainTestBug(5, nil), false},
		{"a task with no parent, with main passing", checkSuccess, holder, mainTestBug(5, nil), false},
		{"a task with no parent, with main not judged", "", holder, mainTestBug(5, nil), false},
		{"a task with no parent, for none", checkFailure, holder, nil, false},
	} {
		d := mainTestDaemon(tt.conclusion)
		if got := d.mainAside(tt.holder, tt.taker); got != tt.want {
			t.Errorf("%s: mainAside = %t; want %t", tt.name, got, tt.want)
		}
	}
}

// While main's tip is judged failure, the worker is free for main's bug
// while only a task with no parent holds it, at in-progress or verifying,
// and for no other task, nor while a task in a story holds it, and the
// pick takes only that bug past the holder (pickAside). Once main's tip
// is judged success, the holder holds it for the bug too.
func TestWorkerFreeForMainBug(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"stage:in-progress", "stage:verifying"} {
		holder := &github.Snapshot{Number: 2, Type: "task", Labels: []string{stage}}
		bug := mainTestBug(5, func(s *github.Snapshot) { s.Labels = []string{"stage:pr-open"} })
		other := &github.Snapshot{Number: 6, Type: "task", Labels: []string{"stage:pr-open"}}
		d := mainTestDaemon(checkFailure, holder, bug, other)
		if free, why := d.workerFree(5); !free || why != "" {
			t.Errorf("%s: workerFree for main's bug = %t, %q; want free", stage, free, why)
		}
		if free, why := d.workerFree(6); free || why != "#2, at "+stage+", holds it" {
			t.Errorf("%s: workerFree for another task = %t, %q; want #2 holding it", stage, free, why)
		}
		r := &Runs{Daemon: d}
		if !r.pickAside([]*github.Snapshot{holder}, bug) || r.pickAside([]*github.Snapshot{holder}, other) {
			t.Errorf("%s: pickAside past #2 = %t for main's bug, and %t for another task; want true, false",
				stage, r.pickAside([]*github.Snapshot{holder}, bug), r.pickAside([]*github.Snapshot{holder}, other))
		}
		inStory := &github.Snapshot{Number: 3, Type: "task", Parent: 1, Labels: []string{stage}}
		if r.pickAside([]*github.Snapshot{inStory}, bug) {
			t.Errorf("%s: pickAside past a task in a story = true for main's bug; want false", stage)
		}
		d.mainTip.Conclusion = checkSuccess
		if free, _ := d.workerFree(5); free || r.pickAside([]*github.Snapshot{holder}, bug) {
			t.Errorf("%s: with main passing, workerFree for main's bug = %t, and pickAside past #2 %t; want false, false",
				stage, free, r.pickAside([]*github.Snapshot{holder}, bug))
		}
	}
}

// While main's tip is judged failure, the pick holds a ready task with no
// parent, logged once a failing tip across passes, not every pass, and
// again for a new failing tip, but not main's bug, nor a task in a story.
// With main's tip judged success, or not judged, it holds nothing. It
// reads logr, so it isn't parallel.
func TestPickMainHeld(t *testing.T) {
	task := &github.Snapshot{Number: 2, Type: "task"}
	for _, conclusion := range []string{"", checkSuccess} {
		r := &Runs{Daemon: mainTestDaemon(conclusion)}
		if r.pickMainHeld(task) {
			t.Errorf("main judged %q: pickMainHeld = true; want false", conclusion)
		}
	}
	r := &Runs{Daemon: mainTestDaemon(checkFailure)}
	if r.pickMainHeld(mainTestBug(5, nil)) || r.pickMainHeld(&github.Snapshot{Number: 3, Type: "task", Parent: 1}) {
		t.Errorf("pickMainHeld for main's bug = %t, and for a task in a story %t; want false, false",
			r.pickMainHeld(mainTestBug(5, nil)), r.pickMainHeld(&github.Snapshot{Number: 3, Type: "task", Parent: 1}))
	}
	stop := logtest.Capture(t, logr.I)
	for range 3 {
		if !r.pickMainHeld(task) {
			t.Error("pickMainHeld for a task with no parent = false; want true")
		}
	}
	next := strings.Repeat("e", 40)
	r.Daemon.mainTip.Tip = next
	r.pickMainHeld(task)
	logs := stop()
	for _, tip := range []string{failureTestMain, next} {
		if got := strings.Count(logs, "o/r: no task with no parent but main's bug is picked, as main's tip "+tip+" fails its checks"); got != 1 {
			t.Errorf("the hold on %s was logged %d times; want once, in\n%s", tip, got, logs)
		}
	}
}

// While main's tip is judged failure, a task with no parent waits on main,
// naming the tip, but main's bug doesn't, nor does a task in a story. Once
// main's tip is judged success, or before it's judged, nothing waits.
func TestMainWait(t *testing.T) {
	t.Parallel()
	task := &github.Snapshot{Number: 2, Type: "task"}
	story := &github.Snapshot{Number: 3, Type: "task", Parent: 1}
	why := "main's tip " + failureTestMain + " fails its checks"
	for _, tt := range []struct {
		name       string
		conclusion string
		s          *github.Snapshot
		want       string
	}{
		{"a task with no parent", checkFailure, task, why},
		{"main's bug", checkFailure, mainTestBug(5, nil), ""},
		{"a closed bug of main's", checkFailure, mainTestBug(5, func(s *github.Snapshot) { s.Closed = true }), why},
		{"a task in a story", checkFailure, story, ""},
		{"none", checkFailure, nil, ""},
		{"main passing", checkSuccess, task, ""},
		{"main not judged", "", task, ""},
	} {
		if got := mainTestDaemon(tt.conclusion).mainWait(tt.s); got != tt.want {
			t.Errorf("%s: mainWait = %q; want %q", tt.name, got, tt.want)
		}
	}
}
