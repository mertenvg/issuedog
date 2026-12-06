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

// A round's failures are kept past its applied run, whose apply ends its
// count in memory: the account still reads them, and a later failed run's
// with them, while the cap's error reads only that one. A second applied
// run keeps both, accountFailures gives a copy, and a new round's replace
// them, or, with none, drop them.
func TestKeepFailuresPastApply(t *testing.T) {
	t.Parallel()
	const key, next = "in-progress-50", "in-progress-90"
	r := &Runs{}
	round := Lease{Issue: 4, AttemptKey: key}
	apply := func(l Lease) {
		r.keep(l)
		delete(r.attempts, countKey(l.Issue, l.AttemptKey))
		delete(r.failures, countKey(l.Issue, l.AttemptKey))
	}
	r.count(Lease{Issue: 4, AttemptKey: key, Attempt: 1, PublicFailure: "rule a: one"})
	apply(Lease{Issue: 4, AttemptKey: key, Attempt: 2})
	if got, want := r.accountFailures(round), map[int]string{1: "rule a: one"}; !maps.Equal(got, want) {
		t.Errorf("after the apply, the account's failures = %v, want %v", got, want)
	}
	if got := roundFailures(round, r.failures); got != nil {
		t.Errorf("after the apply, the cap's error reads failures %v, want none", got)
	}

	r.count(Lease{Issue: 4, AttemptKey: key, Attempt: 3, PublicFailure: publicCauseLogged})
	want := map[int]string{1: "rule a: one", 3: publicCauseLogged}
	if got := r.accountFailures(round); !maps.Equal(got, want) {
		t.Errorf("after a later failed run, the account's failures = %v, want %v", got, want)
	}
	if got := roundFailures(round, r.failures); !maps.Equal(got, map[int]string{3: publicCauseLogged}) {
		t.Errorf("after a later failed run, the cap's error reads failures %v, want only attempt 3's", got)
	}
	got := r.accountFailures(round)
	got[1] = "changed"
	if r.kept[4].Failures[1] != "rule a: one" {
		t.Errorf("accountFailures shares its map with what's kept")
	}

	apply(Lease{Issue: 4, AttemptKey: key, Attempt: 4})
	if got := r.accountFailures(round); !maps.Equal(got, want) {
		t.Errorf("after a second apply, the account's failures = %v, want %v", got, want)
	}
	if got := r.accountFailures(Lease{Issue: 5, AttemptKey: key}); got != nil {
		t.Errorf("another issue's account's failures = %v, want none", got)
	}
	if got := r.accountFailures(Lease{Issue: 4, AttemptKey: next}); got != nil {
		t.Errorf("a new round's account's failures = %v, want none", got)
	}

	r.count(Lease{Issue: 4, AttemptKey: next, Attempt: 1, PublicFailure: "rule b: two"})
	apply(Lease{Issue: 4, AttemptKey: next, Attempt: 2})
	if k := r.kept[4]; k.Key != next || !maps.Equal(k.Failures, map[int]string{1: "rule b: two"}) {
		t.Errorf("after a new round's apply, kept %+v; want its failures alone", k)
	}
	apply(Lease{Issue: 4, AttemptKey: "in-progress-120", Attempt: 1})
	if k, ok := r.kept[4]; ok {
		t.Errorf("after an apply of a round with no failures, kept %+v; want none", k)
	}
}
