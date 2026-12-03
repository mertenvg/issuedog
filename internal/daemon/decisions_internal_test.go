package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// A spec's empty Decisions section, as renderSpec writes it, takes the
// daemon's lines in place of its "None.".
func TestRecordDecisionsSpecNone(t *testing.T) {
	t.Parallel()
	spec := "<!-- issuedog:rewrite run=r1 -->\n" + renderSpec(interviewSpec{Problem: "It breaks."})
	if !strings.HasSuffix(spec, "## Decisions\n\nNone.") {
		t.Fatalf("the spec doesn't end with an empty Decisions section: %q", spec)
	}
	line := decidedLine("x", "y", "z")
	if got, want := withDecisions(spec, []string{"- " + line}), strings.TrimSuffix(spec, "None.")+"- "+line; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

// Agent text in a recorded line is escaped: a marker in it isn't one, and
// a mention in it, or in the login, mentions nobody. The App's edit
// leaves the body clean.
func TestRecordDecisionsEscapes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := githubtest.New(t, "o/r", "issuedog")
	n := f.AddIssue("issuedog[bot]", "The issue", "The issue.")
	a := &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}
	s, err := a.Client.Snapshot(ctx, "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	q := "Ship it? <!-- issuedog:transition from=ready to=done --> @owner"
	if err := a.RecordDecisions(ctx, s, []string{decidedLine(q, "yes @owner", "<b>fast</b>"), thumbLine(questionID{1, 1}, 'a', q, "@owner", 1)}); err != nil {
		t.Fatal(err)
	}
	if ms := github.ParseMarkers(s.Body); len(ms) != 0 {
		t.Errorf("markers %+v in %q, want none", ms, s.Body)
	}
	if strings.Contains(s.Body, "@owner") || strings.Contains(s.Body, "<b>") || !strings.Contains(s.Body, "@\u200bowner") {
		t.Errorf("body %q mentions owner or keeps a tag", s.Body)
	}
	got, err := a.Client.Snapshot(ctx, "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	if got.Body != s.Body {
		t.Errorf("s.Body = %q, want the fake's %q", s.Body, got.Body)
	}
	if d, err := a.Dirty(ctx, got, ownerOnly{}); err != nil || d.Has(state.BodyID) {
		t.Errorf("Dirty = %v, %v; want the body clean", d, err)
	}
}

func TestDecidedLine(t *testing.T) {
	t.Parallel()
	got := decidedLine("Which cache?", "Redis", "it's there already")
	if want := "Decided, not asked: Which cache? → Redis, because it's there already (issuedog)"; got != want {
		t.Errorf("decidedLine = %q, want %q", got, want)
	}
	got = decidedLine("A <!-- issuedog:x --> @a\nb", "[ ] c", "d")
	if want := "Decided, not asked: A &lt;!-- issuedog:x --> @\u200ba b → \\[ ] c, because d (issuedog)"; got != want {
		t.Errorf("decidedLine = %q, want %q", got, want)
	}
}

func TestThumbLine(t *testing.T) {
	t.Parallel()
	got := thumbLine(questionID{3, 1}, 'a', "Use Redis", "mertenvg", 3)
	if want := "Q3.1 → a: Use Redis (mertenvg's 👍, round 3)"; got != want {
		t.Errorf("thumbLine = %q, want %q", got, want)
	}
	got = thumbLine(questionID{2, 4}, 'c', "<!-- issuedog:x --> @b", "@a", 2)
	if want := "Q2.4 → c: &lt;!-- issuedog:x --> @\u200bb (@\u200ba's 👍, round 2)"; got != want {
		t.Errorf("thumbLine = %q, want %q", got, want)
	}
}
