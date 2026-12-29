package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/egress"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/hub/hubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/repo"
)

// runLogged runs the program and returns its exit code and what it logged.
// It reads the process-wide logr output, so a test that calls it is not
// parallel.
func runLogged(t *testing.T, args, environ []string) (int, string) {
	t.Helper()
	var logs bytes.Buffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	defer stop()
	code := run(args, environ, nil, io.Discard)
	logr.Wait()
	return code, logs.String()
}

// TestRunPlainOutput checks that the version and help text go to stdout as
// plain text, not through logr, which would add log metadata.
func TestRunPlainOutput(t *testing.T) {
	// Not parallel: it reads the process-wide logr output, and sets version.
	oldVersion := version
	version = "v1.2.3"
	t.Cleanup(func() { version = oldVersion })
	for _, tc := range []struct {
		args    []string
		environ []string
		want    string
	}{
		{[]string{"--version"}, nil, "issuedog v1.2.3\nimage none\n"},
		{[]string{"--version"}, []string{"ISSUEDOG_IMAGE_VERSION="}, "issuedog v1.2.3\nimage none\n"},
		{[]string{"--version"}, []string{"HOME=/work", "ISSUEDOG_IMAGE_VERSION=v1.0.0"}, "issuedog v1.2.3\nimage v1.0.0\n"},
		{[]string{"-h"}, nil, usage + "\n"},
		{[]string{"key", "import", "-h"}, nil, usage + "\n"},
	} {
		var logs, stdout bytes.Buffer
		stop := logtest.CaptureTo(t, &logs, logr.All)
		code := run(tc.args, tc.environ, nil, &stdout)
		logr.Wait()
		stop()
		if code != 0 || stdout.String() != tc.want || logs.Len() != 0 {
			t.Errorf("%q with %q: exit code %d, stdout %q, logs %q; want 0, %q and no logs", tc.args, tc.environ, code, stdout.String(), logs.String(), tc.want)
		}
	}
}

