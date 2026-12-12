package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// configBranch pushes to w's bare repo a base commit, on main's tip, that
// holds CLAUDE.md, .claude/settings.json and .mcp.json, and a branch
// commit on it that changes CLAUDE.md, adds .claude/agents/x.md,
// sub/CLAUDE.md and a .claude symlink in link/, and deletes .mcp.json. It
// returns both.
func configBranch(t *testing.T, w *Workspace) (base, branch string) {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	git(t, root, "clone", "--quiet", w.Bare, src)
	write(t, src, "CLAUDE.md", []byte("base"))
	write(t, src, ".claude/settings.json", []byte(`{"base":true}`))
	write(t, src, ".mcp.json", []byte(`{"mcpServers":{}}`))
	git(t, src, "add", "--all")
	git(t, src, "commit", "--quiet", "-m", "base")
	base = git(t, src, "rev-parse", "HEAD")
	write(t, src, "CLAUDE.md", []byte("branch"))
	write(t, src, ".claude/agents/x.md", []byte("x"))
	write(t, src, "sub/CLAUDE.md", []byte("sub"))
	if err := os.MkdirAll(filepath.Join(src, "link"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../sub", filepath.Join(src, "link", ".claude")); err != nil {
		t.Fatal(err)
	}
	git(t, src, "rm", "--quiet", ".mcp.json")
	git(t, src, "add", "--all")
	git(t, src, "commit", "--quiet", "-m", "branch")
	branch = git(t, src, "rev-parse", "HEAD")
	git(t, src, "push", "--quiet", w.Bare, base+":refs/heads/base", branch+":refs/heads/branch")
	return base, branch
}

// TestRestoreClaudeConfig gives a checkout of the branch the base's
// version of Claude's configuration in its working tree: the changed file
// is the base's, the deleted one is back, and the added ones are gone,
// while HEAD and the index are still the branch's, and the diff of the
// branch against the base still shows every change to them.
func TestRestoreClaudeConfig(t *testing.T) {
	t.Parallel()
	w, _ := newWorkspace(t)
	ctx := context.Background()
	base, branch := configBranch(t, w)
	if err := w.Prepare(ctx, "r1", Commits{Start: branch, Target: base}, nil); err != nil {
		t.Fatal(err)
	}
	dir := w.Dir("r1")
	if got, err := os.ReadFile(filepath.Join(dir, "CLAUDE.md")); err != nil || string(got) != "branch" {
		t.Fatalf("CLAUDE.md before the restore = %q, %v; want the branch's", got, err)
	}

	if err := w.RestoreClaudeConfig(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	// f.txt is outside the configuration, and stays the branch's.
	for name, want := range map[string]string{"CLAUDE.md": "base", ".claude/settings.json": `{"base":true}`, ".mcp.json": `{"mcpServers":{}}`, "f.txt": "two"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	for _, name := range []string{".claude/agents", "sub/CLAUDE.md", "link/.claude"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s, which only the branch holds, is still there: %v", name, err)
		}
	}
	if got := git(t, dir, "rev-parse", "HEAD"); got != branch {
		t.Errorf("HEAD at %s, want the branch %s", got, branch)
	}
	if got := git(t, dir, "diff", "--cached", "--name-only", "HEAD"); got != "" {
		t.Errorf("the index differs from HEAD at %q", got)
	}
	want := ".claude/agents/x.md\n.mcp.json\nCLAUDE.md\nlink/.claude\nsub/CLAUDE.md"
	if got := git(t, dir, "diff", "--name-only", base+"...HEAD"); got != want {
		t.Errorf("git diff <base>...HEAD lists %q, want %q", got, want)
	}
	// git trims the output, and with it the first line's leading space.
	status := "D .claude/agents/x.md\n M CLAUDE.md\n D link/.claude\n D sub/CLAUDE.md\n?? .mcp.json"
	if got := git(t, dir, "status", "--porcelain", "--untracked-files=all"); got != status {
		t.Errorf("status = %q, want %q", got, status)
	}
}

// TestRestoreClaudeConfigRejects refuses a bad run ID, and a checkout with
// no target, whose working tree it leaves as it was.
func TestRestoreClaudeConfigRejects(t *testing.T) {
	t.Parallel()
	w, _ := newWorkspace(t)
	ctx := context.Background()
	_, branch := configBranch(t, w)
	if err := w.Prepare(ctx, "r1", Commits{Start: branch}, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.RestoreClaudeConfig(ctx, "r1"); err == nil || !strings.Contains(err.Error(), TargetRef) {
		t.Errorf("RestoreClaudeConfig with no target = %v; want an error that names %s", err, TargetRef)
	}
	if got, err := os.ReadFile(filepath.Join(w.Dir("r1"), "CLAUDE.md")); err != nil || string(got) != "branch" {
		t.Errorf("CLAUDE.md = %q, %v; want the branch's, untouched", got, err)
	}
	for _, id := range []string{"", "../r1", ".r1", "missing"} {
		if err := w.RestoreClaudeConfig(ctx, id); err == nil {
			t.Errorf("RestoreClaudeConfig(%q) = no error", id)
		}
	}
}
