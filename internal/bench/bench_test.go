package bench

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/converse"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/node"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/verify"
	"github.com/mertenvg/issuedog/internal/work"
	"github.com/mertenvg/issuedog/internal/workspace"
)

// claude is a fake: it reads the task file its prompt names, and does what
// the task's first line says. Any other task succeeds and reports what the
// run got, with, base64, the MCP configuration file it was given,
// whether only that file's servers load, and the CLAUDE.md it sees. A
// commit, and any other task, report the run's HOME and what was in it as
// the run started.
const claude = `#!/bin/sh
for a; do
	case "$a" in "Your task is in the file "*) prompt="$a" ;; --strict-mcp-config) strict=yes ;; esac
	[ "$prev" = --mcp-config ] && mcp=$(base64 -w0 <"$a")
	prev=$a
done
has=$(ls -A "$HOME" | tr "\n" " ")
task=$(printf '%s' "$prompt" | sed -n 's/^Your task is in the file \(.*\)\. Read all.*/\1/p')
case "$(head -n1 "$task")" in
commit)
	echo "$GIT_AUTHOR_NAME" > made.txt && git add made.txt && git commit -q -m "feat: make it" || exit 3
	echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"what":"Made it.","home":"'"$HOME"'","has":"'"$has"'"}}' ;;
screenshot)
	mkdir -p .issuedog/screenshots && echo shown > .issuedog/screenshots/start-page.png && echo stray > stray.txt || exit 3
	echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"pass":true}}' ;;
limit)
	echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"You have hit your usage limit"}'
	exit 1 ;;
fail)
	echo '{"type":"result","subtype":"error_max_turns","is_error":true}'
	exit 1 ;;
*)
	echo "{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"structured_output\":{\"home\":\"$HOME\",\"has\":\"$has\",\"target\":\"$(git rev-parse -q --verify refs/heads/target)\",\"app\":\"$(cat "$HOME/app" 2>/dev/null)\",\"mcp\":\"$mcp\",\"strict\":\"$strict\",\"claude\":\"$(cat CLAUDE.md 2>/dev/null)\"}}" ;;
esac
`

type fixture struct {
	t      *testing.T
	b      *Bench
	remote string
	work   string
}

func (f *fixture) git(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	is.NoErr(f.t, err, string(out))
	return strings.TrimSpace(string(out))
}

// commit adds a file on a branch of the remote and returns the commit.
func (f *fixture) commit(branch, file, text string) string {
	f.t.Helper()
	f.git(f.work, "checkout", "-q", "-B", branch, "origin/"+branch)
	is.NoErr(f.t, os.WriteFile(filepath.Join(f.work, file), []byte(text), 0o644))
	f.git(f.work, "add", file)
	f.git(f.work, "commit", "-q", "-m", "add "+file)
	f.git(f.work, "push", "-q", "origin", branch)
	return f.git(f.work, "rev-parse", "HEAD")
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	f := &fixture{t: t, remote: filepath.Join(dir, "remote.git"), work: filepath.Join(dir, "work")}
	f.git(dir, "init", "-q", "--bare", "-b", "main", f.remote)
	f.git(dir, "init", "-q", "-b", "main", f.work)
	f.git(f.work, "remote", "add", "origin", f.remote)
	is.NoErr(t, os.WriteFile(filepath.Join(f.work, "a.txt"), []byte("a\n"), 0o644))
	f.git(f.work, "add", "a.txt")
	f.git(f.work, "commit", "-q", "-m", "first")
	f.git(f.work, "push", "-q", "origin", "main")
	f.git(f.work, "fetch", "-q", "origin")

	bin := filepath.Join(dir, "claude")
	is.NoErr(t, os.WriteFile(bin, []byte(claude), 0o755))
	for _, d := range []string{"runs", "ctx", "state", "bundles", "home"} {
		is.NoErr(t, os.Mkdir(filepath.Join(dir, d), 0o755))
	}
	bare := repo.New(f.remote, filepath.Join(dir, "bare.git"))
	ws := &workspace.Workspace{Bare: bare.Dir(), RunsDir: filepath.Join(dir, "runs"), ContextDir: filepath.Join(dir, "ctx")}
	gate, err := agent.NewGate(config.DefaultUsageLimit)
	is.NoErr(t, err)
	cfg := config.Defaults()
	cfg.BaseBranch = "main"
	f.b = &Bench{
		Repo: bare, Workspace: ws, Gate: gate, AppSlug: "issuedog", BundleDir: filepath.Join(dir, "bundles"),
		Token:    func(context.Context) (string, error) { return "token", nil },
		Runner:   &agent.Runner{Claude: bin, StateDir: filepath.Join(dir, "state")},
		Commands: &verify.Commands{Workspace: ws, Timeout: func() time.Duration { return time.Minute }},
		Env:      append(agent.CommandEnv("", filepath.Join(dir, "home")), "PATH="+os.Getenv("PATH")),
		Config:   func(context.Context) (*config.Config, error) { return cfg, nil },
		Now:      time.Now,
	}
	is.NoErr(t, f.b.Sync(context.Background()))
	return f
}

