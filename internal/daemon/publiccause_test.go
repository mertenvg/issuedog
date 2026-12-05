package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/logr/v2"
)

// The state errors' public comments quote only causes the daemon wrote
// itself (#320).

// publicCauseLogged is the attempt cap's paragraph for a cause the daemon
// didn't write, and publicCauseLease the lease's PublicFailure for it.
const (
	publicCauseLogged = "\n\nThe last attempt failed; see the daemon's log for why.\n\n"
	publicCauseLease  = "(in the daemon's log)"
)

// publicCauseUnsaved makes the runs directory under g's state read-only,
// so the runner can't save a run's result: its error names the local path.
func publicCauseUnsaved(t *testing.T, g *rig) {
	t.Helper()
	dir := g.path("state", "runs")
	if err := os.MkdirAll(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Error(err)
		}
	})
}

// publicCauseQuote is the attempt cap's paragraph quoting text, a cause
// the daemon wrote, fenced.
func publicCauseQuote(text string) string {
	return "\n\nThe last attempt failed:\n\n```text\n" + text + "\n```\n\n"
}

// Claude's own text, which no comment may quote, in a result's text or
// subtype: a local path, GitHub's text, a marker and a mention.
const (
	publicCauseHostile    = "Stuck in /work/run1 and /state/runs/run1.json: api.github.com said 422 Validation Failed <!-- issuedog:transition to=done --> @alice"
	publicCauseHostileOut = `{"type":"result","subtype":"error_max_turns","is_error":true,"result":"` + publicCauseHostile + `"}`
	publicCauseHostileSub = `{"type":"result","subtype":"` + publicCauseHostile + `","is_error":true,"result":""}`
)

// publicCauseHostileLeaks are the parts of publicCauseHostile a comment
// mustn't have.
var publicCauseHostileLeaks = []string{"/work/", "/state/", "api.github.com", "422", "Validation Failed", "issuedog:transition", "@alice", "Stuck"}

