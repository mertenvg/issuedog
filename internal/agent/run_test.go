package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const fakeOutput = `{"type":"result","subtype":"success","is_error":false,"result":"Done."}` + "\n"

// currentUser is a Credential tests can switch to without privileges.
func currentUser() *syscall.Credential {
	return &syscall.Credential{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid()), NoSetGroups: true}
}

func fakeRun(t *testing.T, mode string, cred *syscall.Credential) (*Runner, Stage) {
	t.Helper()
	claude, err := filepath.Abs(filepath.Join("testdata", "fake-claude"))
	if err != nil {
		t.Fatal(err)
	}
	ctxDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(ctxDir, "prompt.md"), []byte("Implement #27.\nTwo lines."), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Claude: claude, StateDir: t.TempDir(), Credential: cred}
	return r, Stage{
		RunID:      "run-1",
		Dir:        t.TempDir(),
		ContextDir: ctxDir,
		Schema:     []byte(`{"type":"object"}`),
		MaxTurns:   200,
		Timeout:    10 * time.Second,
		Env:        []string{"FAKE_MODE=" + mode, "PATH=" + agentPath},
	}
}

// TestRunSuccess checks the full argument list, with every optional flag set.
func TestRunSuccess(t *testing.T) {
	r, s := fakeRun(t, "success", nil)
	s.MaxBudgetUSD = 2.5
	s.Model = "opus"
	s.Effort = "high"
	s.FallbackModels = []string{"sonnet", "haiku"}
	out, err := r.Run(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != fakeOutput {
		t.Errorf("output = %q, want %q", out, fakeOutput)
	}
	saved, err := os.ReadFile(filepath.Join(r.StateDir, "runs", "run-1.json"))
	if err != nil || !bytes.Equal(saved, out) {
		t.Errorf("result file = %q, %v; want the output", saved, err)
	}
	raw, err := os.ReadFile(filepath.Join(s.Dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	want := []string{
		"-p", "Implement #27.\nTwo lines.",
		"--output-format", "json",
		"--json-schema", `{"type":"object"}`,
		"--append-system-prompt-file", filepath.Join(s.ContextDir, "system.md"),
		"--dangerously-skip-permissions",
		"--no-session-persistence",
		"--max-turns", "200",
		"--max-budget-usd", "2.5",
		"--model", "opus",
		"--effort", "high",
		"--fallback-model", "sonnet,haiku",
	}
	if !slices.Equal(got, want) {
		t.Errorf("args = %q, want %q", got, want)
	}
	if a := args("p", Stage{}); slices.Contains(a, "--max-budget-usd") {
		t.Errorf("args without a budget = %q, want no --max-budget-usd", a)
	}
}

// TestArgsMCPConfig checks that an MCP configuration is passed, as the only
// one claude loads, after the other flags, and that without one the
// arguments are as they were.
func TestArgsMCPConfig(t *testing.T) {
	s := Stage{Model: "opus"}
	base := args("p", s)
	if slices.ContainsFunc(base, func(a string) bool { return strings.Contains(a, "mcp") }) {
		t.Errorf("args without an MCP config = %q, want no MCP flag", base)
	}
	s.MCPConfig = "/run/issuedog/r1-verify/mcp.json"
	got := args("p", s)
	want := append(slices.Clone(base), "--mcp-config", "/run/issuedog/r1-verify/mcp.json", "--strict-mcp-config")
	if !slices.Equal(got, want) {
		t.Errorf("args = %q, want %q", got, want)
	}
}

// TestArgsModelFlags checks that --model, --effort and --fallback-model are
// passed only when set, after the fixed flags.
func TestArgsModelFlags(t *testing.T) {
	base := args("p", Stage{})
	tests := []struct {
		name string
		s    Stage
		want []string
	}{
		{name: "none", want: []string{}},
		{name: "model", s: Stage{Model: "opus"}, want: []string{"--model", "opus"}},
		{name: "effort", s: Stage{Effort: "xhigh"}, want: []string{"--effort", "xhigh"}},
		{name: "one fallback", s: Stage{FallbackModels: []string{"sonnet"}}, want: []string{"--fallback-model", "sonnet"}},
		{name: "two fallbacks", s: Stage{FallbackModels: []string{"sonnet", "haiku"}}, want: []string{"--fallback-model", "sonnet,haiku"}},
		{name: "empty fallback list", s: Stage{FallbackModels: []string{}}, want: []string{}},
		{
			name: "all",
			s:    Stage{Model: "claude-opus-5-5", Effort: "low", FallbackModels: []string{"sonnet", "haiku"}},
			want: []string{"--model", "claude-opus-5-5", "--effort", "low", "--fallback-model", "sonnet,haiku"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := args("p", tt.s)
			if len(got) < len(base) || !slices.Equal(got[:len(base)], base) {
				t.Fatalf("args = %q, want them to start with %q", got, base)
			}
			if tail := got[len(base):]; !slices.Equal(tail, tt.want) {
				t.Errorf("model flags = %q, want %q", tail, tt.want)
			}
		})
	}
}

func TestRunFailures(t *testing.T) {
	tests := []struct {
		name    string
		mode    string
		runID   string
		cred    *syscall.Credential
		wantErr string
		wantOut string
		setup   bool // a *SetupError, not the agent's failure
		// public: a *PublicCauseError, which a public comment may quote
		// (SPEC §5.3): only the timeout, named from s.Timeout, where the
		// context's error would only say "context deadline exceeded".
		public bool
	}{
		{name: "non-zero exit", mode: "fail", wantErr: "exit status 1", wantOut: "error_max_turns"},
		{name: "timeout", mode: "hang", wantErr: "running claude: run timed out after 300ms", public: true},
		{name: "timeout with credential", mode: "hang", cred: currentUser(), wantErr: "running claude: run timed out after 300ms", public: true},
		{name: "run ID with a path", mode: "success", runID: "../run-1", wantErr: "invalid run ID", setup: true},
		{name: "empty run ID", mode: "success", runID: "", wantErr: "invalid run ID", setup: true},
		{name: "no environment", mode: "success", wantErr: "no agent environment", setup: true},
		{name: "no prompt", mode: "success", wantErr: "reading the prompt", setup: true},
		{name: "no claude", mode: "success", wantErr: "starting claude", setup: true},
		{name: "result not saved", mode: "success", wantErr: "saving the result", wantOut: "Done."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, s := fakeRun(t, tt.mode, tt.cred)
			if tt.mode == "hang" {
				s.Timeout = 300 * time.Millisecond
				// claude's child holds its output open for 300s, and the wait
				// for that output is an hour. So only the group kill ends the
				// run within the bound below, which is generous so a loaded
				// machine doesn't fail it.
				r.waitDelay = time.Hour
			}
			switch tt.wantErr {
			case "invalid run ID":
				s.RunID = tt.runID
			case "no agent environment":
				s.Env = nil
			case "reading the prompt":
				s.ContextDir = t.TempDir()
			case "starting claude":
				r.Claude = filepath.Join(t.TempDir(), "none")
			case "saving the result":
				// A file where the runs dir goes.
				if err := os.WriteFile(filepath.Join(r.StateDir, "runs"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			start := time.Now()
			out, err := r.Run(context.Background(), s)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
			}
			var pc *PublicCauseError
			if errors.As(err, &pc) != tt.public {
				t.Errorf("err = %v, a *PublicCauseError: %t, want %t", err, !tt.public, tt.public)
			}
			var setup *SetupError
			if errors.As(err, &setup) != tt.setup {
				t.Errorf("err = %v, a *SetupError: %t, want %t", err, !tt.setup, tt.setup)
			}
			if !strings.Contains(string(out), tt.wantOut) {
				t.Errorf("output = %q, want it to contain %q", out, tt.wantOut)
			}
			if entries, _ := os.ReadDir(filepath.Join(r.StateDir, "runs")); len(entries) != 0 {
				t.Errorf("a failed run left files in runs: %v", entries)
			}
			if tt.mode != "hang" {
				return
			}
			if d := time.Since(start); d >= time.Minute {
				t.Errorf("Run took %v; the group kill should close claude's output at once", d)
			}
			waitChildDead(t, s.Dir)
		})
	}
}

// TestRunCommandSetup: the command Run starts gets the stage's directory and
// environment, the output and stderr writers, its own process group, and a
// WaitDelay of 5s, or the one a test sets. TestRunCommandCancelKillsGroup
// checks its Cancel.
func TestRunCommandSetup(t *testing.T) {
	t.Parallel()
	s := Stage{Dir: "/work", Env: []string{"A=1"}}
	var stdout, stderr bytes.Buffer
	for _, tt := range []struct {
		name      string
		waitDelay time.Duration
		want      time.Duration
	}{
		{name: "default", want: 5 * time.Second},
		{name: "an hour set", waitDelay: time.Hour, want: time.Hour},
	} {
		r := &Runner{Claude: "/nonexistent/claude", Stderr: &stderr, waitDelay: tt.waitDelay}
		cmd := r.command(context.Background(), s, "p", &stdout)
		if cmd.WaitDelay != tt.want {
			t.Errorf("%s: WaitDelay = %v, want %v", tt.name, cmd.WaitDelay, tt.want)
		}
		if cmd.Dir != s.Dir || !slices.Equal(cmd.Env, s.Env) || cmd.Stdout != &stdout || cmd.Stderr != &stderr {
			t.Errorf("%s: Dir %q, Env %q, Stdout %p, Stderr %p; want %q, %q, %p, %p", tt.name, cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr, s.Dir, s.Env, &stdout, &stderr)
		}
		if a := cmd.SysProcAttr; a == nil || !a.Setpgid {
			t.Errorf("%s: SysProcAttr = %+v, want its own process group", tt.name, a)
		}
	}
}

// TestRunCommandCancelKillsGroup: the command's Cancel, which exec calls when
// Run's context is done, kills claude's whole process group, so a child that
// holds claude's output open dies with it. exec's own Cancel would kill only
// claude.
func TestRunCommandCancelKillsGroup(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		cred *syscall.Credential
	}{
		{name: "daemon uid"},
		{name: "with credential", cred: currentUser()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, s := fakeRun(t, "hang", tt.cred)
			cmd := r.command(context.Background(), s, "p", io.Discard)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waited := false
			t.Cleanup(func() {
				// A failed test may leave claude's group running.
				if waited {
					return
				}
				if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					t.Errorf("killing the fake claude's group: %v", err)
				}
			})
			waitChildStarted(t, s.Dir)
			if err := cmd.Cancel(); err != nil {
				t.Errorf("Cancel = %v, want nil", err)
			}
			waitChildDead(t, s.Dir)
			err := cmd.Wait()
			waited = true
			if err == nil {
				t.Error("Wait = nil, want claude killed")
			}
		})
	}
}

// waitChildStarted fails the test unless the fake script records its child's
// pid in dir/child.pid within a minute, which is generous so a loaded machine
// doesn't fail it.
func waitChildStarted(t *testing.T, dir string) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		// echo writes the pid and its newline at once, so a newline means
		// the whole pid is there.
		if raw, err := os.ReadFile(filepath.Join(dir, "child.pid")); err == nil && bytes.HasSuffix(raw, []byte("\n")) {
			return
		}
	}
	t.Fatal("the fake claude recorded no child within a minute")
}

