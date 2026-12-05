package daemon_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// The planner's task outcome on a task re-planned at its attempt cap,
// checked and applied (SPEC §7.2, §8.3, #923).

// planReplanReason is the golden task output's reason.
const planReplanReason = "Narrowed to the expiry check alone, as every attempt's clock rewrite took the diff over the limit."

// planReplanOutput is internal/agent's golden task output, its scope set
// to scope, so the label's change shows.
func planReplanOutput(t testing.TB, scope string) map[string]any {
	t.Helper()
	out := plGolden(t, "task")
	out["task"].(map[string]any)["scope"] = scope
	return out
}

// planReplanBody is the body the golden task, in scope, writes on
// planReplanned's task, run's rewrite, re-planned on 2026-01-01, the
// fake's day: the task template, its Decisions line, then the origin
// marker it had.
func planReplanBody(run, scope string) string {
	return "<!-- issuedog:rewrite run=" + run + " -->\n" +
		"**Parent:** #1   **Scope:** scope:" + scope + "   **Priority:** p1\n\n" +
		"## Context\n\nBooking checks a quote's expiry in `booking/quote.go`. The attempts proved that comparing in UTC in `isExpired` works, " +
		"but each one also rewrote `booking/clock.go`, and verify found the diff over the line limit.\n\n" +
		"## Change\n\nCompare in UTC in `isExpired` in `booking/quote.go` only, leaving `booking/clock.go` as it is, and add the cases to `booking/quote_test.go`.\n\n" +
		"## Acceptance criteria\n\n- Booking a quote issued 24 hours and 1 minute ago, in any time zone, returns an expired error.\n" +
		"- A quote issued 23 hours and 59 minutes ago still books.\n\n" +
		"## Definition of done\n\n- Tests added or updated for every changed behavior\n- verify.commands pass\n- No new skip markers\n\n" +
		"## Test plan\n\n`TestIsExpired` in `booking/quote_test.go` covers a quote just inside and just past 24 hours, in UTC and in two other time zones.\n\n" +
		"## Decisions\n\n- Re-planned after the round's 3 failed attempts: " + planReplanReason + " (issuedog, 2026-01-01)\n\n" +
		"<!-- issuedog:origin plan=#1 rev=1 item=T1 -->"
}

// planReplanText is the text of the re-planned task's move to ready.
const planReplanText = "I've re-planned this task after its round's attempts failed, and rewritten it in the description above.\n\n" +
	"Why: " + planReplanReason + "\n\n" +
	"It starts a new round at `ready`."

// A task outcome on a task re-planned at its cap rewrites the body whole,
// in the task template, its Decisions line and its origin marker last;
// makes the outcome's scope the task's only scope label; and moves the
// task planning → ready on replanned, keyed by the run, with replan=1,
// seen= and the run's settings, its comment giving the reason. Applied
// again, the same result writes nothing more.
func TestPlannerReplanTask(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := planReplanned(f)
	cs := implementerComments(t, f, r.n)
	seen := cs[len(cs)-1].ID
	g := plRig(t, f, true)
	g.claude(ivResult(t, planReplanOutput(t, "docs")), 0)
	if err := g.work(r.n); err != nil {
		t.Fatal(err)
	}
	if got, want := f.State().Issues[r.n-1].Body, planReplanBody("run1", "docs"); got != want {
		t.Errorf("the body =\n%s\nwant\n%s", got, want)
	}
	if labels := ivLabels(f, r.n); !slices.Equal(labels, []string{"priority:p1", "scope:docs", "stage:ready", "type:task"}) {
		t.Errorf("labels %v, want scope:docs alone, at ready", labels)
	}
	text, markers := plComment(t, f, r.n)
	if text != planReplanText {
		t.Errorf("the move's text =\n%s\nwant\n%s", text, planReplanText)
	}
	ms := github.ParseMarkers(strings.Join(markers, "\n"))
	want := map[string]string{"from": "planning", "to": "ready", "run": "run1", "replan": "1", "seen": strconv.FormatInt(seen, 10),
		"model": "opus", "effort": "high"}
	if len(ms) != 1 || ms[0].Kind != "transition" || !maps.Equal(ms[0].Fields, want) {
		t.Errorf("the move's markers = %+v, want one transition with %v", ms, want)
	}

	d := g.d
	in := ivInput(t, d, r.n)
	writes := len(f.Writes())
	err := (&daemon.Planner{Daemon: d}).Apply(context.Background(), d.Step.Applier,
		daemon.Result{RunID: "run1", S: in.S, Dirt: in.Dirt, Output: ivJSON(t, planReplanOutput(t, "docs"))})
	if err != nil || len(f.Writes()) != writes {
		t.Errorf("the second Apply = %v, writing %v; want nothing written", err, f.Writes()[writes:])
	}
	if err := g.work(r.n); err != nil || len(f.Writes()) != writes || g.runs() != 1 {
		t.Errorf("the pass after = %v, with writes %v and %d runs; want no run and no write", err, f.Writes()[writes:], g.runs())
	}
}

