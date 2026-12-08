package daemon_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// A conflict bug's head that fails its checks once it's the story branch's
// tip (SPEC §7.5, When the branch moves under a failure's bug): here a
// command that passed at the bug's verifying fails afterwards, as a flaky
// test does. Step 4 checks the head in the fast-forward's pass, before
// step 2 reads the bug's PR as merged, so the conflict bug is still open,
// but its own head is the tip, so the failure isn't a comment on it: it
// files a new bug for the tip, then posts the tip's check. The pass after
// closes the conflict bug as completed, on its PR's merge, which leaves the
// new bug open, the one open failure's bug for the tip. The passes after,
// and a restart's, file nothing more, and the restart's make no request
// for the story's sub-issues, as the open bug it holds holds the failure.
func TestConflictFFHeadFails(t *testing.T) {
	t.Parallel()
	broken := filepath.Join(t.TempDir(), "broken")
	c := conflictFFReadyWith(t, false, `, "test ! -f '`+broken+`'"`)
	f, v := c.f, c.v
	v.pickOff()
	if err := os.WriteFile(broken, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	filed := c.pr + 1
	writes := len(f.Writes())
	v.pass()
	if got := v.originTip(tipBranch); got != c.head {
		t.Fatalf("the fast-forward's pass left the story branch at %s; want the bug's head %s", got, c.head)
	}
	if got, want := writesOf(f)[writes:], append([]string{"PATCH /issues/2"}, tipFailureWrites(filed)...); !slices.Equal(got, want) {
		t.Errorf("the fast-forward's pass wrote %q; want %q, the new bug's filing, then the tip's check", got, want)
	}
	if got := f.State().CheckRuns; !slices.Contains(got, tipCheck(c.head, tipBranch, "failure")) {
		t.Errorf("the checks are %+v; want failure on the head %s", got, c.head)
	}
	if got := storyFailureComments(f, c.bug, "<!-- issuedog:failure "); len(got) != 0 {
		t.Errorf("the conflict bug's failure comments = %q; want none, as the failing tip is its own head", got)
	}
	is := f.State().Issues[filed-1]
	if is.Closed || is.Parent != 1 || !strings.HasSuffix(is.Body, "\n\n"+tipFailureOrigin(c.head, false)) ||
		is.Title != "Fix story #1's branch, which fails its checks at "+c.head[:7] {
		t.Fatalf("#%d = %+v; want the open bug for the failing tip %s below the story", filed, is, c.head)
	}

	v.pass()
	if !f.State().Issues[c.bug-1].Closed {
		t.Fatalf("the close's pass left the conflict bug open; want it closed on its PR's merge")
	}
	v.passes(2)
	v.quietPass("after the close")
	if got := pickStage(f, c.bug); got != "stage:completed" {
		t.Errorf("the conflict bug is at %s; want stage:completed", got)
	}
	open := func() []int {
		var bugs []int
		for _, is := range f.State().Issues {
			if !is.Closed && is.Parent == 1 && strings.Contains(is.Body, tipFailureOrigin(c.head, false)) {
				bugs = append(bugs, is.Number)
			}
		}
		return bugs
	}
	if got := open(); !slices.Equal(got, []int{filed}) {
		t.Errorf("the open failure's bugs for the tip %s are %v; want #%d alone", c.head, got, filed)
	}

	v = v.restart()
	from, writes := len(f.Requests()), len(f.Writes())
	v.passes(2)
	if got := writesOf(f)[writes:]; len(got) != 0 {
		t.Errorf("after the restart, the passes wrote %q; want nothing", got)
	}
	for _, r := range f.Requests()[from:] {
		if r.Path == "/issues/1/sub_issues" {
			t.Errorf("after the restart, the passes sent %+v; want no request to file the tip's failure, which #%d holds", r, filed)
		}
	}
	if got := open(); !slices.Equal(got, []int{filed}) || len(f.State().Issues) != filed {
		t.Errorf("after the restart, the open failure's bugs for the tip %s are %v, of %d issues; want #%d alone, of %d",
			c.head, got, len(f.State().Issues), filed, filed)
	}
	if got := f.State().CheckRuns; slices.ContainsFunc(got, func(r githubtest.CheckRunState) bool {
		return r.SHA == c.head && r.Name == github.TipCheck && r != tipCheck(c.head, tipBranch, "failure")
	}) {
		t.Errorf("the checks are %+v; want the head's tip check the failure alone", got)
	}
}
