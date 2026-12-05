package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// Story verification's trigger and commands (SPEC §7.3, §8.1, §10.3), on a
// verdictRig wired as main's, with real temporary repos, that picks no
// task: story #1, planned into tasks #2 to #4 (doneParent), is due once
// they're closed, their closes judged, and its branch's tip checked as
// success, or with no branch, on main's commit. Its story_commands record
// the head of each run.

// storyVerifyBranch1 is story #1's branch, from its title, "Quotes expire".
const storyVerifyBranch1 = "issuedog/1-quotes-expire"

// storyVerifyRig is a verdictRig on a new fake, picking no task, with more
// of verify.commands, as newVerdictRigWith takes them, whose
// story_commands, with commands, record the head they run on, a line a
// run, in the file it returns, or else has no story_commands.
func storyVerifyRig(t *testing.T, commands bool, more string) (*githubtest.Fake, *verdictRig, string) {
	t.Helper()
	f := newFake(t)
	heads := filepath.Join(t.TempDir(), "heads")
	verify := ""
	if commands {
		verify = "  story_commands: [\"git rev-parse HEAD >> '" + heads + "'\"]\n"
	}
	return f, newVerdictRigVerify(t, f, 3, "", more, verify).pickOff(), heads
}

// storyVerifyHeads are the heads the story commands ran on, in order.
func storyVerifyHeads(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(data))
}

// storyVerifyCut cuts story #1's branch in v's origin, pushes a commit of
// the story's to it, and returns that tip.
func (v *verdictRig) storyVerifyCut() string {
	v.t.Helper()
	v.tipCut(storyVerifyBranch1)
	return v.tipPush(storyVerifyBranch1, map[string]string{"story.txt": "the story's change\n"})
}

// storyVerifyPlanned files story #1 with doneParent and runs the pass that
// creates its children, #2 to #4, and checks its branch's tip, if any.
func (v *verdictRig) storyVerifyPlanned() {
	v.t.Helper()
	doneParent(v.t, v.f, "story", storyTasks)
	v.pass()
	if got := v.f.State().Issues[0].SubIssues; len(got) < 3 || !slices.Equal(got[:3], []int{2, 3, 4}) {
		v.t.Fatalf("the story's sub-issues are %v; want its tasks, 2 to 4, first", got)
	}
}

// storyVerifyClose closes each of ns by the owner.
func (v *verdictRig) storyVerifyClose(ns ...int) {
	for _, n := range ns {
		v.f.CloseBy(n, "owner")
	}
}

// storyVerifyRuns runs a pass, which must run the story commands once
// more, on head, and returns the requests it made.
func (v *verdictRig) storyVerifyRuns(heads, head string) []githubtest.Request {
	v.t.Helper()
	before := storyVerifyHeads(v.t, heads)
	from := len(v.f.Requests())
	v.pass()
	if got, want := storyVerifyHeads(v.t, heads), append(slices.Clone(before), head); !slices.Equal(got, want) {
		v.t.Fatalf("the story commands ran on %v; want %v", got, want)
	}
	return v.f.Requests()[from:]
}

// storyVerifyNone runs n passes, which must run no story command.
func (v *verdictRig) storyVerifyNone(heads string, n int, why string) {
	v.t.Helper()
	before := storyVerifyHeads(v.t, heads)
	v.passes(n)
	if got := storyVerifyHeads(v.t, heads); !slices.Equal(got, before) {
		v.t.Fatalf("%s: the story commands ran on %v; want only %v", why, got, before)
	}
}

// storyVerifySettles runs the pass that reads what the pass before wrote,
// such as the digest's assignment of the finished story, which must run
// no story command, then an unchanged pass, which must make no request
// but 304s (quietPass).
func (v *verdictRig) storyVerifySettles(heads, step string) {
	v.t.Helper()
	v.storyVerifyNone(heads, 1, step)
	v.quietPass(step)
}

// countPath is how many of reqs are to path.
func countPath(reqs []githubtest.Request, path string) int {
	n := 0
	for _, r := range reqs {
		if r.Path == path {
			n++
		}
	}
	return n
}

