package verify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/logr/v2"
)

const (
	// appPollEvery is how often StartApp asks the app's URL whether it
	// answers.
	appPollEvery = 250 * time.Millisecond
	// appRequestTimeout bounds one such request.
	appRequestTimeout = 2 * time.Second
)

// AppNotReadyError is an app that didn't answer at its URL: it exited
// first, or its ready timeout passed. Either way it was killed.
type AppNotReadyError struct {
	URL     string        // app.url
	Timeout time.Duration // app.ready_timeout
	Exited  bool          // it exited before it answered
	Output  string        // the last 1,000 characters of its stdout and stderr, together
}

func (e *AppNotReadyError) Error() string {
	if e.Exited {
		return fmt.Sprintf("the app at %s exited before it answered", e.URL)
	}
	return fmt.Sprintf("the app at %s didn't answer within %s", e.URL, e.Timeout)
}

// App is an app StartApp started, which answers at its URL.
type App struct {
	cmd  *exec.Cmd
	cred *syscall.Credential
	done chan struct{} // closed once the app's shell has exited and its output is in
}

// StartApp starts app.Start through /bin/sh, as c.Credential, in its own
// process group, in dir, with home as HOME and a tmp dir in it as TMPDIR:
// the environment Run gives the verify commands. It then asks app.URL,
// through no proxy, every 250ms, until any HTTP response comes. An app that
// exits first, or hasn't answered when app.ReadyTimeout passes, is killed,
// and the error is an *AppNotReadyError. The caller's ctx ending kills it
// too, and is an error. The caller stops a returned App with Stop.
func (c *Commands) StartApp(ctx context.Context, dir, home string, app config.App) (*App, error) {
	out := agent.NewTail(outputTailBytes)
	cmd := exec.Command("/bin/sh", "-c", app.Start)
	cmd.Dir = dir
	cmd.Env = append(agent.CommandEnv(c.Proxy, home), "TMPDIR="+filepath.Join(home, "tmp"))
	cmd.Stdout, cmd.Stderr = out, out // one pipe, so the output keeps its order
	cmd.SysProcAttr = agent.SysProcAttr(c.Credential)
	// A process the app left in the background, outside its group, mustn't
	// hold its output open, and so its Wait, for ever.
	cmd.WaitDelay = agent.DefaultWaitDelay
	if c.waitDelay > 0 {
		cmd.WaitDelay = c.waitDelay
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting the app %q: %w", app.Start, err)
	}
	a := &App{cmd: cmd, cred: c.Credential, done: make(chan struct{})}
	go func() {
		// The shell's exit status means nothing here: the app is meant to
		// run until it is stopped.
		_ = cmd.Wait()
		close(a.done)
	}()

	exited, err := a.waitReady(ctx, app)
	if !exited && err == nil {
		logr.Infof("the app at %s answers", app.URL)
		return a, nil
	}
	if serr := a.Stop(); serr != nil {
		logr.Errorf("stop the app at %s: %v", app.URL, serr)
	}
	if exited || errors.Is(err, errAppTimeout) {
		return nil, &AppNotReadyError{URL: app.URL, Timeout: app.ReadyTimeout, Exited: exited, Output: lastChars(out.Text(), outputChars)}
	}
	return nil, err
}

// errAppTimeout is waitReady's error when the app's ready timeout passes.
var errAppTimeout = errors.New("the app's ready timeout passed")

// waitReady asks app.URL until it answers. It reports whether the app
// exited first, or errAppTimeout, or the caller's ctx ending.
func (a *App) waitReady(ctx context.Context, app config.App) (exited bool, err error) {
	// Never through the egress proxy: app.url is on loopback (config).
	client := &http.Client{
		Transport: &http.Transport{Proxy: nil},
		Timeout:   appRequestTimeout,
		// Any response is an answer, a redirect too.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	// The requests end with the ready timeout too, so none runs past it.
	readyCtx, cancel := context.WithTimeoutCause(ctx, app.ReadyTimeout, errAppTimeout)
	defer cancel()
	tick := time.NewTicker(appPollEvery)
	defer tick.Stop()
	for {
		select {
		case <-a.done:
			return true, nil
		default:
		}
		req, err := http.NewRequestWithContext(readyCtx, http.MethodGet, app.URL, nil)
		if err != nil {
			return false, fmt.Errorf("ask the app at %s: %w", app.URL, err)
		}
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
			return false, nil
		}
		select {
		case <-readyCtx.Done():
			if ctx.Err() != nil {
				return false, fmt.Errorf("wait for the app at %s: %w", app.URL, context.Cause(ctx))
			}
			return false, errAppTimeout
		case <-a.done:
			return true, nil
		case <-tick.C:
		}
	}
}

// Stop kills the app's process group and waits for its shell. A group that
// is gone already, as when a verifier run's KillLeftovers killed every
// agent process, is fine.
func (a *App) Stop() error {
	err := agent.KillGroup(a.cred, a.cmd.Process.Pid)
	<-a.done
	return err
}