func TestBinaryVersion(t *testing.T) {
	t.Parallel()
	moduleCache := &debug.BuildInfo{Main: debug.Module{Path: "github.com/mertenvg/issuedog", Version: "v0.0.0-20261212162007-e94173f0a1b2"}}
	vcsStamped := &debug.BuildInfo{
		Main: debug.Module{Path: "github.com/mertenvg/issuedog", Version: "v0.0.0-20261212162007-e94173f0a1b2+dirty"},
		Settings: []debug.BuildSetting{
			{Key: "vcs", Value: "git"},
			{Key: "vcs.revision", Value: "e94173f0a1b2c3d4e5f60718293a4b5c6d7e8f90"},
		},
	}
	devel := &debug.BuildInfo{Main: debug.Module{Path: "github.com/mertenvg/issuedog", Version: "(devel)"}}
	for _, tc := range []struct {
		name  string
		built string
		info  *debug.BuildInfo
		ok    bool
		want  string
	}{
		{"ldflags", "x", moduleCache, true, "x"},
		{"ldflags without build info", "x", nil, false, "x"},
		{"module cache", "", moduleCache, true, "v0.0.0-20261212162007-e94173f0a1b2"},
		{"tag", "", &debug.BuildInfo{Main: debug.Module{Version: "v2.1.0"}}, true, "v2.1.0"},
		{"vcs stamped", "", vcsStamped, true, "dev"},
		{"devel", "", devel, true, "dev"},
		{"no build info", "", nil, false, "dev"},
	} {
		if got := binaryVersion(tc.built, tc.info, tc.ok); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("stdout closed") }

func TestRunPlainOutputFails(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	var logs bytes.Buffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	code := run([]string{"--version"}, nil, nil, failingWriter{})
	logr.Wait()
	stop()
	if code != 1 || !strings.Contains(logs.String(), "writing to stdout: stdout closed") {
		t.Errorf("exit code %d, logs %q; want 1 and the write error", code, logs.String())
	}
}

func TestRunUnknownFlag(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	code, logs := runLogged(t, []string{"--nope"}, nil)
	if code != 2 || !strings.Contains(logs, "flag provided but not defined: -nope") || !strings.Contains(logs, "usage:") {
		t.Errorf("exit code %d, logs %q; want 2, the flag error and the usage", code, logs)
	}
}

// fakeEgress replaces the startup steps: the firewall returns fwErr, and the
// proxy listens on a free port, or fails with listenErr. It records the
// arguments each step got.
func fakeEgress(t *testing.T, fwErr, listenErr error) *[]string {
	t.Helper()
	var calls []string
	oldApply, oldListen := applyFirewall, listenProxy
	t.Cleanup(func() { applyFirewall, listenProxy = oldApply, oldListen })
	applyFirewall = func(user string) error {
		calls = append(calls, "firewall "+user)
		return fwErr
	}
	listenProxy = func(port int) (net.Listener, error) {
		calls = append(calls, fmt.Sprintf("listen %d", port))
		if listenErr != nil {
			return nil, listenErr
		}
		return egress.Listen(0)
	}
	return &calls
}

// fakeAppKey makes the state dir a temp dir with a key file of mode perm in
// it, and returns the file's path. A zero perm leaves the file missing.
func fakeAppKey(t *testing.T, perm os.FileMode) string {
	t.Helper()
	oldState := stateDir
	t.Cleanup(func() { stateDir = oldState })
	stateDir = t.TempDir()
	path := filepath.Join(stateDir, "app-key.pem")
	if perm == 0 {
		return path
	}
	if err := os.WriteFile(path, []byte("test key"), perm); err != nil {
		t.Fatal(err)
	}
	// Chmod as well, so the umask can't change the mode under test.
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
	return path
}

// daemonEnv is the environment the daemon starts with.
var daemonEnv = []string{"ANTHROPIC_API_KEY=key", "ISSUEDOG_REPO=mertenvg/issuedog",
	"ISSUEDOG_APP_ID=5275196", "ISSUEDOG_INSTALLATION_ID=170308396"}

// fakeBranchesRuleset is the issuedog branches ruleset, active on
// issuedog/*, with the rules story and task branches rely on.
var fakeBranchesRuleset = githubtest.Ruleset{Pattern: "issuedog/*", Rules: []string{"creation", "deletion", "non_fast_forward"}}

// fakeGitHub points the daemon at a fake GitHub for mertenvg/issuedog, with
// mertenvg an admin and mallory a writer, and the issuedog branches ruleset
// in place, and at a local bare repo as the remote, whose main has files
// (path to content). It writes a usable App key. Runs would be the test's
// own uid's, with state in a temp dir.
func fakeGitHub(t *testing.T, files map[string]string) *githubtest.Fake {
	t.Helper()
	fakeAgent(t, nil)
	oldState, oldRun := stateDir, runDir
	t.Cleanup(func() { stateDir, runDir = oldState, oldRun })
	stateDir, runDir = t.TempDir(), t.TempDir()
	// A claude that isn't there, so a stage run a test reaches fails to
	// start rather than running whatever claude is on PATH. A test that
	// needs a run sets its own.
	oldClaude := claudePath
	t.Cleanup(func() { claudePath = oldClaude })
	claudePath = filepath.Join(t.TempDir(), "no-claude")
	f := githubtest.New(t, "mertenvg/issuedog", "issuedog-dev")
	f.SetPermission("mertenvg", "admin")
	f.SetPermission("mallory", "write")
	// The issuedog branches ruleset as SPEC §15's step 4 sets it, which
	// startup checks after the labels.
	f.SetRulesets(fakeBranchesRuleset)
	dir := t.TempDir()
	remote, work := filepath.Join(dir, "remote.git"), filepath.Join(dir, "work")
	gitIn(t, dir, "init", "--bare", "--quiet", "--initial-branch=main", remote)
	gitIn(t, dir, "init", "--quiet", "--initial-branch=main", work)
	files["README.md"] = "hello\n"
	for path, content := range files {
		if err := os.MkdirAll(filepath.Join(work, filepath.Dir(path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, path), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		gitIn(t, work, "add", path)
	}
	gitIn(t, work, "commit", "--quiet", "-m", "init")
	gitIn(t, work, "push", "--quiet", remote, "main")

	oldAPI, oldRemote, oldWork := apiURL, gitRemote, workDir
	t.Cleanup(func() { apiURL, gitRemote, workDir = oldAPI, oldRemote, oldWork })
	apiURL, workDir = f.URL(), t.TempDir()
	// The image makes /work/runs, agent's, where each run's clone goes in a
	// dir of its own.
	if err := os.Mkdir(filepath.Join(workDir, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRemote = func(owner, name string) string {
		if owner+"/"+name != "mertenvg/issuedog" {
			t.Errorf("remote of %s/%s, want mertenvg/issuedog", owner, name)
		}
		return remote
	}
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := fakeAppKey(t, 0)
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") }),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// thisRepo is this repo's own config, with example.com added to
// network.allow, and CODEOWNERS.
func thisRepo(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, path := range []string{".issuedog/config.yaml", ".github/CODEOWNERS"} {
		data, err := os.ReadFile(filepath.Join("..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		files[path] = string(data)
	}
	const allow = "allow: [api.anthropic.com,"
	if !strings.Contains(files[".issuedog/config.yaml"], allow) {
		t.Fatalf("this repo's config has no %q", allow)
	}
	files[".issuedog/config.yaml"] = strings.Replace(files[".issuedog/config.yaml"], allow, "allow: [example.com, api.anthropic.com,", 1)
	// A short sleep, so a test's daemon takes its next pass soon.
	const idle = "idle_sleep: 60s"
	if !strings.Contains(files[".issuedog/config.yaml"], idle) {
		t.Fatalf("this repo's config has no %q", idle)
	}
	files[".issuedog/config.yaml"] = strings.Replace(files[".issuedog/config.yaml"], idle, "idle_sleep: 20ms", 1)
	return files
}

// cancelOnCall makes the daemon's signal context one the returned func
// cancels, and records the signals it was asked to stop on.
func cancelOnCall(t *testing.T) (cancel func(), signals *[]os.Signal) {
	var sigs []os.Signal
	ctx, stop := context.WithCancel(context.Background())
	old := notifyContext
	t.Cleanup(func() { notifyContext = old; stop() })
	notifyContext = func(parent context.Context, s ...os.Signal) (context.Context, context.CancelFunc) {
		sigs = s
		return ctx, func() {}
	}
	return stop, &sigs
}

// decide is a claude that answers every turn with one question, and says
// in a file that it ran.
const decide = `#!/bin/sh
: > "$(dirname "$0")/ran"
echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"decision":"ask","understood":"You want accounts.","reply":"One thing first.","questions":["Which sign-in methods?"]}}'
`

// The whole daemon against the in-memory GitHub: it starts, takes a turn on
// an owner's new issue through a real run of (a fake) claude in a real
// checkout, writes the summary and the label, and stops on a signal.
func TestRunDaemon(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	f := fakeGitHub(t, thisRepo(t))
	n := f.AddIssue("mertenvg", "Accounts", "Users need accounts.")
	stranger := f.AddIssue("eve", "Do my thing", "now")
	bin := t.TempDir()
	oldClaude := claudePath
	t.Cleanup(func() { claudePath = oldClaude })
	claudePath = filepath.Join(bin, "claude")
	if err := os.WriteFile(claudePath, []byte(decide), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := fakeEgress(t, nil, nil)
	cancel, signals := cancelOnCall(t)
	var logs bytes.Buffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	defer stop()
	done := make(chan int, 1)
	go func() { done <- run(nil, daemonEnv, nil, io.Discard) }()

	asked := func() bool {
		is := f.State().Issues[n-1]
		return slices.Equal(is.Labels, []string{"issuedog:discuss"}) && len(is.Comments) > 0
	}
	for deadline := time.Now().Add(20 * time.Second); !asked(); {
		if time.Now().After(deadline) {
			cancel()
			<-done
			logr.Wait()
			t.Fatalf("the daemon took no turn on #%d; logs:\n%s", n, logs.String())
		}
		f.Advance(time.Second) // a pass reads up to two seconds behind GitHub's clock
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the daemon didn't stop on the signal")
	}
	logr.Wait()
	st := f.State()
	var thread strings.Builder
	for _, c := range st.Issues[n-1].Comments {
		if c.Author != "issuedog-dev[bot]" {
			t.Errorf("a comment is %s's, want the App's", c.Author)
		}
		thread.WriteString(c.Body + "\n")
	}
	for _, want := range []string{"Which sign-in methods?", "One thing first.", "<!-- issuedog:node rev=1 asked=mertenvg", "step=discuss -->", "waiting on @mertenvg"} {
		if !strings.Contains(thread.String(), want) {
			t.Errorf("the thread lacks %q:\n%s", want, thread.String())
		}
	}
	if _, err := os.Stat(filepath.Join(bin, "ran")); err != nil {
		t.Errorf("claude didn't run: %v", err)
	}
	if got := st.Issues[stranger-1]; len(got.Comments) != 0 || len(got.Labels) != 0 {
		t.Errorf("an outsider's issue got %d comments and labels %q; want it left alone", len(got.Comments), got.Labels)
	}
	if got := strings.Join(*calls, ", "); got != "firewall agent, listen 3128" {
		t.Errorf("startup steps = %q", got)
	}
	if !slices.Equal(*signals, []os.Signal{os.Interrupt, syscall.SIGTERM}) {
		t.Errorf("signals = %v", *signals)
	}
	for _, want := range []string{"running as issuedog-dev[bot] on mertenvg/issuedog, with pull requests into main", "allowing example.com, api.anthropic.com", "stopping on a signal"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %q:\n%s", want, logs.String())
		}
	}
	left, err := os.ReadDir(filepath.Join(workDir, "runs"))
	if err != nil || len(left) != 0 {
		t.Errorf("runs left %v, %v; want none", left, err)
	}
}

// The daemon opens a relay for each entry of network.services at startup,
// warns about a port it can't bind and runs on, and closes a relay on the
// next pass after a config without its entry merges.
func TestRunRelays(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = busy.Close() })
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort, busyPort := free.Addr().(*net.TCPAddr).Port, busy.Addr().(*net.TCPAddr).Port
	if err := free.Close(); err != nil {
		t.Fatal(err)
	}
	files := thisRepo(t)
	const allow = "  allow: ["
	services := fmt.Sprintf("  services: [db:%d, busy:%d]\n", freePort, busyPort)
	files[".issuedog/config.yaml"] = strings.Replace(files[".issuedog/config.yaml"], allow, services+allow, 1)
	f := fakeGitHub(t, files)
	fakeEgress(t, nil, nil)
	cancel, _ := cancelOnCall(t)
	var logs syncBuffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	defer stop()
	done := make(chan int, 1)
	go func() { done <- run(nil, daemonEnv, nil, io.Discard) }()
	waitFor := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !strings.Contains(logs.String(), want); {
			if time.Now().After(deadline) {
				cancel()
				<-done
				t.Fatalf("logs lack %q:\n%s", want, logs.String())
			}
			f.Advance(time.Second)
			time.Sleep(20 * time.Millisecond)
		}
	}
	opened := fmt.Sprintf("relaying 127.0.0.1:%d to db:%d", freePort, freePort)
	waitFor(opened)
	waitFor(fmt.Sprintf("relay busy:%d: can't listen on port %d, so it is tried again on the next pass", busyPort, busyPort))
	if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", freePort)); err != nil {
		t.Errorf("the relay isn't listening: %v", err)
	} else {
		_ = c.Close()
	}

	remote, co := gitRemote("mertenvg", "issuedog"), filepath.Join(t.TempDir(), "co")
	gitIn(t, t.TempDir(), "clone", "--quiet", remote, co)
	if err := os.WriteFile(filepath.Join(co, ".issuedog", "config.yaml"), []byte(strings.Replace(files[".issuedog/config.yaml"], services, "", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, co, "commit", "--quiet", "-am", "no services")
	gitIn(t, co, "push", "--quiet", "origin", "main")
	waitFor(fmt.Sprintf("stopped relaying 127.0.0.1:%d to db:%d", freePort, freePort))
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	logr.Wait()
	if n := strings.Count(logs.String(), opened) - strings.Count(logs.String(), "stopped "+opened); n != 1 {
		t.Errorf("the relay opened %d times, want once: a pass keeps the relays it has:\n%s", n, logs.String())
	}
}

// A shadow run takes the same turn, and writes nothing to GitHub: it needs
// no ruleset, and looks only at the issues named.
func TestRunShadow(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	f := fakeGitHub(t, thisRepo(t))
	f.SetRulesets()
	n := f.AddIssue("mertenvg", "Accounts", "Users need accounts.")
	other := f.AddIssue("mertenvg", "Billing", "Users need invoices.")
	f.ForgetWrites()
	// The default branch still has another version's config, which this
	// one can't read; the run takes its own from the branch "next".
	remote, co := gitRemote("mertenvg", "issuedog"), filepath.Join(t.TempDir(), "co")
	gitIn(t, t.TempDir(), "clone", "--quiet", remote, co)
	gitIn(t, co, "push", "--quiet", "origin", "main:next")
	if err := os.WriteFile(filepath.Join(co, ".issuedog", "config.yaml"), []byte("stages: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, co, "commit", "--quiet", "-am", "an old config")
	gitIn(t, co, "push", "--quiet", "origin", "main")
	bin := t.TempDir()
	oldClaude := claudePath
	t.Cleanup(func() { claudePath = oldClaude })
	claudePath = filepath.Join(bin, "claude")
	if err := os.WriteFile(claudePath, []byte(decide), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeEgress(t, nil, nil)
	cancel, _ := cancelOnCall(t)
	var logs syncBuffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	defer stop()
	done := make(chan int, 1)
	go func() {
		done <- run([]string{"-shadow", "-issues", fmt.Sprintf("#%d", n), "-config-branch", "next"}, daemonEnv, nil, io.Discard)
	}()
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(logs.String(), "shadow: would add the labels issuedog:discuss"); {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("the shadow run took no turn; logs:\n%s", logs.String())
		}
		f.Advance(time.Second)
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	logr.Wait()
	for _, want := range []string{"this is a shadow run", fmt.Sprintf("shadow: would comment on #%d:", n), "Which sign-in methods?"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %q:\n%s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), fmt.Sprintf("on #%d", other)) {
		t.Errorf("it looked at #%d, which -issues left out:\n%s", other, logs.String())
	}
	if w := f.Writes(); len(w) != 0 {
		t.Errorf("it wrote to GitHub: %+v", w)
	}
	if st := f.State(); len(st.Issues[n-1].Comments) != 0 || len(st.Issues[n-1].Labels) != 0 {
		t.Errorf("#%d changed: %+v", n, st.Issues[n-1])
	}

	for _, args := range [][]string{{"-issues", "3"}, {"-shadow", "-issues", "x"}} {
		if code, logs := runLogged(t, args, daemonEnv); code != 2 || !strings.Contains(logs, "-issues") {
			t.Errorf("%q: exit code %d, logs %q; want 2 and the reason", args, code, logs)
		}
	}
}

// syncBuffer is a bytes.Buffer a test may read while logr writes to it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestRunStartupFailures(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	// GitHub being down is tried again a few times; the test doesn't wait.
	oldWaits := github.RetryWaits
	t.Cleanup(func() { github.RetryWaits = oldWaits })
	github.RetryWaits = []time.Duration{time.Millisecond}
	for name, tt := range map[string]struct {
		environ []string
		files   func(files map[string]string)
		setup   func(t *testing.T, f *githubtest.Fake)
		want    string
	}{
		"no repo": {environ: slices.DeleteFunc(slices.Clone(daemonEnv), func(kv string) bool { return strings.HasPrefix(kv, "ISSUEDOG_REPO=") }),
			want: `reading the settings: ISSUEDOG_REPO is "", not owner/name`},
		"slug": {setup: func(t *testing.T, _ *githubtest.Fake) {
			down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"message":"down on purpose"}`, http.StatusServiceUnavailable)
			}))
			t.Cleanup(down.Close)
			apiURL = down.URL
		}, want: "starting the daemon: reading the App's slug: github app: GET "},
		"clone": {setup: func(t *testing.T, _ *githubtest.Fake) {
			none := filepath.Join(t.TempDir(), "none.git")
			gitRemote = func(string, string) string { return none }
		}, want: "starting the daemon: syncing the clone: "},
		"no config": {files: func(files map[string]string) { delete(files, ".issuedog/config.yaml") },
			want: "starting the daemon: loading the config from main: load config: read main:.issuedog/config.yaml: not found"},
		"a v1 config": {files: func(files map[string]string) { files[".issuedog/config.yaml"] = "plan: { max_tasks: 10 }\n" },
			want: "field plan not found"},
		"its own repo in repos": {files: func(files map[string]string) { files[".issuedog/config.yaml"] += "repos: [mertenvg/issuedog]\n" },
			want: `starting the daemon: loading the config from main: load config: validate .issuedog/config.yaml: repos has "mertenvg/issuedog", the daemon's own repo`},
		"no ruleset": {setup: func(_ *testing.T, f *githubtest.Fake) { f.SetRulesets() },
			want: "starting the daemon: checking the issuedog branches ruleset: the active rules on issuedog/ruleset-check lack creation, deletion, non_fast_forward, which the daemon's branches rely on"},
		"a ruleset without deletion": {setup: func(_ *testing.T, f *githubtest.Fake) {
			f.SetRulesets(githubtest.Ruleset{Pattern: "issuedog/*", Rules: []string{"creation", "non_fast_forward"}})
		}, want: "lack deletion, which"},
		"no agent user": {setup: func(t *testing.T, _ *githubtest.Fake) { fakeAgent(t, errors.New("no such user")) },
			want: "starting the daemon: looking up agent: no such user"},
	} {
		t.Run(name, func(t *testing.T) {
			files := thisRepo(t)
			if tt.files != nil {
				tt.files(files)
			}
			f := fakeGitHub(t, files)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			calls := fakeEgress(t, nil, nil)
			environ := tt.environ
			if environ == nil {
				environ = daemonEnv
			}
			code, logs := runBounded(t, environ)
			if code != 1 || !strings.Contains(logs, tt.want) {
				t.Errorf("exit code %d, logs %q; want 1 and %q", code, logs, tt.want)
			}
			if len(*calls) != 0 {
				t.Errorf("startup steps = %q; want it to stop before egress", *calls)
			}
			if slices.ContainsFunc(f.Requests(), func(r githubtest.Request) bool { return r.Path == "/issues" }) {
				t.Error("it read the issues; want startup to stop before the loops")
			}
		})
	}
}

func TestReadSettings(t *testing.T) {
	set, err := readSettings(daemonEnv)
	if want := (settings{"mertenvg", "issuedog", 5275196, 170308396}); err != nil || set != want {
		t.Errorf("readSettings = %+v, %v; want %+v", set, err, want)
	}
	for kv, want := range map[string]string{
		"ISSUEDOG_REPO=":                    `ISSUEDOG_REPO is "", not owner/name`,
		"ISSUEDOG_REPO=mertenvg":            `ISSUEDOG_REPO is "mertenvg", not owner/name`,
		"ISSUEDOG_REPO=/issuedog":           `ISSUEDOG_REPO is "/issuedog", not owner/name`,
		"ISSUEDOG_REPO=mertenvg/":           `ISSUEDOG_REPO is "mertenvg/", not owner/name`,
		"ISSUEDOG_REPO=mertenvg/issuedog/x": `ISSUEDOG_REPO is "mertenvg/issuedog/x", not owner/name`,
		"ISSUEDOG_APP_ID=abc":               `ISSUEDOG_APP_ID is "abc", not a positive number`,
		"ISSUEDOG_APP_ID=0":                 `ISSUEDOG_APP_ID is "0", not a positive number`,
		"ISSUEDOG_INSTALLATION_ID=-1":       `ISSUEDOG_INSTALLATION_ID is "-1", not a positive number`,
	} {
		// The later setting wins, as in an environment.
		if _, err := readSettings(append(slices.Clone(daemonEnv), kv)); err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", kv, err, want)
		}
	}
}

// runBounded is runLogged, failing t if run hasn't returned in 20s, as when
// startup goes on into the loop.
// It reads the process-wide logr output, so a test that calls it is not
// parallel.
func runBounded(t *testing.T, environ []string) (int, string) {
	t.Helper()
	var logs bytes.Buffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	defer stop()
	done := make(chan int, 1)
	go func() { done <- run(nil, environ, nil, io.Discard) }()
	select {
	case code := <-done:
		logr.Wait()
		return code, logs.String()
	case <-time.After(20 * time.Second):
		t.Fatal("run didn't return; want startup to stop")
		return 0, ""
	}
}

// TestEgressCommandStopsOnSignal runs the unlisted egress command, which
// sandbox/test.sh relies on, and stops it the way the container does.
func TestEgressCommandStopsOnSignal(t *testing.T) {
	listening := make(chan struct{})
	oldApply, oldListen := applyFirewall, listenProxy
	t.Cleanup(func() { applyFirewall, listenProxy = oldApply, oldListen })
	applyFirewall = func(string) error { return nil }
	listenProxy = func(int) (net.Listener, error) {
		defer close(listening)
		return egress.Listen(0)
	}
	done := make(chan int, 1)
	go func() { done <- command([]string{"egress"}, nil, nil, io.Discard) }()
	<-listening
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("egress didn't stop on SIGTERM")
	}
}

func TestRunRefusesBadAppKey(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	for name, tt := range map[string]struct {
		perm os.FileMode
		want string
	}{
		"missing":   {0, "no such file or directory"},
		"mode 0640": {0o640, "mode 0640 gives access to group or others"},
	} {
		t.Run(name, func(t *testing.T) {
			path := fakeAppKey(t, tt.perm)
			calls := fakeEgress(t, nil, nil)
			code, logs := runLogged(t, nil, daemonEnv)
			if code != 1 {
				t.Errorf("exit code = %d, want 1", code)
			}
			if !strings.Contains(logs, "loading the App key: ") || !strings.Contains(logs, path) || !strings.Contains(logs, tt.want) {
				t.Errorf("logs = %q, want the annotated key error naming %s and %q", logs, path, tt.want)
			}
			if len(*calls) != 0 || strings.Contains(logs, "egress proxy listening") {
				t.Errorf("startup steps = %q, logs %q; want startup to stop before the firewall and proxy", *calls, logs)
			}
			if strings.Contains(logs, "loaded the App key") {
				t.Errorf("logs = %q, want no key line for a key that didn't load", logs)
			}
		})
	}
}

// TestRunLogsLoadedAppKey checks the line sandbox/test.sh greps for: a 0600
// key logs that it loaded before the GitHub client is made, so before any
// GitHub request. The key isn't PEM, so startup stops at the client, with no
// request and before egress.
func TestRunLogsLoadedAppKey(t *testing.T) {
	path := fakeAppKey(t, 0o600)
	calls := fakeEgress(t, nil, nil)
	code, logs := runBounded(t, daemonEnv)
	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	line := strings.Index(logs, "loaded the App key from "+path)
	client := strings.Index(logs, "starting the daemon: creating the GitHub client: ")
	if line < 0 || client < 0 || line > client {
		t.Errorf("logs = %q, want the key line naming %s, then the client's error", logs, path)
	}
	if len(*calls) != 0 {
		t.Errorf("startup steps = %q, want none of egress", *calls)
	}
}

// fakeAgent makes as-agent switch to the test's own uid, which needs no
// privileges, and records how often it looked the user up.
func fakeAgent(t *testing.T, err error) *int {
	t.Helper()
	lookups := 0
	old := agentCredential
	t.Cleanup(func() { agentCredential = old })
	agentCredential = func(user string) (*syscall.Credential, error) {
		lookups++
		if user != "agent" {
			t.Errorf("looked up user %q, want agent", user)
		}
		if err != nil {
			return nil, err
		}
		return &syscall.Credential{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid()), NoSetGroups: true}, nil
	}
	return &lookups
}

func TestAsAgentArgs(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	lookups := fakeAgent(t, nil)
	for _, args := range [][]string{
		{"as-agent"},
		{"as-agent", "--"},
		{"as-agent", "true"},
		{"as-agent", "-x", "true"},
	} {
		code, logs := runLogged(t, args, nil)
		if code != 2 || !strings.Contains(logs, asAgentUsage) {
			t.Errorf("%q: exit code %d, logs %q; want 2 and the usage", args, code, logs)
		}
	}
	if *lookups != 0 {
		t.Errorf("looked agent up %d times, want none for bad arguments", *lookups)
	}
	if strings.Contains(usage, "as-agent") {
		t.Errorf("usage lists as-agent: %q", usage)
	}
}

func TestAsAgentRunsCommand(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	fakeAgent(t, nil)
	var logs, stdout bytes.Buffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	defer stop()
	script := `echo "$HOME $PATH $(pwd)"; echo oops >&2; exit 3`
	code := run([]string{"as-agent", "--", "sh", "-c", script}, nil, nil, &stdout)
	logr.Wait()
	if code != 3 {
		t.Errorf("exit code = %d, want the command's 3", code)
	}
	if want := "/home/agent /usr/local/bin:/usr/bin:/bin /\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if !strings.Contains(logs.String(), "sh as agent wrote to stderr: oops") {
		t.Errorf("logs = %q, want the command's stderr", logs.String())
	}
}

func TestAsAgentFailures(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	fakeAgent(t, errors.New("no such user"))
	code, logs := runLogged(t, []string{"as-agent", "--", "true"}, nil)
	if code != 1 || !strings.Contains(logs, "running true as agent: no such user") {
		t.Errorf("exit code %d, logs %q; want 1 and the lookup error", code, logs)
	}
	fakeAgent(t, nil)
	code, logs = runLogged(t, []string{"as-agent", "--", "/no/such/command"}, nil)
	if code != 1 || !strings.Contains(logs, "running /no/such/command as agent: ") {
		t.Errorf("exit code %d, logs %q; want 1 and the start error", code, logs)
	}
}

func TestHandoffArgs(t *testing.T) {
	lookups := fakeAgent(t, nil)
	sha := strings.Repeat("a", 40)
	for _, args := range [][]string{
		{"handoff"},
		{"handoff", "/runs/r1", sha, "/work/r.git"},
		{"handoff", "/runs/r1", sha, "/work/r.git", "r1", "extra"},
		{"handoff", "runs/r1", sha, "/work/r.git", "r1"},
		{"handoff", "/runs/r1", sha, "work/r.git", "r1"},
	} {
		code, logs := runLogged(t, args, nil)
		if code != 2 || !strings.Contains(logs, handoffUsage) {
			t.Errorf("%q: exit code %d, logs %q; want 2 and the usage", args, code, logs)
		}
	}
	if *lookups != 0 {
		t.Errorf("looked agent up %d times, want none for bad arguments", *lookups)
	}
	if strings.Contains(usage, "handoff") {
		t.Errorf("usage lists handoff: %q", usage)
	}
}

// handoffRepos makes a bare repo whose main has one commit, the start, and
// a run's clone of it, runs/clone-r1 in a temp dir, as the test's own uid.
// The clone's dir isn't named after the run ID the tests pass, so a mix-up
// of the two shows. It returns the clone, the bare repo and the start.
func handoffRepos(t *testing.T) (clone, bare, start string) {
	t.Helper()
	dir := t.TempDir()
	bare, clone = filepath.Join(dir, "r.git"), filepath.Join(dir, "runs", "clone-r1")
	gitIn(t, dir, "init", "--bare", "--quiet", "--initial-branch=main", bare)
	gitIn(t, dir, "clone", "--quiet", bare, clone)
	commitFile(t, clone, "a.txt", "start")
	gitIn(t, clone, "push", "--quiet", "origin", "HEAD:main")
	return clone, bare, revParse(t, clone, "HEAD")
}

// commitFile commits path, holding content, in the work tree dir.
func commitFile(t *testing.T, dir, path, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", path)
	gitIn(t, dir, "commit", "--quiet", "-m", path)
}

// revParse is the object rev names in the repo at dir, or "" if none.
func revParse(t *testing.T, dir, rev string) string {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", rev)
	cmd.Dir = dir
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") }),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return ""
	}
	if err != nil {
		t.Fatalf("git rev-parse %s: %v", rev, err)
	}
	return strings.TrimSpace(string(out))
}

// fakeHandoffDirs points the handoff's temp dir and the context dir at temp
// dirs of their own, and returns the temp dir, for a check that the bundle's
// dir is removed.
func fakeHandoffDirs(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	old := runDir
	t.Cleanup(func() { runDir = old })
	runDir = t.TempDir()
	return tmp
}

// TestHandoffRoundTrip runs the unlisted handoff command, which
// sandbox/test.sh relies on, on a run's clone with two commits past its
// start: they're bundled as agent, here the test's own uid, and fetched
// into the bare repo under the run's ref, which the log names. The
// bundle's dir is removed. Run again, it writes nothing new.
func TestHandoffRoundTrip(t *testing.T) {
	lookups := fakeAgent(t, nil)
	tmp := fakeHandoffDirs(t)
	clone, bare, start := handoffRepos(t)
	commitFile(t, clone, "b.txt", "one")
	commitFile(t, clone, "c.txt", "two")
	head := revParse(t, clone, "HEAD")
	for range 2 {
		code, logs := runLogged(t, []string{"handoff", clone, start, bare, "r1"}, nil)
		if code != 0 {
			t.Errorf("exit code = %d, logs %q; want 0", code, logs)
		}
		if want := "fetched run r1's bundle into " + bare + ": " + repo.RunsRef + "r1 is " + head; !strings.Contains(logs, want) {
			t.Errorf("logs = %q, want %q", logs, want)
		}
		if got := revParse(t, bare, repo.RunsRef+"r1"); got != head {
			t.Errorf("%sr1 = %q, want the clone's HEAD %s", repo.RunsRef, got, head)
		}
		if got := revParse(t, bare, "main"); got != start {
			t.Errorf("main = %q, want it left at %s", got, start)
		}
		if got := revParse(t, bare, repo.RunsRef+"clone-r1"); got != "" {
			t.Errorf("%sclone-r1 = %s, want no ref named after the clone's dir", repo.RunsRef, got)
		}
		if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
			t.Errorf("temp dir holds %v, %v; want the bundle's dir removed", left, err)
		}
	}
	if *lookups != 2 {
		t.Errorf("looked agent up %d times, want once a handoff", *lookups)
	}
}

// TestHandoffBundleWhileOpen looks at the handoff while agent's git writes
// the bundle, through a git on the PATH that notes, at its bundle create,
// whether its stdout is a pipe, the modes of the bundle's dir and file,
// and its global config, then runs the real git. The bundle goes through
// a pipe the handoff copies from, as the daemon's does, so agent never
// holds the file. The dir is 0700 and the file 0600, so no other uid can
// write either. Agent's git runs with the global config Prepare writes for
// a stage run: no hooks, and the bare repo a safe.directory. Not parallel,
// as it sets PATH and reads logr.
func TestHandoffBundleWhileOpen(t *testing.T) {
	fakeAgent(t, nil)
	tmp := fakeHandoffDirs(t)
	clone, bare, start := handoffRepos(t)
	commitFile(t, clone, "b.txt", "one")
	tools := map[string]string{}
	for _, name := range []string{"git", "ls", "cat"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		tools[name] = path
	}
	bin, notes := t.TempDir(), t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in\n*\" bundle create \"*)\n" +
		"\tkind=other\n\t[ -p /dev/stdout ] && kind=pipe\n\techo \"$kind\" >>'" + notes + "/stdout'\n" +
		"\t'" + tools["ls"] + "' -ld '" + tmp + "'/issuedog-handoff-* '" + tmp + "'/issuedog-handoff-*/run.bundle >>'" + notes + "/ls' 2>&1\n" +
		"\t'" + tools["cat"] + "' \"$GIT_CONFIG_GLOBAL\" >>'" + notes + "/config' 2>&1\n" +
		"\t;;\nesac\nexec '" + tools["git"] + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if code, logs := runLogged(t, []string{"handoff", clone, start, bare, "r1"}, nil); code != 0 {
		t.Fatalf("exit code = %d, logs %q; want 0", code, logs)
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(notes, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := read("stdout"); got != "pipe\n" {
		t.Errorf("the bundle's stdouts were %q, want one pipe", got)
	}
	lines := strings.Split(strings.TrimSpace(read("ls")), "\n")
	modes := map[string]string{}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 || len(fields[0]) < 10 {
			t.Fatalf("ls line %q, want a mode and a path", line)
		}
		path := fields[len(fields)-1]
		if strings.HasSuffix(path, "/run.bundle") {
			path = "file"
		} else if strings.HasPrefix(path, filepath.Join(tmp, "issuedog-handoff-")) {
			path = "dir"
		}
		modes[path] = fields[0][:10] // a mode can end in a mark for an ACL or a security context
	}
	if want := map[string]string{"dir": "drwx------", "file": "-rw-------"}; len(lines) != 2 || !maps.Equal(modes, want) {
		t.Errorf("while the bundle was open, ls -ld gave\n%s\nwant one bundle dir and file, of modes %v", read("ls"), want)
	}
	if got, want := read("config"), "[core]\n\thooksPath = /dev/null\n[safe]\n\tdirectory = \""+bare+"\"\n"; got != want {
		t.Errorf("agent's git config while it bundled = %q, want %q", got, want)
	}
	if got, err := os.Stat(filepath.Join(runDir, ".agent.gitconfig")); err != nil || got.Mode().Perm() != 0o644 {
		t.Errorf("agent's git config is %v, %v; want it left in the context dir at 0644, as Prepare leaves it", got, err)
	}
}

// TestHandoffGitConfigFails exits 1, with the annotated error, when agent's
// git config can't be written, here as the context dir is missing, and
// neither bundles nor fetches.
func TestHandoffGitConfigFails(t *testing.T) {
	fakeAgent(t, nil)
	tmp := fakeHandoffDirs(t)
	runDir = filepath.Join(runDir, "missing")
	clone, bare, start := handoffRepos(t)
	commitFile(t, clone, "b.txt", "one")
	code, logs := runLogged(t, []string{"handoff", clone, start, bare, "r1"}, nil)
	if want := "handing off run r1 from " + clone + ": writing agent's git config: write git config: "; code != 1 || !strings.Contains(logs, want) {
		t.Errorf("exit code %d, logs %q; want 1 and %q", code, logs, want)
	}
	if got := revParse(t, bare, repo.RunsRef+"r1"); got != "" {
		t.Errorf("%sr1 = %s, want none", repo.RunsRef, got)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Errorf("temp dir holds %v, %v; want the bundle's dir removed", left, err)
	}
}

// TestHandoffUsesAgentCredential gives the handoff an agent credential no
// process can take, uid 2^32-1, which is never valid, so the switch fails
// even for root. The bundle fails with it, so it ran under that credential.
func TestHandoffUsesAgentCredential(t *testing.T) {
	tmp := fakeHandoffDirs(t)
	clone, bare, start := handoffRepos(t)
	commitFile(t, clone, "b.txt", "one")
	old := agentCredential
	t.Cleanup(func() { agentCredential = old })
	agentCredential = func(string) (*syscall.Credential, error) {
		return &syscall.Credential{Uid: math.MaxUint32, Gid: uint32(os.Getgid()), NoSetGroups: true}, nil
	}
	code, logs := runLogged(t, []string{"handoff", clone, start, bare, "r1"}, nil)
	if want := "handing off run r1 from " + clone + ": bundling as agent and fetching into " + bare + ": bundle the checkout: bundle run clone-r1: count commits past " + start + ": git -C: fork/exec "; code != 1 ||
		!strings.Contains(logs, want) || !strings.Contains(logs, syscall.EINVAL.Error()) {
		t.Errorf("exit code %d, logs %q; want 1, %q and the switch's %v", code, logs, want, syscall.EINVAL)
	}
	if got := revParse(t, bare, repo.RunsRef+"r1"); got != "" {
		t.Errorf("%sr1 = %s, want none", repo.RunsRef, got)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Errorf("temp dir holds %v, %v; want the bundle's dir removed", left, err)
	}
}

// TestHandoffNoCommits hands off a clone with no commits past its start:
// there's no bundle, so nothing is fetched, and that isn't an error.
func TestHandoffNoCommits(t *testing.T) {
	fakeAgent(t, nil)
	tmp := fakeHandoffDirs(t)
	clone, bare, start := handoffRepos(t)
	code, logs := runLogged(t, []string{"handoff", clone, start, bare, "r1"}, nil)
	if want := "run r1 has no commits past " + start + " in " + clone + ", so there's no bundle to fetch"; code != 0 || !strings.Contains(logs, want) {
		t.Errorf("exit code %d, logs %q; want 0 and %q", code, logs, want)
	}
	if got := revParse(t, bare, repo.RunsRef+"r1"); got != "" {
		t.Errorf("%sr1 = %s, want none", repo.RunsRef, got)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Errorf("temp dir holds %v, %v; want the bundle's dir removed", left, err)
	}
}

// TestHandoffFailures exits 1, with the annotated error, when agent can't
// be looked up, when the bundle or the fetch refuses, and when the bare
// repo isn't there, and writes no ref.
func TestHandoffFailures(t *testing.T) {
	tmp := fakeHandoffDirs(t)
	clone, bare, start := handoffRepos(t)
	commitFile(t, clone, "b.txt", "one")
	missing := strings.Repeat("b", 40)
	for _, tc := range []struct {
		name, start, bare, runID, want string
		lookupErr                      error
	}{
		{"lookup", start, bare, "r1", "handing off run r1 from " + clone + ": looking up agent: no such user", errors.New("no such user")},
		{"start not a SHA", "main", bare, "r1", "handing off run r1 from " + clone + ": bundling as agent and fetching into " + bare + ": bundle the checkout: bundle run clone-r1: invalid start SHA \"main\"", nil},
		{"start not in the clone", missing, bare, "r1", "handing off run r1 from " + clone + ": bundling as agent and fetching into " + bare + ": bundle the checkout: bundle run clone-r1: count commits past " + missing + ": ", nil},
		{"bad run ID", start, bare, "../r1", "handing off run ../r1 from " + clone + ": bundling as agent and fetching into " + bare + ": fetch the bundle: fetch bundle: invalid run ID \"../r1\"", nil},
		{"no bare repo", start, bare + "-missing", "r1", "handing off run r1 from " + clone + ": bundling as agent and fetching into " + bare + "-missing: fetch the bundle: ", nil},
	} {
		fakeAgent(t, tc.lookupErr)
		code, logs := runLogged(t, []string{"handoff", clone, tc.start, tc.bare, tc.runID}, nil)
		if code != 1 || !strings.Contains(logs, tc.want) {
			t.Errorf("%s: exit code %d, logs %q; want 1 and %q", tc.name, code, logs, tc.want)
		}
		if got := revParse(t, bare, repo.RunsRef+"r1"); got != "" {
			t.Errorf("%s: %sr1 = %s, want none", tc.name, repo.RunsRef, got)
		}
		if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
			t.Errorf("%s: temp dir holds %v, %v; want the bundle's dir removed", tc.name, left, err)
		}
	}
}

func TestRunStopsWhenEgressFails(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	for name, tt := range map[string]struct {
		fwErr, listenErr error
		wantCalls, want  string
	}{
		"firewall": {errors.New("no NET_ADMIN"), nil, "firewall agent", "starting egress: applying the agent firewall: no NET_ADMIN"},
		"proxy":    {nil, errors.New("port in use"), "firewall agent, listen 3128", "starting egress: listening for the egress proxy: port in use"},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeGitHub(t, thisRepo(t))
			calls := fakeEgress(t, tt.fwErr, tt.listenErr)
			code, logs := runLogged(t, nil, daemonEnv)
			if code != 1 {
				t.Errorf("exit code = %d, want 1", code)
			}
			if got := strings.Join(*calls, ", "); got != tt.wantCalls {
				t.Errorf("startup steps = %q, want %q", got, tt.wantCalls)
			}
			if !strings.Contains(logs, tt.want) {
				t.Errorf("logs = %q, want %q", logs, tt.want)
			}
			if slices.ContainsFunc(f.Requests(), func(r githubtest.Request) bool { return r.Path == "/issues" }) {
				t.Errorf("requests = %+v, want startup to stop at egress, before the loop", f.Requests())
			}
		})
	}
}

