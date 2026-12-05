package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/verify"
)

// mainJudged names only the tip judged, and mainFails only a judged
// failure: a daemon that judged none, or main's tip a success, doesn't
// fail.
func TestMainJudgedFails(t *testing.T) {
	d := &Daemon{}
	if d.mainJudged("") || d.mainJudged("abc") || d.mainFails() {
		t.Fatalf("a daemon that judged no tip has %q judged, or fails", "abc")
	}
	d.mainTip = tipJudged{Tip: "abc", Conclusion: checkSuccess}
	if !d.mainJudged("abc") || d.mainJudged("def") || d.mainFails() {
		t.Errorf("with abc judged success, abc judged = %v, def judged = %v, fails = %v; want true, false, false",
			d.mainJudged("abc"), d.mainJudged("def"), d.mainFails())
	}
	d.mainTip = tipJudged{Tip: "def", Conclusion: checkFailure}
	if !d.mainJudged("def") || d.mainJudged("abc") || !d.mainFails() {
		t.Errorf("with def judged failure, def judged = %v, abc judged = %v, fails = %v; want true, false, true",
			d.mainJudged("def"), d.mainJudged("abc"), d.mainFails())
	}
}

// With no verify.commands configured, main's tip isn't checked, and
// nothing is read, not even main: the daemon here has no clone to read.
func TestMainTipCheckNoCommandsConfigured(t *testing.T) {
	r := &Runs{Daemon: &Daemon{Config: &config.Config{}}, Commands: &verify.Commands{}}
	if ran, err := r.mainTipCheck(context.Background()); ran || err != nil {
		t.Errorf("mainTipCheck = %v, %v; want false, nil", ran, err)
	}
}

// The prune of a closed story's back-off keeps main's, as it belongs to no
// issue, and a judgment of main's tip ends its back-off, and keeps an open
// story branch's.
func TestMainJudgeEndsBackoff(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := &Daemon{}
	d.tipFail(mainBranch, "a", t0)
	d.tipFail("issuedog/1-a", "b", t0)
	d.tipFail("issuedog/2-c", "c", t0)
	d.closedListed = map[int]bool{2: true}
	(&Runs{Daemon: d}).pruneClosed()
	if _, ok := d.tipFailed["issuedog/2-c"]; ok || len(d.tipFailed) != 2 {
		t.Fatalf("after the prune, tipFailed = %+v; want main's and issuedog/1-a's", d.tipFailed)
	}
	d.mainJudge("a", checkSuccess)
	if _, got := d.tipBackedOff(mainBranch, "a", t0.Add(time.Minute)); got || d.mainTip != (tipJudged{Tip: "a", Conclusion: checkSuccess}) {
		t.Errorf("after a judgment, main's tip is backed off: %t, judged %+v; want not, and a's success", got, d.mainTip)
	}
	if _, got := d.tipBackedOff("issuedog/1-a", "b", t0.Add(time.Minute)); !got {
		t.Error("main's judgment ended a story branch's back-off; want it kept")
	}
}
