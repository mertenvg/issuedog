package shadow_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/forge/shadow"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/logtest"
)

func TestNothingIsWrittenAndEverythingIsSeen(t *testing.T) {
	ctx := context.Background()
	real := forgetest.New("issuedog")
	a := real.Open("olga", "Accounts", "body")
	b := real.Open("olga", "Billing", "body")
	c := real.Open("olga", "Other", "body")
	is.NoErr(t, real.Label(ctx, a, []string{"stage:intake"}, nil))
	real.Log = nil
	s := &shadow.Forge{Real: real, AppSlug: "issuedog", Only: []int{a, b}}

	open, err := s.OpenIssues(ctx)
	is.NoErr(t, err)
	is.Equal(t, []int{a, b}, open, "only the issues named, so #%d is left out", c)

	id, err := s.Comment(ctx, a, "summary one")
	is.NoErr(t, err)
	is.NoErr(t, s.EditComment(ctx, id, "summary two"))
	is.NoErr(t, s.Label(ctx, a, []string{"issuedog:plan"}, []string{"stage:intake", "issuedog:discuss"}))
	is.NoErr(t, s.Assign(ctx, a, []string{"olga"}, nil))
	kid, err := s.OpenChild(ctx, a, "Sign in", "child body")
	is.NoErr(t, err)
	is.NoErr(t, s.Block(ctx, kid, b))
	is.NoErr(t, s.Unblock(ctx, kid, b))
	_, err = s.Comment(ctx, kid, "its summary")
	is.NoErr(t, err)

	n, err := forge.Node(ctx, s, "issuedog", a)
	is.NoErr(t, err)
	is.Equal(t, []string{"issuedog:plan"}, n.Labels)
	is.Equal(t, []string{"olga"}, n.Assignees)
	snap, err := s.Snapshot(ctx, a)
	is.NoErr(t, err)
	is.Len(t, 1, snap.Comments)
	is.Equal(t, "summary two", snap.Comments[0].Body)
	is.Equal(t, "issuedog[bot]", snap.Comments[0].Author.Login)

	kids, err := s.Children(ctx, a)
	is.NoErr(t, err)
	is.Equal(t, []forge.Child{{Number: kid, Title: "Sign in"}}, kids)
	open, err = s.OpenIssues(ctx)
	is.NoErr(t, err)
	is.Equal(t, []int{a, b, kid}, open)
	child, err := forge.Node(ctx, s, "issuedog", kid)
	is.NoErr(t, err)
	is.Equal(t, a, child.Parent)
	is.Equal(t, "Sign in", child.Title)
	rs, err := s.CommentReactions(ctx, id)
	is.NoErr(t, err)
	is.Len(t, 0, rs)

	is.NoErr(t, s.Close(ctx, kid, true))
	is.NoErr(t, s.Close(ctx, b, false))
	open, err = s.OpenIssues(ctx)
	is.NoErr(t, err)
	is.Equal(t, []int{a}, open)
	kids, err = s.Children(ctx, a)
	is.NoErr(t, err)
	is.True(t, kids[0].Closed)

	_, err = s.OpenPR(ctx, "issuedog/1-x", "main", "t", "b")
	is.ErrIs(t, err, shadow.ErrShadow)
	is.ErrIs(t, s.Merge(ctx, 1, "sha"), shadow.ErrShadow)
	_, err = s.ReviewComment(ctx, 1, "sha", "a.go", 0, "x")
	is.ErrIs(t, err, shadow.ErrShadow)
	is.ErrIs(t, s.DeleteReviewComment(ctx, 1), shadow.ErrShadow)
	said := real.Say(a, "olga", "Go ahead.")
	real.Log = nil
	eyes, err := s.React(ctx, said, false, "eyes")
	is.NoErr(t, err)
	is.NoErr(t, s.Unreact(ctx, said, false, eyes))
	_, err = s.React(ctx, said, true, "+1")
	is.NoErr(t, err)
	is.Len(t, 0, real.AppReactions(said, false))
	is.Len(t, 0, real.AppReactions(said, true))

	// The real repo is as it was.
	is.Len(t, 0, real.Log)
	is.Len(t, 0, real.AppComments(a))
	is.Equal(t, []string{"stage:intake"}, real.Issue(a).Labels)
	is.False(t, real.Issue(b).Closed)
}

// The shadow's Repos reads through the real one and writes nothing: an
// issue it would file and a link it would make are logged as shadow:
// would lines, and an issue it filed is listed by its marker and reads as
// open.
func TestReposWriteNothing(t *testing.T) {
	ctx := context.Background()
	real := forgetest.NewRepos("issuedog")
	real.Install("acme/lib")
	const marker = "<!-- issuedog:filed from=acme/app -->"
	had := real.Add("acme/lib", "issuedog[bot]", "Earlier", "x\n"+marker)
	real.SetState("acme/lib", had, forge.StateNotPlanned)
	s := &shadow.Repos{Real: real}
	stop := logtest.Capture(t, logr.All)

	ok, err := s.Installed(ctx, "acme/lib")
	is.NoErr(t, err)
	is.True(t, ok)
	n, err := s.File(ctx, "acme/lib", "Sign in", "Users sign in.\n"+marker)
	is.NoErr(t, err)
	is.True(t, n >= 900_000_000, "a number far above any real one: %d", n)
	filed, err := s.Filed(ctx, "Acme/Lib", marker)
	is.NoErr(t, err)
	is.Equal(t, []forge.Filed{{Number: had, Title: "Earlier", State: forge.StateNotPlanned}, {Number: n, Title: "Sign in", State: forge.StateOpen}}, filed)
	state, err := s.State(ctx, "acme/lib", n)
	is.NoErr(t, err)
	is.Equal(t, forge.StateOpen, state)
	state, err = s.State(ctx, "acme/lib", had)
	is.NoErr(t, err)
	is.Equal(t, forge.StateNotPlanned, state, "read through")
	real.Move("acme/lib", had, "acme/other")
	to, err := s.MovedTo(ctx, "acme/lib", had)
	is.NoErr(t, err)
	is.Equal(t, "acme/other", to, "read through")
	to, err = s.MovedTo(ctx, "acme/lib", n)
	is.NoErr(t, err)
	is.Equal(t, "", to)
	is.NoErr(t, s.BlockBy(ctx, 7, "acme/lib", n))
	is.NoErr(t, s.UnblockBy(ctx, 7, "acme/lib", n))

	logs := stop()
	is.Contains(t, logs, "shadow: would file in acme/lib: Sign in")
	is.Contains(t, logs, "Users sign in.")
	is.Contains(t, logs, fmt.Sprintf("shadow: would make #7 blocked by acme/lib#%d", n))
	is.Contains(t, logs, fmt.Sprintf("shadow: would remove the link that makes #7 blocked by acme/lib#%d", n))
	is.Len(t, 0, real.Log)
	is.True(t, real.Issue("acme/lib", 2) == nil, "nothing filed")
	is.Len(t, 0, real.BlockedBy("acme/lib", 7))
}

// The shadow's Tag logs the tag it would create, as a shadow: would line,
// is no error, and creates none.
func TestTagWritesNothing(t *testing.T) {
	ctx := context.Background()
	real := forgetest.New("issuedog")
	s := &shadow.Forge{Real: real, AppSlug: "issuedog"}
	stop := logtest.Capture(t, logr.All)

	is.NoErr(t, s.Tag(ctx, "v0.1.0", "abc123"))

	is.Contains(t, stop(), "shadow: would tag v0.1.0 at abc123")
	is.Len(t, 0, real.Log)
	is.Len(t, 0, real.Tags)
}
