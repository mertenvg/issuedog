package daemon

import (
	"maps"
	"testing"
)

// Two failed runs of a round are kept in memory by attempt, the latest
// standing as the last failure; an ended lease's failures, as a restart
// reads them, are kept as a fresh Runs's memory; and roundFailures gives a
// copy.
func TestCountKeepsEveryFailure(t *testing.T) {
	t.Parallel()
	r := &Runs{}
	key := countKey(4, "in-progress-50")
	for k, f := range []string{"rule a: one", publicCauseLogged} {
		r.count(Lease{Issue: 4, AttemptKey: "in-progress-50", Attempt: k + 1, PublicFailure: f})
	}
	want := map[int]string{1: "rule a: one", 2: publicCauseLogged}
	if !maps.Equal(r.failures[key], want) || latestFailure(r.failures[key]) != publicCauseLogged {
		t.Fatalf("failures = %v, want %v, the last %q", r.failures[key], want, publicCauseLogged)
	}
	ended := Lease{Issue: 4, AttemptKey: "in-progress-50", Attempt: 2, Failed: true, PublicFailure: publicCauseLogged, Failures: roundFailures(Lease{Issue: 4, AttemptKey: "in-progress-50"}, r.failures)}
	restarted := &Runs{}
	if n := restarted.count(ended); n != 2 || !maps.Equal(restarted.failures[key], want) {
		t.Errorf("after a restart, count %d, failures %v; want 2 and %v", n, restarted.failures[key], want)
	}
	got := roundFailures(Lease{Issue: 4, AttemptKey: "in-progress-50"}, restarted.failures)
	got[1] = "changed"
	if restarted.failures[key][1] != "rule a: one" {
		t.Errorf("roundFailures shares its map with memory")
	}
	if got := roundFailures(Lease{Issue: 5, AttemptKey: "in-progress-50"}, restarted.failures); got != nil {
		t.Errorf("another issue's failures = %v, want none", got)
	}
}