// A plan or a round on a re-planned task, a scope off the list, a reason
// on two lines, or an empty section is a failed attempt: nothing is
// written, and the task stays at planning, its body as it was.
func TestPlannerReplanTaskInvalid(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		out    func(t testing.TB) map[string]any
		detail string
	}{
		{"a plan", func(t testing.TB) map[string]any { return plGolden(t, "story-plan") },
			`rule outcome: a task re-planned at its attempt cap gets a task, never "plan"`},
		{"a round", func(t testing.TB) map[string]any { return plGolden(t, "questions") },
			`rule outcome: a task re-planned at its attempt cap gets a task, never "questions"`},
		{"a scope off the list", func(t testing.TB) map[string]any { return planReplanOutput(t, "billing") },
			`rule scope: the task's scope "billing" isn't on the list`},
		{"a two-line reason", func(t testing.TB) map[string]any {
			out := planReplanOutput(t, "booking")
			out["task"].(map[string]any)["reason"] = "Narrowed.\nTwice."
			return out
		}, "rule one-line: the reason"},
		{"an empty change", func(t testing.TB) map[string]any {
			out := planReplanOutput(t, "booking")
			out["task"].(map[string]any)["change"] = " "
			return out
		}, "rule section: the task's change is empty"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			r := planReplanned(f)
			d := ivDaemon(t, f, newOrigin(t))
			d.Config.Scopes = []string{"booking", "infra", "docs"}
			in := ivInput(t, d, r.n)
			p := &daemon.Planner{Daemon: d}
			res := daemon.Result{RunID: "run1", S: in.S, Dirt: in.Dirt, Output: ivJSON(t, tt.out(t))}
			if err := p.Check(context.Background(), res); err == nil || !strings.Contains(err.Error(), tt.detail) {
				t.Errorf("Check = %v, want %q", err, tt.detail)
			}
			if err := p.Apply(context.Background(), d.Step.Applier, res); err == nil || len(f.Writes()) != 0 {
				t.Errorf("Apply = %v, writing %v; want an error and nothing written", err, f.Writes())
			}
		})
	}
}

// A task outcome on a story is invalid output, and so is one on a task
// at planning by a move that isn't a re-plan's, which the planner no
// longer runs on.
func TestPlannerReplanTaskElsewhere(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	story, _ := plFiled(f, "story", true, plEntry)
	task, _ := plFiled(f, "task", false, "from=in-progress to=planning event=77")
	d := ivDaemon(t, f, newOrigin(t))
	d.Config.Scopes = []string{"booking"}
	p := &daemon.Planner{Daemon: d}
	for n, want := range map[int]string{
		story: "rule outcome: task is only for a task re-planned at its attempt cap, never an epic or a story",
		task:  fmt.Sprintf("the planner no longer runs on #%d, with type \"task\"", task),
	} {
		in := ivInput(t, d, n)
		err := p.Check(context.Background(), daemon.Result{RunID: "run1", S: in.S, Dirt: in.Dirt, Output: ivJSON(t, planReplanOutput(t, "booking"))})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Check on #%d = %v, want %q", n, err, want)
		}
	}
}

