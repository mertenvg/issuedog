package release

import (
	"context"
	"fmt"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
)

// Git is the repo as the tagger needs it.
type Git interface {
	// Sync fetches the remote's branches and its v* tags.
	Sync(ctx context.Context) error
	// Tip is a branch's commit as of the last Sync, or false.
	Tip(ctx context.Context, branch string) (string, bool, error)
}

// Versioner reports the version to tag a commit with, or false for none.
type Versioner interface {
	Next(ctx context.Context, commit string) (Version, bool, error)
}

// Versions is the Versioner that reads a History through Next.
type Versions struct {
	History History
}

// Next returns Next of v's History for commit.
func (v Versions) Next(ctx context.Context, commit string) (Version, bool, error) {
	return Next(ctx, v.History, commit)
}

// Tagger tags the base branch's tip with its next version when a root
// completes, and says so on the root's thread (docs/tagging.md).
type Tagger struct {
	Forge forge.Forge
	Git   Git
	Next  Versioner
}

// Tag syncs the clone, works out the next version for baseBranch's tip,
// creates it as a tag on the tip and posts one comment on root that names
// it. It returns the tag's name, or "" with nothing written when the tip
// needs no tag. A tag created whose comment fails returns its name with the
// error.
func (t *Tagger) Tag(ctx context.Context, root int, baseBranch string) (string, error) {
	if err := t.Git.Sync(ctx); err != nil {
		return "", fmt.Errorf("tag %s: sync: %w", baseBranch, err)
	}
	tip, ok, err := t.Git.Tip(ctx, baseBranch)
	if err != nil {
		return "", fmt.Errorf("tag %s: %w", baseBranch, err)
	}
	if !ok {
		return "", fmt.Errorf("tag %s: the branch isn't there", baseBranch)
	}
	v, ok, err := t.Next.Next(ctx, tip)
	if err != nil {
		return "", fmt.Errorf("tag %s: %w", baseBranch, err)
	}
	if !ok {
		return "", nil
	}
	name := v.String()
	if err := t.Forge.Tag(ctx, name, tip); err != nil {
		return "", fmt.Errorf("tag %s at %s as %s: %w", baseBranch, tip, name, err)
	}
	note := fmt.Sprintf("I tagged `%s` at %s as `%s`.", baseBranch, tip, name)
	if _, err := t.Forge.Comment(ctx, root, github.Escape(note)); err != nil {
		return name, fmt.Errorf("tag %s: comment on #%d: %w", baseBranch, root, err)
	}
	return name, nil
}
