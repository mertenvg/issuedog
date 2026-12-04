package daemon_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// The story verifier's run (SPEC §7.3, §10.3), on a verdictRig wired as
// main's, with real temporary repos and a fake claude printing the golden
// story verifier outputs: story #1, planned into tasks #2 to #4
// (doneParent), all closed, whose story commands ran on its tip, or on
// main's commit with no branch, gets one story verifier run on that
// commit, whose verdict is one comment on the story.

// storyVerifierRig is a verdictRig on a new fake, picking no task, with the
// story verifier, whose story_commands record the head they run on, a line
// a run, in the file it returns, then run each of more, verify.commands
// entries with a comma before each.
func storyVerifierRig(t *testing.T, more string) (*githubtest.Fake, *verdictRig, string) {
	t.Helper()
	f := newFake(t)
	heads := filepath.Join(t.TempDir(), "heads")
	verify := "  story_commands: [\"git rev-parse HEAD >> '" + heads + "'\"" + more + "]\n"
	v := newVerdictRigVerify(t, f, 3, "", "", verify).pickOff()
	if err := os.WriteFile(v.path("claude", "claude"), []byte(storyVerifierClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	return f, v, heads
}

// storyVerifierClaude is verifierRunClaude, but run n first runs
// $FAKE/during.<n>, if it's there, with sh.
var storyVerifierClaude = strings.Replace(verifierRunClaude, `[ -f "$FAKE/sleep.$n" ]`,
	`[ -f "$FAKE/during.$n" ] && { sh "$FAKE/during.$n" || exit 7; }
[ -f "$FAKE/sleep.$n" ]`, 1)

// storyVerifierGolden is internal/agent's golden story verifier output
// name, decoded, with each scope booking, the rig's, unless keep.
func storyVerifierGolden(t testing.TB, name string, keep bool) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "agent", "testdata", "outputs", "story-verifier", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"findings", "follow_ups"} {
		items, _ := out[key].([]any)
		for _, it := range items {
			if !keep {
				it.(map[string]any)["scope"] = "booking"
			}
		}
	}
	return out
}

// storyVerifierDue files story #1 on v, with its branch cut and a commit of
// its own pushed there, whose tip it returns, if cut, closes its tasks and
// runs the pass that runs its story commands, on that tip, or with no
// branch, main's commit, which it returns then.
func (v *verdictRig) storyVerifierDue(heads string, cut bool) string {
	v.t.Helper()
	tip := ""
	if cut {
		tip = v.storyVerifyCut()
	}
	v.storyVerifyPlanned()
	if !cut {
		tip = v.mainSHA()
	}
	v.storyVerifyClose(2, 3, 4)
	runs := v.runs()
	v.storyVerifyRuns(heads, tip)
	if v.runs() != runs {
		v.t.Fatalf("the pass that ran the story commands ran claude %d times; want none", v.runs()-runs)
	}
	return tip
}

// storyVerdicts are the bodies of the App's comments on issue n that carry
// a story-verify marker.
func storyVerdicts(f *githubtest.Fake, n int) []string {
	var bodies []string
	for _, c := range f.State().Issues[n-1].Comments {
		if c.Author == app && strings.Contains(c.Body, "<!-- issuedog:story-verify ") {
			bodies = append(bodies, c.Body)
		}
	}
	return bodies
}

// storyVerdictMarker is body's story-verify marker, as the App wrote it.
func storyVerdictMarker(t testing.TB, body string) github.Marker {
	t.Helper()
	for _, m := range github.ParseMarkers(body) {
		if m.Kind == "story-verify" {
			return m
		}
	}
	t.Fatalf("no story-verify marker in\n%s", body)
	return github.Marker{}
}

