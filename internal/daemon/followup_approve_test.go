package daemon_test

import (
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// No follow-up waits for approval (SPEC §6.2, §9.2): its first move puts
// it at ready, so a trusted 👍 on it or on its addendum, which once
// approved it, writes nothing and is never read.

// A trusted 👍 on a follow-up at ready, as one moved by its first move,
// writes nothing, and isn't read.
func TestFollowUpThumbIgnored(t *testing.T) {
	t.Parallel()
	f := followFiled(func(testing.TB, *githubtest.Fake) {})(t)
	d := followDaemon(t, f, newOrigin(t))
	iterate(t, d)
	writes := len(f.Writes())
	f.AddIssueReaction(1, "owner", "+1")
	iterate(t, d)
	if got := f.Writes()[writes:]; len(got) != 0 {
		t.Errorf("a 👍 on the follow-up wrote %+v, want nothing", got)
	}
	if n := thumbReads(f, 0); n != 0 {
		t.Errorf("read the follow-up's reactions %d times, want none", n)
	}
	followState(t, f, []string{"priority:p3", "stage:ready"}, []string{startMove(7, "F1", "run3")})
}

// With step 1 as NewStep builds it, every trigger wired, a follow-up at
// intake with no first move gets it, and a 👍 on it is never read.
func TestFollowUpNewStep(t *testing.T) {
	t.Parallel()
	f := followFiled(func(t testing.TB, f *githubtest.Fake) { f.AddIssueReaction(1, "owner", "+1") })(t)
	iterate(t, newStepDaemon(t, f))
	followState(t, f, []string{"priority:p3", "stage:ready"}, []string{startMove(7, "F1", "run3")})
	if n := thumbReads(f, 0); n != 0 {
		t.Errorf("read the follow-up's reactions %d times, want none", n)
	}
}

// A trusted 👍 on a follow-up's addendum, or on the follow-up, writes
// nothing and is never read: a follow-up in a story at intake gets its
// first move, keyed by its run, not by any 👍, and once at ready, a 👍
// on either changes nothing.
func TestFollowUpAddendumThumbIgnored(t *testing.T) {
	t.Parallel()
	f := storyFollowUp(func(t testing.TB, f *githubtest.Fake) { f.AddReaction(1001, "owner", "+1") })(t)
	d := newStepDaemon(t, f)
	iterate(t, d)
	followState(t, f, []string{"priority:p3", "stage:ready"}, []string{startMove(7, "F1", "run3")})
	writes := len(f.Writes())
	f.AddReaction(1001, "owner2", "+1")
	f.AddIssueReaction(1, "owner", "+1")
	iterate(t, d)
	if got := f.Writes()[writes:]; len(got) != 0 {
		t.Errorf("the 👍s wrote %+v, want nothing", got)
	}
	for _, r := range f.Requests() {
		if strings.HasSuffix(r.Path, "/reactions") && (r.Path == "/issues/1/reactions" || strings.HasPrefix(r.Path, "/issues/comments/1001/")) {
			t.Errorf("read %s, a follow-up's or its addendum's reactions; want none", r.Path)
		}
	}
}