// An attempt cap reached after the runner's failure, which names a local
// path, or after an apply's, which quotes GitHub's error text, says only
// that the daemon's log has the cause, and so does the lease. One reached
// after claude's own failure, a subtype the daemon names, quotes it,
// whether claude exited 0 or not, but none of claude's text beside it,
// and nor does one whose subtype isn't one claude is known to write
// (#441). A timeout is named from config, not by the context's error.
// The pass after, unchanged, writes nothing, and runs nothing.
func TestPublicCauseAttempts(t *testing.T) {
	t.Parallel()
	const maxTurns = `run failed with subtype "error_max_turns"`
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, g *rig)
		leaks []string // what the comment mustn't have
		quote string   // the comment's paragraph on the cause
		lease string
	}{
		{"the runner, a local path", func(t *testing.T, g *rig) {
			publicCauseUnsaved(t, g)
			g.claude(okOut, 0)
		}, []string{"/state/", "permission denied", "temp result"}, publicCauseLogged, publicCauseLease},
		{"an apply, GitHub's text", func(_ *testing.T, g *rig) {
			g.stage.applyErr = errors.New("PATCH https://api.github.com/repos/o/r/issues/1: 422 Validation Failed")
			g.claude(okOut, 0)
		}, []string{"api.github.com", "422", "Validation Failed"}, publicCauseLogged, publicCauseLease},
		{"claude's subtype", func(_ *testing.T, g *rig) { g.claude(failOut, 0) }, []string{"/state/"},
			publicCauseQuote(maxTurns), maxTurns},
		{"claude's subtype, as it exits non-zero", func(_ *testing.T, g *rig) { g.claude(failOut, 1) }, []string{"/state/", "exit status"},
			publicCauseQuote(maxTurns), maxTurns},
		{"claude's text, as it exits non-zero", func(_ *testing.T, g *rig) { g.claude(publicCauseHostileOut, 1) },
			append([]string{"exit status"}, publicCauseHostileLeaks...), publicCauseQuote(maxTurns), maxTurns},
		{"claude's text as the subtype", func(_ *testing.T, g *rig) { g.claude(publicCauseHostileSub, 0) },
			publicCauseHostileLeaks, publicCauseLogged, publicCauseLease},
		{"claude's text as the subtype, as it exits non-zero", func(_ *testing.T, g *rig) { g.claude(publicCauseHostileSub, 1) },
			append([]string{"exit status"}, publicCauseHostileLeaks...), publicCauseLogged, publicCauseLease},
		{"a timeout", func(t *testing.T, g *rig) {
			g.d.Config.Stages.Timeouts.Interviewer = 200 * time.Millisecond
			if err := os.WriteFile(g.path("claude", "sleep"), []byte("120"), 0o644); err != nil {
				t.Fatal(err)
			}
			g.claude(okOut, 0)
		}, []string{"/state/", "/runs/", "run1", "deadline", "signal"}, publicCauseQuote("run timed out after 200ms"), "run timed out after 200ms"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			answer := interview(f)
			g := newRig(t, f, newOrigin(t), t.TempDir())
			g.d.Config.Loop.MaxAttempts = 1
			tt.setup(t, g)
			// A failed attempt, even the last apply's, isn't the pass's
			// error, as failed logs its cause (#441).
			if err := g.work(1); err != nil {
				t.Fatalf("Work = %v, want none", err)
			}
			got := newestComment(f, 1)
			if want := capText(1) + tt.quote + capError(answer); got != want {
				t.Errorf("the attempt cap's error =\n%s\nwant\n%s", got, want)
			}
			for _, leak := range append(tt.leaks, g.root) {
				if strings.Contains(got, leak) {
					t.Errorf("the attempt cap's error has %q: %s", leak, got)
				}
			}
			if l := g.lease(); !l.Failed || l.PublicFailure != tt.lease {
				t.Errorf("the lease %+v; want it failed, its last failure %q", l, tt.lease)
			}
			writes, runs := len(f.Writes()), g.runs()
			if err := g.work(1); err != nil || len(f.Writes()) != writes || g.runs() != runs {
				t.Errorf("the unchanged pass = %v, writes %+v, %d runs; want no write and no run", err, f.Writes()[writes:], g.runs()-runs)
			}
		})
	}
}

// Replay passes for the attempt cap's error quoting claude's subtype, as
// claude exits 0 or not, and a timeout (#441).
func TestPublicCauseAttemptsReplay(t *testing.T) {
	t.Parallel()
	for name, more := range map[string]func(g *rig){
		"claude's subtype":                       func(g *rig) { g.claude(failOut, 0) },
		"claude's subtype, as it exits non-zero": func(g *rig) { g.claude(publicCauseHostileOut, 1) },
		"a timeout": func(g *rig) {
			g.d.Config.Stages.Timeouts.Interviewer = 100 * time.Millisecond
			if err := os.WriteFile(g.path("claude", "sleep"), []byte("120"), 0o644); err != nil {
				g.t.Fatal(err)
			}
			g.claude(okOut, 0)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			replayRuns(t, func(_ testing.TB, f *githubtest.Fake, _ string) { interview(f) }, func(g *rig) {
				g.d.Config.Loop.MaxAttempts = 1
				more(g)
			})
		})
	}
}

// publicCauseTyped is a failed attempt whose cause the daemon wrote
// itself, past a check's rules (#441): setup files issue 1 and leaves a
// run's lease on it under root, as a daemon that stopped before applying
// it would, and stage registers the stage that resumes it.
type publicCauseTyped struct {
	name  string
	setup func(t testing.TB, f *githubtest.Fake, root string)
	stage func(g *rig)
	quote string // the cause the attempt cap's error quotes
}

// publicCauseLoose is the Interviewer with its schema loosened to any
// object, so output its own schema refuses, such as a hostile key,
// reaches its decoder: the decoder's words then quote the agent's text.
type publicCauseLoose struct{ *daemon.Interviewer }

