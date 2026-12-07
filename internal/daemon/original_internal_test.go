package daemon

import (
	"regexp"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
)

const originMarker = "<!-- issuedog:origin plan=#1 rev=1 item=T1 -->"

// originalHostile is a text holding a marker, a mention, headings, an
// HTML tag, a fence, a setext underline and a task box.
const originalHostile = "<!-- issuedog:rewrite run=1 -->\nHi @alice.\n# One\n## Two\n<b>bold</b>\n\n" +
	"```go\ncode <!-- issuedog:x -->\n```\n\nTitle\n===\n- [ ] box"

// A rendered section has the heading, a details element with the summary,
// and the text as a block quote, with everything in it inert.
func TestRenderOriginal(t *testing.T) {
	t.Parallel()
	got := renderOriginal(originalHostile)
	head := "## Original description\n\n<details>\n<summary>" + originalSummary + "</summary>\n\n"
	if !strings.HasPrefix(got, head) || !strings.HasSuffix(got, "\n\n</details>") {
		t.Fatalf("got\n%s\nwant the heading, details and summary first and </details> last", got)
	}
	quote := strings.Split(strings.TrimSuffix(strings.TrimPrefix(got, head), "\n\n</details>"), "\n")
	for _, l := range quote {
		if l != ">" && !strings.HasPrefix(l, "> ") {
			t.Errorf("line %q isn't quoted", l)
		}
	}
	if strings.Contains(got, "<!--") {
		t.Errorf("got an unescaped marker in\n%s", got)
	}
	if n := len(regexp.MustCompile(`(?m)^#{1,2}[ \t]`).FindAllString(got, -1)); n != 1 {
		t.Errorf("got %d first- or second-level headings, want only the section's", n)
	}
	for _, want := range []string{
		"> Hi @\u200balice.", "> ### One", "> ### Two", "> &lt;b>bold&lt;/b>",
		"> ```go\n> code &lt;!-- issuedog:x -->\n> ```", "> Title\n> \\===", "> - box",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("got\n%s\nwant it to hold %q", got, want)
		}
	}
	if strings.Contains(got, "[ ]") || strings.Contains(got, "<b>") || strings.Contains(got, "@alice") {
		t.Errorf("got a box, a tag or a mention in\n%s", got)
	}
}

// Reading a rendered section back gives its text, which renders the same,
// and leaves the body above it and the marker lines below it intact.
func TestSplitOriginalRoundTrip(t *testing.T) {
	t.Parallel()
	for _, text := range []string{originalHostile, strings.ReplaceAll(originalHostile, "\n", "\r\n"), "one\n\n\ntwo  \n  three"} {
		sec := renderOriginal(text)
		for _, crlf := range []bool{false, true} {
			body := "## Context\n\nSome context.\n\n" + sec + "\n\n" + originMarker + "\n"
			if crlf {
				body = strings.ReplaceAll(body, "\n", "\r\n")
			}
			rest, got, ok := splitOriginal(body)
			if !ok {
				t.Fatalf("no section found in %q", body)
			}
			if want := "## Context\n\nSome context.\n\n" + originMarker + "\n"; rest != want {
				t.Errorf("rest %q, want %q", rest, want)
			}
			if again := renderOriginal(got); again != sec {
				t.Errorf("text %q renders\n%s\nwant\n%s", got, again, sec)
			}
		}
		if renderOriginal(text) != renderOriginal(strings.ReplaceAll(text, "\r\n", "\n")) {
			t.Errorf("text %q renders apart from its LF form", text)
		}
	}
	if _, got, _ := splitOriginal(renderOriginal("a\n\nb")); got != "a\n\nb" {
		t.Errorf("got %q, want the quote prefix removed", got)
	}
}

// A body with no section, or only a fenced line like the heading, has
// none; one whose details lines a person removed keeps its text.
func TestSplitOriginal(t *testing.T) {
	t.Parallel()
	fenced := "Text.\n\n```\n" + originalHeading + "\n> quoted\n```\n\n" + originMarker
	for _, body := range []string{"## Context\n\nText.\n\n" + originMarker, fenced, ""} {
		if rest, text, ok := splitOriginal(body); ok || rest != body || text != "" {
			t.Errorf("%q: got (%q, %q, %v), want no section", body, rest, text, ok)
		}
	}
	rest, text, ok := splitOriginal("Body.\n\n" + originalHeading + "\n\n> first\n>\n> second\nlazy\n\n" + originMarker)
	if !ok || text != "first\n\nsecond\nlazy" || rest != "Body.\n\n"+originMarker {
		t.Errorf("got (%q, %q, %v), want the text kept without details lines", rest, text, ok)
	}
	rest, text, ok = splitOriginal(originalHeading + "\n\n<details>\n<summary>Edited.</summary>\n\n> kept\n\n</details>")
	if !ok || text != "kept" || rest != "" {
		t.Errorf("got (%q, %q, %v), want only the text", rest, text, ok)
	}
}

