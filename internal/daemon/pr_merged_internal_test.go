package daemon

import (
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// The merger's login isn't the App's text (SPEC §5.1, §9): the hand-off
// for an untrusted merge and the close on a trusted one name it in code,
// with its mentions defused and its marker openers escaped, and a merge by
// nobody GitHub names says so. A merge into main, once the PR was
// retargeted there, names the retarget in each, and a merge commit not
// read is left out.
func TestRenderMergedMerger(t *testing.T) {
	t.Parallel()
	handoff := renderUntrustedMergeHandoff(1, 5, "https://github.com/o/r/pull/5", "eve@x<!--", false, []string{"owner"})
	intro := "PR #5 for this task was merged into the story branch by `eve@\u200bx&lt;!--`, who isn't trusted, and only the App's or a trusted user's merge closes the task, so it waits on you.\n\n"
	if !strings.HasPrefix(handoff, intro) || strings.Contains(handoff, "<!--") || !strings.HasSuffix(handoff, "cc @owner") {
		t.Errorf("the hand-off =\n%s\nwant it to start\n%s\nhold no marker opener, and end in the cc line", handoff, intro)
	}
	nobody := renderUntrustedMergeHandoff(1, 5, "https://github.com/o/r/pull/5", "", false, nil)
	if !strings.HasPrefix(nobody, "PR #5 for this task was merged into the story branch by someone GitHub doesn't name, ") {
		t.Errorf("the hand-off for nobody named =\n%s\nwant it to say GitHub names nobody", nobody)
	}
	retargeted := renderUntrustedMergeHandoff(1, 5, "https://github.com/o/r/pull/5", "eve@x", true, []string{"owner"})
	for _, text := range []string{
		"PR #5 for this task was retargeted from the story branch to `main` and merged there by `eve@\u200bx`, who isn't trusted, and only the App's or a trusted user's merge closes the task, so it waits on you.\n\n",
		"**Goal:** Set what only you hold for this task: the state of its PR on GitHub, which only a trusted user may set, and which was retargeted from the story branch to `main` and merged there by someone who isn't trusted.\n**Kind:** settings\n",
		"Read the merged work on `main`.",
	} {
		if !strings.Contains(retargeted, text) {
			t.Errorf("the hand-off for a merge into main =\n%s\nwant it to hold\n%s", retargeted, text)
		}
	}
	for _, tt := range []struct {
		commit, by string
		main       bool
		want       string
	}{
		{"abc", "eve@x", false, "`eve@\u200bx` merged PR #5 into the story branch as `abc`, so this task is complete."},
		{"abc", "", false, "The App merged PR #5 into the story branch as `abc`, so this task is complete."},
		{"abc", "eve@x", true, "PR #5 was retargeted from the story branch to `main`, and `eve@\u200bx` merged it there as `abc`, so this task is complete, though its work isn't on the story branch."},
		{"", "", true, "PR #5 was retargeted from the story branch to `main`, and the App merged it there, so this task is complete, though its work isn't on the story branch."},
	} {
		if got := renderMergedClose(5, tt.commit, tt.by, tt.main); got != tt.want {
			t.Errorf("renderMergedClose(5, %q, %q, %t) = %q; want %q", tt.commit, tt.by, tt.main, got, tt.want)
		}
	}
}

// The hand-off for an untrusted merge has the kind settings on the line
// after its Goal, which names what only the owner holds, the PR's state on
// GitHub, which only a trusted user may set, and still ends with closing
// the issue to accept the merge, or /done or a 👍 for a new round. The
// digest's item reads its Goal and "Done when" from it (SPEC §9.3, §9.4).
func TestRenderUntrustedMergeHandoffFields(t *testing.T) {
	t.Parallel()
	body := renderUntrustedMergeHandoff(1, 2, prReconcileLink, "mallory", false, nil)
	goal := "Set what only you hold for this task: the state of its PR on GitHub, which only a trusted user may set, and which someone who isn't trusted merged into the story branch."
	done := "The PR's merge is accepted, with the issue closed, or a new round is asked for."
	for _, part := range []string{
		"\n\n**Goal:** " + goal + "\n**Kind:** settings\n**Why it blocks:** ",
		"**Done when:** " + done + "\n",
	} {
		if !strings.Contains(body, part) {
			t.Errorf("the hand-off =\n%s\nwant it to hold\n%s", body, part)
		}
	}
	if finish := "\n\nClosing this issue accepts the merge. Replying `/done` on this issue or reacting 👍 to this comment sends it back to `ready` for a new round."; !strings.HasSuffix(body, finish) {
		t.Errorf("the hand-off =\n%s\nwant it to end\n%s", body, finish)
	}
	body += "\n\n<!-- issuedog:transition from=pr-open to=needs-human event=" + mergedKey(2).ID + " -->"
	it := waitFindOne(t, waitIn(handbackSnap(false, "<!-- issuedog:transition from=verifying to=pr-open run=rv head=abc pr=2 -->", body), Dirt{}))
	want := []string{"A hand-off waits for you: the task's PR was merged into its story branch by someone who isn't trusted.",
		"Kind: settings", "Goal: " + goal, "Done when: " + done,
		"Close the issue to accept the merge, or reply `/done` on the issue or react 👍 to the hand-off for a new round."}
	if got := waitTexts(it.Lines); it.Kind != waitHandoff || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the item is a %s, its lines %q; want a handoff, its lines %q", it.Kind, got, want)
	}
}

