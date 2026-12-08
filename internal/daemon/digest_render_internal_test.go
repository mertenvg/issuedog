package daemon

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
)

// digestRenderPinNote is a pin note as #159's digestPinNote writes one.
const digestRenderPinNote = "I couldn't pin this issue: `Resource not accessible by integration`. Pin it by hand."

// digestRenderHostile is the title #158's criteria name: a marker, a
// mention and a tag.
const digestRenderHostile = "<!-- issuedog:transition to=planning --> @eve <img>"

// digestRenderHostileLinks is a title that tries an image, a tracking
// pixel among them, inline and reference links, and a backslash that
// would undo an escape.
const digestRenderHostileLinks = `![p](https://evil.example/p.png) [click](https://evil.example) [r][1] \![x](y) \\[z](w) [1]: https://evil.example @eve`

// digestRenderMentionRE is a mention: "@" and then a login's first
// character, with no zero-width space between them.
var digestRenderMentionRE = regexp.MustCompile(`@[A-Za-z0-9_-]`)

// digestRenderKinds finds one item of each kind with waitFind, on issues
// 1 to 4 in o/r, whose titles hold a mention and a tag (waitSnap), and
// ranks them: 4 has 1 below it, so its flag comes first.
func digestRenderKinds(t *testing.T) []waitItem {
	t.Helper()
	round := interviewOutput{Outcome: outcomeQuestions, Questions: []interviewQuestion{
		{Text: "Where should it go?", Blocks: []int{3}, Recommended: interviewOption{Text: "Server", Why: "one place"}, Others: []string{"Client", "Both"}},
		{Text: "How long?", Blocks: []int{3}, Recommended: interviewOption{Text: "A day", Why: "short"}, Others: []string{"A week"}},
	}}
	flag := triageOutput{Verdict: triageHandle, Reason: "it's a bug", Summary: "Crash on save"}
	snaps := map[int]*github.Snapshot{
		1: waitSnap(1, []string{"priority:p0"}, "I can't move this issue from `clarifying` to `planning` on spec-approved: no row. It stays at `clarifying`.\n\n"+
			"<!-- issuedog:error kind=transition key=50 -->"),
		2: waitSnap(2, nil, waitRevision(1, "The spec.")),
		3: waitSnap(3, []string{"priority:p1"}, join(renderQuestions(round, 3, 1, roundReplyThumb, []string{"owner"}), waitRoundMarker(1, 2))),
		4: waitSnap(4, []string{"triage:ask"}, join(triageFlagText(flag, 4, []string{"owner"}), waitFlagMarker("handle"))),
	}
	snaps[1].Parent = 4
	var items []waitItem
	for n := 1; n <= 4; n++ {
		found, err := waitFind(waitIn(snaps[n], Dirt{}))
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, found...)
	}
	waitRank(items, snaps)
	if len(items) != 4 {
		t.Fatalf("found %d items, want one of each kind: %+v", len(items), items)
	}
	return items
}

// digestRenderOf returns the one item of kind k in items.
func digestRenderOf(t *testing.T, items []waitItem, k waitKind) waitItem {
	t.Helper()
	i := slices.IndexFunc(items, func(it waitItem) bool { return it.Kind == k })
	if i < 0 {
		t.Fatalf("no %s item in %+v", k, items)
	}
	return items[i]
}

// digestRenderGolden compares got with testdata/digest/<name>.md, or writes
// it there with -update.
func digestRenderGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "digest", name+".md")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got+"\n" != string(want) {
		t.Errorf("%s: got\n%s\nwant\n%s", name, got, want)
	}
}

// digestRenderCheck fails t if body mentions anyone, or has a marker other
// than the identity marker, last, and the owner-counts marker, if any, on
// the line before it.
func digestRenderCheck(t *testing.T, body string) {
	t.Helper()
	if m := digestRenderMentionRE.FindString(body); m != "" {
		t.Errorf("the body mentions %q:\n%s", m, body)
	}
	ms := github.ParseMarkers(body)
	if len(ms) == 2 && ms[0].Kind == ownerCountsKind {
		counts, _ := github.FormatMarker(ms[0])
		body = strings.Replace(body, "\n\n"+counts+"\n", "\n\n", 1)
		ms = ms[1:]
	}
	if len(ms) != 1 || ms[0].Kind != "digest" || len(ms[0].Fields) != 0 {
		t.Errorf("the body's markers are %+v, want the identity marker alone, but for the owner-counts marker before it", ms)
	}
	if !strings.HasSuffix(body, "\n\n"+digestRenderIdentity) {
		t.Errorf("the body doesn't end with the identity marker:\n%s", body)
	}
}

