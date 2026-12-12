// Package bench is the sandbox and the repo as the v2 loops use them: it
// runs Claude and the verify commands in fresh checkouts, as the agent
// user, and does the daemon's own git work in its bare clone
// (docs/work.md, docs/merging.md).
package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/converse"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/mergequeue"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/verify"
	"github.com/mertenvg/issuedog/internal/work"
	"github.com/mertenvg/issuedog/internal/workspace"
)

// Bench does the runs and the git work for one repo. Both loops use the one
// Bench, so its git work and its gate are guarded.
type Bench struct {
	Repo *repo.Repo
	// Token mints the App's token for a fetch or a push.
	Token     func(ctx context.Context) (string, error)
	Workspace *workspace.Workspace
	Runner    *agent.Runner
	Commands  *verify.Commands
	Gate      *agent.Gate
	// Runs counts the runs under way, so one loop's run ending doesn't
	// kill the other loop's. The Runner and the Commands share it.
	Runs *agent.Runs
	// Env is the agent's whole environment (agent.Env).
	Env     []string
	AppSlug string
	// BundleDir is a dir only the daemon can write, for the bundles that
	// carry a run's commits out of its checkout.
	BundleDir string
	// Config reads the config, as of now.
	Config func(ctx context.Context) (*config.Config, error)
	Now    func() time.Time

	git  sync.Mutex // the bare clone: one git command at a time
	gate sync.Mutex
}

var (
	_ work.Bench     = (*Bench)(nil)
	_ converse.Asker = (*Bench)(nil)
	_ mergequeue.Git = (*Bench)(nil)
)

// Sync fetches the remote's branches into the bare clone.
func (b *Bench) Sync(ctx context.Context) error {
	token, err := b.Token(ctx)
	if err != nil {
		return fmt.Errorf("mint a token: %w", err)
	}
	b.git.Lock()
	defer b.git.Unlock()
	return b.Repo.Sync(ctx, token)
}

// Tip is a branch's commit as of the last Sync, or false.
func (b *Bench) Tip(ctx context.Context, branch string) (string, bool, error) {
	b.git.Lock()
	defer b.git.Unlock()
	tips, err := b.Repo.Branches(ctx, branch)
	if err != nil {
		return "", false, err
	}
	sha, ok := tips[branch]
	return sha, ok, nil
}

// Changed are the paths a pull request of head into base would change: the
// paths that differ between their merge base and head.
func (b *Bench) Changed(ctx context.Context, base, head string) ([]string, error) {
	b.git.Lock()
	defer b.git.Unlock()
	from := base
	bases, err := b.Repo.MergeBase(ctx, base, head)
	if err != nil {
		return nil, err
	}
	if len(bases) > 0 {
		from = bases[0]
	}
	changes, err := b.Repo.Changes(ctx, from, head, false)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, c := range changes {
		if !slices.Contains(paths, c.Path) {
			paths = append(paths, c.Path)
		}
	}
	return paths, nil
}

// Lines are the line numbers of path at head that a pull request of head
// into base adds or changes: those the -U0 diff between their merge base
// and head adds, a changed line being one it removes and adds.
func (b *Bench) Lines(ctx context.Context, base, head, path string) ([]int, error) {
	b.git.Lock()
	defer b.git.Unlock()
	from := base
	bases, err := b.Repo.MergeBase(ctx, base, head)
	if err != nil {
		return nil, err
	}
	if len(bases) > 0 {
		from = bases[0]
	}
	added, err := b.Repo.AddedLines(ctx, from, head, []string{path})
	if err != nil {
		return nil, err
	}
	var lines []int
	for _, a := range added {
		lines = append(lines, a.Line)
	}
	return lines, nil
}

// Conflicts reports whether head no longer merges cleanly into base.
func (b *Bench) Conflicts(ctx context.Context, base, head string) (bool, error) {
	b.git.Lock()
	defer b.git.Unlock()
	conflicts, err := b.Repo.MergeTree(ctx, base, head)
	return len(conflicts) > 0, err
}