// The hand-off for an untrusted merge is keyed event=g<PR> (mergedKey), so
// it's no hand-off for a PR's close or untrusted reopen (prClosedMove),
// whose keys are c<PR>-<seconds> and a reopened event's ID, though it may
// move from pr-open too.
func TestMergedHandoffMove(t *testing.T) {
	t.Parallel()
	move := func(from, key string) github.Marker {
		return github.Marker{Kind: "transition", Fields: map[string]string{"from": from, "to": "needs-human", "event": key}}
	}
	for _, tt := range []struct {
		m              github.Marker
		merged, closed bool
	}{
		{move("pr-open", mergedKey(5).ID), true, false},
		{move("needs-human", "g5"), true, false},
		{move("in-progress", "g5"), true, false},
		{move("pr-open", "c5-1700000000"), false, true},
		{move("pr-open", "18734412"), false, true},
		{github.Marker{Kind: "transition", Fields: map[string]string{"from": "pr-open", "to": "closed", "event": "g5"}}, false, false},
	} {
		if got := mergedHandoffMove(tt.m); got != tt.merged {
			t.Errorf("mergedHandoffMove(%v) = %t; want %t", tt.m.Fields, got, tt.merged)
		}
		if got := prClosedMove(tt.m); got != tt.closed {
			t.Errorf("prClosedMove(%v) = %t; want %t", tt.m.Fields, got, tt.closed)
		}
	}
}

// Step 2 keeps a task at pr-open or needs-human, and one at in-progress
// or verifying with a parent in this repo and a PR, for its PR's merge
// (prDirtSet), and none at another stage, nor one with no parent, or a
// parent in another repo, or no PR. A task it keeps at in-progress whose
// PR isn't merged moves nothing, and its move out of pr-open, left
// waiting for the worker, waits no more (prPass), with no request.
func TestPRDirtSetMerge(t *testing.T) {
	t.Parallel()
	snap := func(stage string, parent int, repo string, more ...string) *github.Snapshot {
		s := prItemSnap(stage, more...)
		s.Parent, s.ParentRepo = parent, repo
		return s
	}
	opened := prItemMoved("pr-open", " pr=2")
	back := "<!-- issuedog:transition from=pr-open to=in-progress event=r5 -->"
	for _, tt := range []struct {
		name string
		s    *github.Snapshot
		want bool
	}{
		{"at pr-open", snap("pr-open", 0, "", opened), true},
		{"at in-progress in a story with a PR", snap("in-progress", 9, "", opened, back), true},
		{"at verifying in a story with a PR", snap("verifying", 9, "", opened, "<!-- issuedog:transition from=pr-open to=verifying event=nabc head=abc -->"), true},
		{"at in-progress with no parent", snap("in-progress", 0, "", opened, back), false},
		{"at in-progress with a parent in another repo", snap("in-progress", 9, "o/other", opened, back), false},
		{"at in-progress with no PR", snap("in-progress", 9, ""), false},
		{"at ready", snap("ready", 9, "", opened, "<!-- issuedog:transition from=pr-open to=ready event=x -->"), false},
	} {
		d := prHeadDaemon(tt.s)
		d.Step.AppSlug = waitSlug
		d.prDirtSet(tt.s, Dirt{})
		if _, kept := d.prDirt[1]; kept != tt.want {
			t.Errorf("%s: kept %t; want %t", tt.name, kept, tt.want)
		}
	}

	s := snap("in-progress", 9, "", opened, back)
	d := prHeadDaemon(s)
	d.Step.AppSlug = waitSlug
	d.prs = map[int]listedPR{2: {Number: 2, Open: true}}
	d.prDirtSet(s, Dirt{})
	d.prWait(1, Move{To: state.Verifying, Trigger: state.TriggerNewHead, Key: newHeadKey("bbb")}, "#3 holds it")
	moved, err := d.prPass(t.Context())
	if err != nil || len(moved) != 0 {
		t.Fatalf("prPass = %v, %v; want nothing moved, and no error", moved, err)
	}
	if _, waits := d.prWaiting[1]; waits {
		t.Error("the task's move out of pr-open still waits; want it dropped, as the task is at in-progress")
	}
}