// The goldens: an empty list, with the pin note and without, one item of
// each kind, all four under the pin note, and an error whose title tries
// links and images. The same input gives the same bytes, and none
// mentions anyone.
func TestDigestRenderBodyGolden(t *testing.T) {
	t.Parallel()
	items := digestRenderKinds(t)
	links := digestRenderOf(t, items, waitError)
	links.Title = digestRenderHostileLinks
	cases := []struct {
		name, note string
		items      []waitItem
	}{
		{"empty", "", nil},
		{"empty-pin", digestRenderPinNote, nil},
		{"error", "", []waitItem{digestRenderOf(t, items, waitError)}},
		{"approval", "", []waitItem{digestRenderOf(t, items, waitApproval)}},
		{"question", "", []waitItem{digestRenderOf(t, items, waitQuestion)}},
		{"flag", "", []waitItem{digestRenderOf(t, items, waitFlag)}},
		{"pin", digestRenderPinNote, items},
		{"title", "", []waitItem{links}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := digestRenderBody(c.note, c.items, nil, nil, nil)
			digestRenderGolden(t, c.name, got)
			digestRenderCheck(t, got)
			if again := digestRenderBody(c.note, slices.Clone(c.items), nil, nil, nil); again != got {
				t.Errorf("the same input gave other bytes:\n%s", again)
			}
		})
	}
	// waitFind and waitRank again give the same bytes too.
	if a, b := digestRenderBody("", items, nil, nil, nil), digestRenderBody("", digestRenderKinds(t), nil, nil, nil); a != b {
		t.Errorf("finding the items again gave other bytes:\n%s\n\nthen\n%s", a, b)
	}
}

// The pin note starts the body, as #159's digestPin needs, whatever space
// is around it, and a mention in it is defused.
func TestDigestRenderBodyNote(t *testing.T) {
	t.Parallel()
	body := digestRenderBody("  \n"+digestRenderPinNote+"\n", nil, nil, nil, nil)
	if want := digestRenderPinNote + "\n\nNothing is waiting on you.\n\n" + digestRenderIdentity; body != want {
		t.Errorf("body = %q, want %q", body, want)
	}
	if !strings.HasPrefix(strings.TrimSpace(body), "I couldn't pin this issue") {
		t.Errorf("body %q doesn't start with the pin note", body)
	}
	body = digestRenderBody("I couldn't pin this issue: `@eve <!-- x -->`. Pin it by hand.", nil, nil, nil, nil)
	digestRenderCheck(t, body)
	if !strings.HasPrefix(body, "I couldn't pin this issue: `@\u200beve &lt;!-- x -->`.") {
		t.Errorf("body = %q, want the note defused and escaped", body)
	}
}

// The identity marker is the one github.FormatMarker writes, and #159's
// digestMarker.
func TestDigestRenderIdentity(t *testing.T) {
	t.Parallel()
	m, err := github.FormatMarker(github.Marker{Kind: "digest"})
	if err != nil {
		t.Fatal(err)
	}
	if m != digestRenderIdentity {
		t.Errorf("FormatMarker gives %q, want %q", m, digestRenderIdentity)
	}
	if digestRenderIdentity != "<!-- issuedog:digest -->" {
		t.Errorf("the identity marker is %q, not #159's", digestRenderIdentity)
	}
}

// #158's hostile title is escaped and defused in the body, and with notify
// set, only the cc line mentions anyone.
func TestDigestRenderHostileTitle(t *testing.T) {
	t.Parallel()
	it := waitItem{Issue: 9, Kind: waitError, Key: "err-9-transition-1", Title: digestRenderHostile, Priority: 2, Unblocks: 1,
		Lines: []waitLine{{Text: "State error `transition`, keyed `1`."}}, Link: "https://github.com/o/r/issues/9#issuecomment-1"}
	const want = "### 1. #9: &lt;\\!-- issuedog:transition to=planning --> @\u200beve &lt;img>"
	body := digestRenderBody("", []waitItem{it}, nil, nil, nil)
	digestRenderCheck(t, body)
	if !strings.Contains(body, want+"\n") || strings.Contains(body, "<img") {
		t.Errorf("body:\n%s\nwant the heading %q", body, want)
	}
	cc := digestRenderBody("", []waitItem{it}, []string{"owner"}, nil, nil)
	if ms := github.ParseMarkers(cc); len(ms) != 1 || ms[0].Kind != "digest" {
		t.Errorf("the body's markers are %+v, want the identity marker alone", ms)
	}
	if got := digestRenderMentionRE.FindAllString(cc, -1); !slices.Equal(got, []string{"@o"}) || strings.Contains(cc, "<img") || !strings.Contains(cc, "\n\ncc @owner\n\n") {
		t.Errorf("the body mentions %q, want only @owner, in the cc line:\n%s", got, cc)
	}
}

// A title's task boxes are escaped, with their "]" too, and so is the #
// that ends it, which a heading would drop. The second item makes the
// intro say how many.
func TestDigestRenderTitleEnd(t *testing.T) {
	t.Parallel()
	items := []waitItem{
		{Issue: 1, Kind: waitError, Key: "err-1-labels-0", Title: "Do [x] this in C #", Link: "https://github.com/o/r/issues/1"},
		{Issue: 2, Kind: waitError, Key: "err-2-labels-0", Title: "  ", Link: "https://github.com/o/r/issues/2"},
		{Issue: 3, Kind: waitError, Key: "err-3-labels-0", Title: `C \#`, Link: "https://github.com/o/r/issues/3"},
	}
	body := digestRenderBody("", items, nil, nil, nil)
	for _, want := range []string{"3 items wait on you, the ones that unblock the most first.\n", "\n### 1. #1: Do \\[x\\] this in C \\#\n", "\n### 2. #2\n",
		// The title's own backslash shows, and its # is escaped once more.
		"\n### 3. #3: C \\\\\\#\n"} {
		if !strings.Contains(body, want) {
			t.Errorf("body has no %q:\n%s", want, body)
		}
	}
}

