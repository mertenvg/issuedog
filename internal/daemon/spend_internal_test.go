package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	spendDec   = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	spendJan   = time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)
	spendLater = time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC)
)

func newSpend(t *testing.T) (*Spend, string) {
	t.Helper()
	dir := t.TempDir()
	return &Spend{Path: filepath.Join(dir, "spend.json")}, dir
}

func mustAdd(t *testing.T, s *Spend, now time.Time, runID string, usd float64) {
	t.Helper()
	if err := s.Add(now, runID, usd); err != nil {
		t.Fatalf("Add(%s, %s, %v): %v", now, runID, usd, err)
	}
}

// Adds of different runs are summed into the month's total, the record is
// written through a temp file that is gone after, and a fresh Spend on the
// same path reads the same total back.
func TestSpendAddSumsAndReadsBack(t *testing.T) {
	t.Parallel()
	s, dir := newSpend(t)
	mustAdd(t, s, spendDec, "ab12", 0.5)
	mustAdd(t, s, spendLater, "cd34", 0.25)
	if got := s.Total(spendDec); got != 0.75 {
		t.Errorf("Total = %v, want 0.75", got)
	}
	if got := sweepDirNames(t, dir); !slices.Equal(got, []string{"spend.json"}) {
		t.Errorf("the dir holds %q after the adds, want only spend.json", got)
	}
	data, err := os.ReadFile(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	var rec spendRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	if rec != (spendRecord{Month: "2026-12", TotalUSD: 0.75, LastRun: "cd34"}) {
		t.Errorf("spend.json = %s", data)
	}
	again := &Spend{Path: s.Path}
	if got := again.Total(spendDec); got != 0.75 {
		t.Errorf("a fresh Spend's Total = %v, want 0.75", got)
	}
	mustAdd(t, again, spendDec, "ef56", 1)
	if got := again.Total(spendDec); got != 1.75 {
		t.Errorf("a fresh Spend's Total after an add = %v, want 1.75", got)
	}
}

// The same run added twice, as by a second apply of its result, counts
// once, in a fresh Spend too.
func TestSpendSameRunCountsOnce(t *testing.T) {
	t.Parallel()
	s, _ := newSpend(t)
	mustAdd(t, s, spendDec, "ab12", 0.5)
	mustAdd(t, s, spendDec, "ab12", 0.5)
	if got := s.Total(spendDec); got != 0.5 {
		t.Errorf("Total = %v, want 0.5", got)
	}
	again := &Spend{Path: s.Path}
	mustAdd(t, again, spendDec, "ab12", 0.5)
	if got := again.Total(spendDec); got != 0.5 {
		t.Errorf("a fresh Spend's Total = %v, want 0.5", got)
	}
	// Nor does a month's turn count the last run again.
	mustAdd(t, again, spendJan, "ab12", 0.5)
	if got := again.Total(spendJan); got != 0 {
		t.Errorf("January's Total after December's last run again = %v, want 0", got)
	}
}

// An add in a later UTC month starts the month at zero; until then, the old
// month's total isn't the new month's.
func TestSpendMonthRollover(t *testing.T) {
	t.Parallel()
	s, _ := newSpend(t)
	mustAdd(t, s, spendDec, "ab12", 3)
	if got := s.Total(spendJan); got != 0 {
		t.Errorf("January's Total before an add = %v, want 0", got)
	}
	mustAdd(t, s, spendJan, "cd34", 0.5)
	if got := s.Total(spendJan); got != 0.5 {
		t.Errorf("January's Total = %v, want 0.5", got)
	}
	if got := s.Total(spendDec); got != 0 {
		t.Errorf("December's Total after January's add = %v, want 0", got)
	}
	if got := (&Spend{Path: s.Path}).Total(spendJan); got != 0.5 {
		t.Errorf("a fresh Spend's January Total = %v, want 0.5", got)
	}
	// The month is UTC's: 23:30 on Dec 31 at UTC-5 is already January.
	ny := time.FixedZone("UTC-5", -5*3600)
	if got := s.Total(time.Date(2026, 12, 31, 23, 30, 0, 0, ny)); got != 0.5 {
		t.Errorf("Total at 2026-12-31T23:30-05:00 = %v, want January's 0.5", got)
	}
}

// A missing file is the empty record, and isn't written by reading it.
func TestSpendMissingFile(t *testing.T) {
	t.Parallel()
	s, dir := newSpend(t)
	if got := s.Total(spendDec); got != 0 {
		t.Errorf("Total = %v, want 0", got)
	}
	if reached, err := s.Reached(spendDec, 1); reached || err != nil {
		t.Errorf("Reached(1) of the empty record = %t, %v; want false, nil", reached, err)
	}
	if got := sweepDirNames(t, dir); len(got) != 0 {
		t.Errorf("the dir holds %q after reads, want nothing", got)
	}
}

// A record that can't be read is an error, not the empty record, and Add
// doesn't write over it.
func TestSpendUnreadableFile(t *testing.T) {
	t.Parallel()
	s, _ := newSpend(t)
	if err := os.WriteFile(s.Path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if reached, err := s.Reached(spendDec, 1); reached || err == nil || !strings.Contains(err.Error(), "read the spend record") {
		t.Errorf("Reached(1) of a malformed record = %t, %v; want false and the read's error", reached, err)
	}
	if err := s.Add(spendDec, "ab12", 1); err == nil {
		t.Error("Add over a malformed record succeeded")
	}
	if data, err := os.ReadFile(s.Path); err != nil || string(data) != "{" {
		t.Errorf("spend.json = %q, %v; want it untouched", data, err)
	}
	// Once the record is fixed, the next read finds it.
	if err := os.WriteFile(s.Path, []byte(`{"month":"2026-12","total_usd":2,"last_run":"ab12"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if reached, err := s.Reached(spendDec, 1); !reached || err != nil {
		t.Errorf("Reached(1) of the fixed record at $2 = %t, %v; want true, nil", reached, err)
	}
}

func TestSpendReached(t *testing.T) {
	t.Parallel()
	s, _ := newSpend(t)
	mustAdd(t, s, spendDec, "ab12", 10)
	for ceiling, want := range map[float64]bool{10.01: false, 10: true, 9.5: true} {
		if got, err := s.Reached(spendDec, ceiling); got != want || err != nil {
			t.Errorf("Reached(%v) at a total of 10 = %v, %v; want %v, nil", ceiling, got, err, want)
		}
	}
	if reached, err := s.Reached(spendJan, 10); reached || err != nil {
		t.Errorf("Reached(10) in the next month = %t, %v; want false, nil", reached, err)
	}
}

func TestSpendNextMonthAndMonth(t *testing.T) {
	t.Parallel()
	s := &Spend{}
	for now, want := range map[time.Time]time.Time{
		spendDec: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2027, 1, 31, 23, 59, 59, 0, time.UTC):                        time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 31, 20, 0, 0, 0, time.FixedZone("UTC-5", -5*3600)): time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC),
	} {
		if got := s.NextMonth(now); !got.Equal(want) || got.Location() != time.UTC {
			t.Errorf("NextMonth(%s) = %s, want %s", now, got, want)
		}
	}
	if got := s.Month(spendDec); got != "2026-12" {
		t.Errorf("Month = %q, want 2026-12", got)
	}
	if got := s.Month(time.Date(2026, 12, 31, 20, 0, 0, 0, time.FixedZone("UTC-5", -5*3600))); got != "2027-01" {
		t.Errorf("Month of 2026-12-31T20:00-05:00 = %q, want 2027-01", got)
	}
}
