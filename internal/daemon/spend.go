package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// monthLayout is a spend record's month: YYYY-MM, in UTC.
const monthLayout = "2006-01"

// Spend is the month's spend record, /state/spend.json (SPEC §8.2): the
// total of the runs' reported costs in the current UTC month. It reads the
// file on first use and writes it with writeStateFile on each add.
type Spend struct {
	Path   string
	rec    spendRecord
	loaded bool
}

// spendRecord is spend.json. LastRun is the run ID of the last add, so an
// add of the same run again, as when its result is applied again after a
// restart, counts once.
type spendRecord struct {
	Month    string  `json:"month"`
	TotalUSD float64 `json:"total_usd"`
	LastRun  string  `json:"last_run"`
}

// Month returns now's UTC month as YYYY-MM.
func (s *Spend) Month(now time.Time) string { return now.UTC().Format(monthLayout) }

// NextMonth returns the first instant of the UTC month after now's.
func (s *Spend) NextMonth(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

// load reads the record once. A missing file is the empty record.
func (s *Spend) load() error {
	if s.loaded {
		return nil
	}
	data, err := os.ReadFile(s.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.rec = spendRecord{}
	case err != nil:
		return fmt.Errorf("read the spend record: %w", err)
	default:
		var rec spendRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			return fmt.Errorf("read the spend record: %w", err)
		}
		s.rec = rec
	}
	s.loaded = true
	return nil
}

// Add adds usd, run runID's cost, to now's month's total and writes the
// record. A record of an earlier month starts again at zero. An add of the
// run last added writes nothing. A failed write leaves the record as it was.
func (s *Spend) Add(now time.Time, runID string, usd float64) error {
	if err := s.load(); err != nil {
		return err
	}
	if runID == s.rec.LastRun {
		return nil // counted already, in this month or the one before
	}
	rec := s.rec
	if month := s.Month(now); rec.Month != month {
		rec = spendRecord{Month: month}
	}
	rec.TotalUSD += usd
	rec.LastRun = runID
	data, err := json.Marshal(rec)
	if err == nil {
		err = writeStateFile(filepath.Dir(s.Path), filepath.Base(s.Path), data)
	}
	if err != nil {
		return fmt.Errorf("write the spend record: %w", err)
	}
	s.rec = rec
	return nil
}

// Total returns now's month's total: 0 if the record is of another month,
// or can't be read.
func (s *Spend) Total(now time.Time) float64 {
	if err := s.load(); err != nil || s.rec.Month != s.Month(now) {
		return 0
	}
	return s.rec.TotalUSD
}

// Reached reports whether now's month's total is at or above ceiling. A
// record that can't be read holds nothing (SPEC §3.3): Reached is false,
// with the read's error, so the check that holds stage work can log it
// before any add fails on it too.
func (s *Spend) Reached(now time.Time, ceiling float64) (bool, error) {
	if err := s.load(); err != nil {
		return false, err
	}
	return s.Total(now) >= ceiling, nil
}