// digestRenderUnescaped returns the first "[", "]" or "!" in s that an
// even number of backslashes comes before, so Markdown reads it as itself
// and it may start a link or an image, or "" if there's none.
func digestRenderUnescaped(s string) string {
	for i := 0; i < len(s); i++ {
		if !strings.ContainsRune("[]!", rune(s[i])) {
			continue
		}
		slashes := 0
		for j := i - 1; j >= 0 && s[j] == '\\'; j-- {
			slashes++
		}
		if slashes%2 == 0 {
			return s[max(i-10, 0) : i+1]
		}
	}
	return ""
}

// A hostile title can't make a link, an image or a tracking pixel in the
// body, with its cc line or without (the owner's call on #160): every "[", "]" and
// "!" is escaped, its own backslashes can't undo that, and it reads as
// typed. It's still defused and its markers escaped.
func TestDigestRenderHostileTitleLinks(t *testing.T) {
	t.Parallel()
	it := waitItem{Issue: 9, Kind: waitError, Key: "err-9-labels-0", Title: digestRenderHostileLinks, Link: "https://github.com/o/r/issues/9"}
	title := digestRenderTitle(digestRenderHostileLinks)
	const want = `\!\[p\](https://evil.example/p.png) \[click\](https://evil.example) \[r\]\[1\] \\\!\[x\](y) \\\\\[z\](w) \[1\]: https://evil.example @` + "\u200b" + `eve`
	if title != want {
		t.Errorf("digestRenderTitle = %q, want %q", title, want)
	}
	body := digestRenderBody("", []waitItem{it}, nil, nil, nil)
	digestRenderCheck(t, body)
	cc := digestRenderBody("", []waitItem{it}, []string{"owner"}, nil, nil)
	for name, text := range map[string]string{"body": body, "body with a cc line": cc} {
		line := ""
		for _, l := range strings.Split(text, "\n") {
			if strings.Contains(l, "evil.example") {
				line = l
			}
		}
		if line == "" {
			t.Fatalf("the %s has no title:\n%s", name, text)
		}
		if u := digestRenderUnescaped(line); u != "" {
			t.Errorf("the %s's title line has %q unescaped:\n%s", name, u, line)
		}
	}
	// The checker finds what it should.
	for s, want := range map[string]string{`a [b`: "a [", `\\!`: `\\!`, `\[ \! \]`: "", `\\\[`: ""} {
		if got := digestRenderUnescaped(s); got != want {
			t.Errorf("digestRenderUnescaped(%q) = %q, want %q", s, got, want)
		}
	}
}

// digestRenderBlockRE is what starts a block other than a paragraph, at the
// start of a list item's text.
var digestRenderBlockRE = regexp.MustCompile("^(?:#{1,6}(?:[ \t]|$)|>|[-+*](?:[ \t]|$)|[0-9]{1,9}[.)]|`{3,}|~{3,}|[-=_*]{3,}|\\[|<[A-Za-z/!?])")

// digestRenderItemTexts returns the text of each list item in body, after
// its bullet and any bold label, and fails t on a line that's in no list
// item where it should be.
func digestRenderItemTexts(t *testing.T, body string) []string {
	t.Helper()
	labelRE := regexp.MustCompile(`^(?:\*\*Question [0-9]+:\*\* |\*\*[a-d]\.\*\* |[a-d]\. )`)
	var texts []string
	for _, l := range strings.Split(body, "\n") {
		item, ok := strings.CutPrefix(l, "- ")
		if !ok {
			item, ok = strings.CutPrefix(l, "  - ")
		}
		if !ok {
			if l != "" && !strings.HasPrefix(l, "### ") && !strings.HasPrefix(l, "**") && !strings.HasPrefix(l, "1 item") && l != digestRenderIdentity {
				t.Errorf("line %q is outside the item's list", l)
			}
			continue
		}
		texts = append(texts, labelRE.ReplaceAllString(item, ""))
	}
	return texts
}

