package work

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/node"
)

// withAttention has every pass read the rules rules points at.
func (w *world) withAttention(rules *[]config.AttentionRule) {
	set, err := w.loop.Settings(context.Background())
	is.NoErr(w.t, err)
	w.loop.Settings = func(context.Context) (Settings, error) {
		set.Attention = *rules
		return set, nil
	}
}

// rebuild sends a leaf at Review back to Build and runs a pass that passes.
func (w *world) rebuild(n int) {
	w.t.Helper()
	w.edit(n, func(s *node.Summary) { s.Record.Step = node.Build })
	w.buildsOnce()
	is.True(w.t, w.pass())
}

// onFiles are the App's review comments on a pull request, as
// "path:line body".
func (w *world) onFiles(pr int) []string {
	var out []string
	for _, c := range w.f.AppReviewComments(pr) {
		out = append(out, fmt.Sprintf("%s:%d %s", c.Path, c.Line, c.Body))
	}
	return out
}

func (w *world) labels(pr int) []string {
	w.t.Helper()
	got, err := w.f.PR(context.Background(), pr)
	is.NoErr(w.t, err)
	return got.Labels
}

// logged counts the fake's log lines that start with prefix.
func (w *world) logged(prefix string) int {
	return len(slices.DeleteFunc(slices.Clone(w.f.Log), func(l string) bool { return !strings.HasPrefix(l, prefix) }))
}

func TestMatchedFilesGetAttentionCommentsAndTheLabel(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	rules := []config.AttentionRule{
		{Why: config.DefaultAttentionWhy, Paths: []string{config.Path}},
		{Why: "the docs are the spec", Paths: []string{"docs/"}},
		{Why: "markdown", Paths: []string{"*.md"}},
		{Why: "pictures", Paths: []string{".issuedog/screenshots/"}},
	}
	w.withAttention(&rules)
	w.b.changed = []string{".issuedog/screenshots/a.png", "main.go", "docs/merging.md", ".issuedog/config.yaml"}
	n := w.leaf("Add sign-in!", 0, nil)
	w.buildsOnce()

	is.True(t, w.pass())
	r := w.rec(n)
	is.Equal(t, node.Review, r.Step)
	is.Equal(t, []string{
		"docs/merging.md:0 **Look closer:**\nthe docs are the spec\nmarkdown\n\n<!-- issuedog:attention -->",
		".issuedog/config.yaml:0 **Look closer:**\nthe daemon's own config changes\n\n<!-- issuedog:attention -->",
	}, w.onFiles(r.PR), "one comment on each matched file, on the file, the screenshots left out")
	is.True(t, slices.Contains(w.f.Log, fmt.Sprintf("review comment on #%d docs/merging.md:0 at m1+1", r.PR)), "at the head")
	is.Equal(t, []string{AttentionLabel}, w.labels(r.PR))
	pr, err := w.f.PR(ctx, r.PR)
	is.NoErr(t, err)
	is.NotContains(t, pr.Body, "Look closer")
	is.Equal(t, []string{"sam"}, w.f.Issue(r.PR).Assignees, "the approvers as before")
	is.Len(t, 0, w.f.AppComments(r.PR), "nothing on the conversation")

	// A rebuild with the same match keeps the comments, and writes neither
	// a comment nor the label.
	kept := w.f.AppReviewComments(r.PR)
	posts, labels := w.logged("review comment"), w.logged(fmt.Sprintf("label #%d", r.PR))
	w.rebuild(n)
	is.Equal(t, kept, w.f.AppReviewComments(r.PR))
	is.Equal(t, posts, w.logged("review comment"))
	is.Equal(t, 0, w.logged("delete review comment"))
	is.Equal(t, labels, w.logged(fmt.Sprintf("label #%d", r.PR)))

	// The config left the diff: its comment is deleted. One of the App's
	// on the docs that says something else is replaced, a person's with the
	// marker is theirs, and one whose marker has fields, as the verifier's,
	// is left alone.
	stale, err := w.f.ReviewComment(ctx, r.PR, "m0", "docs/merging.md", 0, "**Look closer:**\nold\n\n<!-- issuedog:attention -->")
	is.NoErr(t, err)
	verifier, err := w.f.ReviewComment(ctx, r.PR, "m0", "main.go", 3, "**Look closer:**\nthis loops\n\n<!-- issuedog:attention by=verifier -->")
	is.NoErr(t, err)
	person := w.f.Note(r.PR, "olga", "docs/merging.md", "<!-- issuedog:attention -->")
	w.b.changed = []string{"main.go", "docs/merging.md"}
	w.rebuild(n)
	is.Equal(t, []string{
		"docs/merging.md:0 **Look closer:**\nthe docs are the spec\nmarkdown\n\n<!-- issuedog:attention -->",
		"main.go:3 **Look closer:**\nthis loops\n\n<!-- issuedog:attention by=verifier -->",
	}, w.onFiles(r.PR))
	is.Equal(t, kept[0].ID, w.f.AppReviewComments(r.PR)[0].ID, "the docs' comment kept")
	is.True(t, slices.Contains(w.f.Log, fmt.Sprintf("delete review comment %d on #%d", kept[1].ID, r.PR)))
	is.True(t, slices.Contains(w.f.Log, fmt.Sprintf("delete review comment %d on #%d", stale, r.PR)))
	notes, err := w.f.PRComments(ctx, r.PR)
	is.NoErr(t, err)
	is.True(t, slices.ContainsFunc(notes, func(c forge.PRComment) bool { return c.ID == person }), "a person's comment stays")
	is.Equal(t, []string{AttentionLabel}, w.labels(r.PR))

	// The docs no longer match a rule: their comment goes, and the
	// verifier's keeps the label.
	rules = rules[:1]
	w.rebuild(n)
	is.Equal(t, []string{"main.go:3 **Look closer:**\nthis loops\n\n<!-- issuedog:attention by=verifier -->"}, w.onFiles(r.PR))
	is.Equal(t, []string{AttentionLabel}, w.labels(r.PR))

	// With no attention comment of the App's left, the label goes.
	is.NoErr(t, w.f.DeleteReviewComment(ctx, verifier))
	w.rebuild(n)
	is.Len(t, 0, w.onFiles(r.PR))
	is.Len(t, 0, w.labels(r.PR))
	is.True(t, slices.Contains(w.f.Log, fmt.Sprintf("label #%d +[] -[%s]", r.PR, AttentionLabel)))
}

func TestAPullRequestWithNoMatchGetsNoAttention(t *testing.T) {
	w := newWorld(t)
	rules := []config.AttentionRule{{Why: config.DefaultAttentionWhy, Paths: []string{config.Path}}}
	w.withAttention(&rules)
	n := w.leaf("Add sign-in!", 0, nil)
	w.buildsOnce()

	is.True(t, w.pass())
	r := w.rec(n)
	is.Equal(t, node.Review, r.Step)
	is.Len(t, 0, w.onFiles(r.PR))
	is.Len(t, 0, w.labels(r.PR))
	is.Equal(t, 0, w.logged(fmt.Sprintf("label #%d", r.PR)), "no label written")
	is.Equal(t, []string{"carl"}, w.f.Issue(r.PR).Assignees)
}
