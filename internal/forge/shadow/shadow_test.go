package shadow_test

import (
	"context"
	"testing"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/forge/shadow"
	"github.com/mertenvg/issuedog/internal/is"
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