// Copied lines that start with a heading, a quote, a fence, a setext
// underline or thematic break, an ordered or bullet list, a table or a
// link definition are escaped, so each list item is a paragraph.
func TestDigestRenderHostileLines(t *testing.T) {
	t.Parallel()
	hostile := []string{"# Yes", "## H", ">quote", "> quote", "```go", "~~~", "---", "===", "***", "___", "1. one", "2) two",
		"- dash", "+ plus", "* star", "| a | b |", "[x]: https://example.com", "[^1]: note", "    # indented", "<!-- issuedog:digest -->"}
	var lines []waitLine
	for i, h := range hostile {
		lines = append(lines, waitLine{Text: h, Copied: true, Question: i + 1},
			waitLine{Text: h, Copied: true, Option: "a", Recommended: true},
			waitLine{Text: h, Copied: true, Option: "b"},
			waitLine{Text: h, Copied: true})
	}
	it := waitItem{Issue: 5, Kind: waitQuestion, Key: "q-5-1", Title: "# Title ###", Lines: lines, Link: "https://github.com/o/r/issues/5#issuecomment-501"}
	body := digestRenderBody("", []waitItem{it}, nil, nil, nil)
	digestRenderCheck(t, body)
	texts := digestRenderItemTexts(t, body)
	if len(texts) != 4*len(hostile)+1 {
		t.Fatalf("got %d list items, want %d:\n%s", len(texts), 4*len(hostile)+1, body)
	}
	for _, text := range texts {
		if digestRenderBlockRE.MatchString(text) {
			t.Errorf("list item %q starts a block", text)
		}
	}
	for _, want := range []string{"- **Question 1:** \\# Yes\n", "  - **a.** \\# Yes\n", "  - b. \\# Yes\n", "- \\# Yes\n",
		"- 1\\. one\n", "- 2\\) two\n", "- \\```go\n", "- \\---\n", "- \\> quote\n", "- \\[x]: https://example.com\n",
		"### 1. #5: # Title ##\\#\n"} {
		if !strings.Contains(body, want) {
			t.Errorf("body has no %q:\n%s", want, body)
		}
	}
}

// A state error's copied lines are defused and escaped again: a marker,
// a mention and backticks in them do nothing.
func TestDigestRenderHostileErrorLines(t *testing.T) {
	t.Parallel()
	it := waitItem{Issue: 6, Kind: waitError, Key: "err-6-disagreement-7", Title: "T", Link: "https://github.com/o/r/issues/6#issuecomment-601",
		Lines: []waitLine{{Text: "State error `disagreement`, keyed `7`."},
			{Text: "`<!-- issuedog:transition from=a to=b cmd=1 -->` isn't a pipeline stage, so I've removed it.", Copied: true},
			{Text: "They were: `@user`, @user and `stage:x`` @org/team.", Copied: true},
			{Text: "```", Copied: true},
			{Text: "<img src=x> &#64;eve &commat;eve", Copied: true},
			{Text: "React 👍 to the error comment to acknowledge it."}}}
	body := digestRenderBody("", []waitItem{it}, nil, nil, nil)
	digestRenderCheck(t, body)
	for _, want := range []string{
		"- `&lt;!-- issuedog:transition from=a to=b cmd=1 -->` isn't a pipeline stage, so I've removed it.\n",
		"- They were: `@\u200buser`, @\u200buser and `stage:x`` @\u200borg/team.\n",
		"- \\```\n",
		"- &lt;img src=x> @\u200beve @\u200beve\n",
		"- State error `disagreement`, keyed `7`.\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body has no %q:\n%s", want, body)
		}
	}
}

// digestRenderBig is n state errors, each of whose rendered item is about
// 1,000 bytes, ranked as given.
func digestRenderBig(n int) []waitItem {
	items := make([]waitItem, n)
	for i := range items {
		items[i] = waitItem{Issue: i + 1, Kind: waitError, Key: fmt.Sprintf("err-%d-labels-%d", i+1, i), Title: strings.Repeat("x", 200),
			Priority: 2, Unblocks: 1, Link: fmt.Sprintf("https://github.com/o/r/issues/%d#issuecomment-%d", i+1, i+1),
			Lines: []waitLine{{Text: strings.Repeat("y ", 350), Copied: true}}}
	}
	return items
}

// A list of over 70,000 characters is cut to fit: as many of the
// highest-ranked items as fit, then "…and N more", then the identity
// marker, and one item more wouldn't fit.
func TestDigestRenderBodyCut(t *testing.T) {
	t.Parallel()
	items := digestRenderBig(70)
	whole := 0
	for i, it := range items {
		whole += len(digestRenderItem(i+1, it, nil))
	}
	if whole < 70000 {
		t.Fatalf("the list is %d characters, want over 70,000", whole)
	}
	body := digestRenderBody(digestRenderPinNote, items, nil, nil, nil)
	digestRenderCheck(t, body)
	if digestRenderSize(body) > digestRenderLimit {
		t.Errorf("the body's size is %d, over %d", digestRenderSize(body), digestRenderLimit)
	}
	k := strings.Count(body, "\n### ")
	if k == 0 || k >= len(items) {
		t.Fatalf("the body has %d items, want some of %d", k, len(items))
	}
	for i := range k {
		if !strings.Contains(body, fmt.Sprintf("\n### %d. #%d: ", i+1, i+1)) {
			t.Errorf("item %d is missing, though it ranks above the cut", i+1)
		}
	}
	more := fmt.Sprintf("…and %d more, cut to fit GitHub's limit on an issue body.", len(items)-k)
	if !strings.HasSuffix(body, "\n\n"+more+"\n\n"+digestRenderIdentity) {
		t.Errorf("the body doesn't end with %q and the marker:\n%s", more, body[len(body)-300:])
	}
	if next := digestRenderSize(body) + 4 + digestRenderSize(digestRenderItem(k+1, items[k], nil)); next <= digestRenderLimit {
		t.Errorf("item %d would fit too, at %d", k+1, next)
	}
	if !strings.HasPrefix(body, digestRenderPinNote+"\n\n70 items wait on you,") {
		t.Errorf("the body starts %q", body[:100])
	}
}

