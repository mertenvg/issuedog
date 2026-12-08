package daemon

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/mertenvg/issuedog/internal/github"
)

// Rendering the digest (SPEC §9.4, "The body" and "Announcing new
// items"). It's pure, with no I/O:
//   - digestRenderBody is the digest's body: the pin note if there is one,
//     then every item in the order given, then how often each open story
//     needed the owner (digestRenderStories), then the owner-counts marker
//     and the identity marker last. The digest's pass (#160) ranks the
//     items with waitRank first.
//
// It's the same bytes for the same input: it holds no times,
// relative or not.
//
// Whose text is what (SPEC §5.1, "Embedded text"):
//   - an item's Title is raw, so it goes through text and github.Escape,
//     with its "[", "]", "!" and "\" escaped too, so it makes no Markdown
//     link, image or tracking pixel (digestRenderTitle, the owner's call
//     on #160). GitHub still autolinks a bare https://… or www.… in it,
//     and owner/repo#1 still makes a cross-reference, each showing its
//     whole target and loading nothing (SPEC §16, "Links in titles");
//   - a line the App copied from its own comment (waitLine.Copied) was only
//     made safe for the middle of a line, and a state error's lines were
//     escaped but never defused, so every copied line is inline'd and
//     escaped again, and then gets the line-start defences
//     (digestRenderLead), as it starts a list item here;
//   - a hold's trigger (waitLine.Hold) names logins and a rename's title,
//     which aren't the App's: logins go in code, defused, and the title
//     is escaped as an item's Title is (digestRenderHold);
//   - a pull request's title (waitLine.PR) isn't the App's either, as
//     anyone with write access may edit it, so it's escaped as an item's
//     Title is (digestRenderPR);
//   - a story's title (ownerStory.Title) is raw, so it's escaped as an
//     item's Title is (digestRenderStories);
//   - waiting.go's own lines, the pin note and the link are the App's.
//
// The body mentions nobody but in the cc line under an item that gets the
// mention (digestRenderItem): titles and copied lines are defused, and the
// pin note is defused too, which changes nothing in digestPinNote's
// (#159). GitHub notifies a mention an edit adds, not one already there.

// digestRenderIdentity is the digest's identity marker, as
// github.FormatMarker writes kind "digest" with no fields. It's the one
// constant for it: digest.go writes it through digestBody, and finds the
// digest by it (digestIdentity).
const digestRenderIdentity = "<!-- issuedog:digest -->"

// digestRenderLimit is what a body or comment may come to, by
// digestRenderSize: GitHub's 65,536 characters, with 1,024 to spare, as
// SPEC §9.1 keeps for the interviewer's texts.
const digestRenderLimit = 65536 - 1024

// digestRenderSize is how much s counts toward digestRenderLimit, counted
// so that it's never less than GitHub's count, however GitHub counts: its
// UTF-8 bytes, which are never fewer than its UTF-16 code units or its
// characters, plus one more for each "\n", in case it's stored as "\r\n".
func digestRenderSize(s string) int {
	return len(s) + strings.Count(s, "\n")
}

// digestRenderBody renders the digest's body (SPEC §9.4, "The body"): note,
// the pin note, at the top if it isn't "", as digestPin (#159) needs the body
// to start with it; then how many items wait, and each of items in the order
// given, with their cc lines (digestRenderItem). With no items it says
// "Nothing is waiting on you." Then, with any stories, how often each
// needed the owner (digestRenderStories); then, with any entries, the
// owner-counts marker holding them (digestRenderCounts), on the line
// before the identity marker, which is last. If the body, cc lines and
// all, would go over digestRenderLimit, the items at the end, the lowest
// ranked, are cut, and a line says how many; if it still would with no
// item, the stories at the end are cut, and a line says how many.
func digestRenderBody(note string, items []waitItem, notify []string, stories []ownerStory, entries map[int]ownerEntry) string {
	identity := digestRenderIdentity
	if counts := digestRenderCounts(entries); counts != "" {
		identity = counts + "\n" + identity
	}
	var head []string
	if note = strings.TrimSpace(note); note != "" {
		head = append(head, github.Escape(defuse(note)))
	}
	switch len(items) {
	case 0:
		head = append(head, "Nothing is waiting on you.")
	case 1:
		head = append(head, "1 item waits on you.")
	default:
		head = append(head, fmt.Sprintf("%d items wait on you, the ones that unblock the most first.", len(items)))
	}
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = digestRenderItem(i+1, it, notify)
	}
	render := func(k, j int) string {
		body := append(append([]string{}, head...), parts[:k]...)
		if k < len(items) {
			body = append(body, fmt.Sprintf("…and %d more, cut to fit GitHub's limit on an issue body.", len(items)-k))
		}
		body = append(body, digestRenderStories(stories, j)...)
		return strings.Join(append(body, identity), "\n\n")
	}
	k := digestRenderFit(len(items), func(k int) string { return render(k, len(stories)) })
	j := len(stories)
	if k == 0 {
		j = digestRenderFit(len(stories), func(j int) string { return render(0, j) })
	}
	return render(k, j)
}