func TestRunRefusesBadCredentials(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	for name, environ := range map[string][]string{
		"both set":    {"CLAUDE_CODE_OAUTH_TOKEN=oauth", "ANTHROPIC_API_KEY=key"},
		"neither set": {"GH_TOKEN=gh"},
	} {
		t.Run(name, func(t *testing.T) {
			code, logs := runLogged(t, nil, environ)
			if code != 1 {
				t.Errorf("exit code = %d, want 1", code)
			}
			if !strings.Contains(logs, "checking the Claude credential: ") || !strings.Contains(logs, "CLAUDE_CODE_OAUTH_TOKEN") {
				t.Errorf("logs = %q, want the annotated credential error", logs)
			}
			if strings.Contains(logs, "reading the settings") {
				t.Errorf("logs = %q, want startup to stop at the credential check", logs)
			}
		})
	}
}

func TestSetupLoggingRoutesByLevel(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	var stdout, stderr bytes.Buffer
	stop := setupLogging(&stdout, &stderr)
	defer stop()

	logr.Info("info message")
	logr.Warn("warn message")
	logr.Error("error message")
	logr.Wait()

	for _, msg := range []string{"info message", "warn message", "error message"} {
		if !strings.Contains(stdout.String(), msg) {
			t.Errorf("stdout is missing %q; got %q", msg, stdout.String())
		}
	}
	if !strings.Contains(stderr.String(), "error message") {
		t.Errorf("stderr is missing the error; got %q", stderr.String())
	}
	for _, msg := range []string{"info message", "warn message"} {
		if strings.Contains(stderr.String(), msg) {
			t.Errorf("stderr contains %q; want errors and worse only", msg)
		}
	}
}