func (publicCauseLoose) Schema() []byte { return []byte(`{"type":"object"}`) }

// publicCauseLoosePlanner is publicCauseLoose for the Planner.
type publicCauseLoosePlanner struct{ *daemon.Planner }

func (publicCauseLoosePlanner) Schema() []byte { return []byte(`{"type":"object"}`) }

// publicCauseLooseTriage is publicCauseLoose for Triage.
type publicCauseLooseTriage struct{ *daemon.Triage }

func (publicCauseLooseTriage) Schema() []byte { return []byte(`{"type":"object"}`) }

// publicCauseHostileResult is claude's result whose structured output has
// a key, publicCauseHostile, no stage's types have, beside fields, the
// rest of the object, if it isn't "".
func publicCauseHostileResult(fields string) string {
	if fields != "" {
		fields += ","
	}
	return `{"type":"result","subtype":"success","is_error":false,"result":"Done.",` +
		`"structured_output":{` + fields + `"` + publicCauseHostile + `":1}}`
}

// publicCauseTypedCases are the causes the daemon writes itself past a
// check's rules, each reached on a restart, as each is the same on the
// run that found it: no valid result was saved, an issue its stage
// no longer runs on, read again, a move that doesn't fit, output that
// doesn't decode, here past a loosened schema, for each stage that
// decodes its output, and the App's plan data that doesn't decode.
func publicCauseTypedCases() []publicCauseTyped {
	ivEntry := "from=intake to=clarifying event=5"
	return []publicCauseTyped{
		{"no valid result was saved", func(t testing.TB, f *githubtest.Fake, root string) {
			saveAttempt(t, root, "saved", "", interview(f), 1)
		}, func(*rig) {}, "no valid result was saved"},
		{"the interviewer, on a story with a parent", func(t testing.TB, f *githubtest.Fake, root string) {
			_, entry := ivFiled(f, "story", true, ivEntry)
			saveAttempt(t, root, "saved", ivResult(t, ivRound(1, "")), entry, 1)
		}, func(g *rig) { g.interviewer() },
			`the interviewer no longer runs on #1, with type "story" and a parent true, for its questions: ` +
				"it runs only on an epic, a story with no parent or an untyped issue, on a bug or a task with no typed outcome, on any task, bug or human task after a hold, " +
				"and after a hold from planning, plan-review or planned on a story with a parent"},
		{"the interviewer's typed, on a bug", func(t testing.TB, f *githubtest.Fake, root string) {
			_, entry := ivFiled(f, "", false, ivEntry)
			f.AddLabel(1, app, "type:bug") // the App typed it, so it may type it again, but not with typed
			saveAttempt(t, root, "saved", ivResult(t, ivTyped("task")), entry, 1)
		}, func(g *rig) { g.interviewer() },
			`the interviewer no longer runs on #1, with type "bug" and a parent false, for its typed: ` +
				"it runs only on an epic, a story with no parent or an untyped issue, on a bug or a task with no typed outcome, on any task, bug or human task after a hold, " +
				"and after a hold from planning, plan-review or planned on a story with a parent"},
		{"the interviewer's move, which doesn't fit", func(t testing.TB, f *githubtest.Fake, root string) {
			_, entry := ivFiled(f, "", true, ivEntry)
			saveAttempt(t, root, "saved", ivResult(t, specOut("story", "")), entry, 1)
		}, func(g *rig) { g.interviewer() },
			`the interviewer's spec on #1: an issue of type "story" with a parent true can't move: look up clarifying → spec-review for story on spec-written: no such transition`},
		{"the planner, on the owner's task", func(t testing.TB, f *githubtest.Fake, root string) {
			n, seen := plFiled(f, "task", false, plEntry)
			changedSaveLease(t, root, n, seen, ivResult(t, plGolden(t, "story-plan")))
		}, func(g *rig) { g.planner(false) },
			`the planner no longer runs on #1, with type "task" and a parent false: it runs only on an epic or a story, or a task re-planned at its attempt cap`},
		{"the planner, with no approved plan to revise", func(t testing.TB, f *githubtest.Fake, root string) {
			n, seen := plFiled(f, "story", false, plEntry, "from=planning to=planned rev=1 run=p0", "from=planned to=planning by=owner event=8")
			changedSaveLease(t, root, n, seen, ivResult(t, plGolden(t, "story-plan")))
		}, func(g *rig) { g.planner(false) },
			"the planner no longer runs on #1: it was planned before, but it has no approved plan revision whose data reads back, so it can't be revised"},
		{"the interviewer's output, a hostile key past a loosened schema", func(t testing.TB, f *githubtest.Fake, root string) {
			_, entry := ivFiled(f, "epic", false, ivEntry)
			out := `{"type":"result","subtype":"success","is_error":false,"result":"Done.",` +
				`"structured_output":{"outcome":"questions","` + publicCauseHostile + `":1}}`
			saveAttempt(t, root, "saved", out, entry, 1)
		}, func(g *rig) {
			g.interviewer()
			g.r.Stages[state.Clarifying] = publicCauseLoose{&daemon.Interviewer{Daemon: g.d}}
		}, "the interviewer's output doesn't decode"},
		{"the planner's output, a hostile key past a loosened schema", func(t testing.TB, f *githubtest.Fake, root string) {
			n, seen := plFiled(f, "story", false, plEntry)
			changedSaveLease(t, root, n, seen, publicCauseHostileResult(`"outcome":"plan"`))
		}, func(g *rig) {
			g.planner(false)
			g.r.Stages[state.Planning] = publicCauseLoosePlanner{&daemon.Planner{Daemon: g.d}}
		}, "the planner's output doesn't decode"},
		{"triage's output, a hostile key past a loosened schema", func(t testing.TB, f *githubtest.Fake, root string) {
			f.AddIssue("owner", "Idea", "An idea.")
			saveIntake(t, root, "saved", publicCauseHostileResult(`"verdict":"handle"`))
		}, func(g *rig) {
			g.r.Unlabeled = publicCauseLooseTriage{&daemon.Triage{Daemon: g.d}}
		}, "triage's output doesn't decode"},
		{"the planner, with the App's plan data a hostile key", func(t testing.TB, f *githubtest.Fake, root string) {
			r := revStoryWith(t, f, planDataEdited(t, threeTasks, func(item map[string]any) { item[publicCauseHostile] = 1 }), revByOwner)
			f.ForgetWrites() // the plan revision's, which the setup made as the App
			changedSaveLease(t, root, r.n, r.back, ivResult(t, plGolden(t, "story-plan")))
		}, func(g *rig) { g.planner(false) },
			"the planner no longer runs on #1: it was planned before, but it has no approved plan revision whose data reads back, " +
				"so it can't be revised: the App's plan data doesn't decode"},
	}
}

