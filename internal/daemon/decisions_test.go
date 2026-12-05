package daemon_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// recordOn files an issue the App wrote with body on a fresh fake, and
// returns the fake, an Applier on it and the issue's snapshot.
func recordOn(t *testing.T, body string) (*githubtest.Fake, *daemon.Applier, *github.Snapshot) {
	t.Helper()
	f := githubtest.New(t, "o/r", "issuedog")
	n := f.AddIssue("issuedog[bot]", "The issue", body)
	a := &daemon.Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}
	s, err := a.Client.Snapshot(context.Background(), "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	return f, a, s
}

// record is RecordDecisions of lines on an issue with body: it returns
// the body the fake holds after it, after checking that s.Body matches it
// and the App's edit left the body clean (SPEC §5.1).
func record(t *testing.T, body string, lines ...string) string {
	t.Helper()
	ctx := context.Background()
	_, a, s := recordOn(t, body)
	if err := a.RecordDecisions(ctx, s, lines); err != nil {
		t.Fatalf("RecordDecisions: %v", err)
	}
	got, err := a.Client.Snapshot(ctx, "o", "r", s.Number)
	if err != nil {
		t.Fatal(err)
	}
	if s.Body != got.Body {
		t.Errorf("s.Body = %q, want the fake's %q", s.Body, got.Body)
	}
	if !state.IsApp(s.BodyEdit.By, "issuedog") {
		t.Errorf("s.BodyEdit.By = %+v, want the App", s.BodyEdit.By)
	}
	d, err := a.Dirty(ctx, got, discTrust{})
	if err != nil {
		t.Fatalf("Dirty: %v", err)
	}
	if d.Has(state.BodyID) {
		t.Errorf("the body is dirty after the App's edit: %v", d)
	}
	return got.Body
}

// New lines land after a Decisions section's bullets, and the body keeps
// one heading.
func TestRecordDecisionsAfterBullets(t *testing.T) {
	t.Parallel()
	body := "## Problem\n\nIt breaks.\n\n## Decisions\n\n- Q1.1 → a: yes (owner, round 1)\n- Added, not asked: more\n\n## Notes\n\nSome."
	got := record(t, body, "Q2.1 → b: no (owner's 👍, round 2)", "Decided, not asked: x → y, because z (issuedog)")
	want := "## Problem\n\nIt breaks.\n\n## Decisions\n\n- Q1.1 → a: yes (owner, round 1)\n- Added, not asked: more\n" +
		"- Q2.1 → b: no (owner's 👍, round 2)\n- Decided, not asked: x → y, because z (issuedog)\n\n## Notes\n\nSome."
	if got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	if n := strings.Count(got, "## Decisions"); n != 1 {
		t.Errorf("%d Decisions headings, want 1", n)
	}
}

// A section's lone "None." placeholder is replaced.
func TestRecordDecisionsReplacesNone(t *testing.T) {
	t.Parallel()
	body := "<!-- issuedog:rewrite run=r1 -->\n## Problem\n\nIt breaks.\n\n## Decisions\n\nNone."
	got := record(t, body, "Decided, not asked: x → y, because z (issuedog)")
	if want := strings.TrimSuffix(body, "None.") + "- Decided, not asked: x → y, because z (issuedog)"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

// A story's body from a plan has no Decisions heading and ends with its
// origin marker: the section goes before the marker, which stays the
// last line, and Derive still reads the origin.
func TestRecordDecisionsBeforeOrigin(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("testdata/children/story.md")
	if err != nil {
		t.Fatal(err)
	}
	story := strings.TrimRight(string(b), "\n")
	marker := "<!-- issuedog:origin plan=#123 rev=1 item=S2 -->"
	content, ok := strings.CutSuffix(story, "\n\n"+marker)
	if !ok {
		t.Fatalf("the story fixture doesn't end with its origin marker: %q", story)
	}
	got := record(t, story, "Decided, not asked: x → y, because z (issuedog)")
	if want := content + "\n\n## Decisions\n\n- Decided, not asked: x → y, because z (issuedog)\n\n" + marker; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	_, a, s := recordOn(t, got)
	if o := state.Derive(s, a.AppSlug, daemon.Dirt{}.Has).Origin; o.Plan != 123 || o.Rev != 1 || o.Item != "S2" {
		t.Errorf("origin = %+v, want plan #123 rev 1 item S2", o)
	}
}

// A body with neither a heading nor a trailing marker gets the section at
// its end.
func TestRecordDecisionsAtEnd(t *testing.T) {
	t.Parallel()
	got := record(t, "The issue.\n", "Q1.2 → c: maybe (owner's 👍, round 1)")
	if want := "The issue.\n\n## Decisions\n\n- Q1.2 → c: maybe (owner's 👍, round 1)\n"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

// A line the body has already is skipped, as is one passed twice, and a
// call with nothing new sends no request.
func TestRecordDecisionsSkipsDuplicates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	body := "Text.\n\n## Decisions\n\n- Q1.1 → a: yes (owner, round 1)"
	f, a, s := recordOn(t, body)
	if err := a.RecordDecisions(ctx, s, []string{"Q1.1 → a: yes (owner, round 1)", "new", "new"}); err != nil {
		t.Fatal(err)
	}
	if want := body + "\n- new"; s.Body != want {
		t.Errorf("body = %q, want %q", s.Body, want)
	}
	writes, edit := len(f.Writes()), s.BodyEdit
	for _, lines := range [][]string{{"new", "Q1.1 → a: yes (owner, round 1)"}, nil} {
		if err := a.RecordDecisions(ctx, s, lines); err != nil {
			t.Fatal(err)
		}
		if w := f.Writes(); len(w) != writes || s.BodyEdit != edit {
			t.Errorf("%q sent %+v, want no request", lines, w[writes:])
		}
	}
}

// A body with \r\n line endings, as a human's edit may leave, keeps them,
// and the added lines end in \r\n too, so no line ends in a bare \n.
func TestRecordDecisionsCRLF(t *testing.T) {
	t.Parallel()
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	for _, c := range []struct{ name, body, want string }{
		{
			"after bullets",
			"## Problem\n\nIt breaks.\n\n## Decisions\n\n- Q1.1 → a: yes (owner, round 1)\n\n## Notes\n\nSome.",
			"## Problem\n\nIt breaks.\n\n## Decisions\n\n- Q1.1 → a: yes (owner, round 1)\n- new\n\n## Notes\n\nSome.",
		},
		{"last bullet", "Text.\n\n## Decisions\n\n- old", "Text.\n\n## Decisions\n\n- old\n- new"},
		{"none", "Text.\n\n## Decisions\n\nNone.\n", "Text.\n\n## Decisions\n\n- new\n"},
		{"at end", "The issue.\n", "The issue.\n\n## Decisions\n\n- new\n"},
		{
			"before origin",
			"The story.\n\n<!-- issuedog:origin plan=#123 rev=1 item=S2 -->",
			"The story.\n\n## Decisions\n\n- new\n\n<!-- issuedog:origin plan=#123 rev=1 item=S2 -->",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got, want := record(t, crlf(c.body), "new"), crlf(c.want); got != want {
				t.Errorf("body = %q, want %q", got, want)
			}
		})
	}
}