// A pass on a story branch with a commit main lacks: the pass after the
// story commands starts one story verifier run, with the verifier's labels'
// settings, in a fresh checkout of the tip the commands ran on, with its
// files, children.md and checks.md among them. Its pass is one comment on
// the story, naming the tip and the verdict, with the story-verify, the
// verify-notes and the verify-data markers, and the story stays at planned.
// The passes after run nothing, and once settled make no request but 304s.
// A replay of the apply writes nothing more.
func TestStoryVerifierRunsOnTheTip(t *testing.T) {
	t.Parallel()
	f, v, heads := storyVerifierRig(t, "")
	tip := v.storyVerifierDue(heads, true)
	f.AddLabel(1, wholeRunOwner, "verifier-model:opus")
	f.AddLabel(1, wholeRunOwner, "verifier-effort:high")
	pass := storyVerifierGolden(t, "pass", false)
	v.out(1, ivResult(t, pass))

	v.pass()
	if v.runs() != 1 {
		t.Fatalf("claude ran %d times; want once", v.runs())
	}
	l := v.leaseOf("1")
	if l.Issue != 1 || l.Stage != state.Planned || l.Start != tip || l.StoryTip != tip || l.Target != "" || l.Attempt != 1 {
		t.Errorf("the story verifier's lease = %+v; want #1 at planned, attempt 1, start and story tip %s, no target", l, tip)
	}
	if got := v.trimmed("head.1"); got != tip {
		t.Errorf("the story verifier's clone was at %s; want the tip %s", got, tip)
	}
	v.checkFlags(1, "opus", "high", "")
	if home := v.trimmed("home.1"); home == "" || v.trimmed("homelist.1") != "tmp" {
		t.Errorf("the run's HOME %q held %q; want a fresh one, with only tmp", home, v.trimmed("homelist.1"))
	}
	for name, want := range map[string]string{
		"children.md": "## Sub-issue #4",
		"checks.md":   "`" + tip + "`, the tip of the story branch `" + storyVerifyBranch1 + "`",
		"system.md":   "# issuedog's rules for this run",
		"prompt.md":   "Judge story #1",
	} {
		if got := v.file("ctx.1/" + name); !strings.Contains(got, want) {
			t.Errorf("%s lacks %q:\n%s", name, want, got)
		}
	}

	verdicts := storyVerdicts(f, 1)
	if len(verdicts) != 1 {
		t.Fatalf("the story has %d verdicts; want one", len(verdicts))
	}
	body := verdicts[0]
	m := storyVerdictMarker(t, body)
	if m.Fields["verdict"] != "pass" || m.Fields["run"] != l.RunID || m.Fields["tip"] != tip || m.Fields["children"] != "2,3,4" ||
		m.Fields["model"] != "opus" || m.Fields["effort"] != "high" {
		t.Errorf("the story-verify marker = %v; want a pass of run %s on %s with children 2,3,4, opus and high", m.Fields, l.RunID, tip)
	}
	for _, want := range []string{
		"Story verification passed at `" + tip + "`, the tip of the story branch `" + storyVerifyBranch1 + "`.",
		"Every criterion holds on the tip",
		"**F1. ", "**F2. ",
		"so the story stays at planned, for its PR to `main`.",
		"<!-- issuedog:verify-notes v=1 ",
		"<!-- issuedog:verify-data v=1 ",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the verdict lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "issuedog:transition") || strings.Contains(body, "story-verify-data") {
		t.Errorf("the pass moved the story, or kept findings:\n%s", body)
	}
	if got := pickStage(f, 1); got != "stage:planned" || f.State().Issues[0].Closed {
		t.Errorf("the story is at %s, closed %t; want open at planned", got, f.State().Issues[0].Closed)
	}

	v.storyVerifySettles(heads, "the passes after the verdict")
	v.quietPass("again")
	if v.runs() != 1 {
		t.Errorf("claude ran %d times; want only once", v.runs())
	}

	// A replay of the apply, as after a crash past its comment, writes
	// nothing more.
	writes := len(f.Writes())
	storyVerifierApply(t, v, l.RunID, tip, pass)
	if w := f.Writes(); len(w) != writes {
		t.Errorf("the replay wrote %+v; want nothing", w[writes:])
	}

	// So does a restart that finds the run's lease and result left, as
	// after a crash past its comment.
	for name, data := range map[string]string{"lease.json": v.file("lease.1"), "runs/" + l.RunID + ".json": ivResult(t, pass)} {
		path := v.path("state", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	v = v.restart()
	v.pass()
	if w := f.Writes(); len(w) != writes || v.runs() != 1 || len(storyVerdicts(f, 1)) != 1 {
		t.Errorf("the restart wrote %+v, with claude at %d runs; want nothing, and one", w[writes:], v.runs())
	}
	if _, err := os.Stat(v.path("state", "lease.json")); !os.IsNotExist(err) {
		t.Errorf("the restart left the lease: %v", err)
	}
}

// storyVerifierApply applies out as run id's on v's story #1, which judged
// tip, as read now.
func storyVerifierApply(t *testing.T, v *verdictRig, id, tip string, out map[string]any) {
	t.Helper()
	ctx := context.Background()
	a := v.d.Step.Applier
	s, err := a.Client.Snapshot(ctx, "o", "r", 1)
	if err != nil {
		t.Fatal(err)
	}
	d, err := a.Dirty(ctx, s, v.d.Step.Trust)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.r.Stages[state.Planned].Apply(ctx, a, daemon.Result{RunID: id, S: s, Dirt: d, Output: ivJSON(t, out), Start: tip}); err != nil {
		t.Fatal(err)
	}
}

// A pass on a story with nothing to merge, with no branch, or one whose tip
// is main's commit, as no task committed, closes the story as completed on
// story-verified, keyed by the run, with one comment saying so, carrying
// the transition and story-verify markers. A replay of the apply writes
// nothing more.
func TestStoryVerifierClosesWithNothingToMerge(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		cut  bool
		on   string
	}{
		{"no branch", false, "`main`'s commit, as the story has no branch."},
		{"a branch at main's commit", true, "the tip of the story branch `" + storyVerifyBranch1 + "`."},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, v, heads := storyVerifierRig(t, "")
			tip := ""
			if c.cut {
				tip = v.tipCut(storyVerifyBranch1)
			}
			v.storyVerifyPlanned()
			if !c.cut {
				tip = v.mainSHA()
			}
			v.storyVerifyClose(2, 3, 4)
			v.storyVerifyRuns(heads, tip)
			pass := storyVerifierGolden(t, "pass", false)
			v.out(1, ivResult(t, pass))
			v.pass()
			if v.runs() != 1 {
				t.Fatalf("claude ran %d times; want once", v.runs())
			}
			id := v.leaseOf("1").RunID
			verdicts := storyVerdicts(f, 1)
			if len(verdicts) != 1 {
				t.Fatalf("the story has %d verdicts; want one", len(verdicts))
			}
			body := verdicts[0]
			for _, want := range []string{
				"Story verification passed at `" + tip + "`, " + c.on,
				"Every child is closed, story verification passed on this commit, and nothing is left to merge into `main`, so the story is closed as completed.",
				"<!-- issuedog:verify-data v=1 ",
			} {
				if !strings.Contains(body, want) {
					t.Errorf("the verdict lacks %q:\n%s", want, body)
				}
			}
			var move github.Marker
			for _, m := range github.ParseMarkers(body) {
				if m.Kind == "transition" {
					move = m
				}
			}
			if move.Fields["from"] != "planned" || move.Fields["to"] != "closed" || move.Fields["run"] != id || move.Fields["reason"] != "completed" {
				t.Errorf("the move = %v; want planned to closed, keyed by run %s, as completed", move.Fields, id)
			}
			if m := storyVerdictMarker(t, body); m.Fields["verdict"] != "pass" || m.Fields["run"] != id || m.Fields["tip"] != tip {
				t.Errorf("the story-verify marker = %v; want a pass of run %s on %s", m.Fields, id, tip)
			}
			if st, reason := epicCloseReason(t, f, 1); st != "closed" || reason != "completed" {
				t.Errorf("the story is %s, %q; want closed as completed", st, reason)
			}

			writes := len(f.Writes())
			storyVerifierApply(t, v, id, tip, pass)
			if w := f.Writes(); len(w) != writes {
				t.Errorf("the replay wrote %+v; want nothing", w[writes:])
			}
			v.passes(2)
			if v.runs() != 1 || len(storyVerdicts(f, 1)) != 1 {
				t.Errorf("after the close, claude ran %d times, and the story has %d verdicts; want once, and one", v.runs(), len(storyVerdicts(f, 1)))
			}
		})
	}
}

