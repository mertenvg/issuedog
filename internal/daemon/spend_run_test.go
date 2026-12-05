package daemon_test

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/logr/v2"
)

// costing is out, a result the fake claude prints, reporting usd as its
// total_cost_usd.
func costing(out string, usd float64) string {
	return strings.Replace(out, `{"type":"result",`, fmt.Sprintf(`{"type":"result","total_cost_usd":%g,`, usd), 1)
}

// ceiling sets the spending ceiling in g's config.
func (g *rig) ceiling(usd float64) { g.d.Config.Spending.MonthlyCeilingUSD = &usd }

// spent writes g's spend record: month's total, as of run last.
func (g *rig) spent(month string, usd float64, last string) {
	g.t.Helper()
	data := fmt.Sprintf(`{"month":%q,"total_usd":%g,"last_run":%q}`, month, usd, last)
	if err := os.WriteFile(g.path("state", "spend.json"), []byte(data), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

// spend reads g's spend record as it is on disk.
func (g *rig) spend() (month string, usd float64, last string) {
	g.t.Helper()
	var rec struct {
		Month    string  `json:"month"`
		TotalUSD float64 `json:"total_usd"`
		LastRun  string  `json:"last_run"`
	}
	data, err := os.ReadFile(g.path("state", "spend.json"))
	if err != nil {
		g.t.Fatal(err)
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		g.t.Fatal(err)
	}
	return rec.Month, rec.TotalUSD, rec.LastRun
}

// A run's reported cost is added to the month's spend, whether the run
// succeeded, failed or hit a usage limit.
func TestSpendAddsEachRunsCost(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		out  string
		exit int
	}{
		"success":     {okOut, 0},
		"failed":      {failOut, 1},
		"usage limit": {limitOut("error_during_execution", githubtest.Start.Add(time.Hour)), 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			interview(f)
			g := newRig(t, f, newOrigin(t), t.TempDir())
			g.claude(costing(tt.out, 0.12), tt.exit)
			if err := g.work(1); err != nil {
				t.Fatal(err)
			}
			if month, usd, last := g.spend(); g.runs() != 1 || month != "2026-01" || usd != 0.12 || last != "run1" {
				t.Errorf("after %d runs the record is %s, $%g, last %s; want one run, and 2026-01 at $0.12 by run1", g.runs(), month, usd, last)
			}
		})
	}
}

// A saved result a restart resumes adds its cost once, however often its
// lease is applied again.
func TestSpendResumeAddsOnce(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	answer := interview(f)
	root := t.TempDir()
	saveRun(t, root, "saved", costing(okOut, 0.3), answer)
	rig := func() *rig {
		g := newRig(t, f, newOrigin(t), root)
		g.claude(failOut, 1)
		return g
	}
	g := rig()
	g.spent("2026-01", 0.2, "earlier")
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	comments := f.State().Issues[0].Comments
	if last := comments[len(comments)-1].Body; last != specWritten("saved", answer) || g.runs() != 0 {
		t.Errorf("newest comment %q, after %d runs; want the saved result applied with no run", last, g.runs())
	}
	if month, usd, last := g.spend(); month != "2026-01" || !near(usd, 0.5) || last != "saved" {
		t.Errorf("the record is %s, $%g, last %s; want 2026-01 at $0.5 by saved", month, usd, last)
	}
	// The same lease again, as a crash in finish leaves it, to a fresh
	// daemon and then to the same one.
	saveRun(t, root, "saved", costing(okOut, 0.3), answer)
	g = rig()
	for range 2 {
		if err := g.work(1); err != nil {
			t.Fatal(err)
		}
	}
	if month, usd, _ := g.spend(); month != "2026-01" || !near(usd, 0.5) || g.runs() != 0 {
		t.Errorf("after the lease again the record is %s, $%g, with %d runs; want 2026-01 at $0.5 still, and no run", month, usd, g.runs())
	}
}

// With the ceiling reached, a pass starts no run on a ready issue, posts
// nothing and writes no lease, and says why once a month. The next UTC
// month the run starts, and its cost opens the month's total.
func TestSpendCeilingHoldsUntilNextMonth(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	f := newFake(t)
	answer := interview(f)
	g := newRig(t, f, newOrigin(t), t.TempDir())
	g.ceiling(0.10)
	g.spent("2026-01", 0.12, "earlier")
	g.claude(costing(okOut, 0.07), 0)
	logs := logtest.Capture(t, logr.I)
	writes := len(f.Writes())
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	if g.runs() != 0 || len(f.Writes()) != writes || g.lease().RunID != "" || len(g.leftovers()) != 0 {
		t.Errorf("with the ceiling reached: %d runs, writes %+v, lease %+v, left %v; want none of each",
			g.runs(), f.Writes()[writes:], g.lease(), g.leftovers())
	}
	want := "stage work waits for the spending ceiling: the month's spend is $0.12, at or above the ceiling of $0.10, until 2026-02-01T00:00:00Z"
	if got := logs(); strings.Count(got, want) != 1 {
		t.Errorf("the log is %q; want %q once", got, want)
	}
	logs = logtest.Capture(t, logr.I)
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	if got := logs(); strings.Contains(got, "spending ceiling") || g.runs() != 0 {
		t.Errorf("a second pass logged %q and ran %d times; want no new line and no run", got, g.runs())
	}
	g.now = time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	comments := f.State().Issues[0].Comments
	if last := comments[len(comments)-1].Body; last != specWritten("run1", answer) || g.runs() != 1 {
		t.Errorf("in the next month: newest comment %q after %d runs; want run1 applied", last, g.runs())
	}
	if month, usd, last := g.spend(); month != "2026-02" || usd != 0.07 || last != "run1" {
		t.Errorf("the record is %s, $%g, last %s; want 2026-02 at $0.07 by run1", month, usd, last)
	}
}