// ownHome checks that the run whose output is raw had an empty HOME of its
// own, RunsDir/<id>-home with id starting with prefix, empty but for the tmp
// dir as the run started, and that it is gone now the run is over.
func ownHome(t *testing.T, b *Bench, raw []byte, prefix string) {
	t.Helper()
	var res struct {
		Out struct{ Home, Has string } `json:"structured_output"`
	}
	is.NoErr(t, json.Unmarshal(raw, &res), string(raw))
	home := res.Out.Home
	is.Equal(t, b.Workspace.RunsDir, filepath.Dir(home), "the HOME is in the runs dir")
	is.True(t, strings.HasPrefix(filepath.Base(home), prefix) && strings.HasSuffix(home, verify.HomeSuffix), home)
	is.Equal(t, "tmp ", res.Out.Has, "the HOME is empty but for its tmp dir")
	_, err := os.Stat(home)
	is.ErrIs(t, err, os.ErrNotExist)
}

func TestABuildRunsCommitsReachTheRemote(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	b := f.b
	base, ok, err := b.Tip(ctx, "main")
	is.NoErr(t, err)
	is.True(t, ok)
	_, ok, err = b.Tip(ctx, "issuedog/1-x")
	is.NoErr(t, err)
	is.False(t, ok)

	raw, head, err := b.Run(ctx, work.Run{ID: "r1-build", Kind: work.BuildRun, Start: base, Target: base,
		Prompt: "commit\n", System: []byte("sys"), Schema: []byte(`{"type":"object"}`)})
	is.NoErr(t, err)
	is.Contains(t, string(raw), "Made it.")
	ownHome(t, b, raw, "r1-build")
	is.True(t, head != base && len(head) == len(base))
	is.Equal(t, "issuedog[bot]", f.git(b.Repo.Dir(), "log", "-1", "--format=%an", head), "the commit is the App's")

	changed, err := b.Changed(ctx, base, head)
	is.NoErr(t, err)
	is.Equal(t, []string{"made.txt"}, changed)

	is.NoErr(t, b.Push(ctx, head, "issuedog/1-x", ""))
	is.Equal(t, head, f.git(f.remote, "rev-parse", "refs/heads/issuedog/1-x"))

	// The verify commands run on that head, and a failure is a result.
	res, err := b.Check(ctx, "r1-check", head, []string{"test -f made.txt", "test -f nope.txt"})
	is.NoErr(t, err)
	is.Len(t, 2, res)
	is.Equal(t, "", res[0].Failure())
	is.True(t, res[1].Failure() != "")

	// The verifier gets the target and an empty HOME of its own.
	raw, vhead, err := b.Run(ctx, work.Run{ID: "r1-verify", Kind: work.VerifyRun, Start: head, Target: base,
		Prompt: "look\n", System: []byte("sys"), Schema: []byte(`{"type":"object"}`)})
	is.NoErr(t, err)
	is.Equal(t, head, vhead)
	is.Contains(t, string(raw), `"target":"`+base+`"`)
	ownHome(t, b, raw, "r1-verify")

	// main moves: the branch is behind, merges cleanly, and the merge
	// commit fast-forwards it.
	base2 := f.commit("main", "b.txt", "b\n")
	is.NoErr(t, b.Sync(ctx))
	upToDate, err := b.Contains(ctx, head, base2)
	is.NoErr(t, err)
	is.False(t, upToDate)
	conflicts, err := b.Conflicts(ctx, base2, head)
	is.NoErr(t, err)
	is.False(t, conflicts)
	merged, paths, err := b.Merge(ctx, 1, base2, head)
	is.NoErr(t, err)
	is.Len(t, 0, paths)
	again, _, err := b.Merge(ctx, 1, base2, head)
	is.NoErr(t, err)
	is.Equal(t, merged, again, "the same pair gives the same commit")
	is.Equal(t, head+" "+base2, f.git(b.Repo.Dir(), "log", "-1", "--format=%P", merged))
	is.NoErr(t, b.Push(ctx, merged, "issuedog/1-x", head))
	upToDate, err = b.Contains(ctx, merged, base2)
	is.NoErr(t, err)
	is.True(t, upToDate)
	changed, err = b.Changed(ctx, base2, merged)
	is.NoErr(t, err)
	is.Equal(t, []string{"made.txt"}, changed, "only the pull request's own change")

	// A conflicting change on main.
	base3 := f.commit("main", "made.txt", "other\n")
	is.NoErr(t, b.Sync(ctx))
	_, paths, err = b.Merge(ctx, 1, base3, merged)
	is.NoErr(t, err)
	is.Equal(t, []string{"made.txt"}, paths)

	// Nothing is left behind.
	for _, d := range []string{b.Workspace.RunsDir, b.Workspace.ContextDir, b.BundleDir} {
		left, err := os.ReadDir(d)
		is.NoErr(t, err)
		left = slices.DeleteFunc(left, func(e os.DirEntry) bool { return e.Name() == ".agent.gitconfig" })
		is.Len(t, 0, left, d)
	}
}