// Findings are one comment on the story, with each finding by number and
// the story-verify-data marker, which reads back whole, and the story
// stays at planned, with no run after.
func TestStoryVerifierFindings(t *testing.T) {
	t.Parallel()
	f, v, heads := storyVerifierRig(t, "")
	tip := v.storyVerifierDue(heads, true)
	out := storyVerifierGolden(t, "findings", false)
	v.out(1, ivResult(t, out))
	v.pass()
	verdicts := storyVerdicts(f, 1)
	if v.runs() != 1 || len(verdicts) != 1 {
		t.Fatalf("claude ran %d times, and the story has %d verdicts; want one of each", v.runs(), len(verdicts))
	}
	body := verdicts[0]
	if m := storyVerdictMarker(t, body); m.Fields["verdict"] != "findings" || m.Fields["tip"] != tip {
		t.Errorf("the story-verify marker = %v; want findings on %s", m.Fields, tip)
	}
	for _, want := range []string{
		"Story verification found 2 defects at `" + tip + "`",
		"### Finding 1: The API books an expired quote", "- Criterion: A quote past its expiry time can't be booked", "- Class: criterion", "- Scope: booking",
		"### Finding 2: No confirmation email after a booking",
		"<!-- issuedog:story-verify-data v=1 ",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the verdict lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "issuedog:verify-data") || strings.Contains(body, "issuedog:transition") {
		t.Errorf("the findings kept candidates, or moved the story:\n%s", body)
	}
	got := storyVerifyDataOf(t, f, body)
	want := out["findings"].([]any)
	if len(got) != len(want) {
		t.Fatalf("the data holds %d findings; want %d", len(got), len(want))
	}
	for i, w := range want {
		wm := w.(map[string]any)
		if g := got[i]; g["title"] != wm["title"] || g["criterion"] != wm["criterion"] || g["class"] != wm["class"] || g["scope"] != wm["scope"] || g["detail"] != wm["detail"] {
			t.Errorf("finding %d reads back as %v; want %v", i+1, g, wm)
		}
	}
	if got := pickStage(f, 1); got != "stage:planned" {
		t.Errorf("the story is at %s; want planned", got)
	}
	v.storyVerifySettles(heads, "the passes after the findings")
	if v.runs() != 1 {
		t.Errorf("claude ran %d times; want only once", v.runs())
	}
}