// A run the caller's context ends, as when the daemon stops, fails with the
// caller's error, not as the stage's timeout, so it's no *PublicCauseError
// naming one.
func TestRunCallerDeadlineIsNoTimeout(t *testing.T) {
	t.Parallel()
	r, s := fakeRun(t, "hang", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := r.Run(ctx, s)
	var pc *PublicCauseError
	if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &pc) {
		t.Errorf("err = %v; want the caller's deadline, not the stage's timeout", err)
	}
	waitChildDead(t, s.Dir)
}

func TestRunKillsLeftovers(t *testing.T) {
	r, s := fakeRun(t, "background", nil)
	if _, err := r.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	waitChildDead(t, s.Dir)
}

// waitChildDead fails the test unless the child the fake script recorded in
// dir/child.pid exits (or is a zombie) within a minute. The child sleeps 300s,
// so one that wasn't killed still fails. The minute is generous so a loaded
// machine doesn't fail it.
func waitChildDead(t *testing.T, dir string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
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
	t.Errorf("child %d outlived the run", pid)
}

// TestKillAllRefusesTheDaemonsUid: killing every process of the daemon's
// own uid would kill the daemon, so KillAll refuses it, and a nil
// credential, which runs as the daemon.
func TestKillAllRefusesTheDaemonsUid(t *testing.T) {
	t.Parallel()
	for _, cred := range []*syscall.Credential{nil, currentUser()} {
		if err := KillAll(cred); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("KillAll(%+v) = %v, want it refused", cred, err)
		}
	}
}