// Contains reports whether ancestor is in sha's history.
func (b *Bench) Contains(ctx context.Context, sha, ancestor string) (bool, error) {
	b.git.Lock()
	defer b.git.Unlock()
	return b.Repo.IsAncestor(ctx, ancestor, sha)
}

// Merge merges base into head as a merge commit whose first parent is head,
// so head's branch fast-forwards to it. The same pair always gives the same
// commit.
func (b *Bench) Merge(ctx context.Context, number int, base, head string) (string, []string, error) {
	b.git.Lock()
	defer b.git.Unlock()
	return b.Repo.MergeCommit(ctx, number, head, base)
}

// Push moves the remote's branch to sha if its tip is still old.
func (b *Bench) Push(ctx context.Context, sha, branch, old string) error {
	token, err := b.Token(ctx)
	if err != nil {
		return fmt.Errorf("mint a token: %w", err)
	}
	b.git.Lock()
	defer b.git.Unlock()
	return b.Repo.Push(ctx, token, sha, branch, old)
}

// Check runs the verify commands in a fresh checkout of head.
func (b *Bench) Check(ctx context.Context, id, head string, cmds []string) ([]verify.CommandResult, error) {
	if len(cmds) == 0 {
		return nil, nil
	}
	defer b.Runs.Enter()()
	return b.Commands.Run(ctx, id, head, cmds)
}

// Run runs the implementer or the verifier (work.Bench).
func (b *Bench) Run(ctx context.Context, run work.Run) ([]byte, string, error) {
	raw, head, err := b.run(ctx, string(run.Kind), run.ID, run.Start, run.Target, run.Prompt, run.System, run.Schema, run.AppURL)
	if errors.Is(err, errLimit) {
		return raw, head, fmt.Errorf("%w: %w", work.ErrUsageLimit, err)
	}
	return raw, head, err
}

// Ask runs one turn of the conversation, in a checkout of the base branch's
// tip (converse.Asker). Nothing the run does there is kept.
func (b *Bench) Ask(ctx context.Context, turn interpret.Turn) ([]byte, error) {
	cfg, err := b.Config(ctx)
	if err != nil {
		return nil, err
	}
	base, ok, err := b.Tip(ctx, cfg.BaseBranch)
	if err != nil || !ok {
		return nil, fmt.Errorf("the base branch %s: found=%v: %w", cfg.BaseBranch, ok, err)
	}
	id := fmt.Sprintf("turn-%d-%d", turn.Node.Number, b.Now().UnixNano())
	raw, _, err := b.run(ctx, config.Converse, id, base, "", turn.Prompt(), interpret.System, interpret.Schema, "")
	if errors.Is(err, errLimit) {
		return raw, fmt.Errorf("%w: %w", converse.ErrUsageLimit, err)
	}
	return raw, err
}

var errLimit = errors.New("the usage limit of Claude")