// storyVerifyDataOf is the findings the story-verify-data marker in body,
// the App's comment on f's story #1, holds, each by field.
func storyVerifyDataOf(t *testing.T, f *githubtest.Fake, body string) []map[string]string {
	t.Helper()
	fs, ok, err := daemon.ReadStoryVerifyData(github.Comment{ID: 1, Author: github.Author{Login: app, Type: "Bot"}, Body: body}, slug)
	if err != nil || !ok {
		t.Fatalf("ReadStoryVerifyData = %v, %v", ok, err)
	}
	return fs
}

// A failed story command is a finding of the daemon's own, first, so a
// pass is recorded as findings, with no candidates kept.
func TestStoryVerifierCommandFails(t *testing.T) {
	t.Parallel()
	f, v, heads := storyVerifierRig(t, `, "echo E2E-BROKE; exit 3"`)
	tip := v.storyVerifierDue(heads, true)
	v.out(1, ivResult(t, storyVerifierGolden(t, "pass", false)))
	v.pass()
	verdicts := storyVerdicts(f, 1)
	if v.runs() != 1 || len(verdicts) != 1 {
		t.Fatalf("claude ran %d times, and the story has %d verdicts; want one of each", v.runs(), len(verdicts))
	}
	body := verdicts[0]
	if m := storyVerdictMarker(t, body); m.Fields["verdict"] != "findings" || m.Fields["tip"] != tip {
		t.Errorf("the story-verify marker = %v; want findings on %s", m.Fields, tip)
	}
	for _, want := range []string{
		"Story verification found 1 defect at `" + tip + "`",
		"### Finding 1: Story command fails: echo E2E-BROKE; exit 3",
		"- Criterion: verify.story_commands pass on the story branch", "- Class: regression", "- Scope: none",
		"It failed: exit status 3. Its output ends:", "E2E-BROKE",
		"Every criterion holds on the tip",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the verdict lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "**F1. ") || strings.Contains(body, "issuedog:verify-data") || strings.Contains(body, "stays at planned") {
		t.Errorf("the findings kept the pass's candidates or ending:\n%s", body)
	}
	got := storyVerifyDataOf(t, f, body)
	if len(got) != 1 || got[0]["title"] != "Story command fails: echo E2E-BROKE; exit 3" || got[0]["class"] != "regression" || got[0]["scope"] != "" {
		t.Errorf("the data = %v; want the command's finding alone", got)
	}
}