func TestRunKeyCommands(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	var logs bytes.Buffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	defer stop()

	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	key := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	path := filepath.Join(t.TempDir(), "app-key.pem")
	for _, tt := range []struct {
		args  []string
		stdin string
		want  int
	}{
		{[]string{"key", "import", "-path", path}, string(key), 0},
		{[]string{"key", "check", "-path", path}, "", 0},
		{[]string{"key", "import", "-path", path}, "not a key", 1},
		{[]string{"key"}, "", 2},
		{[]string{"key", "nope"}, "", 2},
		{[]string{"key", "import", "extra"}, "", 2},
		{[]string{"key", "check", "-nope"}, "", 2},
	} {
		if code := run(tt.args, nil, strings.NewReader(tt.stdin), io.Discard); code != tt.want {
			t.Errorf("%q: exit code = %d, want %d", tt.args, code, tt.want)
		}
	}
	logr.Wait()
	for _, want := range []string{"imported the App key to " + path, path + " is usable", "importing the App key: app key " + path, "unexpected arguments", "usage:"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs = %q, want %q", logs.String(), want)
		}
	}
}

// keepPaths restores the paths readPaths sets once the test ends.
func keepPaths(t *testing.T) {
	t.Helper()
	work, state, rund, user, home := workDir, stateDir, runDir, agentUser, agentHome
	t.Cleanup(func() { workDir, stateDir, runDir, agentUser, agentHome = work, state, rund, user, home })
}

