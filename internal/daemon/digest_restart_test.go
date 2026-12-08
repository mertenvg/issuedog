package daemon_test

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// #216: a command on one issue that writes to another before the other's
// turn, as a parent's /resume writes its "ended" record to a child, makes
// the child skip step 1 that pass. With no items known for the child on
// the start, as on a restart's first pass, the digest would drop them for
// a pass and list them again on the next, two edits and a false "Nothing
// is waiting on you". So such a child is read again at its turn, and
// visited (digestRestartRead).

// digestRestartGets counts, by issue number, the GETs of each issue itself,
// "/issues/<n>", among f's requests from from on: one for each of the
// issue's reads, as Snapshot reads the issue first.
func digestRestartGets(f *githubtest.Fake, from int) map[int]int {
	gets := map[int]int{}
	for _, r := range f.Requests()[from:] {
		rest, ok := strings.CutPrefix(r.Path, "/issues/")
		if n, err := strconv.Atoi(rest); ok && err == nil && r.Method == http.MethodGet {
			gets[n]++
		}
	}
	return gets
}

// digestRestartMentioned checks, at step, that the digest, l's issue 1,
// has no comment, and that its body mentions owner, notify, only in the cc
// lines under the entries of issues ns, in order: discussion holds whose
// trigger no App comment mentioned (SPEC §9.4, "Announcing new items").
func digestRestartMentioned(t *testing.T, l *discRunLoop, step string, ns ...int) {
	t.Helper()
	body := l.digest()
	got, ok := digestRunMentions(body, "owner")
	var issues []int
	for _, it := range got {
		n, _ := strconv.Atoi(strings.TrimPrefix(strings.Fields(it)[0], "#"))
		issues = append(issues, n)
	}
	if !ok || !slices.Equal(issues, ns) {
		t.Errorf("%s: entries with the cc line %q, alone %t, in digest %q; want those of %v, and no other mention", step, got, ok, body, ns)
	}
	if c := digestComments(l.f, 1); len(c) != 0 {
		t.Errorf("%s: the digest's comments = %q; want none", step, c)
	}
}

