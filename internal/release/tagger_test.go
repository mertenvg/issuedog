package release

import (
	"context"
	"errors"
	"testing"

	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/is"
)

// tips stands in for the clone: each branch's tip, and the syncs asked for.
type tips struct {
	branches map[string]string
	syncs    int
	syncErr  error
}

func (g *tips) Sync(context.Context) error {
	g.syncs++
	return g.syncErr
}

func (g *tips) Tip(_ context.Context, branch string) (string, bool, error) {
	sha, ok := g.branches[branch]
	return sha, ok, nil
}

// next stands in for Next: the version for a commit, or none for one it
// hasn't got.
type next map[string]Version

func (n next) Next(_ context.Context, commit string) (Version, bool, error) {
	v, ok := n[commit]
	return v, ok, nil
}

func newTagger() (*Tagger, *forgetest.Fake, *tips, int) {
	f := forgetest.New("issuedog")
	root := f.Open("olga", "root", "body")
	g := &tips{branches: map[string]string{"main": "aaa"}}
	return &Tagger{Forge: f, Git: g, Next: next{"aaa": {Minor: 2, Patch: 1}}}, f, g, root
}

func TestTagTagsTheTipAndSaysSo(t *testing.T) {
	tg, f, g, root := newTagger()
	name, err := tg.Tag(context.Background(), root, "main")
	is.NoErr(t, err)
	is.Equal(t, "v0.2.1", name)
	is.Equal(t, 1, g.syncs)
	is.Equal(t, []forgetest.Tag{{Name: "v0.2.1", SHA: "aaa"}}, f.Tags)
	is.Equal(t, []string{"I tagged `main` at aaa as `v0.2.1`."}, f.AppComments(root))
}

func TestTagWritesNothingWhenTheTipNeedsNoTag(t *testing.T) {
	tg, f, _, root := newTagger()
	tg.Next = next{}
	name, err := tg.Tag(context.Background(), root, "main")
	is.NoErr(t, err)
	is.Equal(t, "", name)
	is.Len(t, 0, f.Tags)
	is.Len(t, 0, f.Log)
}

func TestTagFails(t *testing.T) {
	ctx := context.Background()
	down := errors.New("GitHub is down")

	tg, f, g, root := newTagger()
	g.syncErr = down
	_, err := tg.Tag(ctx, root, "main")
	is.ErrIs(t, err, down)
	is.Len(t, 0, f.Log)

	tg, f, _, root = newTagger()
	_, err = tg.Tag(ctx, root, "develop")
	is.Err(t, err, "develop")
	is.Len(t, 0, f.Log)

	// A tag that fails is no tag, and nothing is said.
	tg, f, _, root = newTagger()
	f.Fail = func(write string) error {
		if write == "tag v0.2.1 at aaa" {
			return down
		}
		return nil
	}
	name, err := tg.Tag(ctx, root, "main")
	is.ErrIs(t, err, down)
	is.Equal(t, "", name)
	is.Len(t, 0, f.AppComments(root))

	// A comment that fails leaves the tag, and names it.
	tg, f, _, root = newTagger()
	f.Fail = func(write string) error {
		if write == "comment #1" {
			return down
		}
		return nil
	}
	name, err = tg.Tag(ctx, root, "main")
	is.ErrIs(t, err, down)
	is.Equal(t, "v0.2.1", name)
	is.Len(t, 1, f.Tags)
}