func TestLinesAreThoseThePullRequestAddsOrChanges(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	b := f.b
	f.commit("main", "lines.txt", "one\ntwo\nthree\n")
	f.git(f.work, "push", "-q", "origin", "main:issuedog/1-x")
	f.git(f.work, "fetch", "-q", "origin")
	head := f.commit("issuedog/1-x", "lines.txt", "one\n2\nthree\nfour\n")
	base := f.commit("main", "lines.txt", "zero\none\ntwo\nthree\n")
	is.NoErr(t, b.Sync(ctx))

	lines, err := b.Lines(ctx, base, head, "lines.txt")
	is.NoErr(t, err)
	is.Equal(t, []int{2, 4}, lines, "the changed line and the added one, from the merge base and not main's tip")
	lines, err = b.Lines(ctx, base, head, "a.txt")
	is.NoErr(t, err)
	is.Len(t, 0, lines, "a file the diff doesn't change")
}

func TestATurnAFailureAndTheLimit(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	b := f.b
	turn := interpret.Turn{Task: interpret.Converse, Node: node.Node{Number: 7, Title: "T"}}
	raw, err := b.Ask(ctx, turn)
	is.NoErr(t, err)
	is.Contains(t, string(raw), `"structured_output"`)
	ownHome(t, b, raw, "turn-7-")

	base, _, err := b.Tip(ctx, "main")
	is.NoErr(t, err)
	run := work.Run{ID: "r2-build", Kind: work.BuildRun, Start: base, Prompt: "fail\n", System: []byte("s"), Schema: []byte(`{"type":"object"}`)}
	_, _, err = b.Run(ctx, run)
	is.Err(t, err, "error_max_turns")
	is.False(t, errors.Is(err, work.ErrUsageLimit))

	run.ID, run.Prompt = "r3-build", "limit\n"
	_, _, err = b.Run(ctx, run)
	is.ErrIs(t, err, work.ErrUsageLimit)
	// The gate is closed now, for a turn too, and no run starts.
	_, err = b.Ask(ctx, turn)
	is.ErrIs(t, err, converse.ErrUsageLimit)

	stopped, cancel := context.WithCancel(ctx)
	cancel()
	b.Gate, err = agent.NewGate(config.DefaultUsageLimit)
	is.NoErr(t, err)
	run.ID, run.Prompt = "r4-build", "commit\n"
	_, _, err = b.Run(stopped, run)
	is.ErrIs(t, err, context.Canceled)
}

// waitDead fails the test unless pid exits (or is a zombie) within a
// minute.
func waitDead(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if err != nil {
			return
		}
		if i := bytes.LastIndexByte(stat, ')'); i > 0 && len(stat) > i+2 && (stat[i+2] == 'Z' || stat[i+2] == 'X') {
			return
		}
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("process %d outlived the run", pid)
}