// A story with closed, judged children and a tip checked as success gets
// its story commands run once, on that tip, in a pass that reads its
// sub-issues once, and the passes after run nothing and make no request
// but 304s. An open child holds it back first. A new tip, once checked,
// gets one more run, and so does a new sub-issue list, as for a task
// added below the story and closed, but not while it's open.
func TestStoryVerifyRunsOnTheTip(t *testing.T) {
	t.Parallel()
	f, v, heads := storyVerifyRig(t, true, "")
	tip := v.storyVerifyCut()
	v.storyVerifyPlanned()
	v.storyVerifyClose(2, 3)
	v.storyVerifyNone(heads, 3, "with #4 open")

	v.storyVerifyClose(4)
	reqs := v.storyVerifyRuns(heads, tip)
	if n := countPath(reqs, "/issues/1/sub_issues"); n != 1 {
		t.Errorf("the pass that ran the commands read the story's sub-issues %d times; want once", n)
	}
	v.storyVerifySettles(heads, "the passes after the story commands ran")
	v.quietPass("again")

	ran := v.checksRan()
	tip2 := v.tipPush(storyVerifyBranch1, map[string]string{"more.txt": "more of the story\n"})
	v.storyVerifyNone(heads, 1, "a pass that checks the new tip")
	if v.checksRan() != ran+1 {
		t.Fatalf("the new tip's pass ran the checks %d times; want once", v.checksRan()-ran)
	}
	v.storyVerifyRuns(heads, tip2)
	v.storyVerifySettles(heads, "the passes after the story commands ran on the new tip")

	extra := pickStoryTask(f, "One more thing")
	v.storyVerifyNone(heads, 2, "with an open task below the story")
	f.CloseBy(extra, "owner")
	v.storyVerifyRuns(heads, tip2)
	v.storyVerifySettles(heads, "the passes after the story commands ran with #"+strconv.Itoa(extra)+" below the story")
}

// A story whose branch's tip is checked as failure isn't due, even once
// the bug filed for it is closed, and the next tip, checked as success, is.
func TestStoryVerifyFailingTip(t *testing.T) {
	t.Parallel()
	f, v, heads := storyVerifyRig(t, true, `, "test ! -f breaks.txt"`)
	v.tipCut(storyVerifyBranch1)
	v.tipPush(storyVerifyBranch1, map[string]string{"breaks.txt": "broken\n"})
	v.storyVerifyPlanned()
	if got := tipLast(t, f); got.Conclusion != "failure" {
		t.Fatalf("the tip's check is %+v; want failure", got)
	}
	bug := slices.IndexFunc(f.State().Issues, func(is githubtest.IssueState) bool { return slices.Contains(is.Labels, "type:bug") }) + 1
	if bug == 0 {
		t.Fatal("the failing tip filed no bug")
	}
	v.storyVerifyClose(2, 3, 4, bug)
	v.storyVerifyNone(heads, 3, "with a failing tip")

	fixed := v.tipPush(storyVerifyBranch1, map[string]string{"breaks.txt": ""})
	v.storyVerifyNone(heads, 1, "a pass that checks the fixed tip")
	v.storyVerifyRuns(heads, fixed)
}

// A story with no branch, as when its only tasks were human tasks, is due
// on main's commit, with no tip check waited for.
func TestStoryVerifyNoBranch(t *testing.T) {
	t.Parallel()
	_, v, heads := storyVerifyRig(t, true, "")
	v.storyVerifyPlanned()
	v.storyVerifyClose(2, 3, 4)
	ran := v.checksRan()
	v.storyVerifyRuns(heads, v.mainSHA())
	if v.checksRan() != ran {
		t.Errorf("the checks ran %d times; want none, as no tip is checked", v.checksRan()-ran)
	}
	v.storyVerifySettles(heads, "the passes after")
}

// With no story_commands, nothing runs, and the story is kept as passed:
// once settled, the passes make no request but 304s.
func TestStoryVerifyNoCommands(t *testing.T) {
	t.Parallel()
	_, v, heads := storyVerifyRig(t, false, "")
	v.storyVerifyCut()
	v.storyVerifyPlanned()
	v.storyVerifyClose(2, 3, 4)
	v.pass()
	v.storyVerifySettles(heads, "a story kept with no results")
	v.quietPass("again")
	if got := storyVerifyHeads(t, heads); len(got) != 0 {
		t.Fatalf("with no story_commands, they ran on %v", got)
	}
}

// A story held by /hold isn't due.
func TestStoryVerifyHeld(t *testing.T) {
	t.Parallel()
	f, v, heads := storyVerifyRig(t, true, "")
	v.storyVerifyCut()
	v.storyVerifyPlanned()
	f.AddComment(1, "owner", "/hold")
	v.storyVerifyClose(2, 3, 4)
	v.storyVerifyNone(heads, 3, "with the story held")
	if got := pickStage(f, 1); got != "stage:held" {
		t.Fatalf("the story is at %s; want held", got)
	}
}