func TestReadPaths(t *testing.T) {
	keepPaths(t)
	defaults := []string{"/work", "/state", "/run/issuedog", "agent", "/home/agent"}
	got := func() []string { return []string{workDir, stateDir, runDir, agentUser, agentHome} }
	if !slices.Equal(got(), defaults) {
		t.Fatalf("defaults = %q, want %q", got(), defaults)
	}
	readPaths([]string{"HOME=/elsewhere", "ISSUEDOG_WORK_DIR=", "ISSUEDOG_STATE_DIR=", "ISSUEDOG_RUN_DIR=",
		"ISSUEDOG_AGENT_USER=", "ISSUEDOG_AGENT_HOME="})
	if !slices.Equal(got(), defaults) {
		t.Errorf("with the variables unset or empty, paths = %q, want the defaults %q", got(), defaults)
	}
	readPaths([]string{"ISSUEDOG_WORK_DIR=/srv/w", "ISSUEDOG_STATE_DIR=/srv/s", "ISSUEDOG_RUN_DIR=/srv/r",
		"ISSUEDOG_AGENT_USER=claude", "ISSUEDOG_AGENT_HOME=/srv/h"})
	if want := []string{"/srv/w", "/srv/s", "/srv/r", "claude", "/srv/h"}; !slices.Equal(got(), want) {
		t.Errorf("paths = %q, want %q", got(), want)
	}
}

