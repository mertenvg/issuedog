package daemon_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// pickEvidenceRig is pickRig with a recorder, the client's Observer and
// step 1's Evidence, as New wires it, on an origin whose main has spec as
// its SPEC.md, or none if it's empty.
func pickEvidenceRig(t *testing.T, f *githubtest.Fake, spec string) (*rig, *evidence.Recorder) {
	t.Helper()
	o := newOrigin(t)
	if spec != "" {
		o.commit("SPEC.md", spec)
	}
	g := newImplementerRig(t, f, o, t.TempDir(), nil, implementerOutput(t, "commits"))
	rec := &evidence.Recorder{}
	g.d.Step.Evidence = rec
	g.d.Step.Client.Observer = rec
	return g, rec
}

// pickSpec is a SPEC.md with a section 16, so self-evidence runs.
const pickSpec = "# Spec\n\n## 16. Open items to confirm\n"

// A ready task the issue search finds blocked is passed over, but while
// search-blocked-finds has no record, its blockers are read, which shows
// its open blocker and confirms the search finds it (SPEC §16). Once
// recorded, the next search's hit is passed over with no read.
func TestPickSearchHitEvidence(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	blocked := pickReady(f, "p0")
	f.SetBlockedBy(blocked, f.AddIssue("owner", "Something first", ""))
	g, rec := pickEvidenceRig(t, f, pickSpec)
	if searches, blockedBy := pickPass(g); searches != 1 || blockedBy != 1 || g.runs() != 0 {
		t.Errorf("the pick made %d searches and %d blocked_by reads, and claude ran %d times; want 1 search, the hit's blocked_by read, and no run",
			searches, blockedBy, g.runs())
	}
	want := fmt.Sprintf("search-blocked-finds confirmed: search hit #%d has 1 open of 1 blockers", blocked)
	if got := recorded(rec); !slices.Contains(got, want) {
		t.Errorf("recorded %q, want %q among them", got, want)
	}
	if got := pickStage(f, blocked); got != "stage:ready" {
		t.Errorf("the blocked task is at %s, want it left at ready", got)
	}
	f.Advance(10*time.Minute + 2*time.Second)
	if searches, blockedBy := pickPass(g); searches != 1 || blockedBy != 0 {
		t.Errorf("a pass 10 minutes on, with the key recorded, made %d searches and %d blocked_by reads, want 1 search and no read", searches, blockedBy)
	}
}

// With the search lagging behind a blocker's close, the first hit's read
// shows no open blocker, so nothing is recorded, and it's passed over all
// the same. Only that hit is read, once a search: an unchanged pass reads
// none, and the next search, 10 minutes on, reads it again.
func TestPickSearchHitEvidenceLags(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	first := pickReady(f, "p0")
	second := pickReady(f, "p1")
	closed := f.AddIssue("owner", "Something first", "")
	f.SetBlockedBy(first, closed)
	f.SetBlockedBy(second, f.AddIssue("owner", "Something else first", ""))
	f.FreezeSearch()
	f.Close(closed)
	g, rec := pickEvidenceRig(t, f, pickSpec)
	if searches, blockedBy := pickPass(g); searches != 1 || blockedBy != 1 || g.runs() != 0 {
		t.Errorf("the pick made %d searches and %d blocked_by reads, and claude ran %d times; want 1 search, the first hit's blocked_by read alone, and no run",
			searches, blockedBy, g.runs())
	}
	if rec.Recorded("search-blocked-finds") {
		t.Errorf("recorded %q, want no search-blocked-finds", recorded(rec))
	}
	if searches, blockedBy := pickPass(g); searches != 0 || blockedBy != 0 {
		t.Errorf("an unchanged pass made %d searches and %d blocked_by reads, want none", searches, blockedBy)
	}
	f.Advance(10*time.Minute + 2*time.Second)
	from := len(f.Requests())
	if searches, blockedBy := pickPass(g); searches != 1 || blockedBy != 1 {
		t.Errorf("a pass 10 minutes on made %d searches and %d blocked_by reads, want 1 of each", searches, blockedBy)
	}
	path := fmt.Sprintf("/issues/%d/dependencies/blocked_by", first)
	if !slices.ContainsFunc(f.Requests()[from:], func(r githubtest.Request) bool { return r.Path == path }) {
		t.Errorf("the pass 10 minutes on read no %s", path)
	}
}

// With search-blocked-finds recorded already, as an earlier hit's read
// made it, a hit is passed over with no read: only the next task's
// blocked_by is.
func TestPickSearchHitEvidenceRecorded(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	blocked := pickReady(f, "p0")
	pickReady(f, "p1")
	f.SetBlockedBy(blocked, f.AddIssue("owner", "Something first", ""))
	g, rec := pickEvidenceRig(t, f, pickSpec)
	rec.Observe("search-blocked-finds", true, "observed already")
	if searches, blockedBy := pickPass(g); searches != 1 || blockedBy != 1 {
		t.Errorf("the pick made %d searches and %d blocked_by reads, want 1 of each: the next task's alone", searches, blockedBy)
	}
}

// On a repo whose main has no SPEC.md with a section 16, self-evidence
// doesn't run, so a hit is passed over with no read: only the next task's
// blocked_by is.
func TestPickSearchHitEvidenceNoSpec(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	blocked := pickReady(f, "p0")
	pickReady(f, "p1")
	f.SetBlockedBy(blocked, f.AddIssue("owner", "Something first", ""))
	g, rec := pickEvidenceRig(t, f, "")
	if searches, blockedBy := pickPass(g); searches != 1 || blockedBy != 1 {
		t.Errorf("the pick made %d searches and %d blocked_by reads, want 1 of each: the next task's alone", searches, blockedBy)
	}
	if rec.Recorded("search-blocked-finds") {
		t.Errorf("recorded %q, want no search-blocked-finds", recorded(rec))
	}
}