// digestRenderCounts is the owner-counts marker holding entries
// (ownerCountsMarker), or "" with none. Entries whose JSON is over
// maxPlanData get none either: a start then reads each story's total back
// from its line alone (ownerKeptRead).
func digestRenderCounts(entries map[int]ownerEntry) string {
	if len(entries) == 0 {
		return ""
	}
	m, err := ownerCountsMarker(entries)
	if err != nil {
		return ""
	}
	s, err := github.FormatMarker(m)
	if err != nil {
		return ""
	}
	return s
}

// digestRenderStoriesHeading heads the section on how often each open story
// needed the owner. It's no item's heading, which has a rank and an issue
// (digestKeptParse).
const digestRenderStoriesHeading = "### How often you were needed, by story"

// digestRenderStories are the paragraphs of the section on how often each
// of the first j of stories needed the owner, in the order given (SPEC
// §9.4, "Counting the owner's interventions"): its heading, then a line
// for each story, then, for j below len(stories), a line saying how many
// more were cut. With no story there's no section. A story's line names
// it, its title escaped as an item's is (digestRenderTitle), then its
// direction rounds, go-ahead and PR review counts, the needs within
// target, then each reason with a count above 0 that's above target, or
// that it's on target when there's none.
func digestRenderStories(stories []ownerStory, j int) []string {
	if len(stories) == 0 {
		return nil
	}
	lines := make([]string, 0, j)
	for _, st := range stories[:j] {
		line := fmt.Sprintf("- #%d", st.Issue)
		if title := digestRenderTitle(st.Title); title != "" {
			line += ": " + title
		}
		c := st.Counts
		line += fmt.Sprintf(" — direction rounds %d, go-ahead %d, PR review %d", c[ownerDirection], c[ownerGoAhead], c[ownerPRReview])
		var above []string
		for _, r := range ownerAbove {
			if c[r] > 0 {
				above = append(above, fmt.Sprintf("%s %d", digestRenderReasonName(r), c[r]))
			}
		}
		if len(above) == 0 {
			line += "; on target"
		} else {
			line += "; above target: " + strings.Join(above, ", ")
		}
		lines = append(lines, line)
	}
	parts := []string{digestRenderStoriesHeading}
	if len(lines) > 0 {
		parts = append(parts, strings.Join(lines, "\n"))
	}
	if j < len(stories) {
		parts = append(parts, fmt.Sprintf("…and %d more stories, cut to fit GitHub's limit on an issue body.", len(stories)-j))
	}
	return parts
}

// digestRenderReasonName names reason r, one above target, as a story's
// line counts it.
func digestRenderReasonName(r ownerReason) string {
	switch r {
	case ownerHandoff:
		return "hand-offs"
	case ownerHold:
		return "holds"
	case ownerOverrule:
		return "overrules"
	case ownerStateError:
		return "state errors"
	}
	return r.String()
}

// digestRenderFit returns n if render(n) fits digestRenderLimit, and
// otherwise the largest k below n for which render(k) fits, or 0 if none
// does. render(k) is a text with the first k of n items, and, for k below
// n, a line saying how many more there are. Each item adds more than that
// line can lose in digits, so the size grows with k below n, and k is
// found by binary search.
func digestRenderFit(n int, render func(k int) string) int {
	if digestRenderSize(render(n)) <= digestRenderLimit {
		return n
	}
	return max(sort.Search(n, func(k int) bool { return digestRenderSize(render(k)) > digestRenderLimit })-1, 0)
}

