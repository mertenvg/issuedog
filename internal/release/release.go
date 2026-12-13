// Package release works out the next semantic version of the base branch
// from its v* tags and the subjects of the commits since the latest.
package release

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/mertenvg/issuedog/internal/repo"
)

// Version is a semantic version, vMAJOR.MINOR.PATCH.
type Version struct {
	Major, Minor, Patch int
}

// String gives v as vMAJOR.MINOR.PATCH.
func (v Version) String() string {
	return fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch)
}

// Compare returns -1, 0 or +1 as v is lower than, equal to or higher than w.
func (v Version) Compare(w Version) int {
	for _, d := range [...]int{v.Major - w.Major, v.Minor - w.Minor, v.Patch - w.Patch} {
		switch {
		case d < 0:
			return -1
		case d > 0:
			return 1
		}
	}
	return 0
}

// Parse reads s as exactly v and three non-negative decimal numbers split
// by dots, such as v1.2.3, none with a leading zero, as String writes them.
// Anything else, such as v2, 1.2.3 or v1.0.0-rc1, is an error.
func Parse(s string) (Version, error) {
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if !strings.HasPrefix(s, "v") || len(parts) != 3 {
		return Version{}, fmt.Errorf("version %q isn't vMAJOR.MINOR.PATCH", s)
	}
	var nums [3]int
	for i, p := range parts {
		// Atoi alone takes a sign, and fails only past an int.
		n, err := strconv.Atoi(p)
		if err != nil || strings.TrimLeft(p, "0123456789") != "" || (len(p) > 1 && p[0] == '0') {
			return Version{}, fmt.Errorf("version %q isn't vMAJOR.MINOR.PATCH", s)
		}
		nums[i] = n
	}
	return Version{Major: nums[0], Minor: nums[1], Patch: nums[2]}, nil
}

// History is what Next reads of a repo's history; the daemon's bare clone,
// a *repo.Repo, has it.
type History interface {
	// Tags returns the v* tags that name commit or a commit in its history.
	Tags(ctx context.Context, commit string) ([]repo.Tag, error)
	// Subjects returns the subjects of the commits in to's history that
	// aren't in from's, or of all of to's history when from is empty.
	Subjects(ctx context.Context, from, to string) ([]string, error)
}

// Next returns the version to tag commit, a full SHA, with, and true; or
// false when it needs none: when a v* tag names commit already, or no commit
// lies between the base and commit. The base is the highest version among
// the v* tags in commit's history whose names Parse reads, other tags
// ignored, or v0.0.0 when there is none, with all of commit's history after
// it. The minor goes up, and the patch to 0, when any commit after the base
// has a subject that starts feat:, and else the patch goes up. The major
// never moves.
func Next(ctx context.Context, history History, commit string) (Version, bool, error) {
	tags, err := history.Tags(ctx, commit)
	if err != nil {
		return Version{}, false, fmt.Errorf("next version of %s: %w", commit, err)
	}
	var base Version
	var from string // the commit of the tag base is, if any
	for _, tag := range tags {
		if tag.Commit == commit {
			return Version{}, false, nil
		}
		v, err := Parse(tag.Name)
		if err != nil {
			continue
		}
		if from == "" || v.Compare(base) > 0 {
			base, from = v, tag.Commit
		}
	}
	subjects, err := history.Subjects(ctx, from, commit)
	if err != nil {
		return Version{}, false, fmt.Errorf("next version of %s: %w", commit, err)
	}
	if len(subjects) == 0 {
		return Version{}, false, nil
	}
	for _, s := range subjects {
		if strings.HasPrefix(s, "feat:") {
			return Version{Major: base.Major, Minor: base.Minor + 1}, true, nil
		}
	}
	return Version{Major: base.Major, Minor: base.Minor, Patch: base.Patch + 1}, true, nil
}