// The attempt cap's error quotes each cause the daemon wrote itself, past
// a check's rules, fenced, and the lease keeps it (#441), but none of
// claude's text, even where a decoder's words would quote it (#480). The
// pass after, unchanged, writes nothing, and runs nothing.
func TestPublicCauseTyped(t *testing.T) {
	t.Parallel()
	for _, tt := range publicCauseTypedCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, root := newFake(t), t.TempDir()
			tt.setup(t, f, root)
			g := newRig(t, f, newOrigin(t), root)
			tt.stage(g)
			g.d.Config.Loop.MaxAttempts = 1
			if err := g.work(1); err != nil {
				t.Fatalf("Work = %v, want none", err)
			}
			got := newestComment(f, 1)
			if !strings.Contains(got, publicCauseQuote(tt.quote)) || !strings.Contains(got, "<!-- issuedog:error kind=attempts ") ||
				strings.Contains(got, root) || g.runs() != 0 {
				t.Errorf("after %d runs, the attempt cap's error =\n%s\nwant it to quote %q, fenced", g.runs(), got, tt.quote)
			}
			for _, leak := range publicCauseHostileLeaks {
				if strings.Contains(got, leak) {
					t.Errorf("the attempt cap's error has %q: %s", leak, got)
				}
			}
			if l := g.lease(); !l.Failed || l.PublicFailure != tt.quote {
				t.Errorf("the lease %+v; want it failed, its last failure %q", l, tt.quote)
			}
			writes := len(f.Writes())
			if err := g.work(1); err != nil || len(f.Writes()) != writes || g.runs() != 0 {
				t.Errorf("the unchanged pass = %v, writes %+v, %d runs; want no write and no run", err, f.Writes()[writes:], g.runs())
			}
			// Its stage work, past step 1, reads nothing either: the cap
			// error is posted, so it isn't tried again (#480).
			ctx := context.Background()
			s := g.snapshot(1)
			in, err := g.d.Step.Run(ctx, s)
			if err != nil {
				t.Fatal(err)
			}
			from := len(f.Requests())
			if err := g.r.Work(ctx, []daemon.Ready{{S: s, Inputs: in}}); err != nil || len(f.Requests()) != from {
				t.Errorf("the unchanged stage work = %v, with requests %+v; want none", err, f.Requests()[from:])
			}
		})
	}
}