// digestRenderItem renders it, ranked rank: a heading with its issue and
// escaped title, what it is, its lines as a list, with each question's
// options under it, the recommended one first and marked, and the link to
// answer at, then, if it gets the mention, notify's cc line, a paragraph of
// its own. An item read back from the digest's body (waitItem.Kept)
// keeps its title and lines as the body showed them, already escaped.
func digestRenderItem(rank int, it waitItem, notify []string) string {
	var cc []string
	if digestRenderMentions(it) {
		cc = ccLines(notify)
	}
	heading := fmt.Sprintf("### %d. #%d", rank, it.Issue)
	if k := it.Kept; k != nil {
		if k.Title != "" {
			heading += ": " + k.Title
		}
		lines := append(slices.Clone(k.Lines), digestKeptAnswer+it.Link)
		return strings.Join(append([]string{heading, digestRenderAbout(it), strings.Join(lines, "\n")}, cc...), "\n\n")
	}
	if title := digestRenderTitle(it.Title); title != "" {
		// A heading drops the #s that end it after a space, so an escaped
		// title keeps its last one.
		if strings.HasSuffix(title, "#") {
			title = title[:len(title)-1] + `\#`
		}
		heading += ": " + title
	}
	about := digestRenderAbout(it)
	var lines []string
	for _, l := range it.Lines {
		t := l.Text
		if l.Copied {
			t = digestRenderLead(digestRenderText(t))
		}
		switch {
		case l.Hold != nil:
			lines = append(lines, "- "+digestRenderHold(*l.Hold))
		case l.PR > 0:
			lines = append(lines, digestRenderPR(l.PR, l.Text))
		case l.Question > 0:
			lines = append(lines, fmt.Sprintf("- **Question %d:** %s", l.Question, t))
		case l.Option != "" && l.Recommended:
			// Its text says "(recommended)" too, as the comment does.
			lines = append(lines, fmt.Sprintf("  - **%s.** %s", l.Option, t))
		case l.Option != "":
			lines = append(lines, fmt.Sprintf("  - %s. %s", l.Option, t))
		default:
			lines = append(lines, "- "+t)
		}
	}
	lines = append(lines, digestKeptAnswer+it.Link)
	return strings.Join(append([]string{heading, about, strings.Join(lines, "\n")}, cc...), "\n\n")
}

// digestRenderAbout is the line under it's heading: its kind, priority
// and score.
func digestRenderAbout(it waitItem) string {
	about := fmt.Sprintf("**%s**, priority p%d", digestRenderKindName(it.Kind), it.Priority)
	if it.Unblocks > 0 {
		about += fmt.Sprintf(", unblocks %s (itself included)", waitCount(it.Unblocks, "open issue"))
	}
	return about
}

// digestRenderText is text the App didn't write, or copied from its own
// comment, made safe for the middle of a line: one line, its tags escaped,
// its mentions defused and its task boxes escaped (inline), then its
// markers escaped (SPEC §5.1). Both are the same again on text they
// already made safe, so App text copied as posted comes out unchanged.
func digestRenderText(s string) string {
	return github.Escape(inline(s))
}

