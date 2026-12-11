package verify

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/config"
)

// serveEnv, in the test binary's environment, has it serve HTTP at the
// address it holds instead of running the tests, as the fake app does, the
// way Go's os/exec tests re-run their binary as a helper.
const serveEnv = "ISSUEDOG_TEST_SERVE"

func TestMain(m *testing.M) {
	if addr := os.Getenv(serveEnv); addr != "" {
		// A moment passes before it listens, so the first asks find nothing.
		time.Sleep(500 * time.Millisecond)
		fmt.Println("listening on", addr)
		// Any response is an answer, a 404 too.
		err := http.ListenAndServe(addr, http.NotFoundHandler())
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// freeURL is an http URL on a loopback port nothing listens on now.
func freeURL(t *testing.T) (url, addr string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr = l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://" + addr + "/", addr
}

// serveCommand is a shell command that runs the test binary as an app that
// serves HTTP at addr.
func serveCommand(t *testing.T, addr string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("export %s=%s; exec '%s'", serveEnv, addr, exe)
}

// newApp makes Commands as cred, and a checkout dir and a HOME with a tmp
// dir in it, as a verifier run has.
func newApp(t *testing.T, cred *syscall.Credential) (c *Commands, dir, home string) {
	t.Helper()
	dir, home = t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &Commands{Credential: cred, Proxy: testProxy}, dir, home
}

// readPid is the pid a fake app wrote to a file.
func readPid(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

var creds = []struct {
	name string
	cred *syscall.Credential
}{
	{name: "daemon uid"},
	{name: "with credential", cred: currentUser()},
}

// TestStartAppReady starts the app through the shell, in the checkout, with
// the verify commands' environment, and returns once its URL answers, which
// it does until Stop.
func TestStartAppReady(t *testing.T) {
	t.Parallel()
	for _, tt := range creds {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, dir, home := newApp(t, tt.cred)
			url, addr := freeURL(t)
			start := `pwd >"$HOME/pwd"; env >"$HOME/env"; ` + serveCommand(t, addr)
			app, err := c.StartApp(context.Background(), dir, home, config.App{Start: start, URL: url, ReadyTimeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.Get(url)
			if err != nil {
				t.Fatalf("the app doesn't answer once StartApp returned: %v", err)
			}
			_ = resp.Body.Close()
			if err := app.Stop(); err != nil {
				t.Fatal(err)
			}
			if resp, err := http.Get(url); err == nil {
				_ = resp.Body.Close()
				t.Error("the app still answers after Stop")
			}

			if raw, err := os.ReadFile(filepath.Join(home, "pwd")); err != nil || string(raw) != dir+"\n" {
				t.Errorf("the app ran in %q, %v; want %q", raw, err, dir)
			}
			raw, err := os.ReadFile(filepath.Join(home, "env"))
			if err != nil {
				t.Fatal(err)
			}
			vars := map[string]string{}
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				k, v, _ := strings.Cut(line, "=")
				vars[k] = v
			}
			for k, want := range map[string]string{
				"HTTPS_PROXY": testProxy,
				"HTTP_PROXY":  testProxy,
				"HOME":        home,
				"TMPDIR":      filepath.Join(home, "tmp"),
				"PATH":        "/usr/local/bin:/usr/bin:/bin",
			} {
				if vars[k] != want {
					t.Errorf("%s = %q, want %q", k, vars[k], want)
				}
			}
			for k := range vars {
				switch k {
				case "HTTPS_PROXY", "HTTP_PROXY", "HOME", "TMPDIR", "PATH", "PWD", "SHLVL", "OLDPWD", "_":
				default:
					t.Errorf("the app's environment holds %s, which nothing gives it", k)
				}
			}
		})
	}
}

// TestStartAppStopKillsGroup kills the app's whole group, a child it
// started too, and is fine with a group that is gone already.
func TestStartAppStopKillsGroup(t *testing.T) {
	t.Parallel()
	for _, tt := range creds {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, dir, home := newApp(t, tt.cred)
			url, addr := freeURL(t)
			start := `sleep 60 & echo $! >"$HOME/child"; ` + serveCommand(t, addr)
			app, err := c.StartApp(context.Background(), dir, home, config.App{Start: start, URL: url, ReadyTimeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			pid := app.cmd.Process.Pid
			if err := app.Stop(); err != nil {
				t.Fatal(err)
			}
			waitDead(t, readPid(t, filepath.Join(home, "child")))
			waitDead(t, pid)

			// A second app whose group is killed before Stop.
			url, addr = freeURL(t)
			app, err = c.StartApp(context.Background(), dir, home, config.App{Start: serveCommand(t, addr), URL: url, ReadyTimeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Kill(-app.cmd.Process.Pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			if err := app.Stop(); err != nil {
				t.Errorf("Stop of a group that is gone = %v, want nil", err)
			}
		})
	}
}

// TestStartAppNotReady kills an app that doesn't answer within its ready
// timeout and quotes the last 1,000 characters of its output.
func TestStartAppNotReady(t *testing.T) {
	t.Parallel()
	for _, tt := range creds {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, dir, home := newApp(t, tt.cred)
			url, _ := freeURL(t)
			start := `echo $$ >"$HOME/pid"; i=0; while [ $i -lt 600 ]; do printf '%03d\n' $i; i=$((i+1)); done; exec sleep 60`
			began := time.Now()
			app, err := c.StartApp(context.Background(), dir, home, config.App{Start: start, URL: url, ReadyTimeout: time.Second})
			took := time.Since(began)
			var notReady *AppNotReadyError
			if !errors.As(err, &notReady) || app != nil {
				t.Fatalf("StartApp = %v, %v; want an *AppNotReadyError", app, err)
			}
			var out strings.Builder
			for i := 350; i < 600; i++ {
				out.WriteString(strconv.Itoa(i) + "\n")
			}
			want := AppNotReadyError{URL: url, Timeout: time.Second, Output: out.String()}
			if *notReady != want {
				t.Errorf("error = %+v, want %+v", *notReady, want)
			}
			if took < time.Second || took >= time.Minute {
				t.Errorf("StartApp took %v; want it to wait out the 1s timeout, and no more than that by much", took)
			}
			waitDead(t, readPid(t, filepath.Join(home, "pid")))
		})
	}
}

// TestStartAppExits fails at once, without waiting out the ready timeout,
// for an app that exits before it answers, and quotes its output.
func TestStartAppExits(t *testing.T) {
	t.Parallel()
	for _, tt := range creds {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, dir, home := newApp(t, tt.cred)
			url, _ := freeURL(t)
			began := time.Now()
			app, err := c.StartApp(context.Background(), dir, home, config.App{Start: "echo starting; echo broken >&2; exit 3", URL: url, ReadyTimeout: time.Hour})
			var notReady *AppNotReadyError
			if !errors.As(err, &notReady) || app != nil {
				t.Fatalf("StartApp = %v, %v; want an *AppNotReadyError", app, err)
			}
			want := AppNotReadyError{URL: url, Timeout: time.Hour, Exited: true, Output: "starting\nbroken\n"}
			if *notReady != want {
				t.Errorf("error = %+v, want %+v", *notReady, want)
			}
			if d := time.Since(began); d >= time.Minute {
				t.Errorf("StartApp took %v; want it to fail as the app exits", d)
			}
		})
	}
}

// TestStartAppCallerCancel kills the app when the caller's ctx ends before
// it answers, and gives that as the error, not as an app that isn't ready.
func TestStartAppCallerCancel(t *testing.T) {
	t.Parallel()
	c, dir, home := newApp(t, nil)
	url, _ := freeURL(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pidFile := filepath.Join(home, "pid")
	go func() {
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if raw, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(raw), "\n") {
				break
			}
		}
		cancel()
	}()
	app, err := c.StartApp(ctx, dir, home, config.App{Start: `echo $$ >"$HOME/pid"; exec sleep 60`, URL: url, ReadyTimeout: time.Hour})
	var notReady *AppNotReadyError
	if !errors.Is(err, context.Canceled) || errors.As(err, &notReady) || app != nil {
		t.Fatalf("StartApp = %v, %v; want the caller's cancellation", app, err)
	}
	waitDead(t, readPid(t, pidFile))
}

func TestAppNotReadyErrorText(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		err  AppNotReadyError
		want string
	}{
		{AppNotReadyError{URL: "http://127.0.0.1:3000/", Timeout: 2 * time.Minute}, "the app at http://127.0.0.1:3000/ didn't answer within 2m0s"},
		{AppNotReadyError{URL: "http://127.0.0.1:3000/", Timeout: 2 * time.Minute, Exited: true}, "the app at http://127.0.0.1:3000/ exited before it answered"},
	} {
		if got := tt.err.Error(); got != tt.want {
			t.Errorf("%+v.Error() = %q, want %q", tt.err, got, tt.want)
		}
	}
}
