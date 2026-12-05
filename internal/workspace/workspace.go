// Package workspace prepares and removes each run's checkout and context files (SPEC §3.2).
package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/mertenvg/issuedog/internal/verify/glob"
	"github.com/mertenvg/logr/v2"
)

// shaPattern matches a full SHA-1 or SHA-256 object name.
var shaPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// Workspace creates per-run checkouts and context dirs. All paths are absolute.
type Workspace struct {
	Bare       string              // the daemon's bare clone, /work/<repo>.git (repo.Repo.Dir)
	RunsDir    string              // /work/runs, owned by agent; checkouts go in RunsDir/<run-id>
	ContextDir string              // /run/issuedog, owned by the daemon; context files go in ContextDir/<run-id>
	Credential *syscall.Credential // agent's; nil (tests only) runs as the daemon

	testEnv []string // extra git environment, for tests only
}

// Dir returns the run's checkout, RunsDir/<run-id>.
func (w *Workspace) Dir(runID string) string { return filepath.Join(w.RunsDir, runID) }

// Context returns the run's context dir, ContextDir/<run-id>.
func (w *Workspace) Context(runID string) string { return filepath.Join(w.ContextDir, runID) }

// TargetRef is where a run's clone holds its named target (Commits.Target).
const TargetRef = "refs/heads/target"

// BaselineRef is where a run's clone holds its named baseline
// (Commits.Baseline), when it isn't Start: a ref that's no branch.
const BaselineRef = "refs/issuedog/baseline"

// Commits are the commits the daemon names for a run (SPEC §3.4): the clone
// holds them and their history, and nothing else. With Pin, the paths
// matching it (glob.Match) are pinned to Baseline's: the working tree and
// index hold Baseline's version of each, and none Baseline lacks, while
// HEAD is still Start, so the run never loads agent config the head
// changed (SPEC §3.4, §12).
type Commits struct {
	Start    string   // required: the clone's HEAD, detached
	Target   string   // optional: a commit to merge, at TargetRef
	Baseline string   // optional: the commit Pin's paths are pinned to, at BaselineRef
	Pin      []string // optional, only with Baseline: the path patterns to pin
}

// Prepare writes the run's context files as the daemon (0755 dir, 0644 files:
// agent can read, not change), then makes the run's clone of c as agent
// (checkout). Start must be a full SHA, and Target and Baseline too if
// they're set; Pin needs Baseline. On failure it removes whatever it created. With no files the context dir is
// empty, as for a verify checkout: a clone of the head alone (SPEC §10.1).
func (w *Workspace) Prepare(ctx context.Context, runID string, c Commits, files map[string][]byte) (err error) {
	if !validName(runID) {
		return fmt.Errorf("prepare run: invalid run ID %q", runID)
	}
	for name := range files {
		if !validName(name) {
			return fmt.Errorf("prepare run %s: invalid context file name %q", runID, name)
		}
	}
	if !shaPattern.MatchString(c.Start) {
		return fmt.Errorf("prepare run %s: invalid start SHA %q", runID, c.Start)
	}
	if c.Target != "" && !shaPattern.MatchString(c.Target) {
		return fmt.Errorf("prepare run %s: invalid target SHA %q", runID, c.Target)
	}
	if c.Baseline != "" && !shaPattern.MatchString(c.Baseline) {
		return fmt.Errorf("prepare run %s: invalid baseline SHA %q", runID, c.Baseline)
	}
	if len(c.Pin) > 0 && c.Baseline == "" {
		return fmt.Errorf("prepare run %s: paths to pin with no baseline", runID)
	}
	cdir := w.Context(runID)
	if err := os.Mkdir(cdir, 0o755); err != nil {
		return fmt.Errorf("prepare run %s: create context dir: %w", runID, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(cdir))
		}
	}()
	if err := writeContext(cdir, files); err != nil {
		return fmt.Errorf("prepare run %s: %w", runID, err)
	}
	if err := w.WriteGitConfig(); err != nil {
		return fmt.Errorf("prepare run %s: %w", runID, err)
	}
	if err := w.checkout(ctx, runID, c); err != nil {
		return fmt.Errorf("prepare run %s: %w", runID, err)
	}
	return nil
}

// PrepareHome makes RunsDir/<runID> as agent, 0700 and empty but for a tmp
// dir, as a fresh HOME and TMPDIR for a verify's commands (SPEC §10.1), so
// nothing an earlier run left in the agent's home reaches them. It mustn't
// exist yet. Cleanup removes it, and Sweep a crash's leftover, as it does
// a run's checkout. On failure it removes whatever it created.
func (w *Workspace) PrepareHome(ctx context.Context, runID string) error {
	if !validName(runID) {
		return fmt.Errorf("prepare home: invalid run ID %q", runID)
	}
	dir := w.Dir(runID)
	if err := w.asAgent(ctx, nil, "mkdir", "-m", "700", "--", dir); err != nil {
		return fmt.Errorf("prepare home %s: %w", runID, err)
	}
	if err := w.asAgent(ctx, nil, "mkdir", "-m", "700", "--", filepath.Join(dir, "tmp")); err != nil {
		return errors.Join(fmt.Errorf("prepare home %s: %w", runID, err), w.removeCheckout(ctx, runID))
	}
	return nil
}