// Output naming a scope not on the list is a failed run, with nothing
// written, its lease counting attempt 1, and the next pass runs it again.
func TestStoryVerifierBadScope(t *testing.T) {
	t.Parallel()
	f, v, heads := storyVerifierRig(t, "")
	tip := v.storyVerifierDue(heads, true)
	v.out(1, ivResult(t, storyVerifierGolden(t, "findings", true)))
	comments := len(f.State().Issues[0].Comments)
	v.pass()
	if v.runs() != 1 || len(f.State().Issues[0].Comments) != comments {
		t.Fatalf("claude ran %d times, and the story has %d comments; want once, and %d", v.runs(), len(f.State().Issues[0].Comments), comments)
	}
	var l daemon.Lease
	data, err := os.ReadFile(v.path("state", "lease.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &l); err != nil {
		t.Fatal(err)
	}
	if !l.Failed || l.Attempt != 1 || l.Issue != 1 || l.Stage != state.Planned {
		t.Errorf("the lease = %+v; want #1's run at planned ended, failed, counting attempt 1", l)
	}

	v.out(2, ivResult(t, storyVerifierGolden(t, "findings", false)))
	v.pass()
	if v.runs() != 2 || len(storyVerdicts(f, 1)) != 1 {
		t.Fatalf("claude ran %d times, and the story has %d verdicts; want twice, and one", v.runs(), len(storyVerdicts(f, 1)))
	}
	if l := v.leaseOf("2"); l.Attempt != 2 || l.Start != tip {
		t.Errorf("the second run's lease = %+v; want attempt 2 on %s", l, tip)
	}
}

// A push to the story branch during the run drops its result, with nothing
// written, and the next passes check the new tip and run the story
// commands on it before the story verifier runs again.
func TestStoryVerifierTipMoves(t *testing.T) {
	t.Parallel()
	f, v, heads := storyVerifierRig(t, "")
	tip := v.storyVerifierDue(heads, true)

	// The new tip is committed in the origin's work tree, and pushed and
	// fetched into the daemon's bare clone only during the run, so the
	// pass's sync doesn't see it.
	w := v.o.work
	gitIn(t, w, "fetch", "--quiet", v.o.url, "refs/heads/"+storyVerifyBranch1)
	gitIn(t, w, "checkout", "--quiet", "-B", "story", "FETCH_HEAD")
	if err := os.WriteFile(filepath.Join(w, "more.txt"), []byte("more of the story\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, w, "add", "more.txt")
	gitIn(t, w, "commit", "--quiet", "-m", "a push during the run")
	tip2 := gitIn(t, w, "rev-parse", "HEAD")
	gitIn(t, w, "checkout", "--quiet", "main")
	during := "git -C '" + w + "' push --quiet '" + v.o.url + "' story:refs/heads/" + storyVerifyBranch1 + " &&\n" +
		"git --git-dir='" + v.d.Clone.Dir() + "' fetch --quiet '" + v.o.url + "' +refs/heads/" + storyVerifyBranch1 + ":refs/heads/" + storyVerifyBranch1 + "\n"
	if err := os.WriteFile(v.path("claude", "during.1"), []byte(during), 0o644); err != nil {
		t.Fatal(err)
	}
	v.out(1, ivResult(t, storyVerifierGolden(t, "pass", false)))
	comments := len(f.State().Issues[0].Comments)
	v.pass()
	if v.runs() != 1 || len(f.State().Issues[0].Comments) != comments {
		t.Fatalf("claude ran %d times, and the story has %d comments; want once, and %d", v.runs(), len(f.State().Issues[0].Comments), comments)
	}
	if got := v.originTip(storyVerifyBranch1); got != tip2 || tip2 == tip {
		t.Fatalf("the branch is at %s; want the push's %s", got, tip2)
	}

	ran := v.checksRan()
	v.storyVerifyNone(heads, 1, "the pass that checks the new tip")
	if v.checksRan() != ran+1 || v.runs() != 1 {
		t.Fatalf("the new tip's pass ran the checks %d times, and claude %d; want once, and no more", v.checksRan()-ran, v.runs()-1)
	}
	v.storyVerifyRuns(heads, tip2)
	if v.runs() != 1 {
		t.Fatalf("claude ran %d times before the story verifier's next pass; want once", v.runs())
	}
	v.out(2, ivResult(t, storyVerifierGolden(t, "pass", false)))
	v.pass()
	verdicts := storyVerdicts(f, 1)
	if v.runs() != 2 || len(verdicts) != 1 || storyVerdictMarker(t, verdicts[0]).Fields["tip"] != tip2 {
		t.Fatalf("claude ran %d times, with the verdicts %q; want twice, and one on %s", v.runs(), verdicts, tip2)
	}
	if l := v.leaseOf("2"); l.Start != tip2 || l.StoryTip != tip2 || l.Attempt != 1 {
		t.Errorf("the second run's lease = %+v; want attempt 1 on %s", l, tip2)
	}
}
