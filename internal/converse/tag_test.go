package converse

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/node"
	"github.com/mertenvg/issuedog/internal/release"
)

// clone stands in for the daemon's clone: main's tip is m1.
type clone struct{}

func (clone) Sync(context.Context) error { return nil }

func (clone) Tip(_ context.Context, branch string) (string, bool, error) {
	return "m1", branch == "main", nil
}

// versions stands in for the version computation: the version for a
// commit, or none for a commit it hasn't got.
type versions map[string]release.Version

func (v versions) Next(_ context.Context, commit string) (release.Version, bool, error) {
	ver, ok := v[commit]
	return ver, ok, nil
}

// newTagWorld is a world whose loop tags main, as with tags: semver, and
// whose main's tip m1 is tagged v0.1.0.
func newTagWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.loop.Tagger = &release.Tagger{Forge: w.f, Git: clone{}, Next: versions{"m1": {Minor: 1}}}
	w.loop.BaseBranch = "main"
	return w
}

// rootParent splits a new root into one sub-issue, approves the split and
// plans the sub-issue, and returns the root and the sub-issue.
func (w *world) rootParent() (root, child int) {
	w.t.Helper()
	root = w.f.Open("olga", "Accounts", "People need accounts.")
	plan := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}}}}
	w.script(root, interpret.Decision{Decision: interpret.Split, Agreement: plan})
	w.pass()
	w.f.ThumbComment(w.node(root).SummaryID, "olga")
	w.script(root+1, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.settle()
	is.Equal(w.t, node.Build, w.rec(root+1).Step)
	return root, root + 1
}

// tagNotes are the App's comments on n that say a tag.
func (w *world) tagNotes(n int) []string {
	var notes []string
	for _, c := range w.f.AppComments(n) {
		if strings.HasPrefix(c, "I tagged ") || strings.HasPrefix(c, "I couldn't tag ") {
			notes = append(notes, c)
		}
	}
	return notes
}

func TestARootParentMetTagsTheBaseBranch(t *testing.T) {
	w := newTagWorld(t)
	n, child := w.rootParent()
	w.f.SetClosed(child, true)
	w.script(n, interpret.Decision{Decision: interpret.Met})
	w.settle()
	is.True(t, w.f.Issue(n).Closed)
	is.False(t, w.f.Issue(n).NotPlanned)
	is.Equal(t, []forgetest.Tag{{Name: "v0.1.0", SHA: "m1"}}, w.f.Tags)
	is.Equal(t, []string{"I tagged `main` at m1 as `v0.1.0`."}, w.tagNotes(n))
	is.Equal(t, "I tagged `main` at m1 as `v0.1.0`.", w.last(n), "after the close")
	is.Len(t, 0, w.tagNotes(child))
}

