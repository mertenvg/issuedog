package verify

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
)

// ReviewFirst names each review-first or escalation path a diff changes
// once, sorted by path, with its kind and what it matched: a path on both
// lists names both, a rename is a deletion and an addition, and a diff
// that changes neither gives an empty list.
func TestReviewFirst(t *testing.T) {
	t.Parallel()
	rr := newRulesRepo(t)
	base := rr.commit(map[string]string{
		"main.go":               "package main\n",
		"go.mod":                "module x\n",
		".issuedog/config.yaml": "types: labels\n",
		".mcp.json":             "{}\n",
		"CLAUDE.md":             "rules\n",
	})
	head := rr.commit(map[string]string{
		".claude/settings.json": "{}\n",
		".issuedog/config.yaml": "types: issue-types\n",
		"go.mod":                "module y\n",
		"docs/CLAUDE.md":        "rules\n",
		"main.go":               "package main // changed\n",
	}, ".mcp.json", "CLAUDE.md")
	rr.checkout(base)
	plain := rr.commit(map[string]string{"main.go": "package main // only\n"})
	esc := config.Escalate{Paths: []string{"go.mod", "**/firewall/**", "**/CLAUDE.md"}}

	got, err := ReviewFirst(context.Background(), rr.bare, base, head, rulesConfig(), esc)
	if err != nil {
		t.Fatalf("ReviewFirst: %v", err)
	}
	want := []ReviewPath{
		{Path: ".claude/settings.json", Status: 'A', Protected: true},
		{Path: ".issuedog/config.yaml", Status: 'M', Protected: true},
		{Path: ".mcp.json", Status: 'D', Protected: true},
		{Path: "CLAUDE.md", Status: 'D', Protected: true, Escalation: "**/CLAUDE.md"},
		{Path: "docs/CLAUDE.md", Status: 'A', Protected: true, Escalation: "**/CLAUDE.md"},
		{Path: "go.mod", Status: 'M', Escalation: "go.mod"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("ReviewFirst =\n%+v\nwant\n%+v", got, want)
	}

	// Without escalate.paths, only the review-first paths are listed.
	got, err = ReviewFirst(context.Background(), rr.bare, base, head, rulesConfig(), config.Escalate{})
	if err != nil {
		t.Fatalf("ReviewFirst with no escalate.paths: %v", err)
	}
	if len(got) != 5 || slices.ContainsFunc(got, func(p ReviewPath) bool { return !p.Protected || p.Escalation != "" }) {
		t.Errorf("ReviewFirst with no escalate.paths = %+v, want the 5 review-first paths alone", got)
	}

	got, err = ReviewFirst(context.Background(), rr.bare, base, plain, rulesConfig(), esc)
	if err != nil || len(got) != 0 {
		t.Errorf("ReviewFirst of a head changing only main.go = %+v, %v; want an empty list", got, err)
	}
}

// ReviewFirst of a commit the bare repo lacks is an error, and no list.
func TestReviewFirstReadError(t *testing.T) {
	t.Parallel()
	rr := newRulesRepo(t)
	base := rr.commit(map[string]string{"main.go": "package main\n"})
	missing := strings.Repeat("0", len(base))
	got, err := ReviewFirst(context.Background(), rr.bare, base, missing, rulesConfig(), config.Escalate{Paths: []string{"go.mod"}})
	if err == nil || !strings.HasPrefix(err.Error(), "review first") || got != nil {
		t.Errorf("ReviewFirst of a missing head = %+v, %v; want an error starting %q", got, err, "review first")
	}
}

// A review-first or escalation file replaced by a symlink, or a symlink
// replaced by a file, keeps its path, so git names the change 'T', a type
// change, and ReviewFirst lists it with that kind.
func TestReviewFirstTypeChange(t *testing.T) {
	t.Parallel()
	rr := newRulesRepo(t)
	base := rr.commit(map[string]string{"CLAUDE.md": "rules\n", "go.mod": "module x\n", "docs/rules.md": "rules\n"})
	replace := func(path string, with func(full string) error) {
		t.Helper()
		full := filepath.Join(rr.work, path)
		if err := os.Remove(full); err != nil {
			t.Fatal(err)
		}
		if err := with(full); err != nil {
			t.Fatal(err)
		}
	}
	replace("CLAUDE.md", func(full string) error { return os.Symlink("docs/rules.md", full) })
	replace("go.mod", func(full string) error { return os.Symlink("docs/rules.md", full) })
	link := rr.commit(nil)
	replace("CLAUDE.md", func(full string) error { return os.WriteFile(full, []byte("rules\n"), 0o644) })
	back := rr.commit(nil)
	esc := config.Escalate{Paths: []string{"go.mod", "**/CLAUDE.md"}}

	got, err := ReviewFirst(context.Background(), rr.bare, base, link, rulesConfig(), esc)
	if err != nil {
		t.Fatalf("ReviewFirst: %v", err)
	}
	want := []ReviewPath{
		{Path: "CLAUDE.md", Status: 'T', Protected: true, Escalation: "**/CLAUDE.md"},
		{Path: "go.mod", Status: 'T', Escalation: "go.mod"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("ReviewFirst of files replaced by symlinks =\n%+v\nwant\n%+v", got, want)
	}

	got, err = ReviewFirst(context.Background(), rr.bare, link, back, rulesConfig(), esc)
	if err != nil {
		t.Fatalf("ReviewFirst: %v", err)
	}
	want = []ReviewPath{{Path: "CLAUDE.md", Status: 'T', Protected: true, Escalation: "**/CLAUDE.md"}}
	if !slices.Equal(got, want) {
		t.Errorf("ReviewFirst of a symlink replaced by a file =\n%+v\nwant\n%+v", got, want)
	}
}