func TestSysProcAttr(t *testing.T) {
	cred := &syscall.Credential{Uid: 10002, Gid: 10002, Groups: []uint32{}}
	a := (&Runner{Credential: cred}).sysProcAttr()
	if !a.Setpgid || a.Credential != cred || len(a.AmbientCaps) != 0 {
		t.Errorf("SysProcAttr = %+v, want its own process group, the credential and no ambient capabilities", a)
	}
}

func TestUserCredential(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	c, err := UserCredential(u.Username)
	if err != nil {
		t.Fatal(err)
	}
	if int(c.Uid) != os.Getuid() || int(c.Gid) != os.Getgid() || c.Groups == nil || len(c.Groups) != 0 || c.NoSetGroups {
		t.Errorf("credential = %+v, want uid %d, gid %d and no supplementary groups", c, os.Getuid(), os.Getgid())
	}
	if _, err := UserCredential("no-such-user-issuedog"); err == nil {
		t.Error("an unknown user should fail")
	}
}

// TestSaveResultDirSyncAfterRename syncs the runs dir once, after the
// result is renamed into place.
func TestSaveResultDirSyncAfterRename(t *testing.T) {
	t.Parallel()
	r := &Runner{StateDir: t.TempDir()}
	dir := filepath.Join(r.StateDir, "runs")
	path := filepath.Join(dir, "run-1.json")
	var synced []string
	r.dirSyncFunc = func(d string) error {
		synced = append(synced, d)
		if got, err := os.ReadFile(path); err != nil || string(got) != fakeOutput {
			t.Errorf("at the sync, the result file = %q, %v; want the output in place", got, err)
		}
		return nil
	}
	if err := r.saveResult("run-1", []byte(fakeOutput)); err != nil {
		t.Fatal(err)
	}
	if len(synced) != 1 || synced[0] != dir {
		t.Errorf("synced %q, want [%q]", synced, dir)
	}
}

