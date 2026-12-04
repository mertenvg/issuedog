package daemon_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A failing main is one item on the digest, on its bug (SPEC §7.5, §9.4,
// #936), on a verdictRig wired as main's that checks main's tip
// (newMainTipRig), picking nothing, so the bug filed at ready stays there:
// it's listed and announced once while main's tip is judged failure and
// the bug is open, and it's gone once a pass judges a tip of main success,
// or the bug closes.

// mainItem is the digest's item on bug n, ranked 1, filed for main's
// failing tip tip.
func mainItem(n int, tip string) string {
	return "### 1. #" + strconv.Itoa(n) + ": Fix main, which fails its checks at " + tip[:7] + "\n\n" +
		"**Failing main**, priority p0, unblocks 1 open issue (itself included)\n\n" +
		"- `main` fails its checks at `" + tip + "`, and this bug is its fix.\n" +
		"- Every other task with no parent waits for it, with no run and no checks, and it's picked first.\n" +
		"- Once a tip of `main` passes its checks, this item goes.\n" +
		"- Answer here: https://github.com/o/r/issues/" + strconv.Itoa(n) + "\n"
}

// mainItemListed files the bug n for a failure of main on v, whose first
// pass judged main's tip old success, and runs the pass after, which reads
// the bug and lists it, then the one after that, which reads those
// writes. It fails unless the digest, issue 1, lists the bug's item alone,
// one comment announces it, mentioning notify, and notify is assigned to
// the bug. It returns main's failing tip.
func (v *verdictRig) mainItemListed(old string, n int) string {
	v.t.Helper()
	tip := v.pickMainBreak()
	v.mainFailureFailed(tip, mainFailureChecks(old, tip), mainFailureWrites(n))
	v.passes(2)
	if body := v.f.State().Issues[0].Body; !strings.HasPrefix(body, "1 item waits on you.\n\n"+mainItem(n, tip)) {
		v.t.Errorf("with main failing, the digest =\n%s\nwant it to list the bug's item alone,\n%s", body, mainItem(n, tip))
	}
	news := "New on the digest, waiting on you:\n\n" +
		"- **Failing main** on #" + strconv.Itoa(n) + ": Fix main, which fails its checks at " + tip[:7] + ". Answer here: https://github.com/o/r/issues/" + strconv.Itoa(n) + "\n\n" +
		"cc @" + wholeRunOwner + "\n\n<!-- issuedog:digest-new items=main-" + strconv.Itoa(n) + " -->"
	if got := digestComments(v.f, 1); !slices.Equal(got, []string{news}) {
		v.t.Errorf("with main failing, the digest's comments = %q; want the announcement alone,\n%s", got, news)
	}
	if got := assignees(v.f, n); !slices.Equal(got, []string{wholeRunOwner}) {
		v.t.Errorf("with main failing, the bug's assignees = %q; want %s", got, wholeRunOwner)
	}
	return tip
}

// mainItemGone fails unless the digest, issue 1, lists nothing, and its
// comments are still the one announcement.
func (v *verdictRig) mainItemGone(step string) {
	v.t.Helper()
	if body := v.f.State().Issues[0].Body; !strings.HasPrefix(body, "Nothing is waiting on you.") {
		v.t.Errorf("%s: the digest =\n%s\nwant nothing listed", step, body)
	}
	if got := digestComments(v.f, 1); len(got) != 1 {
		v.t.Errorf("%s: the digest's comments = %q; want the one announcement", step, got)
	}
}

// While main's tip is judged failure and its bug is open, the digest lists
// the bug's item, naming main's failing tip and the bug as its fix,
// linking the bug, and one comment announces it, which an unchanged pass
// after doesn't repeat, making no request. Once a pass judges main's fixed
// tip success, the pass after drops the item, and an unchanged pass after
// makes no request.
func TestMainItemUntilMainPasses(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v, old, n := mainFailureCut(t, f)
	tip := v.mainItemListed(old, n)
	v.tipQuiet("with main failing")

	fixed := v.pickMainFix()
	v.mainTipJudged(fixed, append(mainFailureChecks(old, tip), mainTipCheck(fixed, "success"))...)
	v.passes(2)
	v.mainItemGone("once main passes")
	if got := assignees(f, n); len(got) != 0 {
		t.Errorf("once main passes, the bug's assignees = %q; want nobody", got)
	}
	v.tipQuiet("once main passes")
}

// Once main's bug closes while main's tip is still judged failure, the
// pass after drops its item.
func TestMainItemUntilTheBugCloses(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v, old, n := mainFailureCut(t, f)
	v.mainItemListed(old, n)
	f.CloseBy(n, wholeRunOwner)
	v.passes(2)
	v.mainItemGone("once the bug closes")
	v.tipQuiet("once the bug closes")
}

// The PR the App opens for the bug filed for a failure of main, at
// verifying with a clean pass on its head, on a verdictRig wired as main's
// (pr_open_test.go), opens with a line saying it closes the bug and fixes
// main, which fails its checks at the tip its origin names, then the
// sections any task's PR has.
func TestMainBugPROpens(t *testing.T) {
	t.Parallel()
	const tip = "0123456789abcdef0123456789abcdef01234567"
	f := newFake(t)
	v := newVerdictRig(t, f, 3)
	head := v.head()
	n := f.AddIssue(app, "Refuse an expired quote", "Main fails its checks.\n\n"+mainFailureOrigin(tip), "type:bug", "priority:p0")
	f.AddLabel(n, app, "stage:verifying")
	f.AddComment(n, app, "The implementer committed.\n\n<!-- issuedog:transition from=in-progress to=verifying attempt=1 run=r1 head="+head+" -->")
	pass := f.AddComment(n, app, prPassComment(t, "rv", head, "Fine."))
	v.passes(2)
	want := "Closes #1, the bug for `main`, which fails its checks at `" + tip + "`" +
		strings.TrimPrefix(v.prFallbackBody(head, v.mainSHA(), pass), "Closes #1")
	if prs := f.State().PRs; len(prs) != 1 || prs[0].Body != want {
		t.Errorf("the PRs = %+v; want one, with the body\n%s", prs, want)
	}
}