// digestRestartHeld runs l, on discRunFamily, up to TestDiscRunParentResume's
// "#3 held for discussion": a pass that knows every issue, then the epic's
// /hold, the tasks' own /holds, and mallory's comment on #3, which the
// digest lists, in one edit, with the cc line under its entry, and which
// assigns owner to #3. It checks that the /hold, on a pass after the
// start's first, reads the tasks only as the /hold's walk of the family
// does, once each. It returns mallory's comment's ID.
func digestRestartHeld(t *testing.T, l *discRunLoop) int64 {
	t.Helper()
	f := l.f
	l.counted("the first pass")
	l.quiet("the family")
	hold := f.AddComment(2, "owner", "/hold")
	from := len(f.Requests())
	l.step("the epic's /hold", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:ready",
		"POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:ready",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:planned", discRunReact(hold), "PATCH /issues/1")
	if got := digestRestartGets(f, from); got[3] != 1 || got[4] != 1 {
		t.Errorf("the /hold's pass read the tasks %v times; want #3 and #4 once each, by the /hold's walk alone", got)
	}
	// The tasks, which the /hold touched, are counted as held on the next
	// pass, which reads them again.
	l.counted("the pass after the /hold")
	l.quiet("the family held")
	own3, own4 := f.AddComment(3, "owner", "/hold"), f.AddComment(4, "owner", "/hold")
	l.step("the tasks' own /holds", discRunReact(own3), discRunReact(own4))
	m := f.AddComment(3, "mallory", "Wait.")
	l.step("mallory's comment on #3", "PATCH /issues/1", "POST /issues/3/assignees")
	l.quiet("#3 held for discussion")
	if body := l.digest(); !strings.Contains(body, fmt.Sprintf("`mallory` posted comment %d", m)) || !strings.Contains(body, "It's on an owner hold too") {
		t.Fatalf("digest %q; want #3's hold listed, with its owner hold", body)
	}
	digestRestartMentioned(t, l, "#3 held for discussion", 3)
	return m
}

// #216's acceptance: the epic's /resume, posted while no daemon runs, is
// the restart's first pass's to handle. It writes the "ended" record to
// each task, so each is read again at its turn and visited: #3's hold
// item stays, and the pass writes what the /resume writes on a pass that
// isn't a restart's, with no digest edit, so #3's cc line stays as it was
// and mentions nobody again, and owner stays assigned. The epic, which
// nothing else wrote to, is read once. The passes after it write nothing,
// and an unchanged one asks only for 304s.
func TestDigestRestartTouchedResume(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	digestRestartHeld(t, l)
	before := l.digest()

	resume := f.AddComment(2, "owner", "/resume")
	l.start()
	from := len(f.Requests())
	l.step("the epic's /resume on a restart's first pass", "POST /issues/3/comments", "POST /issues/4/comments",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:held", discRunReact(resume))
	if body := l.digest(); body != before {
		t.Errorf("digest\n%q\nwant it as before the restart\n%q", body, before)
	}
	if a := assignees(f, 3); !slices.Equal(a, []string{"owner"}) {
		t.Errorf("#3's assignees %q; want owner", a)
	}
	// The epic: the pass's read. Each task: the pass's read, the /resume's
	// two, and the read again at its turn.
	if got := digestRestartGets(f, from); got[2] != 1 || got[3] != 4 || got[4] != 4 {
		t.Errorf("the restart's first pass read the issues %v times; want #2 once, #3 and #4 four times each", got)
	}
	for n, want := range map[int][]string{2: {"stage:planned", "type:epic"}, 3: {"stage:held", "type:task"}, 4: {"stage:held", "type:task"}} {
		if got := ivLabels(f, n); !slices.Equal(got, want) {
			t.Errorf("#%d: labels %q; want %q", n, got, want)
		}
	}
	l.quiet("after the restart")
	if body := l.digest(); body != before {
		t.Errorf("digest\n%q\nwant it as before the restart\n%q", body, before)
	}
	digestRestartMentioned(t, l, "after the restart", 3)
	l.restart("after the restart")
}

// digestRestartResumes builds, on l, on discRunFamily, digestRestartHeld's
// run, then posts the epic's /resume and #3's own after it, both for the
// restart's first pass. It returns the two /resumes' IDs.
func digestRestartResumes(t *testing.T, l *discRunLoop) (resume, r3 int64) {
	t.Helper()
	digestRestartHeld(t, l)
	return l.f.AddComment(2, "owner", "/resume"), l.f.AddComment(3, "owner", "/resume")
}

// The epic's /resume and #3's own after it, both for a restart's first
// pass: #3, read again at its turn after the epic's record, is visited on
// that snapshot, so its /resume is handled in the same pass, as the next
// would handle it, which takes it back to ready. The digest is written
// once, with nothing waiting. #3 is still left out of Work on that pass,
// as any issue a command wrote to is, but its assignees are judged on
// the items its visit found, so owner is unassigned in the same pass, as
// the digest drops its item, not on the next, which reads it again
// (#360). The passes after that write nothing.
func TestDigestRestartTouchedOwnResume(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	entry := discRunFind(t, f, 3, "issuedog:transition")
	resume, r3 := digestRestartResumes(t, l)
	l.start()
	l.step("both /resumes on a restart's first pass", "POST /issues/3/comments", "POST /issues/4/comments",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:held", discRunReact(resume),
		"POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:held", discRunReact(r3),
		"PATCH /issues/1", "DELETE /issues/3/assignees")
	if got := l.added(3); len(got) != 2 || got[1] != moved("Resumed by `/resume`, back to `ready`.", fmt.Sprintf("from=held to=ready cmd=%d seen=%d", r3, entry)) {
		t.Errorf("#3's new comments %q; want the record, then the move back to ready", got)
	}
	if l.digest() != digestList || len(assignees(f, 3)) != 0 {
		t.Errorf("digest %q, #3's assignees %q; want nothing listed or assigned", l.digest(), assignees(f, 3))
	}
	l.step("the restart's second pass")
	if l.digest() != digestList || len(assignees(f, 3)) != 0 {
		t.Errorf("digest %q, #3's assignees %q; want nothing listed or assigned", l.digest(), assignees(f, 3))
	}
	l.quiet("#3 resumed")
	l.restart("#3 resumed")
}

// Not only a restart forgets an issue's items: a close, as the poll lists
// it, does too (Daemon.leave). Mallory's close of #3, while it's listed,
// and the epic's /resume, in one pass that isn't a restart's: the close
// is reverted before the visits, and the /resume writes its record to #3
// before #3's turn, so #3 is read again then, and visited. The digest is
// written once, with #3's hold and its new trigger, the close, whose
// notice mentions notify, and the cc line under #3's entry stays for
// mallory's comment, which nothing else mentioned. The pass after writes
// nothing.
func TestDigestRestartTouchedReopened(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	m := digestRestartHeld(t, l)
	f.CloseBy(3, "mallory")
	resume := f.AddComment(2, "owner", "/resume")
	l.step("mallory's close and the epic's /resume", "PATCH /issues/3", "POST /issues/3/comments", "POST /issues/4/comments",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:held", discRunReact(resume),
		"POST /issues/3/comments", "PATCH /issues/1")
	notice := discRunFind(t, f, 3, "closed this issue")
	if body := l.digest(); !strings.Contains(body, fmt.Sprintf("`mallory` posted comment %d", m)) ||
		!strings.Contains(body, fmt.Sprintf("`mallory` closed this issue, which I reopened. A code owner's 👍 on its notice accepts it. See https://github.com/o/r/issues/3#issuecomment-%d", notice)) {
		t.Errorf("digest %q; want #3's hold listed, with mallory's comment and her close", body)
	}
	digestRestartMentioned(t, l, "mallory's close and the epic's /resume", 3)
	l.quiet("after the close")
}

// Only the visit that failed holds back what it wrote to. Mallory's
// comment holds #4 for discussion too, so the digest lists both tasks.
// On a restart's first pass, the epic's /resume writes to both, and #3's
// visit, read again, fails at its own /resume's first write. #4, which
// only the epic's visit, which worked, wrote to, is still read again and
// visited, so its item stays. #3's stays too, as the digest's body showed
// it, cc line and all, since a failed visit after a restart has no items
// cached to keep (#360): so the digest isn't written, and mentions nobody
// again, and owner stays assigned to #3, as
// any issue whose visit fails keeps its assignees. The next pass, which
// handles #3's /resume, takes it back to ready, and drops its item and
// owner together.
func TestDigestRestartTouchedFailedVisit(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	m3 := digestRestartHeld(t, l)
	m4 := f.AddComment(4, "mallory", "Wait.")
	l.step("mallory's comment on #4", "PATCH /issues/1", "POST /issues/4/assignees")
	l.quiet("both tasks held for discussion")
	digestRestartMentioned(t, l, "both tasks held for discussion", 3, 4)
	before := l.digest()
	resume, r3 := f.AddComment(2, "owner", "/resume"), f.AddComment(3, "owner", "/resume")
	l.start()
	f.FailWrite(len(f.Writes()) + 7) // #3's /resume's first, after the epic's six
	l.fail("both /resumes on a restart's first pass, #3's failing", []string{"step 1 on o/r#3"}, "POST /issues/3/comments", "POST /issues/4/comments",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:held", discRunReact(resume),
		"POST /issues/3/comments")
	if body := l.digest(); body != before || !strings.Contains(body, fmt.Sprintf("`mallory` posted comment %d", m3)) {
		t.Errorf("digest\n%q\nwant it as before the restart, #3's hold listed with #4's\n%q", body, before)
	}
	if a := assignees(f, 3); !slices.Equal(a, []string{"owner"}) {
		t.Errorf("#3's assignees %q; want owner, as the digest lists #3", a)
	}
	f.FailWrite(0)
	l.step("the restart's second pass", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:held", discRunReact(r3),
		"PATCH /issues/1", "DELETE /issues/3/assignees")
	if body := l.digest(); !strings.Contains(body, "1 item waits on you.") || !strings.Contains(body, fmt.Sprintf("`mallory` posted comment %d", m4)) {
		t.Errorf("digest %q; want #4's hold alone listed", body)
	}
	digestRestartMentioned(t, l, "the restart's second pass", 4)
	l.quiet("#3 resumed")
}

// digestRestartTransitions is the bodies of issue n's App comments that
// carry a transition marker whose fields hold fields.
func digestRestartTransitions(f *githubtest.Fake, n int, fields string) []string {
	var got []string
	for _, c := range f.State().Issues[n-1].Comments {
		if c.Author == app && strings.Contains(c.Body, "<!-- issuedog:transition ") && strings.Contains(c.Body, fields) {
			got = append(got, c.Body)
		}
	}
	return got
}

// The epic's /hold, then #3's own, both for a restart's first pass. The
// epic's holds #3, before #3's turn, so #3 is read again then, and its
// own /hold is handled on that snapshot, which shows it held: it writes no
// marker, only its 👍 (6.4). Visited on the snapshot from before the
// epic's /hold, #3 would look at ready, and get a second hold marker.
func TestDigestRestartTouchedHolds(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	l.counted("the first pass")
	l.quiet("the family")
	hold, own := f.AddComment(2, "owner", "/hold"), f.AddComment(3, "owner", "/hold")
	l.start()
	l.step("both /holds on a restart's first pass", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:ready",
		"POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:ready",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:planned", discRunReact(hold), discRunReact(own), "PATCH /issues/1")
	if got := digestRestartTransitions(f, 3, "to=held"); len(got) != 1 || !strings.Contains(got[0], fmt.Sprintf("cmd=%d ", hold)) {
		t.Errorf("#3's hold markers %q; want the epic's /hold's alone", got)
	}
	if got := ivLabels(f, 3); !slices.Equal(got, []string{"stage:held", "type:task"}) {
		t.Errorf("#3: labels %q; want it held", got)
	}
	l.quiet("both held")
	l.restart("both held")
}

// The epic held by its /hold, with mallory's comment holding #4 for
// discussion too, so the digest lists #4's hold, on the epic's owner hold
// too. Then the owner's /resume on the epic, and a later /hold on #3, both
// for a restart's first pass. The /resume takes the epic and #3 back to
// their stages, and ends its hold on #4, which stays held for discussion
// alone, so its item no longer names an owner hold. #3, read again at its
// turn, at ready, is held again by its own /hold, with one marker for it.
// Visited on the snapshot from before the /resume, #3 would look held, and
// its /hold would write no marker, so the /resume would leave it at ready.
func TestDigestRestartTouchedResumeThenHold(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	l.counted("the first pass")
	l.quiet("the family")
	hold := f.AddComment(2, "owner", "/hold")
	l.step("the epic's /hold", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:ready",
		"POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:ready",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:planned", discRunReact(hold), "PATCH /issues/1")
	m := f.AddComment(4, "mallory", "Wait.")
	l.step("mallory's comment on #4", "PATCH /issues/1", "POST /issues/4/assignees")
	if body := l.digest(); !strings.Contains(body, fmt.Sprintf("`mallory` posted comment %d", m)) || !strings.Contains(body, "It's on an owner hold too") {
		t.Fatalf("digest %q; want #4's hold listed, on the owner hold too", body)
	}
	digestRestartMentioned(t, l, "mallory's comment on #4", 4)
	l.quiet("#4 held for discussion")
	resume, own := f.AddComment(2, "owner", "/resume"), f.AddComment(3, "owner", "/hold")
	l.start()
	l.step("the /resume and #3's /hold on a restart's first pass", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:held",
		"POST /issues/4/comments", "POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:held", discRunReact(resume),
		"POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:ready", discRunReact(own), "PATCH /issues/1")
	if got := digestRestartTransitions(f, 3, fmt.Sprintf("cmd=%d ", own)); len(got) != 1 || !strings.Contains(got[0], "from=ready to=held ") {
		t.Errorf("#3's markers for its own /hold %q; want one hold from ready", got)
	}
	for n, want := range map[int][]string{2: {"stage:planned", "type:epic"}, 3: {"stage:held", "type:task"}, 4: {"stage:held", "type:task"}} {
		if got := ivLabels(f, n); !slices.Equal(got, want) {
			t.Errorf("#%d: labels %q; want %q", n, got, want)
		}
	}
	if body := l.digest(); !strings.Contains(body, "1 item waits on you.") || !strings.Contains(body, fmt.Sprintf("`mallory` posted comment %d", m)) ||
		strings.Contains(body, "owner hold too") {
		t.Errorf("digest %q; want #4's hold alone listed, with no owner hold", body)
	}
	digestRestartMentioned(t, l, "the /resume and #3's /hold on a restart's first pass", 4)
	l.quiet("#3 held by its own /hold")
	l.restart("#3 held by its own /hold")
}

// An issue read again whose visit then fails is still one whose items
// aren't cached. The epic's /resume, and #3's own /hold after it, which
// #3, held already, answers with a 👍 alone, for a restart's first pass:
// #3's visit, read again, fails at that 👍, so the digest keeps #3's item
// as its body showed it, cc line and all, with nothing cached for #3
// (#360), and isn't written. On the next pass, the epic's new /hold writes
// to #3 before its turn again, so #3 is read again again, and visited: its
// 👍 is posted, and its own item, the same, with the same cc line, takes
// the place of the one kept, so the digest isn't written then either.
func TestDigestRestartTouchedFailedThenTouched(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	m := digestRestartHeld(t, l)
	before := l.digest()
	resume, own := f.AddComment(2, "owner", "/resume"), f.AddComment(3, "owner", "/hold")
	l.start()
	f.FailWrite(len(f.Writes()) + 7) // #3's 👍, after the epic's six
	l.fail("the /resume and #3's /hold on a restart's first pass, #3's 👍 failing", []string{"step 1 on o/r#3"},
		"POST /issues/3/comments", "POST /issues/4/comments", "POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:held",
		discRunReact(resume), discRunReact(own))
	if body := l.digest(); body != before {
		t.Errorf("digest\n%q\nwant it as before the restart, #3's hold listed\n%q", body, before)
	}
	f.FailWrite(0)
	hold := f.AddComment(2, "owner", "/hold")
	l.step("the epic's /hold, and #3 read again", "POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:planned",
		discRunReact(hold), discRunReact(own), "PATCH /issues/1")
	if body := l.digest(); !strings.Contains(body, fmt.Sprintf("`mallory` posted comment %d", m)) {
		t.Errorf("digest %q; want #3's hold listed still", body)
	}
	digestRestartMentioned(t, l, "the epic's /hold, and #3 read again", 3)
	if a := assignees(f, 3); !slices.Equal(a, []string{"owner"}) {
		t.Errorf("#3's assignees %q; want owner, as the digest lists #3", a)
	}
	l.quiet("all held")
}

// A visit that waits for its next pass after its command wrote to an issue
// holds the issue back too. The owner's label on #3, whose event GitHub
// hasn't written yet, and the epic's /resume, for a restart's first pass:
// the /resume's walk reaches #3, and checks its labels, which are held
// back (ErrLabelsHeld), so the epic's visit waits, and #3 isn't read again.
// Once the event is written, the next pass handles the /resume.
func TestDigestRestartTouchedLabelsHeld(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	l.counted("the first pass")
	l.quiet("the family")
	hold := f.AddComment(2, "owner", "/hold")
	l.step("the epic's /hold", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:ready",
		"POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:ready",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:planned", discRunReact(hold), "PATCH /issues/1")
	// The tasks, which the /hold touched, are counted as held on the next
	// pass, which reads them again.
	l.counted("the pass after the /hold")
	l.quiet("the family held")
	f.LagEvents(5 * time.Second)
	f.AddLabel(3, "owner", "priority:p1")
	f.LagEvents(0)
	resume := f.AddComment(2, "owner", "/resume")
	l.start()
	from := len(f.Requests())
	l.step("the /resume on a restart's first pass")
	// #3: the pass's read and the /resume's three, and no read again.
	if got := digestRestartGets(f, from); got[3] != 4 {
		t.Errorf("the restart's first pass read the issues %v times; want #3 four times", got)
	}
	f.Advance(10 * time.Second)
	l.step("the /resume, once the event is written", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:held",
		"POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:held",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:held", discRunReact(resume))
	l.quiet("resumed")
}

// A crash at any write of TestDigestRestartTouchedOwnResume's restart's
// first pass replays safely: each replay is a restart, so its first pass
// reads #3 again at its turn, and handles its /resume there, unless the
// crash failed the epic's visit after its /resume wrote to #3, which then
// waits for the next pass, as the epic's /resume does.
func TestDigestRestartTouchedReplay(t *testing.T) {
	t.Parallel()
	discRunReplay(t, discRunFamily, nil, func(l *discRunLoop) { digestRestartResumes(t, l) })
}

// A read again that fails leaves the issue unvisited that pass, as any
// issue a command wrote to before its turn is. The epic's /hold, then #3's
// own, both for a restart's first pass, as in TestDigestRestartTouchedHolds,
// but #3's read again, the first GET of #3 after the epic's 👍, the last of
// its visit's writes, answers 500: #3 skips the pass, so its own /hold
// waits. The next pass reads #3, held, and its /hold writes only its 👍,
// with no marker. Visited on the snapshot from before the epic's /hold,
// #3 would look at ready, and get a second hold marker.
func TestDigestRestartTouchedReadFails(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	l.counted("the first pass")
	l.quiet("the family")
	hold, own := f.AddComment(2, "owner", "/hold"), f.AddComment(3, "owner", "/hold")
	l.start()
	react := discRunReact(hold)
	f.BeforeRequest(func(r githubtest.Request) bool { return r.Method+" "+r.Path == react }, func() {
		f.AnswerOnce(func(r githubtest.Request) bool { return r.Method == http.MethodGet && r.Path == "/issues/3" }, http.StatusInternalServerError)
	})
	from := len(f.Requests())
	l.step("both /holds on a restart's first pass, #3's read again failing", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:ready",
		"POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:ready",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:planned", react, "PATCH /issues/1")
	// #3: the pass's read, the /hold's, and the read again, which failed.
	if got := digestRestartGets(f, from); got[3] != 3 {
		t.Errorf("the restart's first pass read the issues %v times; want #3 three times", got)
	}
	l.step("the restart's second pass", discRunReact(own), "PATCH /issues/1")
	if got := digestRestartTransitions(f, 3, "to=held"); len(got) != 1 || !strings.Contains(got[0], fmt.Sprintf("cmd=%d ", hold)) {
		t.Errorf("#3's hold markers %q; want the epic's /hold's alone", got)
	}
	if got := ivLabels(f, 3); !slices.Equal(got, []string{"stage:held", "type:task"}) {
		t.Errorf("#3: labels %q; want it held", got)
	}
	l.quiet("both held")
}

// #490: a read again that finds the issue gone counts as the first of the
// two reads that drop it, as the pass's own read would. The epic's /hold,
// for a restart's first pass, writes to both tasks, and #4, the newest, is
// deleted after the epic's 👍, the last of its visit's writes, so its read
// again at its turn answers 404, and it skips the pass. The next pass's
// read, the second 404, drops it, so the pass after that doesn't read it.
// Not counted, the next pass's read would be the first, and the one after
// it would drop it, a pass later than SPEC §8.1's two reads do.
func TestDigestRestartTouchedGoneReread(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	l.counted("the first pass")
	l.quiet("the family")
	hold := f.AddComment(2, "owner", "/hold")
	l.start()
	react := discRunReact(hold)
	f.BeforeRequest(func(r githubtest.Request) bool { return r.Method+" "+r.Path == react }, f.DeleteIssue)
	from := len(f.Requests())
	l.step("the epic's /hold on a restart's first pass, #4 deleted before its read again", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:ready",
		"POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:ready",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:planned", react, "PATCH /issues/1")
	// #4: the pass's read, the /hold's, and the read again, which found it gone.
	if got := digestRestartGets(f, from); got[4] != 3 {
		t.Errorf("the restart's first pass read the issues %v times; want #4 three times", got)
	}
	from = len(f.Requests())
	l.step("the restart's second pass")
	if got := digestRestartGets(f, from); got[4] != 1 {
		t.Errorf("the restart's second pass read the issues %v times; want #4 once", got)
	}
	from = len(f.Requests())
	l.step("the pass after #4 is dropped")
	if got := digestRestartGets(f, from); got[4] != 0 {
		t.Errorf("the pass after the second 404 read the issues %v times; want #4 dropped, and not read", got)
	}
	l.quiet("#4 gone")
}

// #579: a read again that fails other than as gone, here a 500, isn't
// counted as one of the two reads that drop the issue. The epic's /hold,
// for a restart's first pass, writes to both tasks, and #4's read again,
// the first GET of #4 after the epic's 👍, answers 500, so it skips the
// pass. #4 is deleted before the next pass, whose read, a 404, is the
// first of the two, so the pass after reads it again, and that 404 drops
// it. Counted as gone, the 500 would let the next pass's 404 drop it, a
// pass early, with one wrong answer (SPEC §8.1).
func TestDigestRestartTouchedFailedRereadNotGone(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	l.counted("the first pass")
	l.quiet("the family")
	hold := f.AddComment(2, "owner", "/hold")
	l.start()
	react := discRunReact(hold)
	f.BeforeRequest(func(r githubtest.Request) bool { return r.Method+" "+r.Path == react }, func() {
		f.AnswerOnce(func(r githubtest.Request) bool { return r.Method == http.MethodGet && r.Path == "/issues/4" }, http.StatusInternalServerError)
	})
	from := len(f.Requests())
	l.step("the epic's /hold on a restart's first pass, #4's read again failing", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:ready",
		"POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:ready",
		"POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:planned", react, "PATCH /issues/1")
	// #4: the pass's read, the /hold's, and the read again, which failed.
	if got := digestRestartGets(f, from); got[4] != 3 {
		t.Errorf("the restart's first pass read the issues %v times; want #4 three times", got)
	}
	f.DeleteIssue()
	for _, step := range []string{"the restart's second pass, the first 404", "the pass after, the second 404"} {
		from = len(f.Requests())
		l.step(step)
		if got := digestRestartGets(f, from); got[4] != 1 {
			t.Errorf("%s read the issues %v times; want #4 once", step, got)
		}
	}
	from = len(f.Requests())
	l.step("the pass after #4 is dropped")
	if got := digestRestartGets(f, from); got[4] != 0 {
		t.Errorf("the pass after the second 404 read the issues %v times; want #4 dropped, and not read", got)
	}
	l.quiet("#4 gone")
}

// A visit that ends closing an issue again (errClosingClosedAgain) after
// its command wrote to another holds that one back too, as a visit that
// fails does. Owner's close of #4 stands, at completed, and mallory
// reopens it while no daemon runs. Then the epic's /hold, and #3's own,
// for the restart's first pass: the /hold's walk holds #3, then checks
// #4's labels, which closes #4 again, so the epic's visit waits for its
// next pass, and neither task is read again: #3's own /hold isn't handled
// before the rest of the epic's, and #4, closed again, isn't visited. The
// next pass finishes the epic's /hold, which writes to #3 before its turn
// again, so #3, still with no visit since the start, is read again then,
// and its /hold writes only its 👍.
func TestDigestRestartTouchedClosedAgain(t *testing.T) {
	t.Parallel()
	f := discRunFamily(t)
	l := newDiscRunLoop(t, f)
	l.counted("the first pass")
	l.quiet("the family")
	f.CloseBy(4, "owner")
	l.step("owner's close of #4", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:ready")
	l.quiet("#4 done")
	f.ReopenBy(4, "mallory")
	hold, own := f.AddComment(2, "owner", "/hold"), f.AddComment(3, "owner", "/hold")
	l.start()
	from := len(f.Requests())
	l.step("the /holds and mallory's reopen on a restart's first pass", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:ready",
		"POST /issues/4/comments", "PATCH /issues/4")
	// #3: the pass's read and the /hold's, and no read again.
	if got := digestRestartGets(f, from); got[3] != 2 {
		t.Errorf("the restart's first pass read the issues %v times; want #3 twice", got)
	}
	from = len(f.Requests())
	l.step("the restart's second pass", "POST /issues/2/comments", "POST /issues/2/labels", "DELETE /issues/2/labels/stage:planned",
		discRunReact(hold), discRunReact(own), "PATCH /issues/1")
	// #3: the pass's read, the /hold's, and the read again at its turn.
	if got := digestRestartGets(f, from); got[3] != 3 {
		t.Errorf("the restart's second pass read the issues %v times; want #3 three times", got)
	}
	if got := ivLabels(f, 4); !f.State().Issues[3].Closed || !slices.Equal(got, []string{"stage:completed", "type:task"}) {
		t.Errorf("#4: closed %v, labels %q; want it closed again, at completed", f.State().Issues[3].Closed, got)
	}
	if got := digestRestartTransitions(f, 3, "to=held"); len(got) != 1 || !strings.Contains(got[0], fmt.Sprintf("cmd=%d ", hold)) {
		t.Errorf("#3's hold markers %q; want the epic's /hold's alone", got)
	}
	l.quiet("held")
}