// The task outcome's writes, the body, the scope label and the move, are
// safe to replay after a crash at any of them (SPEC §5.2): each is written
// once, the body as the run wrote it.
func TestPlannerReplanTaskReplay(t *testing.T) {
	t.Parallel()
	o := newOrigin(t)
	roots := map[*githubtest.Fake]string{}
	githubtest.Replay(t, func(tb testing.TB) *githubtest.Fake {
		f := newFake(tb)
		roots[f] = t.TempDir()
		planReplanned(f)
		return f
	}, func(f *githubtest.Fake) error {
		g := newRig(t, f, o, roots[f])
		g.planner(true)
		g.claude(ivResult(t, planReplanOutput(t, "docs")), 0)
		return g.work(2)
	})
}

// planReplanClaude is the fake claude, which also copies the run's
// issue.md from the context directory, as the agent reads it, to
// $FAKE/issue.<n>.
var planReplanClaude = strings.Replace(fakeClaude, `cat "$FAKE/out"`,
	`for i in "$FAKE"/../ctx/*/issue.md; do [ -f "$i" ] && cp "$i" "$FAKE/issue.$n"; done
cat "$FAKE/out"`, 1)

// The whole re-plan, pass by pass: after the implementer's cap moves a
// task to planning with replan=1 (#921), the next pass runs the planner on
// it, whose task outcome lands it at ready; the pass after picks it, as
// any ready task, and the implementer's run is attempt 1 of a new round,
// its issue.md holding the rewritten body.
func TestPlannerReplanRunLoop(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := implementerTask(f)
	o := newOrigin(t)
	o.commit(config.Path, "types: labels\nnotify: [owner]\nscopes: [booking, docs]\nloop:\n  idle_sleep: 7s\n")
	g := restartCapRig(t, f, o, t.TempDir())
	if err := os.WriteFile(g.path("claude", "claude"), []byte(planReplanClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	g.r.Stages[state.Planning] = &daemon.Planner{Daemon: g.d}
	for range 3 {
		g.pass()
	}
	if stage := pickStage(f, n); stage != "stage:planning" || !strings.Contains(newestComment(f, n), " replan=1 ") {
		t.Fatalf("after the cap, #%d is at %s, its newest comment\n%s\nwant the re-plan's move to planning", n, stage, newestComment(f, n))
	}

	g.claude(ivResult(t, planReplanOutput(t, "docs")), 0)
	g.pass()
	if l := g.leaseOf("4"); g.runs() != 4 || l.Stage != state.Planning || l.Issue != n {
		t.Fatalf("after the cap, %d runs, the 4th leased %+v; want the planner's run on #%d", g.runs(), l, n)
	}
	if stage := pickStage(f, n); stage != "stage:ready" {
		t.Fatalf("after the planner's run, #%d is at %s, want ready", n, stage)
	}
	body := f.State().Issues[n-1].Body
	if !strings.Contains(body, "## Decisions\n\n- Re-planned after the round's 3 failed attempts: "+planReplanReason) {
		t.Errorf("the body =\n%s\nwant the re-planned task", body)
	}

	g.claude(failOut, 1)
	g.pass()
	l := g.leaseOf("5")
	if l.Stage != state.InProgress || l.Issue != n || l.Attempt != 1 {
		t.Errorf("the run after the re-plan leased %+v; want the implementer's on #%d, attempt 1", l, n)
	}
	issue := g.file("issue.5")
	if !strings.Contains(issue, "**Parent:** none   **Scope:** scope:docs   **Priority:** p1") ||
		!strings.Contains(issue, "Re-planned after the round's 3 failed attempts: "+planReplanReason) {
		t.Errorf("the implementer's issue.md =\n%s\nwant the rewritten body", issue)
	}
}