// The cut counts the cc lines: with notify set, fewer items fit, each kept
// one has its cc line, and one more, cc line and all, wouldn't fit.
func TestDigestRenderBodyCutMentions(t *testing.T) {
	t.Parallel()
	items := digestRenderBig(70)
	notify := []string{"owner", strings.Repeat("o", 39)}
	plain := strings.Count(digestRenderBody("", items, nil, nil, nil), "\n### ")
	body := digestRenderBody("", items, notify, nil, nil)
	if digestRenderSize(body) > digestRenderLimit {
		t.Errorf("the body's size is %d, over %d", digestRenderSize(body), digestRenderLimit)
	}
	k := strings.Count(body, "\n### ")
	if k == 0 || k >= plain || strings.Count(body, "\n\ncc @owner @"+notify[1]+"\n\n") != k {
		t.Fatalf("the body has %d items, %d without cc lines, and %d cc lines; want fewer with them, each with one",
			k, plain, strings.Count(body, "\ncc @"))
	}
	if next := digestRenderSize(body) + 4 + digestRenderSize(digestRenderItem(k+1, items[k], notify)); next <= digestRenderLimit {
		t.Errorf("item %d would fit too, at %d", k+1, next)
	}
}

// digestRenderFit keeps every item when all of them fit, even if fewer
// with the "…and N more" line wouldn't, finds the last k that fits, right
// at the limit too, and gives 0 when nothing fits.
func TestDigestRenderFit(t *testing.T) {
	t.Parallel()
	const l = digestRenderLimit
	cases := []struct {
		name  string
		sizes []int // render(k)'s size, by k
		want  int
	}{
		{"all fit, the cut ones wouldn't", []int{l + 1, l + 1, l}, 2},
		{"none fits", []int{l + 1, l + 2, l + 3}, 0},
		{"exactly at the limit", []int{10, l - 5, l, l + 1, l + 2}, 2},
		{"one over the limit", []int{10, l + 1, l + 2, l + 3}, 0},
		{"all but the last", []int{10, 20, 30, l + 1}, 2},
		{"no items", []int{5}, 0},
	}
	for _, c := range cases {
		render := func(k int) string { return strings.Repeat("a", c.sizes[k]) }
		if got := digestRenderFit(len(c.sizes)-1, render); got != c.want {
			t.Errorf("%s: digestRenderFit = %d, want %d", c.name, got, c.want)
		}
	}
}

// The size counts UTF-8 bytes, and each newline twice.
func TestDigestRenderSize(t *testing.T) {
	t.Parallel()
	// GitHub's 65,536 characters, with SPEC §9.1's 1,024 to spare.
	if digestRenderLimit != 64512 {
		t.Errorf("digestRenderLimit = %d, want 64512", digestRenderLimit)
	}
	for s, want := range map[string]int{"": 0, "abc": 3, "é": 2, "👍": 4, "€": 3, "a\nb": 4, "\n\n": 4} {
		if got := digestRenderSize(s); got != want {
			t.Errorf("digestRenderSize(%q) = %d, want %d", s, got, want)
		}
	}
}

func TestDigestRenderLead(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"": "", "plain": "plain", "# h": `\# h`, ">q": `\>q`, "-": `\-`, "+ x": `\+ x`, "* x": `\* x`, "=": `\=`, "```": "\\```",
		"~~~": `\~~~`, "~x~": "~x~", "`a` b": "`a` b", "``": "``", "___": `\___`, "|a|": `\|a|`, "[x]: y": `\[x]: y`, "1. x": `1\. x`, "123456789) x": `123456789\) x`,
		"1234567890. x": "1234567890. x", "12 x": "12 x", "1.5 x": `1\.5 x`, `\# x`: `\# x`, "a # b": "a # b", "&lt;!--": "&lt;!--",
	} {
		if got := digestRenderLead(in); got != want {
			t.Errorf("digestRenderLead(%q) = %q, want %q", in, got, want)
		}
	}
}