// With the ceiling reached, a saved result is still applied, and its cost
// added, while no new run starts.
func TestSpendCeilingAppliesSavedResult(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	answer := interview(f)
	root := t.TempDir()
	saveRun(t, root, "saved", costing(okOut, 0.05), answer)
	g := newRig(t, f, newOrigin(t), root)
	g.ceiling(0.10)
	g.spent("2026-01", 0.12, "earlier")
	g.claude(okOut, 0)
	if err := g.work(1); err != nil {
		t.Fatal(err)
	}
	comments := f.State().Issues[0].Comments
	if last := comments[len(comments)-1].Body; last != specWritten("saved", answer) || g.runs() != 0 || len(g.leftovers()) != 0 {
		t.Errorf("newest comment %q, after %d runs, left %v; want the saved result applied, no run and nothing left", last, g.runs(), g.leftovers())
	}
	if _, usd, _ := g.spend(); !near(usd, 0.17) {
		t.Errorf("the month's total is $%g; want $0.17", usd)
	}
}

// With no ceiling set, or no spend record, or a record that can't be read,
// nothing is held: the run starts and is applied as it would be anyway,
// and an unreadable record is warned of.
func TestSpendHoldsNothingWithoutCeilingOrRecord(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	for name, tt := range map[string]struct {
		setup func(g *rig)
		warn  bool
	}{
		"no ceiling": {setup: func(g *rig) { g.spent("2026-01", 0.12, "earlier") }},
		"no record": {setup: func(g *rig) {
			g.ceiling(0.10)
			g.d.Spend = nil
		}},
		"unreadable record": {setup: func(g *rig) {
			g.ceiling(0.10)
			if err := os.WriteFile(g.path("state", "spend.json"), []byte("not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, warn: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			answer := interview(f)
			g := newRig(t, f, newOrigin(t), t.TempDir())
			g.d.Config.Loop.MaxAttempts = 1
			tt.setup(g)
			g.claude(costing(okOut, 0.07), 0)
			warns := logtest.Capture(t, logr.W)
			if err := g.work(1); err != nil {
				t.Fatal(err)
			}
			is := f.State().Issues[0]
			if last := is.Comments[len(is.Comments)-1].Body; last != specWritten("run1", answer) || g.runs() != 1 || len(g.leftovers()) != 0 {
				t.Errorf("newest comment %q, after %d runs, left %v; want run1 applied", last, g.runs(), g.leftovers())
			}
			want := "run run1's cost isn't added to the month's spend: read the spend record"
			if got := warns(); strings.Contains(got, want) != tt.warn {
				t.Errorf("the warnings are %q; want %q there %t", got, want, tt.warn)
			}
		})
	}
}

// With the ceiling reached, Iterate still applies commands and keeps the
// digest, while no stage run starts.
func TestSpendCeilingKeepsSteps(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	interview(f)
	o := newOrigin(t)
	o.commit(config.Path, "types: labels\nspending:\n  monthly_ceiling_usd: 0.10\n")
	g := newRig(t, f, o, t.TempDir())
	g.d.Digest = true
	g.spent("2026-01", 0.12, "earlier")
	g.claude(okOut, 0)
	f.AddComment(1, "owner", "/priority p1")
	iterate(t, g.d)
	st := f.State()
	if !slices.Contains(st.Issues[0].Labels, "priority:p1") || g.runs() != 0 {
		t.Errorf("labels %v after %d runs; want /priority p1 applied and no run", st.Issues[0].Labels, g.runs())
	}
	if !slices.ContainsFunc(st.Issues, func(is githubtest.IssueState) bool { return is.Title == "issuedog digest" }) {
		t.Errorf("no digest among %d issues; want the digest kept", len(st.Issues))
	}
	f.AddComment(1, "owner", "/hold")
	iterate(t, g.d)
	if labels := f.State().Issues[0].Labels; !slices.Contains(labels, "stage:held") || g.runs() != 0 {
		t.Errorf("labels %v after %d runs; want /hold applied and no run", labels, g.runs())
	}
}

// near reports whether a total of floats is b, give or take their rounding.
func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// A record that can't be read is warned of by the pass's ceiling check,
// though no run starts whose cost would fail to add, once while it stays
// so, and not once it's read.
func TestSpendUnreadableWarnedByCeilingCheck(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	f := newFake(t)
	g := newRig(t, f, newOrigin(t), t.TempDir())
	g.ceiling(0.10)
	corrupt := func() {
		if err := os.WriteFile(g.path("state", "spend.json"), []byte("not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pass := func() string {
		t.Helper()
		warns := logtest.Capture(t, logr.W)
		if err := g.r.Work(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		return warns()
	}
	want := "the spending ceiling holds nothing, as the month's spend can't be read: read the spend record"
	corrupt()
	if got := pass(); strings.Count(got, want) != 1 || strings.Contains(got, "isn't added") {
		t.Errorf("the first pass warned %q; want %q once, and no add's warning", got, want)
	}
	if got := pass(); strings.Contains(got, want) {
		t.Errorf("a second pass warned %q; want no new warning", got)
	}
	g.spent("2026-01", 0.12, "earlier")
	if got := pass(); strings.Contains(got, want) {
		t.Errorf("the pass after the record was fixed warned %q; want no warning", got)
	}
}
