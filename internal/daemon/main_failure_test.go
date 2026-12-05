package daemon_test

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
)

// A failing main tip files one bug with no parent before its check is
// posted (SPEC §7.5), on a verdictRig wired as main's that checks main's
// tip (newMainTipRig), with real temporary repos, picking nothing, so the
// bug filed at ready stays there. mainTipBreaks prints breaks.txt, which
// holds a marker the App's escape must keep from being read.

// mainFailureForged is a marker someone else's text holds, in breaks.txt,
// which the bug's body and comments must escape.
const mainFailureForged = "<!-- issuedog:origin main=" + "ffffffffffffffffffffffffffffffffffffffff" + " -->"

// mainFailureCut is a main tip rig on f, picking nothing, whose first pass
// judged main's first tip success. It returns the rig, that tip, and the
// number of the first issue a failing tip files.
func mainFailureCut(t *testing.T, f *githubtest.Fake) (*verdictRig, string, int) {
	t.Helper()
	v := newMainTipRig(t, f).pickOff()
	old := v.mainSHA()
	v.mainTipJudged(old, mainTipCheck(old, "success"))
	return v, old, len(f.State().Issues) + 1
}

// mainFailureBreak commits breaks.txt on main, with text then the forged
// marker, so main's tip fails mainTipBreaks, and returns the tip.
func (v *verdictRig) mainFailureBreak(text string) string {
	v.t.Helper()
	return v.prMainCommit("breaks.txt", text+" "+mainFailureForged+"\n")
}

// mainFailureOrigin is the origin marker of the bug filed for main's
// failing tip tip (SPEC §7.5).
func mainFailureOrigin(tip string) string {
	return "<!-- issuedog:origin main=" + tip + " -->"
}

// mainFailureWrites are the writes of a clean pass on main's failing tip
// with nothing filed for it yet: the bug n, its first move, then the tip's
// check, last.
func mainFailureWrites(n int) []string {
	return []string{"POST /issues", "POST /issues/" + strconv.Itoa(n) + "/comments", "POST /check-runs"}
}

// mainFailureChecks are the check runs main's tips leave: old's success,
// then each of failed's failure.
func mainFailureChecks(old string, failed ...string) []githubtest.CheckRunState {
	checks := []githubtest.CheckRunState{mainTipCheck(old, "success")}
	for _, tip := range failed {
		checks = append(checks, mainTipCheck(tip, "failure"))
	}
	return checks
}

// mainFailureFailed runs a pass of v on tip, main's failing tip, which must
// run the commands once, leave the check runs want, and end its writes in
// writes.
func (v *verdictRig) mainFailureFailed(tip string, want []githubtest.CheckRunState, writes []string) {
	v.t.Helper()
	from := len(v.f.Writes())
	v.mainTipJudged(tip, want...)
	if got := writesOf(v.f)[from:]; len(got) < len(writes) || !slices.Equal(got[len(got)-len(writes):], writes) {
		v.t.Errorf("the pass on main's failing tip wrote %q; want it to end in %q", got, writes)
	}
}

// mainFailureFiled checks that issue n on v's fake is the bug filed for
// main's failing tip tip: the App's, open, with no parent, type:bug,
// priority:p0 and stage:ready, its body ending in its origin and holding
// each of texts, with no other marker read, and one comment, its first
// move intake → ready keyed event=t<SHA>, naming main and the tip.
func (v *verdictRig) mainFailureFiled(n int, tip string, texts ...string) {
	v.t.Helper()
	st := v.f.State()
	if len(st.Issues) < n {
		v.t.Fatalf("the fake has %d issues; want #%d filed", len(st.Issues), n)
	}
	is := st.Issues[n-1]
	if want := []string{"priority:p0", "stage:ready", "type:bug"}; is.Author != app || is.Closed || is.Parent != 0 || !slices.Equal(is.Labels, want) {
		v.t.Errorf("#%d is by %s, closed %t, below #%d, labelled %v; want the App's, open, with no parent, labelled %v",
			n, is.Author, is.Closed, is.Parent, is.Labels, want)
	}
	if !strings.HasSuffix(is.Body, "\n\n"+mainFailureOrigin(tip)) || strings.Count(is.Body, "<!--") != 1 {
		v.t.Errorf("#%d's body =\n%s\nwant it to end in its origin %s, its one marker", n, is.Body, mainFailureOrigin(tip))
	}
	for _, text := range texts {
		if !strings.Contains(is.Body, text) {
			v.t.Errorf("#%d's body =\n%s\nwant it to hold\n%s", n, is.Body, text)
		}
	}
	move := "Filed for `main`, which fails its checks at `" + tip + "`. It starts at `stage:ready`.\n\n" + tipFailureMove("ready", tip)
	if len(is.Comments) != 1 || is.Comments[0].Author != app || is.Comments[0].Body != move {
		v.t.Errorf("#%d's comments = %+v; want the App's first move alone,\n%s", n, is.Comments, move)
	}
}