func TestAVerifyRunStartsTheAppAndStopsIt(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	b := f.b
	base, _, err := b.Tip(ctx, "main")
	is.NoErr(t, err)
	run := work.Run{ID: "r5-verify", Kind: work.VerifyRun, Start: base, Target: base,
		Prompt: "look\n", System: []byte("sys"), Schema: []byte(`{"type":"object"}`)}
	cfg := config.Defaults()
	cfg.BaseBranch = "main"
	b.Config = func(context.Context) (*config.Config, error) { return cfg, nil }
	pidFile := filepath.Join(t.TempDir(), "pid")
	// The app tells the verifier it runs through the HOME they share.
	start := `echo $$ >` + pidFile + `; echo running >"$HOME/app"; exec sleep 60`

	// Without an app section, no app starts.
	raw, _, err := b.Run(ctx, run)
	is.NoErr(t, err)
	is.Contains(t, string(raw), `"app":""`)
	_, err = os.Stat(pidFile)
	is.ErrIs(t, err, os.ErrNotExist)

	// With one, the app runs while the verifier does, and is stopped after.
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	cfg.App = &config.App{Start: start, URL: srv.URL, ReadyTimeout: time.Minute}
	run.ID = "r6-verify"
	raw, _, err = b.Run(ctx, run)
	is.NoErr(t, err)
	is.Contains(t, string(raw), `"app":"running"`)
	raw2, err := os.ReadFile(pidFile)
	is.NoErr(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw2)))
	is.NoErr(t, err)
	waitDead(t, pid)

	// An app that never answers fails the run before the verifier runs,
	// with the end of its output.
	url := srv.URL
	srv.Close()
	cfg.App = &config.App{Start: "echo not yet; exec sleep 60", URL: url, ReadyTimeout: 500 * time.Millisecond}
	run.ID = "r7-verify"
	raw, _, err = b.Run(ctx, run)
	var notReady *verify.AppNotReadyError
	is.True(t, errors.As(err, &notReady), err)
	is.Equal(t, verify.AppNotReadyError{URL: url, Timeout: 500 * time.Millisecond, Output: "not yet\n"}, *notReady)
	is.Len(t, 0, raw, "the verifier didn't run")

	// Nothing is left behind.
	for _, d := range []string{b.Workspace.RunsDir, b.Workspace.ContextDir} {
		left, err := os.ReadDir(d)
		is.NoErr(t, err)
		left = slices.DeleteFunc(left, func(e os.DirEntry) bool { return e.Name() == ".agent.gitconfig" })
		is.Len(t, 0, left, d)
	}
}

func TestAVerifyRunWithAnAppGetsTheBrowser(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	b := f.b
	b.Commands.Proxy = "http://127.0.0.1:3128"
	base, _, err := b.Tip(ctx, "main")
	is.NoErr(t, err)
	got := func(raw []byte) (mcp []byte, strict string) {
		t.Helper()
		var res struct {
			Out struct {
				MCP    string `json:"mcp"`
				Strict string `json:"strict"`
			} `json:"structured_output"`
		}
		is.NoErr(t, json.Unmarshal(raw, &res), string(raw))
		mcp, err := base64.StdEncoding.DecodeString(res.Out.MCP)
		is.NoErr(t, err)
		return mcp, res.Out.Strict
	}

	// Without an app's URL, claude gets no MCP flag.
	run := work.Run{ID: "r8-verify", Kind: work.VerifyRun, Start: base, Target: base,
		Prompt: "look\n", System: []byte("sys"), Schema: []byte(`{"type":"object"}`)}
	raw, _, err := b.Run(ctx, run)
	is.NoErr(t, err)
	mcp, strict := got(raw)
	is.Len(t, 0, mcp)
	is.Equal(t, "", strict)

	// With one, its MCP configuration is the browser's server alone.
	run.ID, run.AppURL = "r9-verify", "http://127.0.0.1:3000/"
	raw, _, err = b.Run(ctx, run)
	is.NoErr(t, err)
	mcp, strict = got(raw)
	is.Equal(t, "yes", strict)
	var conf struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	is.NoErr(t, json.Unmarshal(mcp, &conf), string(mcp))
	is.Len(t, 1, conf.Servers)
	server, ok := conf.Servers["playwright"]
	is.True(t, ok, string(mcp))
	is.Equal(t, "mcp-server-playwright", server.Command)
	is.Equal(t, []string{
		"--headless", "--isolated", "--browser", "chromium", "--no-sandbox",
		"--viewport-size", "1280,720",
		"--proxy-server", "http://127.0.0.1:3128",
		"--proxy-bypass", "localhost,127.0.0.1,[::1]",
		"--output-dir", filepath.Join(b.Workspace.Dir("r9-verify"), ".issuedog", "screenshots"),
	}, server.Args)

	// A build run gets no browser, whatever it is given.
	run = work.Run{ID: "r10-build", Kind: work.BuildRun, Start: base, Target: base,
		Prompt: "look\n", System: []byte("sys"), Schema: []byte(`{"type":"object"}`), AppURL: "http://127.0.0.1:3000/"}
	raw, _, err = b.Run(ctx, run)
	is.NoErr(t, err)
	mcp, strict = got(raw)
	is.Len(t, 0, mcp)
	is.Equal(t, "", strict)
}