// A clean story-verify marker naming the tip and the story's sub-issue
// list stops the run, and once settled the passes make no request but
// 304s; one naming another tip or list doesn't, nor does one someone else
// wrote.
func TestStoryVerifyMarker(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, author, tip, children string
		runs                        bool
	}{
		{"the same tip and list", app, "", "2,3,4", false},
		{"another tip", app, strings.Repeat("a", 40), "2,3,4", true},
		{"another list", app, "", "2,3", true},
		{"someone else's", "owner", "", "2,3,4", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, v, heads := storyVerifyRig(t, true, "")
			tip := v.storyVerifyCut()
			v.storyVerifyPlanned()
			named := c.tip
			if named == "" {
				named = tip
			}
			f.AddComment(1, c.author, "The story passed.\n\n<!-- issuedog:story-verify verdict=pass run=sv1 tip="+named+" children="+c.children+" -->")
			v.storyVerifyClose(2, 3, 4)
			if c.runs {
				v.storyVerifyRuns(heads, tip)
			} else {
				v.storyVerifyNone(heads, 1, "with a marker naming the tip and list")
			}
			v.storyVerifySettles(heads, "the passes after")
			v.quietPass("again")
		})
	}
}

// Only the first due story, by priority then number, gets its story
// commands run in a pass: a later story, at p1, with no children and no
// branch, on main's commit, before story #1, at p2, which the next pass
// runs.
func TestStoryVerifyOneStoryAPass(t *testing.T) {
	t.Parallel()
	f, v, heads := storyVerifyRig(t, true, "")
	tip := v.storyVerifyCut()
	v.storyVerifyPlanned()
	storyVerifyEmpty(t, f)
	v.storyVerifyClose(2, 3, 4)
	v.storyVerifyRuns(heads, v.mainSHA())
	v.storyVerifyRuns(heads, tip)
	v.storyVerifySettles(heads, "the passes after both ran")
}

// storyVerifyEmpty files a story at priority:p1, planned into tasks by a
// plan that skips review, whose created record names no children, and
// returns its number.
func storyVerifyEmpty(t *testing.T, f *githubtest.Fake) int {
	t.Helper()
	n := f.AddIssue("owner", "Nothing left", "The story.", "type:story", "priority:p1")
	f.AddLabel(n, app, "stage:planning")
	f.AddComment(n, app, "<!-- issuedog:transition from=intake to=planning run=a -->")
	c := f.Client(t)
	s, err := c.Snapshot(context.Background(), "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	a := &daemon.Applier{Client: c, Owner: "o", Repo: "r", AppSlug: slug}
	m := daemon.Move{To: state.Planned, Trigger: state.TriggerPlanNoReview, Key: state.Key{Field: "run", ID: "p1"}, PlanRev: 1,
		Text: planText(n, 1), Markers: []github.Marker{planData(t, storyTasks)}}
	if err := a.Transition(context.Background(), s, clean, m); err != nil {
		t.Fatal(err)
	}
	f.AddComment(n, app, "Every child is created.\n\n<!-- issuedog:created rev=1 children=none -->")
	return n
}

// A story verified by a clean story-verify marker, or with its story
// commands' results kept, reads no sub-issue list again when an issue
// that isn't below it closes, nor runs anything (#1029).
func TestStoryVerifyUnrelatedClose(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		marker bool
	}{
		{"kept results", false},
		{"a marker", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, v, heads := storyVerifyRig(t, true, "")
			tip := v.storyVerifyCut()
			v.storyVerifyPlanned()
			if c.marker {
				f.AddComment(1, app, "The story passed.\n\n<!-- issuedog:story-verify verdict=pass run=sv1 tip="+tip+" children=2,3,4 -->")
			}
			v.storyVerifyClose(2, 3, 4)
			if c.marker {
				v.storyVerifyNone(heads, 1, "with a marker naming the tip and list")
			} else {
				v.storyVerifyRuns(heads, tip)
			}
			v.storyVerifySettles(heads, "the passes after")

			from := len(f.Requests())
			other := f.AddIssue("owner", "Elsewhere", "Not below the story.", "type:task", "priority:p3")
			f.CloseBy(other, "owner")
			v.storyVerifyNone(heads, 2, "with #"+strconv.Itoa(other)+" closed")
			if n := countPath(f.Requests()[from:], "/issues/1/sub_issues"); n != 0 {
				t.Errorf("the passes after #%d closed read the story's sub-issues %d times; want none", other, n)
			}
		})
	}
}
