package forgetest_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/mertenvg/issuedog/internal/forge"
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

// The fake's Block links an issue that exists, once, and refuses one that
// doesn't and the issue itself; Unblock removes a link, and one that is
// gone is no error. Each write is logged.
func TestBlockAndUnblock(t *testing.T) {
	ctx := context.Background()
	f := forgetest.New("issuedog")
	a := f.Open("olga", "A", "body")
	b := f.Open("olga", "B", "body")

	is.NoErr(t, f.Block(ctx, a, b))
	is.NoErr(t, f.Block(ctx, a, b), "a link that exists is no error")
	is.Err(t, f.Block(ctx, a, 99), "no such issue")
	is.Err(t, f.Block(ctx, a, a), "blocked by itself")
	is.Equal(t, []int{b}, f.Issue(a).BlockedBy)

	is.NoErr(t, f.Unblock(ctx, a, b))
	is.NoErr(t, f.Unblock(ctx, a, b), "a link that is gone is no error")
	is.Len(t, 0, f.Issue(a).BlockedBy)
	is.Equal(t, []string{"block #1 by #2", "unblock #1 by #2"}, f.Log)
}

// The fake's Snapshot of an issue it hasn't got matches forge.ErrNoIssue,
// and a read FailRead fails returns its error.
func TestSnapshotFails(t *testing.T) {
	ctx := context.Background()
	f := forgetest.New("issuedog")
	n := f.Open("olga", "A", "body")

	_, err := f.Snapshot(ctx, 99)
	is.ErrIs(t, err, forge.ErrNoIssue)

	failed := errors.New("failed")
	f.FailRead = func(read string) error {
		if read == fmt.Sprintf("snapshot #%d", n) {
			return failed
		}
		return nil
	}
	_, err = f.Snapshot(ctx, n)
	is.ErrIs(t, err, failed)
	is.False(t, errors.Is(err, forge.ErrNoIssue), "a failed read isn't a missing issue")
	is.Len(t, 0, f.Log, "a read isn't logged as a write")
}