// TestRunKeyCommandsStateDir checks that key import and key check default
// to app-key.pem in ISSUEDOG_STATE_DIR.
func TestRunKeyCommandsStateDir(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	keepPaths(t)
	var logs bytes.Buffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	defer stop()

	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	key := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	dir := t.TempDir()
	path := filepath.Join(dir, "app-key.pem")
	environ := []string{"ISSUEDOG_STATE_DIR=" + dir}
	if code := run([]string{"key", "check"}, environ, nil, io.Discard); code != 1 {
		t.Errorf("key check with no key: exit code = %d, want 1", code)
	}
	if code := run([]string{"key", "import"}, environ, bytes.NewReader(key), io.Discard); code != 0 {
		t.Errorf("key import: exit code = %d, want 0", code)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, key) {
		t.Errorf("%s holds %q, %v; want the imported key", path, got, err)
	}
	if code := run([]string{"key", "check"}, environ, nil, io.Discard); code != 0 {
		t.Errorf("key check: exit code = %d, want 0", code)
	}
	logr.Wait()
	for _, want := range []string{"checking the App key: ", "imported the App key to " + path, path + " is usable"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs = %q, want %q", logs.String(), want)
		}
	}
}

// TestAsAgentHome checks that as-agent gives the command
// ISSUEDOG_AGENT_HOME as HOME and looks up ISSUEDOG_AGENT_USER.
func TestAsAgentHome(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	keepPaths(t)
	var users []string
	old := agentCredential
	t.Cleanup(func() { agentCredential = old })
	agentCredential = func(user string) (*syscall.Credential, error) {
		users = append(users, user)
		return &syscall.Credential{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid()), NoSetGroups: true}, nil
	}
	var stdout bytes.Buffer
	environ := []string{"ISSUEDOG_AGENT_USER=claude", "ISSUEDOG_AGENT_HOME=/srv/agent"}
	if code := run([]string{"as-agent", "--", "sh", "-c", `echo "$HOME"`}, environ, nil, &stdout); code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if stdout.String() != "/srv/agent\n" || !slices.Equal(users, []string{"claude"}) {
		t.Errorf("HOME %q, looked up %q; want /srv/agent and claude", stdout.String(), users)
	}
}

// hubWorkerToken is the worker token the fake hub takes.
const hubWorkerToken = "idw_test-worker-token"

// hubEnv is the environment a hub-connected daemon starts with, but for
// ISSUEDOG_HUB_URL and the worker token: no key settings.
var hubEnv = []string{"ANTHROPIC_API_KEY=key", "ISSUEDOG_REPO=mertenvg/issuedog"}

// fakeHub is fakeGitHub for a hub-connected daemon: it removes the App key
// fakeGitHub writes, and starts a fake hub serving cfg, which it fills in
// with the worker token, the slug, the installation and the repo where cfg
// leaves them empty, and points the daemon at it. It returns the GitHub
// fake, the hub fake and hubEnv with ISSUEDOG_HUB_URL added.
func fakeHub(t *testing.T, files map[string]string, cfg hubtest.Config) (*githubtest.Fake, *hubtest.Fake, []string) {
	t.Helper()
	f := fakeGitHub(t, files)
	if err := os.Remove(filepath.Join(stateDir, "app-key.pem")); err != nil {
		t.Fatal(err)
	}
	if cfg.WorkerToken == "" {
		cfg.WorkerToken = hubWorkerToken
	}
	if cfg.Slug == "" {
		cfg.Slug = "issuedog-dev"
	}
	if cfg.AppID == 0 {
		cfg.AppID = githubtest.AppID
	}
	if cfg.InstallationID == 0 {
		cfg.InstallationID = 170308396
	}
	if cfg.Repo == "" {
		cfg.Repo = "mertenvg/issuedog"
	}
	h := hubtest.New(t, cfg)
	old := hubTransport
	t.Cleanup(func() { hubTransport = old })
	hubTransport = h.Transport()
	return f, h, append(slices.Clone(hubEnv), "ISSUEDOG_HUB_URL="+h.URL())
}

