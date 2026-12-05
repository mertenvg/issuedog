package daemon_test

import (
	"reflect"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
)

// Two failed runs in one round leave an ended lease holding both causes,
// by attempt, the last as its PublicFailure too. A restart that reads it
// keeps them: its next failed run's lease holds all three, and the cap's
// error still quotes the last.
func TestFailedRunsKeepEveryCause(t *testing.T) {
	t.Parallel()
	const sub = `run failed with subtype "error_max_turns"`
	f := newFake(t)
	answer := interview(f)
	o, root := newOrigin(t), t.TempDir()
	rig := func() *rig {
		g := newRig(t, f, o, root)
		g.d.Config.Loop.MaxAttempts = 3
		g.stage.pending = func(daemon.Input) bool { return true }
		return g
	}
	g := rig()
	for _, out := range []string{"claude crashed", failOut} {
		g.claude(out, 1)
		if err := g.work(1); err != nil {
			t.Fatal(err)
		}
	}
	want := map[int]string{1: "(in the daemon's log)", 2: sub}
	if l := g.lease(); !l.Failed || l.Attempt != 2 || !reflect.DeepEqual(l.Failures, want) || l.PublicFailure != sub {
		t.Fatalf("after two failed runs, lease %+v; want attempt 2 with failures %v, the last %q", l, want, sub)
	}
	g = rig()
	g.claude("claude crashed", 1)
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	want[3] = "(in the daemon's log)"
	if l := g.lease(); l.Attempt != 3 || !reflect.DeepEqual(l.Failures, want) {
		t.Errorf("after a restart and a third failed run, lease %+v; want attempt 3 with failures %v", l, want)
	}
	wantCap := capText(3) + "\n\nThe last attempt failed; see the daemon's log for why.\n\n" + capError(answer)
	if got := newestComment(f, 1); got != wantCap {
		t.Errorf("the attempt cap's error =\n%s\nwant\n%s", got, wantCap)
	}
}
