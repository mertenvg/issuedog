package agent

import (
	"testing"

	"github.com/mertenvg/issuedog/internal/is"
)

// TestRunsSparesAnOverlappingRun: a run's cleanup kills every agent
// process only while no other run is counted; a nil Runs counts none.
func TestRunsSparesAnOverlappingRun(t *testing.T) {
	r := &Runs{}
	others := func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.others()
	}
	leaveTurn := r.Enter()
	is.False(t, others(), "a run alone")
	leaveBuild := r.Enter()
	is.True(t, others(), "a turn and a build overlap")
	leaveTurn()
	is.False(t, others(), "the build is alone again")
	leaveBuild()
	is.False(t, others())

	var none *Runs
	none.Enter()() // doesn't panic
}
