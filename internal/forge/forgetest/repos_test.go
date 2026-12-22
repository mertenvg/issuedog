package forgetest_test

import (
	"context"
	"testing"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/is"
)

// The fake's Repos files, lists by marker, reads states, links and unlinks as the
// port says, logs each write, and refuses what its helpers set up.
func TestRepos(t *testing.T) {
	ctx := context.Background()
	r := forgetest.NewRepos("issuedog")
	const marker = "<!-- m -->"
	ok, err := r.Installed(ctx, "acme/lib")
	is.NoErr(t, err)
	is.False(t, ok)
	_, err = r.File(ctx, "acme/lib", "Sign in", marker)
	is.Err(t, err, "isn't installed")
	_, err = r.State(ctx, "acme/lib", 1)
	is.Err(t, err, "isn't installed")
	is.ErrIs(t, r.BlockBy(ctx, 3, "acme/lib", 1), forge.ErrBlockRefused)

	r.Install("Acme/Lib")
	human := r.Add("acme/lib", "olga", "Copied", marker)
	n, err := r.File(ctx, "acme/lib", "Sign in", "x\n"+marker)
	is.NoErr(t, err)
	filed, err := r.Filed(ctx, "acme/lib", marker)
	is.NoErr(t, err)
	is.Equal(t, []forge.Filed{{Number: n, Title: "Sign in", State: forge.StateOpen}}, filed, "not #%d, a human's", human)
	to, err := r.MovedTo(ctx, "acme/lib", n)
	is.NoErr(t, err)
	is.Equal(t, "", to, "not moved")
	r.Move("acme/lib", n, "acme/other")
	state, err := r.State(ctx, "acme/lib", n)
	is.NoErr(t, err)
	is.Equal(t, forge.StateMoved, state)
	to, err = r.MovedTo(ctx, "acme/lib", n)
	is.NoErr(t, err)
	is.Equal(t, "acme/other", to)
	state, err = r.State(ctx, "acme/lib", 99)
	is.NoErr(t, err)
	is.Equal(t, forge.StateGone, state)

	is.NoErr(t, r.BlockBy(ctx, 3, "acme/lib", n))
	is.NoErr(t, r.BlockBy(ctx, 3, "acme/lib", n), "a link that exists is no error")
	is.Equal(t, []int{n}, r.BlockedBy("acme/lib", 3))
	r.RefuseLinks("acme/lib")
	is.ErrIs(t, r.BlockBy(ctx, 4, "acme/lib", n), forge.ErrBlockRefused)
	is.NoErr(t, r.UnblockBy(ctx, 3, "Acme/Lib", n))
	is.NoErr(t, r.UnblockBy(ctx, 3, "acme/lib", n), "a link that is gone is no error")
	is.Len(t, 0, r.BlockedBy("acme/lib", 3))
	is.Equal(t, []string{"file in acme/lib: Sign in", "block #3 by acme/lib#2", "unblock #3 by Acme/Lib#2"}, r.Log)
}