// digestRenderTitle is an issue's raw title made safe for the middle of a
// line: one line, its tags escaped and its mentions defused (text), then
// each "[", "]" and "!" backslash-escaped, so a title makes no Markdown
// link, image or tracking pixel, and each "\" too, so none of those
// escapes can be undone, and the title reads as typed. Then its markers
// are escaped (SPEC §5.1). With every "[" escaped, no task box is left
// (escapeBoxes). A bare https://… or www.… still autolinks, and
// owner/repo#1 still makes a cross-reference: each shows its whole target
// and loads nothing (SPEC §16, "Links in titles").
func digestRenderTitle(s string) string {
	var b strings.Builder
	for _, r := range text(s) {
		if strings.ContainsRune(`\[]!`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return github.Escape(b.String())
}

// digestRenderOrderedRE starts an ordered list item.
var digestRenderOrderedRE = regexp.MustCompile(`^[0-9]{1,9}([.)])`)

// digestRenderLeadChars are the characters that may start a block when
// they start a list item's text: a heading, a block quote, a list item, a
// thematic break or setext underline, a table and a link reference or
// footnote definition. A fence is three backticks or tildes, but one
// backtick may start a code span, which an escape would break.
// digestRenderText already escapes the "<" of an HTML block.
const digestRenderLeadChars = "#>-+*=_|["

// digestRenderLead backslash-escapes what could make s, digestRenderText's
// output, start a block where it starts a list item's text, so it's always
// a paragraph: a first character in digestRenderLeadChars, a fence's
// first character, or an ordered list's "." or ")". Mid-line, an escaped
// character reads as itself.
func digestRenderLead(s string) string {
	if m := digestRenderOrderedRE.FindStringSubmatchIndex(s); m != nil {
		return s[:m[2]] + `\` + s[m[2]:]
	}
	if s != "" && strings.IndexByte(digestRenderLeadChars, s[0]) >= 0 || strings.HasPrefix(s, "```") || strings.HasPrefix(s, "~~~") {
		return `\` + s
	}
	return s
}

// digestRenderKindName names kind k for the owner.
func digestRenderKindName(k waitKind) string {
	switch k {
	case waitError:
		return "State error"
	case waitHold:
		return "Discussion hold"
	case waitApproval:
		return "Approval"
	case waitPlanApproval:
		return "Plan approval"
	case waitQuestion:
		return "Question round"
	case waitFlag:
		return "Triage flag"
	case waitHuman:
		return "Human task"
	case waitDone:
		return "Finished story"
	case waitHandoff:
		return "Hand-off"
	case waitFollowUp:
		return "Follow-up"
	case waitPR:
		return "Pull request"
	case waitStalled:
		return "Stalled task"
	case waitDropped:
		return "Dropped with an open PR"
	}
	return "Item (" + k.String() + ")"
}

// digestRenderMentions reports whether item it gets the digest's
// mention (SPEC §9.4, "Announcing new items"): only one whose own comment
// doesn't mention notify already. A question round, a spec's revision, a
// plan's revision (the plan comment ends in one, #270) and a triage flag end
// in a cc line, and so do a human task's body (#287, SPEC §9.4), a
// hand-off comment (renderHandoff) and a follow-up's body (followUpBody,
// SPEC §10.2), so that
// leaves state errors, and a discussion hold with a trigger that no App
// comment mentioning notify names (waitItem.news, #192): a comment on an
// issue held already, which writes no hold marker (SPEC §6.4), or a trigger
// whose notice discLost held back, unless the hold's own transition marker
// records it. A hold's other triggers, named by the hold's comment or a
// notice, each ending in a cc line (SPEC §6.4), give it none. A finished
// story (#278) gets it, as it isn't listed here: no comment says its children
// have all closed. So does a pull request, as the move to pr-open has no cc
// line (prMove), a stalled task, as nothing the App posts says it's
// stalled, and a task a revision dropped while its PR is open, as its
// hold's comment has no cc line (droppedHoldText). A kind added later gets
// the mention unless it's listed here. A state error's comment, a finished
// story's comment (storyDonePass) and a pull request's body (prCCPass) now
// end in a cc line too (#1103), and keep the digest's mention all the same.
// A kept item (waitItem.Kept) gets it if the body showed it (waitKept.Mention).
func digestRenderMentions(it waitItem) bool {
	if it.Kept != nil {
		return it.Kept.Mention
	}
	switch it.Kind {
	case waitApproval, waitPlanApproval, waitQuestion, waitFlag, waitHuman, waitHandoff, waitFollowUp:
		return false
	case waitHold:
		return len(it.news()) > 0
	}
	return true
}

// digestRenderHold renders h, an open trigger on a hold item, for its line
// in the list: what it is, how a code owner resolves it, and its link.
// What it is says who did it and to whose content, as the hold's comment
// and its notice do (discWhat), with each login in code and defused, and a
// rename's title escaped as an item's Title is (digestRenderTitle), so it
// makes no link, image, mention or marker. One known from its record alone
// says it was recorded earlier (discWhatRecorded), in the App's words
// only, and links the comment that holds the record (holdItemTrigger.Link).
// An own edit of an approved comment also says, after how it's resolved,
// that accepting it doesn't approve the new text, and how to approve it,
// as its notice does but shorter (editNoticeDigest).
func digestRenderHold(h holdItemTrigger) string {
	tr := h.Trigger
	what := discWhat(tr) // discWhatRecorded for one known from its record alone
	if tr.Kind == discRename && !tr.FromRecord {
		what = fmt.Sprintf("%s renamed this issue to “%s”", discLogin(tr.By), digestRenderTitle(tr.Title))
	}
	return fmt.Sprintf("**Trigger:** %s. %s See %s", github.Escape(what), editNoticeAppend(h.How, editNoticeDigest(tr)), h.Link)
}

// digestRenderPR renders the line of a pull request item that names PR
// pr, whose title is raw: the PR, then its title escaped as an item's
// Title is (digestRenderTitle), so it makes no link, image, mention or
// marker, or no title for an empty one.
func digestRenderPR(pr int, title string) string {
	line := fmt.Sprintf("- **PR #%d**", pr)
	if t := digestRenderTitle(title); t != "" {
		line += ": " + t
	}
	return line
}