// writeHubToken writes token to hub-token in the state dir with mode perm,
// set after creation so the umask can't change it, and returns its path.
func writeHubToken(t *testing.T, token string, perm os.FileMode) string {
	t.Helper()
	path := filepath.Join(stateDir, "hub-token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
	return path
}

// daemonRun is a daemon running in the background, as startDaemonRun
// starts it.
type daemonRun struct {
	f      *githubtest.Fake
	logs   *syncBuffer
	done   chan int
	cancel func()
	code   int
	exited bool
}

// startDaemonRun runs the daemon in the background with environ, with
// decide as claude and egress faked. When the test ends it is stopped on a
// signal, if it hasn't exited.
func startDaemonRun(t *testing.T, f *githubtest.Fake, environ []string) *daemonRun {
	t.Helper()
	bin := t.TempDir()
	oldClaude := claudePath
	t.Cleanup(func() { claudePath = oldClaude })
	claudePath = filepath.Join(bin, "claude")
	if err := os.WriteFile(claudePath, []byte(decide), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeEgress(t, nil, nil)
	cancel, _ := cancelOnCall(t)
	r := &daemonRun{f: f, logs: &syncBuffer{}, done: make(chan int, 1), cancel: cancel}
	stop := logtest.CaptureTo(t, r.logs, logr.All)
	go func() { r.done <- run(nil, environ, nil, io.Discard) }()
	t.Cleanup(func() {
		r.cancel()
		r.exit(t)
		stop()
	})
	return r
}

// waitFor waits up to 20s for cond, advancing GitHub's clock, and fails t
// with the logs if it doesn't come to hold.
func (r *daemonRun) waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s; logs:\n%s", what, r.logs.String())
		}
		r.f.Advance(time.Second) // a pass reads up to two seconds behind GitHub's clock
		time.Sleep(20 * time.Millisecond)
	}
}

// waitForLog waits for a log line containing want.
func (r *daemonRun) waitForLog(t *testing.T, want string) {
	t.Helper()
	r.waitFor(t, fmt.Sprintf("%q in the logs", want), func() bool { return strings.Contains(r.logs.String(), want) })
}

// exit waits up to 20s for the daemon to exit, and returns its exit code.
func (r *daemonRun) exit(t *testing.T) int {
	t.Helper()
	if !r.exited {
		select {
		case r.code = <-r.done:
			r.exited = true
		case <-time.After(20 * time.Second):
			t.Fatalf("the daemon didn't exit; logs:\n%s", r.logs.String())
		}
	}
	logr.Wait()
	return r.code
}

// The whole daemon against the in-memory GitHub, connected to the hub with
// no key settings and no usable key: it takes its worker token from
// ISSUEDOG_HUB_TOKEN, or from hub-token in the state dir, its slug and
// installation from the hub, and runs both loops on the hub's installation
// tokens, taking a turn on an owner's issue. A loose key left in the state
// dir isn't read, or the daemon would refuse it.
func TestRunHubDaemon(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	for name, tt := range map[string]struct {
		env     []string
		file    bool
		hubRepo string
		from    func() string
	}{
		"ISSUEDOG_HUB_TOKEN": {env: []string{"ISSUEDOG_HUB_TOKEN=" + hubWorkerToken}, from: func() string { return "ISSUEDOG_HUB_TOKEN" }},
		// GitHub names a repo ignoring case, and so does the check.
		"hub-token": {file: true, hubRepo: "MertenVG/IssueDog", from: func() string { return filepath.Join(stateDir, "hub-token") }},
	} {
		t.Run(name, func(t *testing.T) {
			f, h, environ := fakeHub(t, thisRepo(t), hubtest.Config{Repo: tt.hubRepo})
			environ = append(environ, tt.env...)
			if tt.file {
				writeHubToken(t, " "+hubWorkerToken+"\n", 0o600)
			}
			if err := os.WriteFile(filepath.Join(stateDir, "app-key.pem"), []byte("not a key"), 0o644); err != nil {
				t.Fatal(err)
			}
			n := f.AddIssue("mertenvg", "Accounts", "Users need accounts.")
			d := startDaemonRun(t, f, environ)
			d.waitFor(t, fmt.Sprintf("a turn on #%d", n), func() bool {
				is := f.State().Issues[n-1]
				return slices.Equal(is.Labels, []string{"issuedog:discuss"}) && len(is.Comments) > 0
			})
			d.waitForLog(t, "work loop: idle;")
			d.cancel()
			if code := d.exit(t); code != 0 {
				t.Errorf("exit code = %d, want 0", code)
			}
			logs := d.logs.String()
			for _, c := range f.State().Issues[n-1].Comments {
				if c.Author != "issuedog-dev[bot]" {
					t.Errorf("a comment is %s's, want the App's", c.Author)
				}
			}
			for _, want := range []string{
				"running against the hub at " + h.URL() + ", with the worker token from " + tt.from(),
				"the hub gave the App issuedog-dev and its installation 170308396 on " + cmp.Or(tt.hubRepo, "mertenvg/issuedog"),
				"running as issuedog-dev[bot] on mertenvg/issuedog, with pull requests into main",
				"stopping on a signal",
			} {
				if !strings.Contains(logs, want) {
					t.Errorf("logs lack %q:\n%s", want, logs)
				}
			}
			if strings.Contains(logs, "App key") {
				t.Errorf("a hub-connected daemon touched the App key:\n%s", logs)
			}
			// Every request to GitHub carries an installation token from
			// the hub, and none the App's JWT; GitHub minted nothing.
			reqs := f.Requests()
			if len(reqs) == 0 {
				t.Fatal("no requests to GitHub")
			}
			for _, r := range reqs {
				if !strings.HasPrefix(r.Authorization, "token hub-token-") {
					t.Errorf("%s %s carried %q, want a hub token", r.Method, r.Path, r.Authorization)
				}
			}
			if m := f.Mints(); len(m) != 0 {
				t.Errorf("GitHub minted %+v, want nothing", m)
			}
			for _, r := range h.Requests() {
				if r.Bearer != hubWorkerToken {
					t.Errorf("the hub got %s %s with %q, want the worker token", r.Method, r.Path, r.Bearer)
				}
			}
		})
	}
}

// A hub-connected daemon's startup stops, before egress and the loops, on
// key settings beside the hub's, on a missing or loose worker token, on a
// hub that refuses the token or names another repo, and on a config that
// lists repos.
func TestRunHubStartupFailures(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	withToken := []string{"ISSUEDOG_HUB_TOKEN=" + hubWorkerToken}
	for name, tt := range map[string]struct {
		env   []string
		hub   hubtest.Config
		files func(files map[string]string)
		setup func(t *testing.T) string // returns more of want
		want  string
	}{
		"an app ID": {env: append([]string{"ISSUEDOG_APP_ID=5275196"}, withToken...),
			want: "reading the settings: ISSUEDOG_HUB_URL is set with ISSUEDOG_APP_ID; a hub-connected daemon takes no key settings"},
		"an installation ID": {env: append([]string{"ISSUEDOG_INSTALLATION_ID=170308396"}, withToken...),
			want: "reading the settings: ISSUEDOG_HUB_URL is set with ISSUEDOG_INSTALLATION_ID; a hub-connected daemon takes no key settings"},
		"no worker token": {setup: func(*testing.T) string { return filepath.Join(stateDir, "hub-token") },
			want: "loading the hub's worker token: ISSUEDOG_HUB_TOKEN is unset and there is no hub-token at "},
		"an empty ISSUEDOG_HUB_TOKEN": {env: []string{"ISSUEDOG_HUB_TOKEN="}, setup: func(*testing.T) string { return filepath.Join(stateDir, "hub-token") },
			want: "loading the hub's worker token: ISSUEDOG_HUB_TOKEN is unset and there is no hub-token at "},
		"a loose hub-token": {setup: func(t *testing.T) string {
			return writeHubToken(t, hubWorkerToken, 0o640) + ": mode 0640 gives access to group or others, want 0600"
		}, want: "loading the hub's worker token: hub token "},
		"a refused worker token": {env: []string{"ISSUEDOG_HUB_TOKEN=idw_another"},
			want: `starting the daemon: creating the GitHub client on the hub: github app from the token source: hub GET /worker/info: the hub refused the worker token: 401 Unauthorized: "Unauthorized"`},
		"another repo": {env: withToken, hub: hubtest.Config{Repo: "mertenvg/other"},
			want: "starting the daemon: the hub gave the worker token for mertenvg/other, and ISSUEDOG_REPO is mertenvg/issuedog"},
		"repos in the config": {env: withToken, files: func(files map[string]string) { files[".issuedog/config.yaml"] += "repos: [mertenvg/other]\n" },
			want: "starting the daemon: loading the config from main: load config: repos lists 1 repo, which a hub-connected daemon can't reach"},
	} {
		t.Run(name, func(t *testing.T) {
			files := thisRepo(t)
			if tt.files != nil {
				tt.files(files)
			}
			f, _, environ := fakeHub(t, files, tt.hub)
			want := tt.want
			if tt.setup != nil {
				want += tt.setup(t)
			}
			calls := fakeEgress(t, nil, nil)
			code, logs := runBounded(t, append(environ, tt.env...))
			if code != 1 || !strings.Contains(logs, want) {
				t.Errorf("exit code %d, logs %q; want 1 and %q", code, logs, want)
			}
			if len(*calls) != 0 {
				t.Errorf("startup steps = %q; want it to stop before egress", *calls)
			}
			if slices.ContainsFunc(f.Requests(), func(r githubtest.Request) bool { return r.Path == "/issues" }) {
				t.Error("it read the issues; want startup to stop before the loops")
			}
		})
	}
}

