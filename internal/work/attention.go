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

// VerifierMarker marks the verifier's attention comments, as against a
// rule's.
const VerifierMarker = "<!-- issuedog:attention verifier -->"

// AttentionLabel is the label of a pull request with any attention comment
// of the daemon's on it.
const AttentionLabel = "pr:attention"

// attentionSort is the kind of attention comment of the App's on a pull
// request's file a comment is.
type attentionSort int

const (
	notAttention attentionSort = iota
	ruleAttention
	verifierAttention
	// otherAttention has a marker with fields, which is neither a rule's
	// nor the verifier's.
	otherAttention
)

// attention writes the attention comments on the pull request's changed
// files and labels it AttentionLabel while any attention comment of the
// App's is on it (docs/merging.md, The pull request; docs/work.md, Opening
// the pull request). On each changed file an attention rule matches it
// writes one comment on the whole file that gives the reason of every rule
// it matched; for each of the verifier's looks at a changed file, one
// marked as the verifier's, on its line when the diff between base and
// head adds or changes that line, else on the file. A comment of the App's
// of either kind that says the same on the same file and line already is
// kept; every other one of that kind is deleted. One with fields in its
// marker is neither, and is left alone.
func (l *Loop) attention(ctx context.Context, n *node.Node, pr int, base, head string, rules []config.AttentionRule, looks []Look, changed []string) error {
	rule, err := ruleComments(rules, changed)
	if err != nil {
		return err
	}
	verifier, err := l.verifierComments(ctx, base, head, looks, changed)
	if err != nil {
		return err
	}
	comments, err := l.Forge.PRComments(ctx, pr)
	if err != nil {
		return fmt.Errorf("read the comments of #%d: %w", pr, err)
	}
	return putRight(ctx, l.Forge, n, pr, head, comments, rule, verifier)
}

// Attention puts right the attention comments on a pull request whose
// head may have moved, on a pass that has no verifier's result, as the
// merge queue's (docs/merging.md, The pull request): the rules' comments as
// a build pass writes them, and the verifier's kept as they are unless
// their file left the diff. It labels the pull request AttentionLabel
// while any attention comment of the App's is on it. changed are the paths
// the pull request changes, the screenshots left out, and head is its head
// commit. A pull request that is right already gets no write.
func Attention(ctx context.Context, f forge.Forge, n *node.Node, pr int, head string, rules []config.AttentionRule, changed []string) error {
	rule, err := ruleComments(rules, changed)
	if err != nil {
		return err
	}
	comments, err := f.PRComments(ctx, pr)
	if err != nil {
		return fmt.Errorf("read the comments of #%d: %w", pr, err)
	}
	var verifier []onFile
	for _, c := range comments {
		at := onFile{c.Path, c.Line, c.Body}
		if attentionOf(n, c) == verifierAttention && slices.Contains(changed, c.Path) && !slices.Contains(verifier, at) {
			verifier = append(verifier, at)
		}
	}
	return putRight(ctx, f, n, pr, head, comments, rule, verifier)
}

// putRight makes the App's attention comments among comments, those on
// pull request pr, the rule and verifier comments, and labels the pull
// request AttentionLabel while any attention comment of the App's is on
// it. A comment of the App's of either kind that says the same on the same
// file and line already is kept; every other one of that kind is deleted,
// and those missing are posted at head. One with fields in its marker is
// neither, and is left alone.
func putRight(ctx context.Context, f forge.Forge, n *node.Node, pr int, head string, comments []forge.PRComment, rule, verifier []onFile) error {
	kept := map[onFile]bool{}
	others := false
	for _, c := range comments {
		want := rule
		switch attentionOf(n, c) {
		case notAttention:
			continue
		case otherAttention:
			others = true
			continue
		case verifierAttention:
			want = verifier
		}
		at := onFile{c.Path, c.Line, c.Body}
		if slices.Contains(want, at) && !kept[at] {
			kept[at] = true
			continue
		}
		if err := f.DeleteReviewComment(ctx, c.ID); err != nil {
			return fmt.Errorf("delete the attention comment on %s: %w", c.Path, err)
		}
	}
	for _, at := range slices.Concat(rule, verifier) {
		if kept[at] {
			continue
		}
		if _, err := f.ReviewComment(ctx, pr, head, at.path, at.line, at.body); err != nil {
			return fmt.Errorf("comment on %s: %w", at.path, err)
		}
	}
	got, err := f.PR(ctx, pr)
	if err != nil {
		return fmt.Errorf("read pull request #%d: %w", pr, err)
	}
	marked, has := len(rule)+len(verifier) > 0 || others, slices.Contains(got.Labels, AttentionLabel)
	switch {
	case marked && !has:
		err = f.Label(ctx, pr, []string{AttentionLabel}, nil)
	case !marked && has:
		err = f.Label(ctx, pr, nil, []string{AttentionLabel})
	}
	if err != nil {
		return fmt.Errorf("label the pull request: %w", err)
	}
	return nil
}

// onFile is an attention comment on a file of a pull request's diff: on
// line of path, or on the whole file for 0.
type onFile struct {
	path string
	line int
	body string
}

// ruleComments are the rules' comments on the changed files: one on each
// file a rule matches, on the whole file.
func ruleComments(rules []config.AttentionRule, changed []string) ([]onFile, error) {
	attended, err := (&config.Config{Attention: rules}).Attend(changed)
	if err != nil {
		return nil, fmt.Errorf("match the attention rules: %w", err)
	}
	marker, err := github.FormatMarker(github.Marker{Kind: AttentionKind})
	if err != nil {
		return nil, fmt.Errorf("format the attention marker: %w", err)
	}
	var out []onFile
	for _, a := range attended {
		out = append(out, onFile{a.Path, 0, attentionBody(a.Why, marker)})
	}
	return out, nil
}

// verifierComments are the verifier's comments for its looks at the
// changed files, on the look's line when the diff between base and head
// adds or changes it, else on the file. A look at a path that isn't changed
// is left out, and looks that come to the same comment are one.
func (l *Loop) verifierComments(ctx context.Context, base, head string, looks []Look, changed []string) ([]onFile, error) {
	lines := map[string][]int{}
	var out []onFile
	for _, look := range looks {
		if !slices.Contains(changed, look.Path) {
			continue
		}
		line := 0
		if look.Line > 0 {
			got, ok := lines[look.Path]
			if !ok {
				var err error
				if got, err = l.Bench.Lines(ctx, base, head, look.Path); err != nil {
					return nil, fmt.Errorf("the lines the diff changes in %s: %w", look.Path, err)
				}
				lines[look.Path] = got
			}
			if slices.Contains(got, look.Line) {
				line = look.Line
			}
		}
		at := onFile{look.Path, line, "**Look closer:** " + oneLine(look.Why) + "\n\n" + VerifierMarker}
		if !slices.Contains(out, at) {
			out = append(out, at)
		}
	}
	return out, nil
}

// attentionOf is the kind of attention comment of the App's on a file c
// is: a rule's, whose marker has no fields, the verifier's, with
// VerifierMarker, or another, whose marker has fields; or notAttention.
// One someone else edited last is theirs.
func attentionOf(n *node.Node, c forge.PRComment) attentionSort {
	if c.Path == "" || !n.IsApp(c.Author) || (!c.Edit.At.IsZero() && !n.IsApp(c.Edit.By)) {
		return notAttention
	}
	rule, other := false, false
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
	switch {
	case other:
		return otherAttention
	case strings.Contains(c.Body, VerifierMarker):
		return verifierAttention
	case rule:
		return ruleAttention
	}
	return notAttention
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