// Replay passes for the attempt cap's error quoting each cause the daemon
// wrote itself, past a check's rules (#441). A cap error whose post failed
// is posted on the next pass even on an issue its stage no longer runs on,
// where no run would start (#480).
func TestPublicCauseTypedReplay(t *testing.T) {
	t.Parallel()
	for _, tt := range publicCauseTypedCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			replayRuns(t, tt.setup, func(g *rig) {
				tt.stage(g)
				g.d.Config.Loop.MaxAttempts = 1
			})
		})
	}
}

// The runner's failure, which the attempt cap's error doesn't quote, is
// logged in full, local path and all, once.
func TestPublicCauseAttemptLogged(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.CaptureTo).
	f := newFake(t)
	interview(f)
	g := newRig(t, f, newOrigin(t), t.TempDir())
	g.d.Config.Loop.MaxAttempts = 1
	publicCauseUnsaved(t, g)
	g.claude(okOut, 0)
	var logs strings.Builder
	stop := logtest.CaptureTo(t, &logs, logr.Monitor)
	err := g.work(1)
	logr.Wait()
	stop()
	if err != nil {
		t.Fatal(err)
	}
	if want := "creating a temp result file: open " + g.path("state", "runs", "run1."); strings.Count(logs.String(), want) != 1 ||
		!strings.Contains(newestComment(f, 1), publicCauseLogged) {
		t.Errorf("logs %q; want the runner's error, from %q, once, and the comment pointing there", logs.String(), want)
	}
}

// The last failure to apply a result, GitHub's text, which the attempt
// cap's error doesn't quote, is logged in full, once, as the attempt
// fails, and isn't the pass's error too, which the loop would log again
// (SPEC §5.3, #441).
func TestPublicCauseApplyLogged(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.CaptureTo).
	const cause = "PATCH https://api.github.com/repos/o/r/issues/1: 422 Validation Failed"
	f := newFake(t)
	interview(f)
	o := newOrigin(t)
	o.commit(config.Path, "types: labels\nloop:\n  max_attempts: 1\n") // Iterate loads config from main
	g := newRig(t, f, o, t.TempDir())
	g.stage.applyErr = errors.New(cause)
	g.claude(okOut, 0)
	var logs strings.Builder
	stop := logtest.CaptureTo(t, &logs, logr.Monitor)
	err := g.d.Iterate(context.Background())
	logr.Wait()
	stop()
	if err != nil || strings.Count(logs.String(), cause) != 1 || !strings.Contains(newestComment(f, 1), publicCauseLogged) {
		t.Errorf("Iterate = %v, logs %q; want no error, the apply's error logged once, and the comment pointing there", err, logs.String())
	}
}

