package daemon

import (
	"context"
	"testing"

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
