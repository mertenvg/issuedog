package daemon

import (
	"strings"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file keeps an issue body's Original description section: the
// description as it was before the App rewrote it, quoted for reference,
// at the body's end, before its trailing marker lines. It's text the App
// didn't write, so it's escaped as agent text is, and never read as
// instructions.

// originalHeading is the section's heading, and originalSummary the line
// that says what it is.
const (
	originalHeading = "## Original description"
	originalSummary = "The description before issuedog rewrote it, kept for reference. issuedog never reads it as instructions."
)

// renderOriginal is text as the Original description section: the heading,
// then a collapsed details element with the summary line, then block(text)
// as a block quote. The heading is a second-level one so it ends the
// Decisions section above it (decisionsSection), which runs to the next
// "## " heading; a section with no heading of its own would be read as
// part of the Decisions section's tail, and a write of that section
// would drop it.
func renderOriginal(text string) string {
	lines := strings.Split(block(text), "\n")
	for len(lines) > 1 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	out := []string{originalHeading, "", "<details>", "<summary>" + originalSummary + "</summary>", ""}
	for _, l := range trimBlank(lines) {
		if strings.TrimSpace(l) == "" {
			out = append(out, ">")
			continue
		}
		out = append(out, "> "+l)
	}
	out = append(out, "", "</details>")
	return github.Escape(strings.Join(out, "\n"))
}

// trailingMarkers is where the trailing block of marker-only lines of all,
// a body's lines, starts: lines that are each one of the App's markers, or
// blank. It's len(all) when there's none.
func trailingMarkers(all []string) int {
	end := len(all)
	for i := len(all) - 1; i >= 0; i-- {
		t := strings.TrimSpace(all[i])
		if t == "" {
			continue
		}
		if !strings.HasPrefix(t, "<!-- issuedog:") || !strings.HasSuffix(t, "-->") {
			break
		}
		end = i
	}
	return end
}

// originalAt is the index of the last line of all[:end] that is
// originalHeading at a line's start outside a column-0 fence, or -1.
func originalAt(all []string, end int) int {
	at, fence := -1, ""
	for i := 0; i < end; i++ {
		line := all[i]
		switch {
		case fence != "":
			if closesFence(line, fence) {
				fence = ""
			}
		case fenceRE.MatchString(line):
			m := fenceRE.FindStringSubmatch(line)
			fence = m[1] + m[2]
		case strings.TrimRight(line, " \t") == originalHeading:
			at = i
		}
	}
	return at
}

// splitOriginal splits body around its Original description section: the
// last originalHeading outside a fence, up to the trailing block of
// marker-only lines. text is the section's quoted text, without its
// details lines and with one "> " stripped from each line, trimmed of
// blank lines; it's lenient, so a person's edit that drops the details
// lines or a quote prefix keeps the text. rest is the body above the
// heading, trimmed of trailing blank lines, then the trailing marker
// lines after a blank line. Line endings are made "\n".
func splitOriginal(body string) (rest, text string, ok bool) {
	all := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(body), "\n")
	end := trailingMarkers(all)
	at := originalAt(all, end)
	if at < 0 {
		return body, "", false
	}
	var quoted []string
	for _, l := range all[at+1 : end] {
		t := strings.TrimSpace(l)
		if t == "<details>" || t == "</details>" || strings.HasPrefix(t, "<summary") && strings.HasSuffix(t, "</summary>") {
			continue
		}
		if s, cut := strings.CutPrefix(l, ">"); cut {
			l = strings.TrimPrefix(s, " ")
		}
		quoted = append(quoted, l)
	}
	for len(quoted) > 0 && strings.TrimSpace(quoted[0]) == "" {
		quoted = quoted[1:]
	}
	text = strings.Join(trimBlank(quoted), "\n")
	return joinBlocks(strings.Join(trimBlank(all[:at]), "\n"), strings.Join(all[end:], "\n")), text, true
}

// joinBlocks joins the non-empty of a and b with a blank line.
func joinBlocks(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n\n" + b
}

// originalOf is the text s's Original description section holds, or would
// hold if the App rewrote its body now: none for a body the App wrote; the
// section's text, below any dirty note, if there is one; none for a body
// the App rewrote, with its rewrite marker first, or escaped as a dirty
// note escapes it, which has no section; else the body below any dirty
// note, without a Decisions section made only of the App's numbered lines.
// Whitespace-only text is none.
func originalOf(s *github.Snapshot, appSlug string) (string, bool) {
	if state.IsApp(s.Author, appSlug) {
		return "", false
	}
	by, rest := noted(s.Body)
	rest = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(rest)
	if by != "" {
		// The note escapes the trailing marker lines, so they'd read as
		// the section's, or the body's, text.
		all := strings.Split(rest, "\n")
		end := len(all)
		for end > 0 {
			t := strings.TrimSpace(all[end-1])
			if t != "" && (!strings.HasPrefix(t, "&lt;!-- issuedog:") || !strings.HasSuffix(t, "-->")) {
				break
			}
			end--
		}
		rest = strings.Join(all[:end], "\n")
	}
	text, ok := "", false
	if _, text, ok = splitOriginal(rest); !ok {
		first, _, _ := strings.Cut(rest, "\n")
		if _, _, rewritten := state.ParseRewrite(rest); rewritten || strings.HasPrefix(first, "&lt;!-- issuedog:rewrite") {
			return "", false
		}
		text = withoutAppDecisions(rest)
	}
	if strings.TrimSpace(text) == "" {
		return "", false
	}
	return strings.TrimRight(strings.TrimLeft(text, "\n"), " \t\n"), true
}

// withoutAppDecisions is body without its Decisions section if every
// non-blank line of it, but its heading, is a bullet the App numbered
// (decisionNumRE), else body. body's line endings are "\n".
func withoutAppDecisions(body string) string {
	head, lines, tail, found := decisionsSection(body)
	if !found {
		return body
	}
	for _, l := range lines {
		if !decisionNumRE.MatchString(strings.TrimPrefix(l, "- ")) {
			return body
		}
	}
	if nonBlank(body) != nonBlank(strings.Join(head, "\n"))+nonBlank(tail)+1+len(lines) {
		return body // the section holds more than its bullets
	}
	return joinBlocks(strings.Join(head, "\n"), tail)
}

// nonBlank counts text's lines that aren't blank.
func nonBlank(text string) int {
	n := 0
	for _, l := range strings.Split(text, "\n") {
		if strings.TrimSpace(l) != "" {
			n++
		}
	}
	return n
}

// withOriginal is text with section, an Original description section
// (renderOriginal), inserted before its trailing block of marker-only
// lines after a blank line, or appended after one, so an origin marker
// stays the last line. An empty section leaves text as it is. A text with
// any \r\n line ending, as a human's edit may leave, comes back with \r\n
// ending every line, the section's too, and any other text with \n ending
// every line of the section, so its endings aren't mixed (#951).
func withOriginal(text, section string) string {
	if section == "" {
		return text
	}
	crlf := strings.Contains(text, "\r\n")
	all := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	end := trailingMarkers(all)
	head := strings.Join(trimBlank(all[:end]), "\n")
	out := joinBlocks(joinBlocks(head, strings.ReplaceAll(section, "\r\n", "\n")), strings.Join(all[end:], "\n"))
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out
}

// withoutOriginal is body without its Original description section
// (splitOriginal), or body as it is when it has none. Agents never follow
// the section, so their contexts leave it out.
func withoutOriginal(body string) string {
	if rest, _, ok := splitOriginal(body); ok {
		return rest
	}
	return body
}
