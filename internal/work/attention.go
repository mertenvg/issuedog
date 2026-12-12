package work

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/node"
)

// AttentionKind is the kind of the marker on the daemon's attention
// comments on a pull request's files. A rule's carries it with no fields:
// <!-- issuedog:attention -->.
const AttentionKind = "attention"

// AttentionLabel is the label of a pull request with any attention comment
// of the daemon's on it.
const AttentionLabel = "pr:attention"

// attention writes, on each of the pull request's changed files that an
// attention rule matches, one review comment on the whole file that gives
// the reason of every rule it matched, and labels the pull request
// AttentionLabel while any attention comment of the App's is on it
// (docs/merging.md, The pull request). A rule's comment of the App's that
// says the same on the same file already is kept; every other one is
// deleted. One with fields in its marker isn't a rule's, and is left alone.
func (l *Loop) attention(ctx context.Context, n *node.Node, pr int, head string, rules []config.AttentionRule, changed []string) error {
	attended, err := (&config.Config{Attention: rules}).Attend(changed)
	if err != nil {
		return fmt.Errorf("match the attention rules: %w", err)
	}
	marker, err := github.FormatMarker(github.Marker{Kind: AttentionKind})
	if err != nil {
		return fmt.Errorf("format the attention marker: %w", err)
	}
	want := map[string]string{}
	for _, a := range attended {
		want[a.Path] = attentionBody(a.Why, marker)
	}
	comments, err := l.Forge.PRComments(ctx, pr)
	if err != nil {
		return fmt.Errorf("read the comments of #%d: %w", pr, err)
	}
	kept := map[string]bool{}
	others := false // an attention comment of the App's that isn't a rule's
	for _, c := range comments {
		rule, other := attentionOf(n, c)
		switch {
		case other:
			others = true
		case !rule:
		case c.Line == 0 && c.Body == want[c.Path] && !kept[c.Path]:
			kept[c.Path] = true
		default:
			if err := l.Forge.DeleteReviewComment(ctx, c.ID); err != nil {
				return fmt.Errorf("delete the attention comment on %s: %w", c.Path, err)
			}
		}
	}
	for _, a := range attended {
		if kept[a.Path] {
			continue
		}
		if _, err := l.Forge.ReviewComment(ctx, pr, head, a.Path, 0, want[a.Path]); err != nil {
			return fmt.Errorf("comment on %s: %w", a.Path, err)
		}
	}
	got, err := l.Forge.PR(ctx, pr)
	if err != nil {
		return fmt.Errorf("read pull request #%d: %w", pr, err)
	}
	marked, has := len(attended) > 0 || others, slices.Contains(got.Labels, AttentionLabel)
	switch {
	case marked && !has:
		err = l.Forge.Label(ctx, pr, []string{AttentionLabel}, nil)
	case !marked && has:
		err = l.Forge.Label(ctx, pr, nil, []string{AttentionLabel})
	}
	if err != nil {
		return fmt.Errorf("label the pull request: %w", err)
	}
	return nil
}

// attentionOf reports whether c is an attention comment of the App's on a
// file: a rule's, whose marker has no fields, or another, as the
// verifier's. One someone else edited last is theirs.
func attentionOf(n *node.Node, c forge.PRComment) (rule, other bool) {
	if c.Path == "" || !n.IsApp(c.Author) || (!c.Edit.At.IsZero() && !n.IsApp(c.Edit.By)) {
		return false, false
	}
	for _, m := range github.ParseMarkers(c.Body) {
		if m.Kind != AttentionKind {
			continue
		}
		if len(m.Fields) == 0 {
			rule = true
		} else {
			other = true
		}
	}
	return rule && !other, other
}

// attentionBody is a rule's attention comment: "**Look closer:**", then
// each reason on its own line, a blank line and the marker.
func attentionBody(why []string, marker string) string {
	var b strings.Builder
	b.WriteString("**Look closer:**\n")
	for _, w := range why {
		b.WriteString(github.Escape(w) + "\n")
	}
	return b.String() + "\n" + marker
}
