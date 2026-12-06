package evidence

import (
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/logtest"
)

// specObservation is one "Observation `<key>`" sentence in section 16,
// up to the next one or the line's end: its key, its comma part, ", relied
// on", if any, and the rest.
var specObservation = regexp.MustCompile("Observation `([a-z0-9-]+)`(, relied on)?:")

// specItem is a section 16 item's bold heading.
var specItem = regexp.MustCompile(`^- \*\*(.+?)\.?\*\*`)

// specItems reads SPEC.md's section 16 and returns each observation it
// names, as an Item, in order. An item checked live, whose sentence no
// longer says whether it's relied on or confirm-only, has neither set, and
// checked tells which keys are.
func specItems(t *testing.T) (items []Item, checked map[Key]bool) {
	t.Helper()
	data, err := os.ReadFile("../../SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	_, s16, ok := strings.Cut(string(data), "\n## 16. ")
	if !ok {
		t.Fatal("SPEC.md has no section 16")
	}
	if end := strings.Index(s16, "\n## "); end >= 0 {
		s16 = s16[:end]
	}
	checked = map[Key]bool{}
	var heading string
	for line := range strings.SplitSeq(s16, "\n") {
		if m := specItem.FindStringSubmatch(line); m != nil {
			heading = m[1]
		}
		ms := specObservation.FindAllStringSubmatchIndex(line, -1)
		for i, m := range ms {
			end := len(line)
			if i+1 < len(ms) {
				end = ms[i+1][0]
			}
			rest := line[m[1]:end]
			it := Item{Key: Key(line[m[2]:m[3]]), Section: heading}
			if strings.HasPrefix(rest, " checked live") {
				checked[it.Key] = true
			} else {
				it.Relied = m[4] >= 0
				it.ConfirmOnly = strings.Contains(rest, "refuted by nothing the daemon does in normal operation")
			}
			items = append(items, it)
		}
	}
	return items, checked
}

// The catalogue holds every key section 16 names, and no other, each with
// its item's heading and, until it's checked live, its relied-on and
// confirm-only flags as the spec's sentence gives them.
func TestCatalogueMatchesSpec(t *testing.T) {
	t.Parallel()
	spec, checked := specItems(t)
	if len(spec) == 0 {
		t.Fatal("section 16 names no observation")
	}
	inSpec := map[Key]Item{}
	for _, it := range spec {
		if _, dup := inSpec[it.Key]; dup {
			t.Errorf("SPEC.md names %s twice", it.Key)
		}
		inSpec[it.Key] = it
	}
	inCode := map[Key]bool{}
	for _, it := range Catalogue {
		if inCode[it.Key] {
			t.Errorf("the catalogue lists %s twice", it.Key)
		}
		inCode[it.Key] = true
		want, ok := inSpec[it.Key]
		switch {
		case !ok:
			t.Errorf("the catalogue lists %s, which SPEC.md's section 16 doesn't name", it.Key)
		case checked[it.Key] && it.Section != want.Section:
			t.Errorf("catalogue's %s is under %q; SPEC.md has it under %q", it.Key, it.Section, want.Section)
		case !checked[it.Key] && it != want:
			t.Errorf("catalogue's item %+v; SPEC.md gives %+v", it, want)
		}
	}
	for _, it := range spec {
		if !inCode[it.Key] {
			t.Errorf("SPEC.md's section 16 names %s, which the catalogue doesn't list", it.Key)
		}
	}
}

func TestLookup(t *testing.T) {
	t.Parallel()
	if it, ok := Lookup("closer-shape"); !ok || it.Section != "Closes and merges" || !it.Relied || it.ConfirmOnly {
		t.Errorf("Lookup(closer-shape) = %+v, %t; want the relied-on Closes and merges item", it, ok)
	}
	if it, ok := Lookup("no-such-key"); ok {
		t.Errorf("Lookup(no-such-key) = %+v, true; want none", it)
	}
}

// A key's first report makes its one record, with the result, the summary
// on one line and the recorder's time. A second report, agreeing or not,
// is a warning and changes nothing.
func TestObserveRecordsFirstOnly(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	r := &Recorder{Now: func() time.Time { return at }}
	stop := logtest.Capture(t, logr.W)
	r.Observe("closer-shape", false, "closer was\n  a  Commit\twith no repository")
	at = at.Add(time.Minute)
	r.Observe("closer-shape", true, "a PullRequest")
	r.Observe("closer-shape", false, "again")
	logs := stop()
	want := []Record{{Key: "closer-shape", Result: Refuted, Summary: "closer was a Commit with no repository", At: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}}
	if got := r.Records(); !slices.Equal(got, want) {
		t.Errorf("Records() = %+v; want %+v", got, want)
	}
	if n := strings.Count(logs, "closer-shape"); n != 2 || !strings.Contains(logs, "closer-shape confirmed again") || !strings.Contains(logs, "closer-shape refuted again") {
		t.Errorf("warnings %q; want one for each later report", logs)
	}
}

// A summary keeps at most 500 characters.
func TestObserveClampsSummary(t *testing.T) {
	t.Parallel()
	r := &Recorder{}
	r.Observe("squash-tree", true, strings.Repeat("é", 600))
	recs := r.Records()
	if len(recs) != 1 {
		t.Fatalf("Records() = %+v; want one", recs)
	}
	got := recs[0].Summary
	if n := len([]rune(got)); n != 500 || !strings.HasSuffix(got, "…") {
		t.Errorf("summary of %d characters, ending %q; want 500, ending in an ellipsis", n, got[len(got)-8:])
	}
	if at := recs[0].At; time.Since(at) > time.Minute || at.After(time.Now()) {
		t.Errorf("At = %v; want the local clock's now, with Now unset", at)
	}
}

// A refutation of a confirm-only item is a warning and makes no record,
// and a key not in the catalogue is an error and makes none either.
func TestObserveIgnores(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	r := &Recorder{}
	warn := logtest.Capture(t, logr.W)
	r.Observe("usage-limit-text", false, "no match")
	warns := warn()
	errs := logtest.Capture(t, logr.E)
	r.Observe("no-such-key", true, "seen")
	errLogs := errs()
	if got := r.Records(); len(got) != 0 {
		t.Errorf("Records() = %+v; want none", got)
	}
	if !strings.Contains(warns, "usage-limit-text refuted, but it's confirm-only") {
		t.Errorf("warnings %q; want the confirm-only refutation", warns)
	}
	if !strings.Contains(errLogs, "no-such-key confirmed, a key not in the catalogue") {
		t.Errorf("errors %q; want the unknown key", errLogs)
	}
	// It can still be confirmed.
	r.Observe("usage-limit-text", true, "matched")
	if got := r.Records(); len(got) != 1 || got[0].Result != Confirmed {
		t.Errorf("Records() = %+v; want usage-limit-text confirmed", got)
	}
}

// Loaded records are written already, and known: a report on one changes
// nothing. A new record is pending until it's marked written.
func TestPendingWritten(t *testing.T) {
	t.Parallel()
	r := &Recorder{}
	loaded := Record{Key: "squash-tree", Result: Confirmed, Summary: "same tree", Bug: 0}
	r.Load([]Record{loaded})
	r.Observe("squash-tree", false, "differs")
	r.Observe("merge-sha-409", false, "merged")
	r.Observe("lease-push-ff", true, "landed")
	pending := r.Pending()
	if len(pending) != 2 || pending[0].Key != "merge-sha-409" || pending[1].Key != "lease-push-ff" {
		t.Fatalf("Pending() = %+v; want merge-sha-409 then lease-push-ff", pending)
	}
	r.Written([]Key{"merge-sha-409"})
	if got := r.Pending(); len(got) != 1 || got[0].Key != "lease-push-ff" {
		t.Errorf("Pending() = %+v; want only lease-push-ff", got)
	}
	if got := r.Records(); len(got) != 3 || got[0] != loaded {
		t.Errorf("Records() = %+v; want the loaded record first, then the two new", got)
	}
	// A load drops the written records it doesn't hold, keeps a pending
	// one it doesn't hold, and drops one it holds, its own record first.
	r.Observe("comment-deleted-author", true, "seen")
	again := Record{Key: "comment-deleted-author", Result: Confirmed}
	r.Load([]Record{again})
	if got := r.Records(); len(got) != 2 || got[0] != again || got[1].Key != "lease-push-ff" {
		t.Errorf("Records() after a load = %+v; want the loaded record, then lease-push-ff", got)
	}
	if got := r.Pending(); len(got) != 1 || got[0].Key != "lease-push-ff" {
		t.Errorf("Pending() after a load = %+v; want only lease-push-ff", got)
	}
	r.Written([]Key{"lease-push-ff"})
	r.Load(nil)
	if got := r.Records(); len(got) != 0 {
		t.Errorf("Records() after Load(nil) = %+v; want none", got)
	}
}

// Unobserved gives the keys with no record in catalogue order, and
// LogStatus counts them on one line after its prefix.
func TestUnobservedAndLogStatus(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	r := &Recorder{}
	r.Load([]Record{{Key: Catalogue[1].Key, Result: Confirmed}})
	r.Observe(Catalogue[3].Key, true, "seen")
	var want []Key
	for i, it := range Catalogue {
		if i != 1 && i != 3 {
			want = append(want, it.Key)
		}
	}
	if got := r.Unobserved(); !slices.Equal(got, want) {
		t.Errorf("Unobserved() = %v; want %v", got, want)
	}
	stop := logtest.Capture(t, logr.I)
	r.LogStatus("o/r: ")
	logs := stop()
	keys := make([]string, len(want))
	for i, k := range want {
		keys[i] = string(k)
	}
	line := "o/r: evidence: 2 of " + strconv.Itoa(len(Catalogue)) + " items observed; unobserved: " + strings.Join(keys, ", ")
	if !strings.Contains(logs, line) {
		t.Errorf("log %q; want %q", logs, line)
	}
	all := &Recorder{}
	for _, it := range Catalogue {
		all.Observe(it.Key, true, "seen")
	}
	if got := all.status(); !strings.HasSuffix(got, "items observed; unobserved: none") {
		t.Errorf("status() = %q; want none unobserved", got)
	}
}

// A nil Recorder and Nop observe nothing.
func TestNilAndNop(t *testing.T) {
	t.Parallel()
	var r *Recorder
	r.Observe("squash-tree", true, "seen")
	r.LogStatus("")
	var o Observer = Nop{}
	o.Observe("squash-tree", true, "seen")
}

// Recorded reports a key with a record, loaded or observed, and no other:
// not one whose refutation, of a confirm-only item, made none. A nil
// Recorder has none.
func TestRecorded(t *testing.T) {
	t.Parallel()
	r := &Recorder{}
	r.Load([]Record{{Key: "squash-tree", Result: Confirmed}})
	r.Observe("blocked-by-state", false, "seen")
	r.Observe("search-blocked-finds", false, "seen")
	for key, want := range map[Key]bool{"squash-tree": true, "blocked-by-state": true, "search-blocked-finds": false, "search-etag": false} {
		if got := r.Recorded(key); got != want {
			t.Errorf("Recorded(%s) = %t; want %t", key, got, want)
		}
	}
	var none *Recorder
	if none.Recorded("squash-tree") {
		t.Error("a nil Recorder's Recorded = true; want false")
	}
}