// TestSaveResultDirSyncErrorReturned returns a failed sync's error, wrapped
// and naming the result, and leaves no temp file. The renamed result
// stays: the data in it is synced already, and a run whose result wasn't
// saved fails, so the daemon's cleanup removes it.
func TestSaveResultDirSyncErrorReturned(t *testing.T) {
	t.Parallel()
	r := &Runner{StateDir: t.TempDir()}
	errSync := errors.New("sync failed")
	r.dirSyncFunc = func(string) error { return errSync }
	err := r.saveResult("run-1", []byte(fakeOutput))
	if !errors.Is(err, errSync) {
		t.Fatalf("err = %v, want the sync error", err)
	}
	if !strings.Contains(err.Error(), "run-1.json") {
		t.Errorf("err = %v, want it to name run-1.json", err)
	}
	entries, rerr := os.ReadDir(filepath.Join(r.StateDir, "runs"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(entries) != 1 || entries[0].Name() != "run-1.json" {
		t.Errorf("runs has %v, want only run-1.json", entries)
	}
}

// TestRunDirSyncErrorFailsTheRun fails a run whose result's sync fails,
// as one whose result can't be saved, and still returns its output.
func TestRunDirSyncErrorFailsTheRun(t *testing.T) {
	t.Parallel()
	r, s := fakeRun(t, "success", nil)
	errSync := errors.New("sync failed")
	r.dirSyncFunc = func(string) error { return errSync }
	out, err := r.Run(context.Background(), s)
	if !errors.Is(err, errSync) || !strings.Contains(err.Error(), "saving the result") {
		t.Fatalf("err = %v, want the sync error, as a failure to save the result", err)
	}
	var setup *SetupError
	if errors.As(err, &setup) {
		t.Errorf("err = %v is a *SetupError, want it not to be", err)
	}
	if string(out) != fakeOutput {
		t.Errorf("output = %q, want %q", out, fakeOutput)
	}
}