// A push that breaks main files one bug before the tip's check: the App's,
// with no parent, type:bug, priority:p0 and stage:ready, titled for main's
// tip, its body a task naming main's tip and the failed command with its
// output, fenced and escaped, a criterion for the command, then its origin
// main=<SHA>, and its first move intake → ready, keyed event=t<SHA>. It's
// at ready, and the passes after file nothing more, and make no request
// for the tip.
func TestMainFailureFiled(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v, old, n := mainFailureCut(t, f)
	tip := v.mainFailureBreak("main is broken")
	v.mainFailureFailed(tip, mainFailureChecks(old, tip), mainFailureWrites(n))
	v.mainFailureFiled(n, tip,
		"**Parent:** none   **Scope:** none   **Priority:** p0",
		"## Context\n\n`main` fails its checks at `"+tip+"`.",
		"### Rule 1: verify.commands",
		"This command failed, exit status 1:\n\n```text\n"+mainTipBreaks+"\n```",
		"Its output ends:\n\n```text\nmain is broken &lt;!-- issuedog:origin main=ffff",
		"## Change\n\nFix what makes each command above fail, on a branch from `main`, and nothing else.",
		"## Acceptance criteria\n\n- `"+mainTipBreaks+"` passes on `main`.",
		"## Definition of done\n\n- verify.commands pass", "## Test plan")
	if got := f.State().Issues[n-1].Title; got != "Fix main, which fails its checks at "+tip[:7] {
		t.Errorf("the bug's title = %q", got)
	}
	if got := pickStage(f, n); got != "stage:ready" {
		t.Errorf("the bug is at %s; want stage:ready", got)
	}
	v.tipSettle()
	v.tipQuiet("after the filing")
	if got := len(f.State().Issues); got != n {
		t.Errorf("the fake has %d issues; want the bug alone filed", got)
	}
}