// Cleanup removes the checkout as agent (the daemon can't delete in agent's dir),
// then the context dir. Missing dirs are fine.
func (w *Workspace) Cleanup(ctx context.Context, runID string) error {
	if !validName(runID) {
		return fmt.Errorf("clean up run: invalid run ID %q", runID)
	}
	if err := w.removeCheckout(ctx, runID); err != nil {
		return fmt.Errorf("clean up run %s: %w", runID, err)
	}
	if err := os.RemoveAll(w.Context(runID)); err != nil {
		return fmt.Errorf("clean up run %s: remove context dir: %w", runID, err)
	}
	return nil
}

// Bundle writes the run's commits past start, start..HEAD in its clone, to
// out as a git bundle, made as agent (SPEC §3.2). The daemon gives an out
// in a dir only it can write, such as a file it created there, so it never
// opens a path agent controls. A clone with no commits past start writes
// nothing to out, and gives false and no error. On an error, out may hold
// part of a bundle. Its git calls read the commits as they were made
// (asCommitted).
func (w *Workspace) Bundle(ctx context.Context, runID, start string, out io.Writer) (bool, error) {
	if !validName(runID) {
		return false, fmt.Errorf("bundle run: invalid run ID %q", runID)
	}
	if !shaPattern.MatchString(start) {
		return false, fmt.Errorf("bundle run %s: invalid start SHA %q", runID, start)
	}
	dir, commits := w.Dir(runID), start+"..HEAD"
	var count bytes.Buffer
	if err := w.gitTo(ctx, &count, asCommitted, "-C", dir, "rev-list", "--count", commits, "--"); err != nil {
		return false, fmt.Errorf("bundle run %s: count commits past %s: %w", runID, start, err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(count.String()))
	if err != nil {
		return false, fmt.Errorf("bundle run %s: count commits past %s: %w", runID, start, err)
	}
	if n == 0 {
		return false, nil
	}
	if err := w.gitTo(ctx, out, asCommitted, "-C", dir, "bundle", "create", "--quiet", "-", commits, "--"); err != nil {
		return false, fmt.Errorf("bundle run %s: %w", runID, err)
	}
	return true, nil
}

// asCommitted is the environment that makes git read a clone's commits as
// they were made: a replace ref (refs/replace/*) or a graft (info/grafts)
// in the clone can't change what history git sees, such as by making
// start..HEAD look empty. The graft file is one that can't exist, not
// /dev/null, which git reads and then warns of grafts' deprecation.
var asCommitted = []string{"GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE=/dev/null/no-grafts"}

// Sweep removes what a crash left (SPEC §8.2), so it must run before any
// run is prepared: the checkout and context dir of every run but keep's,
// where keep may be "" for none, and the temp files writeGitConfig left.
// A dir that doesn't exist holds nothing to remove. It goes on past a
// failed removal, and returns every failure, joined.
func (w *Workspace) Sweep(ctx context.Context, keep string) error {
	var errs []error
	runs := map[string]bool{}
	tempConfig := filepath.Base(w.gitConfig()) + "."
	for _, dir := range []string{w.RunsDir, w.ContextDir} {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("sweep %s: %w", dir, err))
			continue
		}
		for _, e := range entries {
			switch name := e.Name(); {
			case dir == w.ContextDir && strings.HasPrefix(name, tempConfig):
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					errs = append(errs, fmt.Errorf("sweep the temp git config: %w", err))
					continue
				}
				logr.Infof("removed the leftover temp git config %s", filepath.Join(dir, name))
			case validName(name) && name != keep:
				runs[name] = true
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(runs)) {
		if err := w.Cleanup(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("sweep: %w", err))
			continue
		}
		logr.Infof("removed the leftover checkout and context dir of run %s", id)
	}
	return errors.Join(errs...)
}

// validName refuses empty names, path separators and leading dots.
func validName(s string) bool {
	return s != "" && !strings.ContainsRune(s, filepath.Separator) && !strings.HasPrefix(s, ".")
}

// writeContext sets the dir to 0755 and each file to 0644, whatever the umask.
func writeContext(dir string, files map[string][]byte) error {
	if err := os.Chmod(dir, 0o755); err != nil {
		return fmt.Errorf("chmod context dir: %w", err)
	}
	for name, data := range files {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return fmt.Errorf("create context file %s: %w", name, err)
		}
		err = f.Chmod(0o644)
		if err == nil {
			_, err = f.Write(data)
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("write context file %s: %w", name, err)
		}
	}
	return nil
}