// TestAVerifyRunCommitsItsScreenshots: the screenshots the verifier of a
// repo with an app saved are committed by the App on the run's start and
// handed off, and the run's head is that commit; nothing else it wrote goes
// in, nor the base branch's CLAUDE.md its working tree held in place of the
// branch's. A run that changed no screenshot, or a verifier with no app,
// makes no commit, and its head is its start.
func TestAVerifyRunCommitsItsScreenshots(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	b := f.b
	base := f.commit("main", "CLAUDE.md", "base\n")
	branch := f.commit("main", "CLAUDE.md", "branch\n")
	is.NoErr(t, b.Sync(ctx))
	run := work.Run{ID: "r11-verify", Kind: work.VerifyRun, Start: branch, Target: base, AppURL: "http://127.0.0.1:3000/",
		Prompt: "screenshot\n", System: []byte("sys"), Schema: []byte(`{"type":"object"}`)}

	_, head, err := b.Run(ctx, run)
	is.NoErr(t, err)
	is.True(t, head != branch && len(head) == len(branch))
	is.Equal(t, branch, f.git(b.Repo.Dir(), "log", "-1", "--format=%P", head))
	is.Equal(t, "issuedog[bot] issuedog[bot]@users.noreply.github.com", f.git(b.Repo.Dir(), "log", "-1", "--format=%an %ae", head), "the commit is the App's")
	changed, err := b.Changed(ctx, branch, head)
	is.NoErr(t, err)
	is.Equal(t, []string{".issuedog/screenshots/start-page.png"}, changed)
	is.Equal(t, "branch", f.git(b.Repo.Dir(), "show", head+":CLAUDE.md"))

	// The same screenshot again changes nothing.
	run.ID, run.Start = "r12-verify", head
	_, again, err := b.Run(ctx, run)
	is.NoErr(t, err)
	is.Equal(t, head, again)

	// Without an app, nothing the verifier wrote is committed.
	run.ID, run.Start, run.AppURL = "r13-verify", branch, ""
	_, none, err := b.Run(ctx, run)
	is.NoErr(t, err)
	is.Equal(t, branch, none)
}

// TestAVerifyRunReadsTheBaseBranchsClaudeConfiguration: on a branch that
// changes CLAUDE.md, the verifier sees the base branch's, where a build run
// sees the branch's, and the verifier's head is still the branch's.
func TestAVerifyRunReadsTheBaseBranchsClaudeConfiguration(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	b := f.b
	base := f.commit("main", "CLAUDE.md", "base")
	branch := f.commit("main", "CLAUDE.md", "branch")
	is.NoErr(t, b.Sync(ctx))
	run := work.Run{ID: "r14-verify", Kind: work.VerifyRun, Start: branch, Target: base,
		Prompt: "look\n", System: []byte("sys"), Schema: []byte(`{"type":"object"}`)}

	raw, head, err := b.Run(ctx, run)
	is.NoErr(t, err)
	is.Contains(t, string(raw), `"claude":"base"`)
	is.Equal(t, branch, head)

	run.ID, run.Kind = "r15-build", work.BuildRun
	raw, _, err = b.Run(ctx, run)
	is.NoErr(t, err)
	is.Contains(t, string(raw), `"claude":"branch"`)
}
