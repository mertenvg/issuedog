package evidence

import (
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mertenvg/logr/v2"
)

// Result is what an observation found: the behaviour held or it didn't.
type Result string

const (
	Confirmed Result = "confirmed"
	Refuted   Result = "refuted"
)

// Record is a key's one record, made at its first observation (SPEC §16).
// Bug is the type:bug filed for a refutation of an item the daemon relies
// on, or 0 for none.
type Record struct {
	Key     Key
	Result  Result
	Summary string
	At      time.Time
	Bug     int
}

// Observer is told of each observation the GitHub client or the daemon
// makes: confirmed or refuted, with a one-line summary of what it saw.
type Observer interface {
	Observe(key Key, confirmed bool, summary string)
}

// Nop is an Observer that does nothing, the default where no recorder is
// wired in.
type Nop struct{}

// Observe does nothing.
func (Nop) Observe(Key, bool, string) {}

// maxSummary is how many characters a record's summary keeps at most.
const maxSummary = 500

// Recorder is the Observer the daemon wires into the client and its step.
// It keeps one record per key, made at the key's first observation, and
// which of them are written. Its methods are safe for concurrent use. A nil
// Recorder observes nothing and logs nothing.
type Recorder struct {
	// Now, if set, gives a record's time. Unset, it's the local clock.
	Now func() time.Time

	mu      sync.Mutex
	records []Record
	written map[Key]bool
}

var _ Observer = (*Recorder)(nil)

// Load sets the records known already, as read back from where they're
// written, in place of the written ones the recorder held, so a written
// record no longer read back is gone. They count as written. A record
// still to write stays, after them, unless they hold its key: the one read
// back came first.
func (r *Recorder) Load(records []Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	known := make(map[Key]bool, len(records))
	for _, rec := range records {
		known[rec.Key] = true
	}
	kept := append([]Record(nil), records...)
	for _, rec := range r.records {
		if !r.written[rec.Key] && !known[rec.Key] {
			kept = append(kept, rec)
		}
	}
	r.records, r.written = kept, known
}

// Observe records the observation of key, if it's the key's first. A key
// not in the catalogue is logged as an error, a key with a record already
// is logged as a warning, and so is a refutation of a confirm-only item,
// which the daemon can't see fail: none of them makes a record.
func (r *Recorder) Observe(key Key, confirmed bool, summary string) {
	if r == nil {
		return
	}
	result := Refuted
	if confirmed {
		result = Confirmed
	}
	summary = oneLine(summary)
	item, ok := Lookup(key)
	if !ok {
		logr.Errorf("evidence: %s %s, a key not in the catalogue: %s", key, result, summary)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.records {
		if rec.Key == key {
			logr.Warnf("evidence: %s %s again, recorded %s already: %s", key, result, rec.Result, summary)
			return
		}
	}
	if !confirmed && item.ConfirmOnly {
		logr.Warnf("evidence: %s refuted, but it's confirm-only, so not recorded: %s", key, summary)
		return
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	r.records = append(r.records, Record{Key: key, Result: result, Summary: summary, At: now()})
	logr.Infof("evidence: %s %s: %s", key, result, summary)
}

// oneLine is s on one line, its runs of white space each one space, cut to
// maxSummary characters, the last an ellipsis when it's cut.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxSummary {
		return s
	}
	return string([]rune(s)[:maxSummary-1]) + "…"
}

// Pending returns the records not yet written, oldest first.
func (r *Recorder) Pending() []Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Record
	for _, rec := range r.records {
		if !r.written[rec.Key] {
			out = append(out, rec)
		}
	}
	return out
}

// Written marks the records of keys written.
func (r *Recorder) Written(keys []Key) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.written == nil {
		r.written = map[Key]bool{}
	}
	for _, k := range keys {
		r.written[k] = true
	}
}

// Records returns every record, written or not, oldest first.
func (r *Recorder) Records() []Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Record(nil), r.records...)
}

// Recorded reports whether key has a record. A nil Recorder has none.
func (r *Recorder) Recorded(key Key) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.records {
		if rec.Key == key {
			return true
		}
	}
	return false
}

// Unobserved returns the catalogue's keys with no record, in catalogue
// order.
func (r *Recorder) Unobserved() []Key {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := make(map[Key]bool, len(r.records))
	for _, rec := range r.records {
		seen[rec.Key] = true
	}
	var out []Key
	for _, it := range Catalogue {
		if !seen[it.Key] {
			out = append(out, it.Key)
		}
	}
	return out
}

// LogStatus logs, after prefix, how many of the catalogue's items have a
// record and which keys have none (SPEC §16, 8.1).
func (r *Recorder) LogStatus(prefix string) {
	if r == nil {
		return
	}
	logr.Info(prefix + r.status())
}

// status is LogStatus's line, without its prefix.
func (r *Recorder) status() string {
	un := r.Unobserved()
	list := "none"
	if len(un) > 0 {
		keys := make([]string, len(un))
		for i, k := range un {
			keys[i] = string(k)
		}
		list = strings.Join(keys, ", ")
	}
	return fmt.Sprintf("evidence: %d of %d items observed; unobserved: %s", len(Catalogue)-len(un), len(Catalogue), list)
}