// checkout makes the run's clone as agent, holding only c's commits and
// their history, with no remote (SPEC §3.2). It creates the dir, which
// mustn't exist yet, then fills it (fetch) and pins c.Pin's paths (pin).
// A failure after that removes the dir.
func (w *Workspace) checkout(ctx context.Context, runID string, c Commits) error {
	dir := w.Dir(runID)
	if err := w.asAgent(ctx, nil, "mkdir", "--", dir); err != nil {
		return fmt.Errorf("create checkout: %w", err)
	}
	if err := w.fetch(ctx, dir, c); err != nil {
		return errors.Join(fmt.Errorf("clone %s: %w", c.Start, err), w.removeCheckout(ctx, runID))
	}
	if err := w.pin(ctx, dir, c); err != nil {
		return errors.Join(fmt.Errorf("pin %s to %s: %w", c.Start, c.Baseline, err), w.removeCheckout(ctx, runID))
	}
	return nil
}

// fetch inits a repo in dir, of Start's object format, and fetches c into
// it from the bare repo by SHA, with no tags and no FETCH_HEAD, so nothing
// names the bare repo: Target to TargetRef, Baseline, when it isn't Start,
// to BaselineRef, and Start to no ref, as the detached HEAD it checks out
// holds it. The fetch copies the objects, so
// the clone shares no object files with the daemon's repo. Fetching a SHA
// no ref of the bare repo advertises works under protocol v2, git's
// default.
func (w *Workspace) fetch(ctx context.Context, dir string, c Commits) error {
	format := "sha1"
	if len(c.Start) == 64 {
		format = "sha256"
	}
	if err := w.git(ctx, "init", "--quiet", "--object-format="+format, "--", dir); err != nil {
		return fmt.Errorf("init clone: %w", err)
	}
	args := []string{"-C", dir, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--", w.Bare, c.Start}
	if c.Target != "" {
		args = append(args, c.Target+":"+TargetRef)
	}
	if c.Baseline != "" && c.Baseline != c.Start {
		args = append(args, c.Baseline+":"+BaselineRef)
	}
	if err := w.git(ctx, args...); err != nil {
		return fmt.Errorf("fetch from %s: %w", w.Bare, err)
	}
	if err := w.git(ctx, "-C", dir, "checkout", "--quiet", "--detach", c.Start); err != nil {
		return fmt.Errorf("check out %s: %w", c.Start, err)
	}
	return nil
}

// literalPaths makes git read each pathspec as a path, not a pattern, so
// a path such as "*" names only itself.
var literalPaths = []string{"GIT_LITERAL_PATHSPECS=1"}

// pin sets the paths of c.Baseline and c.Start that match c.Pin to
// c.Baseline's, in dir's working tree and index, as agent, leaving HEAD at
// c.Start and the restore uncommitted: it removes those Start has and
// Baseline lacks, then checks out Baseline's. The checkout replaces any
// path of Start's in the way of one of Baseline's, such as a dir or a
// symlink where Baseline has a file, or a file where it has a dir, never
// writing through a symlink, so a pinned path whose type Start changed is
// restored too. With no Pin it does nothing.
func (w *Workspace) pin(ctx context.Context, dir string, c Commits) error {
	if len(c.Pin) == 0 {
		return nil
	}
	base, err := w.pinned(ctx, dir, c.Baseline, c.Pin)
	if err != nil {
		return err
	}
	head, err := w.pinned(ctx, dir, c.Start, c.Pin)
	if err != nil {
		return err
	}
	var gone []string
	for _, p := range head {
		if !slices.Contains(base, p) {
			gone = append(gone, p)
		}
	}
	if len(gone) > 0 {
		if err := w.gitIn(ctx, nulList(gone), literalPaths, "-C", dir, "rm", "-q", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return fmt.Errorf("remove the paths %s lacks: %w", c.Baseline, err)
		}
	}
	if len(base) > 0 {
		if err := w.gitIn(ctx, nulList(base), literalPaths, "-C", dir, "checkout", "--quiet", c.Baseline, "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return fmt.Errorf("check out %s's paths: %w", c.Baseline, err)
		}
	}
	return nil
}

// pinned lists the paths of commit in dir's clone that match one of
// patterns (glob.Match).
func (w *Workspace) pinned(ctx context.Context, dir, commit string, patterns []string) ([]string, error) {
	var out bytes.Buffer
	if err := w.gitTo(ctx, &out, nil, "-C", dir, "ls-tree", "-r", "--name-only", "-z", commit, "--"); err != nil {
		return nil, fmt.Errorf("list %s's paths: %w", commit, err)
	}
	var paths []string
	for _, p := range strings.Split(out.String(), "\x00") {
		if p != "" && slices.ContainsFunc(patterns, func(pat string) bool { return glob.Match(pat, p) }) {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// nulList is paths, each ended by a NUL, as --pathspec-file-nul reads them.
func nulList(paths []string) io.Reader {
	return strings.NewReader(strings.Join(paths, "\x00") + "\x00")
}

// removeCheckout deletes the checkout as agent, making read-only dirs
// writable first. It checks with Lstat first, so anything but a real dir,
// such as a symlink the agent planted, is only unlinked, never followed:
// chmod would change the mode of the dir a symlink points to.
func (w *Workspace) removeCheckout(ctx context.Context, runID string) error {
	dir := w.Dir(runID)
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove checkout: %w", err)
	}
	script := `chmod -R u+rwx -- "$1" 2>/dev/null; rm -rf -- "$1"`
	if !fi.IsDir() {
		// rm unlinks a symlink operand itself, as os.Remove would; the
		// daemon can't, as the runs dir is agent's.
		script = `rm -f -- "$1"`
	}
	if err := w.asAgent(ctx, nil, "/bin/sh", "-c", script, "sh", dir); err != nil {
		return fmt.Errorf("remove checkout: %w", err)
	}
	return nil
}

// gitConfig is agent's git config, in the daemon's dir; run IDs can't start with a dot.
func (w *Workspace) gitConfig() string { return filepath.Join(w.ContextDir, ".agent.gitconfig") }

// WriteGitConfig writes gitConfig (0644), the global config of agent's git,
// as Prepare does for each run. It must be a file: git clears
// GIT_CONFIG_COUNT for a local fetch's upload-pack, which checks safe.directory.
func (w *Workspace) WriteGitConfig() error {
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(w.Bare)
	data := "[core]\n\thooksPath = /dev/null\n[safe]\n\tdirectory = \"" + quoted + "\"\n"
	f, err := os.CreateTemp(w.ContextDir, ".agent.gitconfig.*")
	if err != nil {
		return fmt.Errorf("write git config: %w", err)
	}
	defer func() {
		// After the rename the temp file is gone, which is fine.
		if err := os.Remove(f.Name()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			logr.Warnf("removing %s: %v", f.Name(), err)
		}
	}()
	err = f.Chmod(0o644)
	if err == nil {
		_, err = f.WriteString(data)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), w.gitConfig())
	}
	if err != nil {
		return fmt.Errorf("write git config: %w", err)
	}
	return nil
}

// git runs git as agent, inheriting nothing (no GIT_* or SSH_ASKPASS), with no
// system config and gitConfig as the global one: no hooks, and the daemon's
// bare repo, which agent doesn't own, is a safe.directory.
func (w *Workspace) git(ctx context.Context, args ...string) error {
	return w.gitTo(ctx, nil, nil, args...)
}

// gitTo is git, with git's stdout going to stdout and extra in its
// environment; errors include its stderr.
func (w *Workspace) gitTo(ctx context.Context, stdout io.Writer, extra []string, args ...string) error {
	return w.gitIO(ctx, nil, stdout, extra, args...)
}

// gitIn is git, reading stdin, with extra in its environment.
func (w *Workspace) gitIn(ctx context.Context, stdin io.Reader, extra []string, args ...string) error {
	return w.gitIO(ctx, stdin, nil, extra, args...)
}

// gitIO is git, reading stdin, with git's stdout going to stdout and extra
// in its environment; errors include its stderr.
func (w *Workspace) gitIO(ctx context.Context, stdin io.Reader, stdout io.Writer, extra []string, args ...string) error {
	env := append(append([]string{
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + w.gitConfig(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=", // empty, so git doesn't fall back to core.askPass
	}, extra...), w.testEnv...)
	if err := w.asAgentTo(ctx, stdin, stdout, env, "git", args...); err != nil {
		return fmt.Errorf("git %s: %w", args[0], err)
	}
	return nil
}

// asAgent runs a command as w.Credential from /, with only env; errors include its output.
func (w *Workspace) asAgent(ctx context.Context, env []string, name string, args ...string) error {
	return w.asAgentTo(ctx, nil, nil, env, name, args...)
}

// asAgentTo is asAgent, reading stdin, with the command's stdout going to
// stdout, and only its stderr in errors. A nil stdout keeps both in errors,
// as asAgent does, and a nil stdin reads nothing.
func (w *Workspace) asAgentTo(ctx context.Context, stdin io.Reader, stdout io.Writer, env []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = "/"
	cmd.Env = append([]string{}, env...) // never nil, so nothing is inherited
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: w.Credential}
	var out bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &out
	if stdout == nil {
		cmd.Stdout = &out // one buffer, so the output keeps its order, as CombinedOutput's does
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out.Bytes()))
	}
	return nil
}
