package forgetest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/is"
)

// The fake's Tag records each tag by name and commit, logs it as a write,
// refuses a name it holds with ErrTagExists, and a write Fail fails
// records nothing.
func TestTag(t *testing.T) {
	ctx := context.Background()
	f := forgetest.New("issuedog")

	is.NoErr(t, f.Tag(ctx, "v0.1.0", "aaa"))
	is.NoErr(t, f.Tag(ctx, "v0.2.0", "bbb"))
	is.Equal(t, []forgetest.Tag{{Name: "v0.1.0", SHA: "aaa"}, {Name: "v0.2.0", SHA: "bbb"}}, f.Tags)
	is.Equal(t, []string{"tag v0.1.0 at aaa", "tag v0.2.0 at bbb"}, f.Log)

	is.ErrIs(t, f.Tag(ctx, "v0.1.0", "ccc"), github.ErrTagExists)
	is.ErrIs(t, f.Tag(ctx, "v0.1.0", "aaa"), github.ErrTagExists)

	failed := errors.New("failed")
	f.Fail = func(write string) error {
		if write == "tag v0.3.0 at ccc" {
			return failed
		}
		return nil
	}
	is.ErrIs(t, f.Tag(ctx, "v0.3.0", "ccc"), failed)
	is.Len(t, 2, f.Tags, "the failed tag isn't recorded")
	is.Len(t, 2, f.Log)
}