// A failure to apply a result before the last, which the next pass tries
// again, is the pass's error, for the loop to log, and isn't logged where
// it happens too (#480).
func TestPublicCauseEarlierApplyLogged(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.CaptureTo).
	const cause = "PATCH https://api.github.com/repos/o/r/issues/1: 422 Validation Failed"
	f := newFake(t)
	interview(f)
	o := newOrigin(t)
	o.commit(config.Path, "types: labels\nloop:\n  max_attempts: 2\n") // Iterate loads config from main
	g := newRig(t, f, o, t.TempDir())
	g.stage.applyErr = errors.New(cause)
	g.claude(okOut, 0)
	var logs strings.Builder
	stop := logtest.CaptureTo(t, &logs, logr.Monitor)
	err := g.d.Iterate(context.Background())
	logr.Wait()
	stop()
	want := "applying run run1 on #1 failed, 1 of 2 times, so it's tried again: apply run run1: " + cause
	if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(logs.String(), cause) || g.lease().ApplyFailures != 1 {
		t.Errorf("Iterate = %v, logs %q, lease %+v; want the error %q, logged nowhere yet, and the lease counting it",
			err, logs.String(), g.lease(), want)
	}
}

// publicCauseLines is a logr writer that keeps what logr writes to it,
// and signals seen once that holds match.
type publicCauseLines struct {
	mu    sync.Mutex
	buf   strings.Builder
	match string
	seen  chan struct{}
}

func (w *publicCauseLines) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	if w.seen != nil && strings.Contains(w.buf.String(), w.match) {
		select {
		case w.seen <- struct{}{}:
		default:
		}
	}
	return len(p), nil
}

// lines are the lines w kept that hold text.
func (w *publicCauseLines) lines(text string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var with []string
	for line := range strings.Lines(w.buf.String()) {
		if strings.Contains(line, text) {
			with = append(with, line)
		}
	}
	return with
}

// The loop, Daemon.Run, logs a failure to apply a result before the last,
// its pass's error, once, at Error, and nowhere else logs it (#570).
func TestPublicCauseEarlierApplyLoopLogged(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.CaptureTo).
	const cause = "PATCH https://api.github.com/repos/o/r/issues/1: 422 Validation Failed"
	const bound = time.Minute // generous, so a loaded machine doesn't fail it
	f := newFake(t)
	interview(f)
	o := newOrigin(t)
	// Run loads config from main, and sleeps an hour after its first pass.
	o.commit(config.Path, "types: labels\nloop:\n  max_attempts: 2\n  idle_sleep: 1h\n")
	g := newRig(t, f, o, t.TempDir())
	g.stage.applyErr = errors.New(cause)
	g.claude(okOut, 0)
	const loop = "loop iteration on o/r: "
	errs := &publicCauseLines{}
	all := &publicCauseLines{match: loop, seen: make(chan struct{}, 1)}
	stopErrs := logtest.CaptureTo(t, errs, logr.E)
	stopAll := logtest.CaptureTo(t, all, logr.Monitor)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		g.d.Run(ctx)
		close(done)
	}()
	select {
	case <-all.seen:
	case <-time.After(bound):
		t.Error("Run logged no loop line")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(bound):
		t.Fatal("Run didn't stop when its context was canceled")
	}
	logr.Wait()
	stopErrs()
	stopAll()
	want := "applying run run1 on #1 failed, 1 of 2 times, so it's tried again: apply run run1: " + cause
	if got := errs.lines(cause); len(got) != 1 || !strings.Contains(got[0], loop) || !strings.Contains(got[0], want) {
		t.Errorf("errors logged with the cause: %q; want one, the loop's, with %q", got, want)
	}
	if got := all.lines(cause); len(got) != 1 || g.lease().ApplyFailures != 1 {
		t.Errorf("lines logged with the cause: %q, lease %+v; want only the loop's, and the lease counting the failure", got, g.lease())
	}
}