func TestReadSettingsHub(t *testing.T) {
	set, err := readSettings(append(slices.Clone(hubEnv), "ISSUEDOG_HUB_URL=https://hub.example.com", "ISSUEDOG_APP_ID="))
	if want := (settings{owner: "mertenvg", name: "issuedog"}); err != nil || set != want {
		t.Errorf("readSettings = %+v, %v; want %+v", set, err, want)
	}
	if _, err := readSettings([]string{"ISSUEDOG_HUB_URL=https://hub.example.com"}); err == nil || err.Error() != `ISSUEDOG_REPO is "", not owner/name` {
		t.Errorf("without ISSUEDOG_REPO: err = %v, want the repo's", err)
	}
}

// Against the fake hub, the daemon asks for a new installation token before
// the one it has expires, and uses it on GitHub. Once the hub revokes the
// worker token, the daemon's next request to the hub gets its 401, and the
// daemon stops, exiting 1 with an error naming the hub's answer.
func TestRunHubRenewsAndStopsOnRevoke(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	// Each token expires within the minute before which the client renews
	// it, so the next request to GitHub takes a new one.
	f, h, environ := fakeHub(t, thisRepo(t), hubtest.Config{TokenExpiry: 30 * time.Second})
	start := time.Now()
	d := startDaemonRun(t, f, append(environ, "ISSUEDOG_HUB_TOKEN="+hubWorkerToken))
	// The tokens GitHub's requests carried, in order, without repeats.
	carried := func() []string {
		var tokens []string
		for _, r := range f.Requests() {
			if len(tokens) == 0 || tokens[len(tokens)-1] != r.Authorization {
				tokens = append(tokens, r.Authorization)
			}
		}
		return tokens
	}
	d.waitFor(t, "a request with a second hub token", func() bool { return len(carried()) >= 2 })
	if tokens := carried(); tokens[0] != "token hub-token-1" || !strings.HasPrefix(tokens[1], "token hub-token-") {
		t.Errorf("requests carried %q, want hub-token-1 and then a later hub token", tokens[:2])
	}
	if elapsed := time.Since(start); elapsed >= 30*time.Second {
		t.Errorf("the second token came %v after the start, not before the first expired", elapsed)
	}
	h.Revoke()
	if code := d.exit(t); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	logs := d.logs.String()
	for _, want := range []string{"stopping: ", `the hub refused the worker token: 401 Unauthorized: "Unauthorized"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs lack %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "stopping on a signal") {
		t.Errorf("the daemon stopped as on a signal:\n%s", logs)
	}
}

// pushConfig commits content as .issuedog/config.yaml on main of the
// daemon's remote.
func pushConfig(t *testing.T, content string) {
	t.Helper()
	remote, co := gitRemote("mertenvg", "issuedog"), filepath.Join(t.TempDir(), "co")
	gitIn(t, t.TempDir(), "clone", "--quiet", remote, co)
	if err := os.WriteFile(filepath.Join(co, ".issuedog", "config.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, co, "commit", "--quiet", "-am", "a config")
	gitIn(t, co, "push", "--quiet", "origin", "main")
}

// A config that comes to list repos is an error on the next pass of a
// hub-connected daemon, reported as a config that doesn't parse is. A
// daemon on the App's key starts and runs with such a config.
func TestRunHubConfigRepos(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	const repos = "repos: [mertenvg/other]\n"
	refused := "load config: repos lists 1 repo, which a hub-connected daemon can't reach"
	t.Run("hub", func(t *testing.T) {
		files := thisRepo(t)
		f, _, environ := fakeHub(t, files, hubtest.Config{})
		d := startDaemonRun(t, f, append(environ, "ISSUEDOG_HUB_TOKEN="+hubWorkerToken))
		d.waitForLog(t, "work loop: idle;")
		pushConfig(t, files[".issuedog/config.yaml"]+repos)
		d.waitForLog(t, "conversation loop: "+refused)
	})
	t.Run("key", func(t *testing.T) {
		files := thisRepo(t)
		files[".issuedog/config.yaml"] += repos
		f := fakeGitHub(t, files)
		n := f.AddIssue("mertenvg", "Accounts", "Users need accounts.")
		d := startDaemonRun(t, f, daemonEnv)
		d.waitFor(t, fmt.Sprintf("a turn on #%d", n), func() bool { return len(f.State().Issues[n-1].Comments) > 0 })
		d.waitForLog(t, "work loop: idle;")
		if logs := d.logs.String(); strings.Contains(logs, "repos lists") {
			t.Errorf("a daemon on the App's key refused repos:\n%s", logs)
		}
	})
}

// Every method of a hub-connected daemon's Repos is an error that names the
// repo and says it is beside the daemon's own and out of reach.
func TestHubRepos(t *testing.T) {
	t.Parallel()
	ctx, r := context.Background(), hubRepos{}
	const other = "mertenvg/other"
	errs := map[string]error{}
	_, errs["Installed"] = r.Installed(ctx, other)
	_, errs["File"] = r.File(ctx, other, "title", "body")
	_, errs["Filed"] = r.Filed(ctx, other, "marker")
	_, errs["State"] = r.State(ctx, other, 1)
	_, errs["MovedTo"] = r.MovedTo(ctx, other, 1)
	errs["BlockBy"] = r.BlockBy(ctx, 1, other, 2)
	errs["UnblockBy"] = r.UnblockBy(ctx, 1, other, 2)
	for method, err := range errs {
		if want := "mertenvg/other is beside the daemon's own repo: a hub-connected daemon can't reach a repo beside its own"; err == nil || err.Error() != want || !errors.Is(err, errBeside) {
			t.Errorf("%s: err = %v, want %q", method, err, want)
		}
	}
}

func TestRunHubImport(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	keepPaths(t)
	var logs bytes.Buffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	defer stop()
	defer syscall.Umask(syscall.Umask(0o022))

	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "token")
	statePath := filepath.Join(dir, "hub-token")
	environ := []string{"ISSUEDOG_STATE_DIR=" + dir}
	for _, tt := range []struct {
		args  []string
		stdin string
		want  int
	}{
		{[]string{"hub", "import", "-path", path}, "  idw_first\n", 0},
		{[]string{"hub", "import", "-path", path}, "", 1},
		{[]string{"hub", "import", "-path", path}, " \n\t\n", 1},
		{[]string{"hub", "import"}, "idw_state\n", 0},
		{[]string{"hub", "import"}, "\n", 1},
		{[]string{"hub"}, "", 2},
		{[]string{"hub", "check"}, "", 2},
		{[]string{"hub", "import", "extra"}, "", 2},
		{[]string{"hub", "import", "-nope"}, "", 2},
	} {
		if code := run(tt.args, environ, strings.NewReader(tt.stdin), io.Discard); code != tt.want {
			t.Errorf("%q with %q: exit code = %d, want %d", tt.args, tt.stdin, code, tt.want)
		}
	}
	logr.Wait()
	for p, want := range map[string]string{path: "idw_first", statePath: "idw_state"} {
		if got, err := os.ReadFile(p); err != nil || string(got) != want {
			t.Errorf("%s holds %q, %v; want %q, left by the refused imports", p, got, err, want)
		}
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v; want mode 0600", p, info, err)
		}
	}
	for _, want := range []string{"imported the hub's worker token to " + path, "imported the hub's worker token to " + statePath,
		"importing the hub's worker token: hub token " + path + ": input is empty", "unexpected arguments", "usage:", "issuedog hub import [-path file]"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs = %q, want %q", logs.String(), want)
		}
	}
	var stdout bytes.Buffer
	if code := run([]string{"hub", "import", "-h"}, nil, nil, &stdout); code != 0 || stdout.String() != usage+"\n" {
		t.Errorf("hub import -h: exit code %d, stdout %q; want 0 and the usage", code, stdout.String())
	}
}