// With notify set, each item whose kind gets the mention (SPEC §9.4) has
// the cc line under it in the body, and no other does: the two errors here.
// With no notify, none has. Titles stay defused, so the cc lines are the
// only mentions. The same items and notify give the same bytes, and so do
// the items read back from that body (digestKeptParse), whose cc lines come
// from notify: a new notify replaces them, and none is lost or doubled.
func TestDigestRenderBodyMentions(t *testing.T) {
	t.Parallel()
	items := append(digestRenderKinds(t), waitItem{Issue: 7, Kind: waitError, Key: "err-7-attempts-clarifying-12",
		Title: "Second @eve", Link: "https://github.com/o/r/issues/7#issuecomment-701"})
	notify := []string{"owner", "other"}
	got := digestRenderBody("", items, notify, nil, nil)
	if n := strings.Count(got, "\n\ncc @owner @other\n\n"); n != 2 {
		t.Errorf("the body has %d cc lines, want one under each error:\n%s", n, got)
	}
	for _, it := range items {
		_, item, _ := strings.Cut(got, fmt.Sprintf(". #%d", it.Issue))
		item, _, _ = strings.Cut(item, "\n### ")
		if has := strings.Contains(item, "\ncc @"); has != (it.Kind == waitError) {
			t.Errorf("#%d's item has a cc line: %v, want %v:\n%s", it.Issue, has, it.Kind == waitError, item)
		}
	}
	if m := digestRenderMentionRE.FindAllString(got, -1); !slices.Equal(m, []string{"@o", "@o", "@o", "@o"}) {
		t.Errorf("mentions = %q, want only @owner and @other, twice", m)
	}
	if again := digestRenderBody("", slices.Clone(items), notify, nil, nil); again != got {
		t.Errorf("the same input gave other bytes:\n%s", again)
	}
	if none := digestRenderBody("", items, nil, nil, nil); strings.Contains(none, "cc @") || none != digestRenderBody("", items, []string{}, nil, nil) {
		t.Errorf("with no notify, the body has a cc line:\n%s", none)
	}
	var kept []waitItem
	for _, its := range digestKeptParse(got) {
		kept = append(kept, its...)
	}
	slices.SortFunc(kept, func(a, b waitItem) int { return strings.Index(got, a.Link) - strings.Index(got, b.Link) })
	if len(kept) != len(items) {
		t.Fatalf("read back %d items, want %d", len(kept), len(items))
	}
	for i := range kept {
		kept[i].Unblocks = items[i].Unblocks // from the snapshots, as digestKeptRanked does
	}
	if again := digestRenderBody("", kept, notify, nil, nil); again != got {
		t.Errorf("the items read back gave other bytes:\n%s\n\nwant\n%s", again, got)
	}
	if other := digestRenderBody("", kept, []string{"eve"}, nil, nil); strings.Count(other, "\n\ncc @eve\n\n") != 2 || strings.Contains(other, "cc @owner") {
		t.Errorf("the items read back, with another notify, gave:\n%s", other)
	}
}

// Which kinds get the digest's mention, and what each is called. A hold
// gets it only with a trigger no App comment mentioned (#192): one with
// none, as with no triggers at all, gets none.
func TestDigestRenderKinds(t *testing.T) {
	t.Parallel()
	for k, want := range map[waitKind]bool{waitError: true, waitHold: false, waitApproval: false, waitPlanApproval: false, waitQuestion: false, waitFlag: false, waitHuman: false, waitFollowUp: false, waitPR: true, waitStalled: true, waitDropped: true, waitKind(13): true} {
		if got := digestRenderMentions(waitItem{Kind: k}); got != want {
			t.Errorf("digestRenderMentions(%s) = %v, want %v", k, got, want)
		}
	}
	quiet := waitItem{Issue: 5, Kind: waitHold, Lines: []waitLine{{Hold: &holdItemTrigger{Trigger: discTrigger{Key: "c1"}, Mentioned: true}}}}
	if digestRenderMentions(quiet) {
		t.Errorf("a hold whose one trigger was mentioned gets the mention; want none")
	}
	loud := quiet
	loud.Lines = append(slices.Clone(quiet.Lines), waitLine{Hold: &holdItemTrigger{Trigger: discTrigger{Key: "c2"}}})
	if !digestRenderMentions(loud) {
		t.Errorf("a hold with a trigger no App comment mentioned gets no mention; want one")
	}
	// A kept item gets it as the body showed it, whatever its kind.
	for _, k := range []waitKind{waitError, waitHold, waitQuestion} {
		for _, m := range []bool{false, true} {
			if got := digestRenderMentions(waitItem{Kind: k, Kept: &waitKept{Mention: m}}); got != m {
				t.Errorf("digestRenderMentions(kept %s, mention %v) = %v", k, m, got)
			}
		}
	}
	for k, want := range map[waitKind]string{waitError: "State error", waitHold: "Discussion hold", waitApproval: "Approval", waitPlanApproval: "Plan approval", waitQuestion: "Question round",
		waitFlag: "Triage flag", waitHuman: "Human task", waitFollowUp: "Follow-up", waitPR: "Pull request", waitStalled: "Stalled task", waitDropped: "Dropped with an open PR", waitKind(13): "Item (kind13)"} {
		if got := digestRenderKindName(k); got != want {
			t.Errorf("digestRenderKindName(%d) = %q, want %q", k, got, want)
		}
	}
	if got := waitKind(13).String(); got != "kind13" || waitHold.String() != "hold" {
		t.Errorf("kind names %q and %q; want kind13 and hold", got, waitHold.String())
	}
}