// run makes one run of Claude: a fresh checkout of start, an empty HOME of
// its own, the task in its context dir, claude as the agent user, and, for
// a build, the commits the run made, taken into the bare clone; for the
// verifier, the base branch's Claude configuration in its checkout's
// working tree, and for the verifier of a repo with an app, the commit of
// the screenshots that changed, made by the daemon. The checkout and the
// HOME are removed afterwards.
func (b *Bench) run(ctx context.Context, kind, id, start, target, prompt string, system, schema []byte, appURL string) (raw []byte, head string, err error) {
	b.gate.Lock()
	open, until := b.Gate.Open(b.Now()), b.Gate.OpenAt()
	b.gate.Unlock()
	if !open {
		return nil, "", fmt.Errorf("%w: runs wait until %s", errLimit, until.Format(time.RFC3339))
	}
	// Counted from before the checkout is made to after it is removed:
	// both are agent processes, which a run ending alone would kill.
	defer b.Runs.Enter()()
	cfg, err := b.Config(ctx)
	if err != nil {
		return nil, "", err
	}
	// The task goes in a file, not in claude's arguments, which the kernel
	// bounds: a long thread must not fail the run.
	task := filepath.Join(b.Workspace.Context(id), "task.md")
	files := map[string][]byte{
		"task.md":   []byte(prompt),
		"system.md": system,
		"prompt.md": []byte("Your task is in the file " + task + ". Read all of it first, then do what it says.\n"),
	}
	mcp := ""
	if kind == config.Verify && appURL != "" {
		// The verifier of a repo with an app gets its browser.
		conf, err := mcpConfig(b.Commands.Proxy, filepath.Join(b.Workspace.Dir(id), workspace.ScreenshotsDir))
		if err != nil {
			return nil, "", fmt.Errorf("write the MCP configuration of run %s: %w", id, err)
		}
		files["mcp.json"] = conf
		mcp = filepath.Join(b.Workspace.Context(id), "mcp.json")
	}
	if err := b.Workspace.Prepare(ctx, id, workspace.Commits{Start: start, Target: target}, files); err != nil {
		return nil, "", fmt.Errorf("prepare the checkout of run %s: %w", id, err)
	}
	homeID := id + verify.HomeSuffix
	defer func() {
		// The checkout and the HOME go even when the daemon is stopping.
		clean := context.WithoutCancel(ctx)
		err = errors.Join(err, b.Workspace.Cleanup(clean, id), b.Workspace.Cleanup(clean, homeID))
	}()
	// Every run gets an empty HOME of its own, so nothing an earlier run
	// left under ~/.claude, or anywhere else in a HOME, reaches it.
	if err := b.Workspace.PrepareHome(ctx, homeID); err != nil {
		return nil, "", fmt.Errorf("prepare the HOME of run %s: %w", id, err)
	}
	env := agent.WithHome(b.Env, b.Workspace.Dir(homeID))
	switch kind {
	case config.Build:
		name, email := b.identity()
		env = append(env, "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	case config.Verify:
		// The verifier, and the app it looks at, read the base branch's
		// Claude configuration, whatever the branch did to it.
		if err := b.Workspace.RestoreClaudeConfig(ctx, id); err != nil {
			return nil, "", err
		}
		if cfg.App != nil {
			app, aerr := b.Commands.StartApp(ctx, b.Workspace.Dir(id), b.Workspace.Dir(homeID), *cfg.App)
			if aerr != nil {
				return nil, "", fmt.Errorf("start the app of run %s: %w", id, aerr)
			}
			// Deferred after the checkout's cleanup, so it runs first: the
			// app goes before its checkout does, also when the run fails
			// or the daemon is stopping.
			defer func() {
				if serr := app.Stop(); serr != nil {
					err = errors.Join(err, fmt.Errorf("stop the app of run %s: %w", id, serr))
				}
			}()
		}
	}
	stderr := agent.NewTail(4096)
	runner := *b.Runner
	runner.Stderr = stderr
	raw, runErr := runner.Run(ctx, agent.Stage{
		RunID: id, Dir: b.Workspace.Dir(id), ContextDir: b.Workspace.Context(id), Schema: schema, Env: env,
		MaxTurns: int(cfg.Runs.MaxTurns.Of(kind)), Timeout: cfg.Runs.Timeouts.Of(kind),
		Model: cfg.Runs.Model.Of(kind), Effort: cfg.Runs.Effort.Of(kind), MCPConfig: mcp,
	})
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	failed, text := outcome(raw)
	b.gate.Lock()
	limited := b.Gate.Observe(b.Now(), failed, text)
	until = b.Gate.OpenAt()
	b.gate.Unlock()
	if limited {
		return raw, "", fmt.Errorf("%w: run %s hit it; runs wait until %s", errLimit, id, until.Format(time.RFC3339))
	}
	if runErr != nil {
		if stderr.Len() > 0 {
			logr.Warnf("run %s failed; the end of what claude wrote to stderr:\n%s", id, stderr.Text())
		}
		if sub := agent.FailedSubtype(raw); sub != nil {
			runErr = fmt.Errorf("%w: %w", runErr, sub)
		}
		return raw, "", fmt.Errorf("run %s: %w", id, runErr)
	}
	switch {
	case kind == config.Verify && appURL != "":
		// The screenshots that changed are the daemon's own commit, handed
		// off as a build run's commits are (docs/work.md, Screenshots).
		name, email := b.identity()
		if _, err := b.Workspace.CommitScreenshots(ctx, id, start, name, email); err != nil {
			return raw, "", err
		}
	case kind != config.Build:
		return raw, start, nil
	}
	head, err = b.handOff(ctx, id, start)
	if err != nil {
		return raw, "", fmt.Errorf("take the commits of run %s: %w", id, err)
	}
	return raw, head, nil
}

// playwrightServer is the command, on the agent's PATH, that starts the
// Playwright MCP server the image installs (Dockerfile), and
// playwrightFlags the browser flags it is started with, the ones
// sandbox/test.sh checks the browser with: Playwright's own Chromium, not
// the Chrome channel the server defaults to, headless, in a fresh profile
// each time, and without Chromium's own sandbox, whose namespaces Docker's
// seccomp profile denies; the agent user and the firewall are the sandbox.
const playwrightServer = "mcp-server-playwright"

var playwrightFlags = []string{"--headless", "--isolated", "--browser", "chromium", "--no-sandbox"}

// mcpConfig is Claude Code's MCP configuration for a verifier's browser:
// the one server, playwright, with the browser at a fixed 1280×720
// viewport, through the egress proxy at proxy but for loopback, which it
// reaches directly and is all it can reach, and saving what it writes,
// screenshots included, in outputDir.
func mcpConfig(proxy, outputDir string) ([]byte, error) {
	args := append(slices.Clone(playwrightFlags),
		"--viewport-size", "1280,720",
		"--proxy-server", proxy,
		"--proxy-bypass", "localhost,127.0.0.1,[::1]",
		"--output-dir", outputDir,
	)
	type server struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	return json.MarshalIndent(map[string]any{
		"mcpServers": map[string]server{"playwright": {Command: playwrightServer, Args: args}},
	}, "", "  ")
}

// identity is the name and email the App's commits are made under.
func (b *Bench) identity() (name, email string) {
	name = b.AppSlug + "[bot]"
	return name, name + "@users.noreply.github.com"
}

// handOff takes the commits a run made past start into the bare clone and
// returns the run's head, or start when it made none.
func (b *Bench) handOff(ctx context.Context, id, start string) (string, error) {
	path := filepath.Join(b.BundleDir, id+".bundle")
	defer func() {
		if rerr := os.Remove(path); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			logr.Errorf("remove %s: %v", path, rerr)
		}
	}()
	b.git.Lock()
	defer b.git.Unlock()
	head, err := BundleAndFetch(ctx, b.Workspace, b.Repo, id, id, start, path)
	if err != nil || head == "" {
		return start, err
	}
	return head, nil
}

