package daemon_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/state"
)

// failureClaude is fakeClaude, also copying each run's context files to
// $FAKE/ctx.<n>, as wholeRunClaude does.
var failureClaude = strings.Replace(fakeClaude, `echo "$n" > "$FAKE/count"`, `sys=
prev=
for a in "$@"; do
	[ "$prev" = "--append-system-prompt-file" ] && sys="$a"
	prev="$a"
done
mkdir "$FAKE/ctx.$n" && cp "$(dirname "$sys")"/* "$FAKE/ctx.$n/" || exit 3
echo "$n" > "$FAKE/count"`, 1)

// failureRig is restartCapRig, its fake claude copying each run's context
// files (failureClaude).
func failureRig(t *testing.T, root string) (*rig, int) {
	t.Helper()
	f := newFake(t)
	n := implementerTask(f)
	g := restartCapRig(t, f, digestNotifyOrigin(t), root)
	if err := os.WriteFile(g.path("claude", "claude"), []byte(failureClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	return g, n
}

// failureSection is input.md's section on why attempt n failed, as failOut
// fails.
func failureSection(n int) string {
	return "## Why implementer attempt " + strconv.Itoa(n) + " failed\n\n```text\nrun failed with subtype \"error_max_turns\"\n```\n"
}

// A failed implementer run's cause, as the attempt cap's hand-off would
// quote it, reaches the next attempt's input.md, under a heading naming
// the failed attempt, so the retry learns why (SPEC §8.3, §12). The first
// run's has none.
func TestImplementerRetryGetsLastFailure(t *testing.T) {
	t.Parallel()
	g, n := failureRig(t, t.TempDir())
	g.pass()
	if got := g.file("ctx.1/input.md"); !strings.HasSuffix(got, "\n\nnone: first run\n") || strings.Contains(got, "failed") {
		t.Errorf("attempt 1's input.md =\n%s\nwant none: first run, and no failure", got)
	}
	g.pass()
	if g.runs() != 2 || pickStage(g.f, n) != "stage:in-progress" {
		t.Fatalf("%d runs, the task at %s; want 2, at in-progress", g.runs(), pickStage(g.f, n))
	}
	want := "# Input for this run\n\n" +
		"What's new since the implementer last ran, or since the task came to in-progress. " +
		"Verify's findings on the task's head, if any, come first: fix every one, unless they say there's nothing to fix.\n\n" +
		failureSection(1)
	if got := g.file("ctx.2/input.md"); got != want {
		t.Errorf("attempt 2's input.md =\n%s\nwant\n%s", got, want)
	}
	g.pass()
	if got := g.file("ctx.3/input.md"); !strings.HasSuffix(got, failureSection(2)) || strings.Contains(got, failureSection(1)) {
		t.Errorf("attempt 3's input.md =\n%s\nwant only attempt 2's failure", got)
	}
}

// A restart reads the failure back from the ended lease (SPEC §8.2), so
// the next attempt's input.md still names it.
func TestImplementerRetryGetsLastFailureAfterRestart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	g, _ := failureRig(t, root)
	l, err := json.Marshal(daemon.Lease{Issue: 1, Stage: state.InProgress, RunID: "old", Clone: filepath.Join(root, "runs", "old"),
		AttemptKey: restartKey(t, g.f, 1), Attempt: 1, Failed: true,
		PublicFailure: "rule question-story: the task's story #9 is closed or dropped, so the task asks no question: decide by the simplest sound option, and record it in decisions"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "state", "lease.json"), l, 0o600); err != nil {
		t.Fatal(err)
	}
	g.pass()
	want := "## Why implementer attempt 1 failed\n\n```text\nrule question-story: the task's story #9 is closed or dropped, so the task asks no question: " +
		"decide by the simplest sound option, and record it in decisions\n```\n"
	if l := g.leaseOf("1"); g.runs() != 1 || l.Attempt != 2 {
		t.Fatalf("%d runs, the first leased %+v; want 1, attempt 2", g.runs(), l)
	}
	if got := g.file("ctx.1/input.md"); !strings.HasSuffix(got, want) {
		t.Errorf("attempt 2's input.md after the restart =\n%s\nwant it to end in\n%s", got, want)
	}
}
