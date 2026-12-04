// Package verify judges a task's head by SPEC §10.1's deterministic
// rules, from the daemon's own reads of the bare repo, and runs its
// verify.commands as agent in a fresh checkout.
package verify

import (
	"cmp"
	"slices"
	"strings"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/trust"
)

// Pinned are the review-first paths of SPEC §6.3 a run reads before it
// starts: .issuedog/**, the daemon's config directory, and the
// agent-config paths. A named list, so the checkout can pin them to the
// baseline's versions.
var Pinned = []string{".issuedog/**", ".claude/**", "**/CLAUDE.md", "**/CLAUDE.local.md", ".mcp.json"}

// builtinProtected are the review-first paths of SPEC §6.3: CODEOWNERS in
// each of the three places GitHub reads it (codeownersPaths), .github/**
// and Pinned.
var builtinProtected = slices.Concat(codeownersPaths(), []string{".github/**"}, Pinned)

// builtinBlocked are the blocked paths of SPEC §6.3 that every repo has,
// before verify.protected_paths: GitHub Actions workflow files.
var builtinBlocked = []string{".github/workflows/**"}

// codeownersPaths lists the places GitHub reads CODEOWNERS from, as
// trust.Locations lists them, in the order the implementer's preamble
// names them: the root's first, then the others in GitHub's order. So the
// list is trust's, and the preamble's text stays as it was.
func codeownersPaths() []string {
	paths := slices.Clone(trust.Locations)
	slices.SortStableFunc(paths, func(a, b string) int { return cmp.Compare(strings.Count(a, "/"), strings.Count(b, "/")) })
	return paths
}

// Protected returns the review-first paths of SPEC §6.3, the built-in list
// alone, as path patterns (glob.Match): a change to one needs a person's
// review, but fails rule 2 of SPEC §10.1 only where it's blocked too. c's
// verify.protected_paths aren't among them: they're blocked (Blocked).
func Protected(c config.Verify) []string {
	return slices.Clone(builtinProtected)
}

// Blocked returns the blocked paths of SPEC §6.3, GitHub Actions workflow
// files, then c's verify.protected_paths, as path patterns (glob.Match).
// Rule 2 of SPEC §10.1 fails a head whose own diff changes one, or whose
// blocked paths differ from its baseline.
func Blocked(c config.Verify) []string {
	return slices.Concat(builtinBlocked, c.ProtectedPaths)
}
