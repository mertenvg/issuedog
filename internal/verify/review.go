package verify

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/verify/glob"
)

// ReviewPath is one file of a diff that the owner should look at first: a
// review-first path (Protected), an escalation path (escalate.paths), or
// both.
type ReviewPath struct {
	Path string
	// Status is the change's kind, git's status letter: 'A' added, 'D'
	// deleted, 'M' modified or 'T' changed type.
	Status byte
	// Protected is whether Path is a review-first path of SPEC §6.3.
	Protected bool
	// Escalation is the first escalate.paths pattern Path matches, or ""
	// for none.
	Escalation string
}

// ReviewFirst returns the files the diff from from to to changes that are
// review-first paths (Protected of v) or match one of e's paths, each once,
// sorted by path: the matched files and rules of SPEC §9.5's "Look at
// these first", which the PR's text gives (§11.5). It reads only the bare
// repo r, without renames, so a rename is a deletion of its old path and
// an addition of its new one.
func ReviewFirst(ctx context.Context, r *repo.Repo, from, to string, v config.Verify, e config.Escalate) ([]ReviewPath, error) {
	changes, err := r.Changes(ctx, from, to, false)
	if err != nil {
		return nil, fmt.Errorf("review first: %w", err)
	}
	protected := Protected(v)
	var paths []ReviewPath
	for _, c := range changes {
		p := ReviewPath{Path: c.Path, Status: c.Status, Protected: matchAny(protected, c.Path)}
		if i := slices.IndexFunc(e.Paths, func(pat string) bool { return glob.Match(pat, c.Path) }); i >= 0 {
			p.Escalation = e.Paths[i]
		}
		if p.Protected || p.Escalation != "" {
			paths = append(paths, p)
		}
	}
	slices.SortFunc(paths, func(a, b ReviewPath) int { return cmp.Compare(a.Path, b.Path) })
	return paths, nil
}
