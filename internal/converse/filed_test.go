package converse

import (
	"context"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/node"
)

// filedForge shows the issues in filed as opened by the App, as a daemon
// in another repo files them, and those in edited with their body last
// edited by a human since.
type filedForge struct {
	*forgetest.Fake
	filed, edited map[int]bool
}

func (f *filedForge) Snapshot(ctx context.Context, number int) (*github.Snapshot, error) {
	s, err := f.Fake.Snapshot(ctx, number)
	if err != nil {
		return nil, err
	}
	if f.filed[number] {
		s.Author = github.Author{Login: slug + "[bot]", Type: "Bot"}
	}
	if f.edited[number] {
		s.BodyEdit = github.Edit{By: github.Author{Login: "olga", Type: "User"}, At: s.CreatedAt.Add(time.Minute)}
	}
	return s, nil
}

// file opens an issue as the App would file it from the repo from, and
// returns its number.
func (w *world) file(f *filedForge, from string) int {
	w.t.Helper()
	m, err := node.FiledMarker(from)
	is.NoErr(w.t, err)
	n := w.f.Open("nobody", "Expose the sign-in hook", "The site can call sign-in.\n\n- A hook exists\n\n"+m)
	f.filed[n] = true
	return n
}

func newFiledWorld(t *testing.T, repos ...string) (*world, *filedForge) {
	t.Helper()
	w := newWorld(t)
	f := &filedForge{Fake: w.f, filed: map[int]bool{}, edited: map[int]bool{}}
	w.loop.Forge = f
	w.loop.Repos = repos
	return w, f
}

func TestAnIssueFiledFromAListedRepoWaitsForAdoption(t *testing.T) {
	w, f := newFiledWorld(t, "Acme/Site")
	n := w.file(f, "acme/site")

	is.Equal(t, 0, w.pass(), "the App's own body is no event")
	r := w.rec(n)
	is.True(t, r.Waiting)
	is.Equal(t, node.ScopeOwn, r.Scope)
	is.False(t, r.Owed, "nothing is planned while it waits")
	is.Equal(t, []string{"olga"}, r.Asked)
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
	is.Equal(t, []string{"issuedog:discuss"}, w.f.Issue(n).Labels)

	w.f.Say(n, "wes", "Which hook?")
	w.script(n, interpret.Decision{Decision: interpret.Revise, Agreement: &node.Agreement{Outcome: "The site can call sign-in."}})
	w.pass()
	is.Len(t, 1, w.claude.turns, "Claude may discuss it")
	is.True(t, w.rec(n).Waiting)

	w.f.ThumbBody(n, "olga")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()
	r = w.rec(n)
	is.False(t, r.Waiting)
	is.Equal(t, "olga", r.Adopted)
	is.Equal(t, node.Plan, r.Step)
}

func TestAnIssueFiledFromAnUnlistedRepoIsLeftAlone(t *testing.T) {
	w, f := newFiledWorld(t, "acme/site")
	n := w.file(f, "evil/elsewhere")

	is.Equal(t, 0, w.pass())
	is.Equal(t, 0, w.pass())
	is.Len(t, 0, w.f.Issue(n).Comments, "no summary")
	is.Len(t, 0, w.f.Issue(n).Labels)
	is.Len(t, 0, w.f.Issue(n).Assignees)
	is.Len(t, 0, w.f.Log, "nothing is written")
	is.Len(t, 0, w.claude.turns, "Claude never sees it")

	w.loop.Repos = []string{"acme/site", "evil/elsewhere"}
	w.pass()
	is.True(t, w.rec(n).Waiting, "a listing on a later pass makes it a node")
}

func TestAFiledIssueWhoseBodyWasEditedWaitsUntrusted(t *testing.T) {
	w, f := newFiledWorld(t)
	n := w.file(f, "evil/elsewhere")
	f.edited[n] = true

	w.pass()
	r := w.rec(n)
	is.True(t, r.Waiting, "an App issue with no trusted marker waits as today")
	is.Equal(t, node.ScopeOwn, r.Scope)
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
}