// BundleAndFetch carries a run's commits out of its checkout. ws bundles
// the commits past start in the checkout ws.Dir(checkout), as the agent
// user, into the file at path, which must be in a dir only the caller can
// write; then bare checks that file and fetches it, as the caller, under
// repo.RunsRef+runID. It returns the fetched head, or "" when the checkout
// has no commits past start. The agent's process gets a writer this copies
// from, never the file itself. The unlisted handoff command, which
// sandbox/test.sh runs, calls it too, so the sandbox checks the daemon's
// own path.
func BundleAndFetch(ctx context.Context, ws *workspace.Workspace, bare *repo.Repo, checkout, runID, start, path string) (string, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", fmt.Errorf("create the bundle file: %w", err)
	}
	made, err := ws.Bundle(ctx, checkout, start, struct{ io.Writer }{f})
	if cerr := f.Close(); cerr != nil {
		err = errors.Join(err, fmt.Errorf("close the bundle file: %w", cerr))
	}
	if err != nil {
		return "", fmt.Errorf("bundle the checkout: %w", err)
	}
	if !made {
		return "", nil
	}
	head, err := bare.FetchBundle(ctx, path, runID, start)
	if err != nil {
		return "", fmt.Errorf("fetch the bundle: %w", err)
	}
	return head, nil
}

// outcome reads from a run's output whether it failed, and its text, for
// the usage-limit gate.
func outcome(raw []byte) (failed bool, text string) {
	var res agent.Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return true, string(raw)
	}
	return res.Subtype != "success" || res.IsError, res.Result
}