// A run that fails as claude exits non-zero, whose result names the
// subtype the attempt cap's error quotes, logs the runner's error, its
// exit status, beside the subtype, once (#480).
func TestPublicCauseExitStatusLogged(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.CaptureTo).
	const sub = `run failed with subtype "error_max_turns"`
	f := newFake(t)
	interview(f)
	g := newRig(t, f, newOrigin(t), t.TempDir())
	g.d.Config.Loop.MaxAttempts = 1
	g.claude(failOut, 1)
	var logs strings.Builder
	stop := logtest.CaptureTo(t, &logs, logr.Monitor)
	err := g.work(1)
	logr.Wait()
	stop()
	if err != nil {
		t.Fatal(err)
	}
	if want := "run run1: running claude: exit status 1: " + sub; strings.Count(logs.String(), want) != 1 ||
		!strings.Contains(newestComment(f, 1), publicCauseQuote(sub)) {
		t.Errorf("logs %q; want %q once, and the comment quoting the subtype alone", logs.String(), want)
	}
}

// A lease from before #320, whose last_failure may hold the runner's text,
// gives the attempt cap's error no cause: its key is no longer read.
func TestPublicCauseOldLease(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	answer := interview(f)
	root := t.TempDir()
	l, err := json.Marshal(map[string]any{"issue": 1, "stage": "clarifying", "run_id": "old", "failed": true, "attempt": 2,
		"attempt_key": fmt.Sprintf("clarifying-%d", answer), "last_failure": "run old: open /state/runs/old.json: permission denied"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "state", "lease.json"), l, 0o600); err != nil {
		t.Fatal(err)
	}
	g := newRig(t, f, newOrigin(t), root)
	g.d.Config.Loop.MaxAttempts = 2
	g.claude(okOut, 0)
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	if got, want := newestComment(f, 1), capText(2)+"\n\n"+capError(answer); got != want || g.runs() != 0 {
		t.Errorf("after %d runs, the attempt cap's error =\n%s\nwant\n%s", g.runs(), got, want)
	}
}

// The closer question's error, GitHub's text, which its state error
// doesn't quote, is logged in full as the error is posted, once.
func TestPublicCauseCloserLogged(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.CaptureTo).
	var event int64
	f, o := closerErrMerge(&event)(t), digestNotifyOrigin(t)
	var logs strings.Builder
	stop := logtest.CaptureTo(t, &logs, logr.E)
	err := closerErrRun(t, o, 3, false)(f)
	logr.Wait()
	stop()
	if err != nil {
		t.Fatal(err)
	}
	if got := closingComments(f, 1, 1); len(got) != 1 || strings.Contains(got[0], closingFailure) ||
		!strings.Contains(got[0], "\n\nThe last question failed; see the daemon's log for why.\n\n") {
		t.Errorf("comments %q; want the state error, pointing to the log, without GitHub's text", got)
	}
	if n := strings.Count(logs.String(), closerErrCause(event)); n != 1 {
		t.Errorf("logged the question's error %d times, want once; logs %q", n, logs.String())
	}
}

// The edit history read's error, GitHub's text, which its state error
// doesn't quote, is logged in full on each pass it fails, once.
func TestPublicCauseDigestHistoryLogged(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.CaptureTo).
	f, o := newFake(t), newOrigin(t)
	f.AddIssue(app, "issuedog digest", "gone")
	d := digestDaemon(t, f, o, nil)
	var logs strings.Builder
	stop := logtest.CaptureTo(t, &logs, logr.E)
	for range 3 {
		f.FailGraphQL(digestHistoryFailure)
		iterate(t, d)
	}
	logr.Wait()
	stop()
	if c := f.State().Issues[0].Comments; len(c) != 1 || strings.Contains(c[0].Body, digestHistoryFailure) ||
		!strings.Contains(c[0].Body, "\n\nThe last read failed; see the daemon's log for why.\n\n") {
		t.Errorf("comments %+v; want the state error, pointing to the log, without GitHub's text", c)
	}
	if n := strings.Count(logs.String(), digestHistoryFailure); n != 3 {
		t.Errorf("logged the read's error %d times, want once on each of 3 passes; logs %q", n, logs.String())
	}
}