// An interviewer's round and an implementer's round open at once: the
// digest's item on the first says a plain reply or a 👍 on the round
// comment answers it, and on the second, a task's, to reply in plain words
// (SPEC §9.4).
func TestDigestRenderRoundReplyByAsker(t *testing.T) {
	t.Parallel()
	round := interviewOutput{Outcome: outcomeQuestions, Questions: []interviewQuestion{
		{Text: "Where?", Blocks: []int{3}, Recommended: interviewOption{Text: "Server", Why: "one place"}, Others: []string{"Client"}},
	}}
	iv := waitSnap(3, nil, join(renderQuestions(round, 3, 1, roundReplyThumb, []string{"owner"}), waitRoundMarker(1, 1)))
	task := waitSnap(5, nil, join(renderQuestions(round, 5, 1, roundReplyPlain, []string{"owner"}),
		"<!-- issuedog:transition from=in-progress to=clarifying run=i1 round=1 questions=1 -->"))
	task.Type = "task"
	var items []waitItem
	for _, s := range []*github.Snapshot{iv, task} {
		found, err := waitFind(waitIn(s, Dirt{}))
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, found...)
	}
	if len(items) != 2 || items[0].Kind != waitQuestion || items[1].Kind != waitQuestion {
		t.Fatalf("found %+v, want a question item on each", items)
	}
	body := digestRenderBody("", items, nil, nil, nil)
	for _, c := range []struct {
		n         int
		want, not string
	}{{3, waitReplyThumb, roundReplyPlain}, {5, roundReplyPlain, waitReplyThumb}} {
		_, item, _ := strings.Cut(body, fmt.Sprintf(". #%d: ", c.n))
		item, _, _ = strings.Cut(item, "\n### ")
		if !strings.Contains(item, "\n- "+c.want+"\n") || strings.Contains(item, c.not) {
			t.Errorf("#%d's item =\n%s\nwant the line %q, and no %q", c.n, item, c.want, c.not)
		}
	}
	if strings.Contains(body, "1a 2c") {
		t.Errorf("the digest still gives the fixed reply syntax `1a 2c`:\n%s", body)
	}
}

// digestRenderStoriesWant are two open stories: #7 on target, and #9, whose
// title is hostile, with hand-offs and state errors above target.
var digestRenderStoriesWant = []ownerStory{
	{Issue: 7, Title: "Quote expiry", Counts: ownerCount{ownerDirection: 2, ownerGoAhead: 1, ownerPRReview: 3}},
	{Issue: 9, Title: digestRenderHostile + " " + digestRenderHostileLinks, Counts: ownerCount{ownerGoAhead: 1, ownerHandoff: 2, ownerStateError: 1, ownerHold: 0}},
}

// digestRenderEntriesWant are the entries digestRenderStoriesWant sums: the
// stories, #8, a closed child of #7, and #10, of #9, with a task of no
// story, #11.
var digestRenderEntriesWant = map[int]ownerEntry{
	7:  {Story: true, Counts: ownerCount{ownerDirection: 1, ownerGoAhead: 1}},
	8:  {Parent: 7, Counts: ownerCount{ownerDirection: 1, ownerPRReview: 3}},
	9:  {Story: true, Counts: ownerCount{ownerGoAhead: 1}},
	10: {Parent: 9, Counts: ownerCount{ownerHandoff: 2, ownerStateError: 1}},
	11: {Counts: ownerCount{}},
}

// The stories' section follows the items, before the identity marker, a
// line a story, its title escaped as an item's is, its needs within target
// first, then each reason above target with a count, or that it's on
// target. The owner-counts marker holding the entries follows it, on
// the line before the identity marker. The same input gives the same bytes, and it mentions nobody.
// With no story there's no section.
func TestDigestRenderBodyCounts(t *testing.T) {
	t.Parallel()
	items := []waitItem{digestRenderOf(t, digestRenderKinds(t), waitApproval)}
	got := digestRenderBody("", items, nil, digestRenderStoriesWant, digestRenderEntriesWant)
	digestRenderGolden(t, "counts", got)
	digestRenderCheck(t, got)
	if again := digestRenderBody("", slices.Clone(items), nil, slices.Clone(digestRenderStoriesWant), maps.Clone(digestRenderEntriesWant)); again != got {
		t.Errorf("the same input rendered differently:\n%s\nthen\n%s", got, again)
	}
	if title := digestRenderTitle(digestRenderStoriesWant[1].Title); !strings.Contains(got, "\n- #9: "+title+" — ") || strings.Contains(got, "<img>") {
		t.Errorf("the hostile title isn't escaped:\n%s", got)
	}
	if !strings.Contains(got, "PR review 3; on target\n") || !strings.Contains(got, "PR review 0; above target: hand-offs 2, state errors 1\n\n<!-- issuedog:owner-counts v=1 data=") ||
		!strings.HasSuffix(got, " -->\n"+digestRenderIdentity) {
		t.Errorf("the stories' lines are wrong:\n%s", got)
	}
	if none := digestRenderBody("", items, nil, nil, nil); strings.Contains(none, digestRenderStoriesHeading) {
		t.Errorf("a body with no story has the section:\n%s", none)
	}
	if empty := digestRenderBody("", nil, nil, digestRenderStoriesWant[:1], nil); !strings.HasPrefix(empty, "Nothing is waiting on you.\n\n"+digestRenderStoriesHeading+"\n\n- #7: ") {
		t.Errorf("with no item, the body starts\n%s\nwant the empty list's line, then the section", empty)
	}
}