func TestOriginalOf(t *testing.T) {
	t.Parallel()
	person := github.Author{Login: "alice", Type: "User"}
	app := github.Author{Login: decisionsSlug + "[bot]", Type: "Bot"}
	noted := func(text string) string {
		body, err := note(-1, "mallory", text)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	refined := "<!-- issuedog:rewrite run=7 -->\n## Context\n\nRefined.\n\n" + originMarker
	withSection := "<!-- issuedog:rewrite run=7 -->\n## Context\n\nRefined.\n\n" + renderOriginal("The original, @bob.") + "\n\n" + originMarker
	for _, tc := range []struct {
		name   string
		author github.Author
		body   string
		want   string
		ok     bool
	}{
		{"app authored", app, "Plain body.", "", false},
		{"plain", person, "\nPlain body.\n\nMore.\n", "Plain body.\n\nMore.", true},
		{"dirty note and app decisions", person, noted("Plain body.\n\n## Decisions\n\n- D1. x (issuedog)\n- D2. y (issuedog)\n\n## After\n\nz"),
			"Plain body.\n\n## After\n\nz", true},
		{"own decisions kept", person, "Body.\n\n## Decisions\n\n- D1. x\n- mine", "Body.\n\n## Decisions\n\n- D1. x\n- mine", true},
		{"decisions with prose kept", person, "Body.\n\n## Decisions\n\nWe chose.\n- D1. x", "Body.\n\n## Decisions\n\nWe chose.\n- D1. x", true},
		{"section", person, withSection, "The original, @\u200bbob.", true},
		{"section after a dirty note", person, noted(withSection), "The original, @\u200bbob.", true},
		{"edited section", person, strings.Replace(withSection, "> The original", "> The edited original", 1), "The edited original, @\u200bbob.", true},
		{"refined", person, refined, "", false},
		{"refined and noted", person, noted(refined), "", false},
		{"empty", person, "", "", false},
		{"blank", person, " \n\t\n", "", false},
		{"empty section", person, "Body.\n\n" + originalHeading + "\n\n<details>\n</details>", "", false},
	} {
		got, ok := originalOf(&github.Snapshot{Author: tc.author, Body: tc.body}, decisionsSlug)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// The section goes before a trailing block of marker lines, so the origin
// marker stays last, or at the end of a body without one.
func TestWithOriginal(t *testing.T) {
	t.Parallel()
	sec := renderOriginal("text")
	for _, tc := range []struct{ body, want string }{
		{"## Context\n\nc\n\n" + originMarker, "## Context\n\nc\n\n" + sec + "\n\n" + originMarker},
		{"## Context\n\nc\n", "## Context\n\nc\n\n" + sec},
		{"", sec},
	} {
		if got := withOriginal(tc.body, sec); got != tc.want {
			t.Errorf("%q: got\n%s\nwant\n%s", tc.body, got, tc.want)
		}
	}
	if got := withOriginal("body", ""); got != "body" {
		t.Errorf("an empty section got %q, want the body as it is", got)
	}
}

// A body with \r\n line endings gets the section with \r\n endings too,
// and one with \n endings gets a section with \r\n ones as \n, so no
// written body mixes them (#951).
func TestWithOriginalLineEndings(t *testing.T) {
	t.Parallel()
	sec := renderOriginal("text\n\nmore")
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	for _, tc := range []struct{ name, body, section, want string }{
		{"crlf body", crlf("## Context\n\nc\n\n" + originMarker), sec, crlf("## Context\n\nc\n\n" + sec + "\n\n" + originMarker)},
		{"crlf body, no marker", crlf("## Context\n\nc\n"), sec, crlf("## Context\n\nc\n\n" + sec)},
		{"crlf body and section", crlf("## Context\n\nc"), crlf(sec), crlf("## Context\n\nc\n\n" + sec)},
		{"lf body, crlf section", "## Context\n\nc\n\n" + originMarker, crlf(sec), "## Context\n\nc\n\n" + sec + "\n\n" + originMarker},
	} {
		if got := withOriginal(tc.body, tc.section); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// withoutOriginal leaves out the section, keeping the body above it and
// its trailing marker lines, and leaves a body with none as it is.
func TestWithoutOriginal(t *testing.T) {
	t.Parallel()
	sec := renderOriginal("text")
	for _, tc := range []struct{ body, want string }{
		{"## Context\n\nc\n\n" + sec + "\n\n" + originMarker, "## Context\n\nc\n\n" + originMarker},
		{"## Context\n\nc\n\n" + sec, "## Context\n\nc"},
		{"## Context\n\nc\n\n" + originMarker, "## Context\n\nc\n\n" + originMarker},
	} {
		if got := withoutOriginal(tc.body); got != tc.want {
			t.Errorf("%q: got\n%s\nwant\n%s", tc.body, got, tc.want)
		}
	}
}