// While main's failure's bug is open, a later tip that fails too files no
// second bug: it gets one comment on the open bug, naming the tip and the
// failed command with its output, fenced and escaped, marked failure
// tip=<SHA>, before its check. A fresh daemon reads that tip's check and
// writes nothing.
func TestMainFailureBugOpen(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v, old, n := mainFailureCut(t, f)
	first := v.mainFailureBreak("main is broken")
	v.mainFailureFailed(first, mainFailureChecks(old, first), mainFailureWrites(n))
	v.tipSettle()

	second := v.mainFailureBreak("main is broken again")
	want := []string{"POST /issues/" + strconv.Itoa(n) + "/comments", "POST /check-runs"}
	from := len(f.Writes())
	v.mainTipJudged(second, mainFailureChecks(old, first, second)...)
	if got := writesOf(f)[from:]; !slices.Equal(got, want) {
		t.Errorf("the pass on the second failing tip wrote %q; want %q", got, want)
	}
	bug := f.State().Issues[n-1]
	if len(bug.Comments) != 2 || bug.Comments[1].Author != app {
		t.Fatalf("the bug's comments = %+v; want its first move, then the App's comment", bug.Comments)
	}
	c := bug.Comments[1].Body
	for _, want := range []string{
		"`main` moved to `" + second + "`, which fails its checks too. This bug is open, so it's this bug's to fix too, and no second bug is filed.\n\n### Rule 1: verify.commands",
		"This command failed, exit status 1:\n\n```text\n" + mainTipBreaks + "\n```",
		"Its output ends:\n\n```text\nmain is broken again &lt;!-- issuedog:origin main=ffff",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("the comment =\n%s\nwant it to hold\n%s", c, want)
		}
	}
	if marker := "\n\n<!-- issuedog:failure tip=" + second + " -->"; !strings.HasSuffix(c, marker) || strings.Count(c, "<!--") != 1 {
		t.Errorf("the comment =\n%s\nwant it to end in its marker, its one marker,%s", c, marker)
	}
	if got := len(f.State().Issues); got != n {
		t.Errorf("the fake has %d issues; want no second bug", got)
	}
	v.tipSettle()
	v.tipQuiet("after the comment")

	v = v.restart()
	from, ran := len(f.Writes()), v.checksRan()
	v.passes(2)
	if got := writesOf(f)[from:]; len(got) != 0 || v.checksRan() != ran {
		t.Errorf("after the restart, the passes wrote %q and ran the commands %d times; want nothing", got, v.checksRan()-ran)
	}
	v.tipQuiet("after the restart")
}

// Once main's failure's bug closed, a later tip that fails files a new
// bug, not a comment on the closed one.
func TestMainFailureBugClosed(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v, old, n := mainFailureCut(t, f)
	first := v.mainFailureBreak("main is broken")
	v.mainFailureFailed(first, mainFailureChecks(old, first), mainFailureWrites(n))
	v.tipSettle()
	f.CloseBy(n, "owner")
	v.tipSettle()

	again := v.mainFailureBreak("main is broken again")
	from := len(f.Writes())
	v.mainTipJudged(again, mainFailureChecks(old, first, again)...)
	if got, want := writesOf(f)[from:], mainFailureWrites(n+1); !slices.Equal(got, want) {
		t.Errorf("the pass on the later failing tip wrote %q; want %q", got, want)
	}
	if c := len(f.State().Issues[n-1].Comments); c != 1 {
		t.Errorf("the closed bug has %d comments; want its first move alone", c)
	}
	v.mainFailureFiled(n+1, again, "`main` fails its checks at `"+again+"`.")
}

// A 422 on the bug's create is warned of once, and the tip's check is
// posted anyway, so the tip isn't checked again: the passes after write
// nothing more, log no second warning, and no issue is filed. It reads
// logr, so it isn't parallel.
func TestMainFailureRefused(t *testing.T) {
	f := newFake(t)
	v, old, n := mainFailureCut(t, f)
	tip := v.mainFailureBreak("main is broken")
	f.AnswerOnce(func(r githubtest.Request) bool { return r.Method == http.MethodPost && r.Path == "/issues" }, http.StatusUnprocessableEntity)
	stop := logtest.Capture(t, logr.W)
	v.mainFailureFailed(tip, mainFailureChecks(old, tip), []string{"POST /check-runs"})
	v.tipSettle()
	v.tipQuiet("after the refusal")
	logs := stop()
	warning := "o/r: main's failing tip " + tip + " isn't filed, so only its check is posted"
	if got := strings.Count(logs, warning); got != 1 {
		t.Errorf("the refusal was warned of %d times; want once, in\n%s", got, logs)
	}
	if got := len(f.State().Issues); got != n-1 {
		t.Errorf("the fake has %d issues; want none filed", got)
	}
}