func TestASubIssueParentMetTagsNothing(t *testing.T) {
	w := newTagWorld(t)
	n := w.f.Open("olga", "Accounts", "People need accounts.")
	plan := &node.Agreement{Outcome: "o", DoneWhen: []string{"d"}, Children: []node.Child{{Title: "A", Outcome: "a", DoneWhen: []string{"ok"}}}}
	w.script(n, interpret.Decision{Decision: interpret.Split, Agreement: plan})
	w.pass()
	w.f.ThumbComment(w.node(n).SummaryID, "olga")
	sub := &node.Agreement{Outcome: "a", DoneWhen: []string{"ok"}, Children: []node.Child{{Title: "A1", Outcome: "a1", DoneWhen: []string{"ok"}}}}
	w.script(2, interpret.Decision{Decision: interpret.Split, Agreement: sub})
	w.script(3, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.settle()
	is.Equal(t, node.Parent, w.rec(2).Kind)
	is.Equal(t, node.Build, w.rec(3).Step)

	// The sub-issue parent's check is met: it closes, and nothing is tagged.
	w.f.SetClosed(3, true)
	w.script(2, interpret.Decision{Decision: interpret.Met})
	w.pass()
	is.True(t, w.f.Issue(2).Closed)
	is.False(t, w.f.Issue(2).NotPlanned)
	is.Len(t, 0, w.f.Tags)
	is.Len(t, 0, w.tagNotes(2))

	// Its root's is, and the root is tagged.
	w.script(n, interpret.Decision{Decision: interpret.Met})
	w.settle()
	is.True(t, w.f.Issue(n).Closed)
	is.Equal(t, []forgetest.Tag{{Name: "v0.1.0", SHA: "m1"}}, w.f.Tags)
	is.Len(t, 1, w.tagNotes(n))
	is.Len(t, 0, w.tagNotes(2))
}

func TestADroppedRootTagsNothing(t *testing.T) {
	w := newTagWorld(t)
	n, child := w.rootParent()
	w.f.Say(n, "olga", "Close this, not needed.")
	w.script(n, basedOnAll(interpret.Drop))
	w.pass()
	is.True(t, w.f.Issue(n).Closed && w.f.Issue(n).NotPlanned)
	is.True(t, w.f.Issue(child).Closed && w.f.Issue(child).NotPlanned)
	is.Len(t, 0, w.f.Tags)
	is.Len(t, 0, w.tagNotes(n))
	is.NotContains(t, strings.Join(w.f.Log, "\n"), "tag ")
}

func TestALoopWithoutATaggerTagsNothing(t *testing.T) {
	w := newTagWorld(t)
	w.loop.Tagger = nil
	n, child := w.rootParent()
	w.f.SetClosed(child, true)
	w.script(n, interpret.Decision{Decision: interpret.Met})
	w.settle()
	is.True(t, w.f.Issue(n).Closed)
	is.Len(t, 0, w.f.Tags)
	is.Len(t, 0, w.tagNotes(n))
}

// A tip that needs no tag, as one with a v* tag on it already, gets none
// and no note.
func TestATaggedTipGetsNoTagOnAMetRoot(t *testing.T) {
	w := newTagWorld(t)
	w.loop.Tagger = &release.Tagger{Forge: w.f, Git: clone{}, Next: versions{}}
	n, child := w.rootParent()
	w.f.SetClosed(child, true)
	w.script(n, interpret.Decision{Decision: interpret.Met})
	w.settle()
	is.True(t, w.f.Issue(n).Closed)
	is.Len(t, 0, w.f.Tags)
	is.Len(t, 0, w.tagNotes(n))
}

func TestAFailedTagLeavesTheRootParentClosed(t *testing.T) {
	w := newTagWorld(t)
	n, child := w.rootParent()
	w.f.Fail = func(write string) error {
		if strings.HasPrefix(write, "tag ") {
			return errors.New("GitHub is down")
		}
		return nil
	}
	w.f.SetClosed(child, true)
	w.script(n, interpret.Decision{Decision: interpret.Met})
	w.settle()
	is.True(t, w.f.Issue(n).Closed)
	is.False(t, w.f.Issue(n).NotPlanned)
	is.Len(t, 0, w.f.Tags)
	notes := w.tagNotes(n)
	is.Len(t, 1, notes, "said once")
	is.Contains(t, notes[0], "I couldn't tag `main` with its next version after closing this")
	is.Contains(t, notes[0], "GitHub is down")
}

// A tag whose comment fails names the tag in the note that says so.
func TestATagWhoseCommentFailsIsSaid(t *testing.T) {
	w := newTagWorld(t)
	n, child := w.rootParent()
	failed := false
	w.f.Fail = func(write string) error {
		// The comment right after the tag fails, once.
		if write == "comment #1" && len(w.f.Tags) == 1 && !failed {
			failed = true
			return errors.New("GitHub is down")
		}
		return nil
	}
	w.f.SetClosed(child, true)
	w.script(n, interpret.Decision{Decision: interpret.Met})
	w.settle()
	is.True(t, w.f.Issue(n).Closed)
	is.Equal(t, []forgetest.Tag{{Name: "v0.1.0", SHA: "m1"}}, w.f.Tags)
	notes := w.tagNotes(n)
	is.Len(t, 1, notes)
	is.Contains(t, notes[0], "I tagged `main` as `v0.1.0` after closing this, but couldn't say so")
}
