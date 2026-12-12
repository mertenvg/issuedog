package workspace

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
)

// ClaudeConfig is Claude's configuration in a repo, as git pathspecs
// (docs/config.md, Claude's configuration): every CLAUDE.md and
// CLAUDE.local.md, every .claude directory, and .mcp.json at the root.
// A .claude that isn't a directory, such as a symlink to one, counts too,
// as Claude Code reads through it.
var ClaudeConfig = []string{
	":(glob)**/CLAUDE.md",
	":(glob)**/CLAUDE.local.md",
	":(glob)**/.claude/**",
	":(glob)**/.claude",
	".mcp.json",
}

// RestoreClaudeConfig gives the run's checkout the base branch's version
// of ClaudeConfig, the version at TargetRef, in its working tree only
// (docs/config.md, Claude's configuration): it removes what the working
// tree holds at those paths, each .claude directory whole, then restores
// TargetRef's files there. HEAD and the index stay as they were, so
// git diff <base>...HEAD still shows what the branch does to them, and
// git status shows them changed. It fails when the checkout has no
// TargetRef. Like Bundle, it runs git as agent and reads the commits as
// they were made (asCommitted).
func (w *Workspace) RestoreClaudeConfig(ctx context.Context, runID string) error {
	if !validName(runID) {
		return fmt.Errorf("restore Claude's configuration: invalid run ID %q", runID)
	}
	if err := w.restoreClaudeConfig(ctx, w.Dir(runID)); err != nil {
		return fmt.Errorf("restore Claude's configuration of run %s: %w", runID, err)
	}
	return nil
}

func (w *Workspace) restoreClaudeConfig(ctx context.Context, dir string) error {
	git := func(out io.Writer, env []string, args ...string) error {
		return w.gitTo(ctx, out, append(slices.Clone(asCommitted), env...), append([]string{"-C", dir}, args...)...)
	}
	var target bytes.Buffer
	if err := git(&target, nil, "rev-parse", "--verify", "--quiet", TargetRef+"^{commit}"); err != nil {
		return fmt.Errorf("the checkout has no %s: %w", TargetRef, err)
	}
	var held bytes.Buffer
	if err := git(&held, nil, append([]string{"ls-files", "-z", "--cached", "--others", "--"}, ClaudeConfig...)...); err != nil {
		return err
	}
	if remove := configRoots(dir, nulSplit(held.Bytes())); len(remove) > 0 {
		// rm doesn't follow a symlink it is given, and git lists no path
		// beyond one.
		if err := w.asAgent(ctx, nil, "rm", append([]string{"-rf", "--"}, remove...)...); err != nil {
			return fmt.Errorf("remove the branch's version: %w", err)
		}
	}
	// git ls-tree takes no glob pathspecs, so TargetRef's files are its
	// changes from the empty tree, in the clone's object format.
	var empty bytes.Buffer
	if err := git(&empty, nil, "hash-object", "-t", "tree", "--stdin"); err != nil {
		return err
	}
	var listed bytes.Buffer
	args := []string{"diff-tree", "-r", "--name-only", "-z", "--no-renames", strings.TrimSpace(empty.String()), strings.TrimSpace(target.String()), "--"}
	if err := git(&listed, nil, append(args, ClaudeConfig...)...); err != nil {
		return err
	}
	paths := nulSplit(listed.Bytes())
	if len(paths) == 0 {
		return nil
	}
	// --worktree alone leaves the index, and so HEAD's tree, as it is.
	restore := append([]string{"restore", "--source=" + TargetRef, "--worktree", "--"}, paths...)
	if err := git(nil, []string{"GIT_LITERAL_PATHSPECS=1"}, restore...); err != nil {
		return err
	}
	return nil
}

// configRoots are the paths under dir to remove for paths, which are
// relative to dir and in ClaudeConfig: a path within a .claude directory
// gives that directory, so it goes whole, and any other path gives itself.
func configRoots(dir string, paths []string) []string {
	var roots []string
	for _, p := range paths {
		parts := strings.Split(p, "/")
		if i := slices.Index(parts, ".claude"); i >= 0 {
			parts = parts[:i+1]
		}
		roots = append(roots, filepath.Join(dir, filepath.Join(parts...)))
	}
	slices.Sort(roots)
	return slices.Compact(roots)
}