// A crash just after each write of the filing, a write GitHub made whose
// answer was lost, then a fresh daemon: its first pass reads the tip's
// checks, finds none, checks the tip again, finds the bug filed, open, and
// makes only the writes left, so the bug ends filed once, moved once, with
// the tip's check. After a crash just after the check, the fresh daemon
// reads it, and runs and files nothing.
func TestMainFailureCrash(t *testing.T) {
	t.Parallel()
	for k, write := range mainFailureWrites(0) {
		t.Run(write, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			v, old, n := mainFailureCut(t, f)
			writes := mainFailureWrites(n)
			tip := v.mainFailureBreak("main is broken")
			method, path, _ := strings.Cut(writes[k], " ")
			f.BeforeRequest(func(r githubtest.Request) bool { return r.Method == method && r.Path == path },
				func() { f.FailWriteAfter(len(f.Writes()) + 1) })
			if err := v.d.Iterate(context.Background()); err == nil {
				t.Fatalf("the pass whose answer to %s was lost gave no error", writes[k])
			}
			f.FailWriteAfter(0)
			if got := writesOf(f); !slices.Equal(got[len(got)-k-1:], writes[:k+1]) {
				t.Fatalf("the pass wrote %q; want it to end in %q", got, writes[:k+1])
			}
			v = v.restart()
			ran, again := v.checksRan(), 1
			if writes[k] == "POST /check-runs" {
				again = 0
			}
			v.passes(3)
			if v.checksRan() != ran+again {
				t.Errorf("after the restart, the commands ran %d times; want %d", v.checksRan()-ran, again)
			}
			v.mainFailureFiled(n, tip, "### Rule 1: verify.commands")
			bySHA := func(a, b githubtest.CheckRunState) int { return strings.Compare(a.SHA, b.SHA) }
			got, want := slices.Clone(f.State().CheckRuns), mainFailureChecks(old, tip)
			slices.SortFunc(got, bySHA)
			slices.SortFunc(want, bySHA)
			if !slices.Equal(got, want) {
				t.Errorf("after the restart, the check runs = %+v; want %+v", got, want)
			}
			if got := len(f.State().Issues); got != n {
				t.Errorf("the fake has %d issues; want one filed", got)
			}
			v.tipQuiet("after the restart")
		})
	}
}

// Replay passes for the filing (SPEC §5.2): the bug and its first move,
// then the check, and with the bug for an earlier failing tip of main
// open, the comment on it, then the check. Each pass is a fresh daemon's,
// with its own bare clone, and the digest and assignment off, so its only
// writes are the filing's and the check.
func TestMainFailureReplay(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		open bool // the bug for an earlier failing tip of main is open
		want []string
	}{
		{"a bug", false, mainFailureWrites(1)},
		{"a comment on the open bug", true, []string{"POST /issues/1/comments", "POST /check-runs"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			base := newMainTipRig(t, newFake(t))
			tip := base.mainFailureBreak("main is broken")
			roots := map[*githubtest.Fake]string{}
			setup := func(tb testing.TB) *githubtest.Fake {
				f := newFake(tb)
				f.SetPermission(wholeRunOwner, "admin")
				f.SetGitRemote(base.o.url)
				if tt.open {
					earlier := strings.Repeat("e", 40)
					bug := f.AddIssue(app, "Fix main", "Main failed.\n\n"+mainFailureOrigin(earlier), "type:bug", "priority:p0")
					f.AddLabel(bug, app, "stage:ready")
					f.AddComment(bug, app, "Filed.\n\n"+tipFailureMove("ready", earlier))
				}
				f.ForgetWrites()
				roots[f] = t.TempDir()
				return f
			}
			pass := func(f *githubtest.Fake) error {
				v := &verdictRig{rig: newRig(t, f, base.o, roots[f]), o: base.o, cfg: base.cfg, ran: base.ran, noPick: true, mainTip: true}
				v.wire()
				v.d.Digest, v.d.Assign = false, false
				return v.d.Iterate(context.Background())
			}
			clean := setup(t)
			if err := pass(clean); err != nil {
				t.Fatal(err)
			}
			if got := writesOf(clean); !slices.Equal(got, tt.want) {
				t.Errorf("the clean pass wrote %q; want %q", got, tt.want)
			}
			if got, want := clean.State().CheckRuns, []githubtest.CheckRunState{mainTipCheck(tip, "failure")}; !slices.Equal(got, want) {
				t.Errorf("the clean pass left the check runs %+v; want %+v", got, want)
			}
			githubtest.Replay(t, setup, pass)
		})
	}
}