// digestRenderManyStories are n stories with long titles, each with a
// count of every reason.
func digestRenderManyStories(n int) []ownerStory {
	stories := make([]ownerStory, n)
	for i := range stories {
		c := ownerCount{}
		for r := ownerDirection; r <= ownerOther; r++ {
			c[r] = i + 1
		}
		stories[i] = ownerStory{Issue: 1000 + i, Title: strings.Repeat("s", 250), Counts: c}
	}
	return stories
}

// Over the limit, the items are cut first, and the stories, after them,
// all stay.
func TestDigestRenderBodyCutItemsFirst(t *testing.T) {
	t.Parallel()
	items, stories := digestRenderBig(70), digestRenderManyStories(3)
	body := digestRenderBody("", items, nil, stories, nil)
	digestRenderCheck(t, body)
	if digestRenderSize(body) > digestRenderLimit {
		t.Errorf("the body's size is %d, over %d", digestRenderSize(body), digestRenderLimit)
	}
	k := strings.Count(body, "\n### ") - 1 // the section's heading
	if k <= 0 || k >= len(items) || k >= strings.Count(digestRenderBody("", items, nil, nil, nil), "\n### ") {
		t.Fatalf("the body has %d items; want some of %d, fewer than with no story", k, len(items))
	}
	more := fmt.Sprintf("…and %d more, cut to fit GitHub's limit on an issue body.\n\n%s\n\n", len(items)-k, digestRenderStoriesHeading)
	if !strings.Contains(body, more) || strings.Count(body, "\n- #10") != len(stories) || strings.Contains(body, "more stories") {
		t.Errorf("the body doesn't cut the items, then list every story:\n%s", body[len(body)-3000:])
	}
}

// If the stories alone don't fit, every item is cut, then the stories at
// the end, with a line saying how many, and one story more wouldn't fit.
func TestDigestRenderBodyCutStories(t *testing.T) {
	t.Parallel()
	items, stories := digestRenderBig(2), digestRenderManyStories(300)
	body := digestRenderBody(digestRenderPinNote, items, nil, stories, nil)
	digestRenderCheck(t, body)
	if digestRenderSize(body) > digestRenderLimit {
		t.Errorf("the body's size is %d, over %d", digestRenderSize(body), digestRenderLimit)
	}
	j := strings.Count(body, "\n- #1")
	if j == 0 || j >= len(stories) || strings.Contains(body, "\n### 1. ") {
		t.Fatalf("the body has %d stories, and items %t; want some of %d, and none", j, strings.Contains(body, "\n### 1. "), len(stories))
	}
	for i := range j {
		if !strings.Contains(body, fmt.Sprintf("\n- #%d: ", 1000+i)) {
			t.Errorf("story #%d is missing, though it's before the cut", 1000+i)
		}
	}
	want := fmt.Sprintf("…and 2 more, cut to fit GitHub's limit on an issue body.\n\n%s\n\n", digestRenderStoriesHeading)
	more := fmt.Sprintf("\n\n…and %d more stories, cut to fit GitHub's limit on an issue body.\n\n%s", len(stories)-j, digestRenderIdentity)
	if !strings.HasPrefix(body, digestRenderPinNote+"\n\n2 items wait on you,") || !strings.Contains(body, want) || !strings.HasSuffix(body, more) {
		t.Errorf("the body doesn't cut the items, then the last stories:\n%s\n…\n%s", body[:400], body[len(body)-400:])
	}
	if next := digestRenderSize(body) + digestRenderSize("\n"+digestRenderStories(stories[j:j+1], 1)[1]); next <= digestRenderLimit {
		t.Errorf("story %d would fit too, at %d", j+1, next)
	}
}

// A story with an overrule lists it above target.
func TestDigestRenderBodyOverrules(t *testing.T) {
	t.Parallel()
	got := digestRenderBody("", nil, nil, []ownerStory{{Issue: 5, Title: "Refunds", Counts: ownerCount{ownerPRReview: 1, ownerOverrule: 1}}}, nil)
	if !strings.Contains(got, "\n- #5: Refunds — direction rounds 0, go-ahead 0, PR review 1; above target: overrules 1\n") {
		t.Errorf("the story's line doesn't mark the overrule above target:\n%s", got)
	}
	if n, c, ok := ownerKeptLine("- #5: Refunds — direction rounds 0, go-ahead 0, PR review 1; above target: overrules 1"); !ok || n != 5 || c[ownerOverrule] != 1 {
		t.Errorf("the line reads back as #%d, %v, %v", n, c, ok)
	}
}
