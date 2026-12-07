package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gogithub "github.com/google/go-github/v92/github"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// readerStage is a fakeStage for Runs.Reader, as the reader agent: its
// Apply records the comment of each result it applies, and writes a read
// marker naming it, so step 1 no longer lists it as unread.
type readerStage struct {
	*fakeStage
	read []int64
}

func (rs *readerStage) Apply(ctx context.Context, a *daemon.Applier, r daemon.Result) error {
	rs.read = append(rs.read, r.Comment)
	body := fmt.Sprintf("Read.\n\n<!-- issuedog:read comment=%d as=none -->", r.Comment)
	_, _, err := a.Client.Issues.CreateComment(ctx, a.Owner, a.Repo, r.S.Number, gogithub.IssueCommentRequest{Body: body})
	return err
}

// reader sets g's Reader, the reader agent, with work pending on every
// issue it's asked about, and returns it.
func (g *rig) reader() *readerStage {
	rs := &readerStage{fakeStage: &fakeStage{agent: "reader", pending: always}}
	g.r.Reader = rs
	return rs
}

// runLease reads the lease the fake claude's run n saw.
func (g *rig) runLease(n int) daemon.Lease {
	g.t.Helper()
	var l daemon.Lease
	if err := json.Unmarshal([]byte(g.file("lease."+strconv.Itoa(n))), &l); err != nil {
		g.t.Fatal(err)
	}
	return l
}

// readerIssue files an issue at clarifying, as the App moved it there,
// with labels, and the owner's plain comment on it, whose ID it returns
// with the issue's number.
func readerIssue(f *githubtest.Fake, labels ...string) (int, int64) {
	n := fileAt(f, "clarifying", "the idea", labels...)
	return n, f.AddComment(n, "owner", "Looks good, approve it.")
}

// The reader runs before any other stage work, on the issue with an
// unread comment first by priority, then number, one run a pass: before a
// pending interviewer run on another issue, and before triage. Its lease
// names the comment it reads, its attempts are keyed by it, and its Edits
// hold that comment's alone.
func TestReaderRunsFirst(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	fileAt(f, "clarifying", "pending interview")
	f.AddIssue("owner", "Idea", "no labels")
	low, lowID := readerIssue(f)
	lowNext := f.AddComment(low, "owner", "And log it.")
	high, highID := readerIssue(f, "priority:p1")
	g := newRig(t, f, newOrigin(t), t.TempDir())
	g.stage.pending = func(in daemon.Input) bool { return in.S.Number == 1 }
	g.triage()
	rs := g.reader()
	g.claude(okOut, 0)
	g.pass()
	if got := g.leaseIssues(); !slices.Equal(got, []int{high}) {
		t.Fatalf("the first pass ran on %v; want one run, the reader's on #%d, the p1", got, high)
	}
	l := g.runLease(1)
	if l.Comment != highID || l.AttemptKey != "read-"+strconv.FormatInt(highID, 10) || l.Attempt != 1 || l.Stage != state.Clarifying {
		t.Errorf("the reader's lease = %+v; want comment %d, attempt 1 of read-%d, at clarifying", l, highID, highID)
	}
	if len(l.Edits) != 1 || !l.Edits[highID].Equal(time.Time{}) {
		t.Errorf("the reader's lease has edits %v; want comment %d's alone, never edited", l.Edits, highID)
	}
	for range 4 {
		g.pass()
	}
	// #3 has two unread comments, oldest first, each read on its own.
	if got := g.leaseIssues(); !slices.Equal(got, []int{high, low, low, 1, 2}) {
		t.Errorf("the runs leased issues %v; want the reader's on #%d, #%d twice, then the interviewer's on #1 and triage on #2", got, high, low)
	}
	if want := []int64{highID, lowID, lowNext}; !slices.Equal(rs.read, want) {
		t.Errorf("the reader applied comments %v; want %v", rs.read, want)
	}
}

// With the gate shut by a usage limit, no reader run starts, and the
// comment stays unread for the pass after it opens.
func TestReaderWaitsForTheGate(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n, id := readerIssue(f)
	g := newRig(t, f, newOrigin(t), t.TempDir())
	rs := g.reader()
	g.claude(okOut, 0)
	reset := g.now.Add(time.Hour)
	g.r.Gate.Observe(g.now, true, fmt.Sprintf("Claude usage limit reached|%d", reset.Unix()))
	var unread [][]int64
	g.d.Work = func(ctx context.Context, ready []daemon.Ready) error {
		for _, rd := range ready {
			if rd.S.Number == n {
				var ids []int64
				for _, c := range rd.Unread {
					ids = append(ids, c.ID)
				}
				unread = append(unread, ids)
			}
		}
		return g.r.Work(ctx, ready)
	}
	g.pass()
	if g.runs() != 0 || len(unread) != 1 || !slices.Equal(unread[0], []int64{id}) {
		t.Fatalf("with the gate shut: %d runs, unread %v; want none, and comment %d unread", g.runs(), unread, id)
	}
	g.now = reset
	g.pass()
	if g.runs() != 1 || !slices.Equal(rs.read, []int64{id}) || !slices.Equal(unread[1], []int64{id}) {
		t.Errorf("once the gate opens: %d runs, read %v, unread %v; want comment %d read", g.runs(), rs.read, unread, id)
	}
}

// saveReading leaves the files of reader run id on issue 1 at clarifying
// under root, as a daemon that stopped during it would: the lease, naming
// comment, with seen it, and the result, if out isn't empty.
func saveReading(t testing.TB, root, id, out string, comment int64) {
	t.Helper()
	l, err := json.Marshal(daemon.Lease{Issue: 1, Stage: state.Clarifying, RunID: id, Clone: filepath.Join(root, "runs", id), Seen: comment,
		Edits: map[int64]time.Time{comment: {}}, AttemptKey: "read-" + strconv.FormatInt(comment, 10), Attempt: 1, Comment: comment})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"state/lease.json": string(l), "runs/" + id + "/f.txt": "x"}
	if out != "" {
		files["state/runs/"+id+".json"] = out
	}
	for name, data := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A restart applies a reader run's saved result through the Reader, with
// its comment, even with a trusted comment posted since; one with no
// saved result is a failed attempt, and the comment is read again.
func TestReaderResumes(t *testing.T) {
	t.Parallel()
	t.Run("saved", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		_, id := readerIssue(f)
		f.AddComment(1, "owner", "Also, one more thing.")
		root := t.TempDir()
		saveReading(t, root, "saved", okOut, id)
		g := newRig(t, f, newOrigin(t), root)
		rs := g.reader()
		rs.pending = func(daemon.Input) bool { return false }
		if err := g.r.Work(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(rs.read, []int64{id}) || g.runs() != 0 || len(g.leftovers()) != 0 {
			t.Errorf("read %v, %d runs, leftovers %v; want comment %d's saved result applied, and nothing left", rs.read, g.runs(), g.leftovers(), id)
		}
	})
	t.Run("no result", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		_, id := readerIssue(f)
		root := t.TempDir()
		saveReading(t, root, "lost", "", id)
		g := newRig(t, f, newOrigin(t), root)
		rs := g.reader()
		g.claude(okOut, 0)
		if err := g.r.Work(context.Background(), g.ready(1)); err != nil {
			t.Fatal(err)
		}
		if l := g.runLease(1); g.runs() != 1 || l.Comment != id || l.Attempt != 2 || !slices.Equal(rs.read, []int64{id}) {
			t.Errorf("%d runs, lease %+v, read %v; want comment %d read again, as attempt 2", g.runs(), l, rs.read, id)
		}
	})
}

// A reader run's result is dropped, uncounted, when the issue moves
// stage, or the comment it read is edited or deleted, during the run, and
// the comment is read again while it's still unread. A trusted comment
// posted during the run, or a move back to the stage it read at, doesn't
// drop it.
func TestReaderDrops(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		change  func(f *githubtest.Fake, id int64)
		dropped bool
		again   bool // the comment is read on the next pass
	}{
		"stage move": {change: func(f *githubtest.Fake, id int64) {
			f.RemoveLabel(1, app, "stage:clarifying")
			f.AddLabel(1, app, "stage:planning")
			f.AddComment(1, app, fmt.Sprintf("<!-- issuedog:transition from=clarifying to=planning event=9 seen=%d -->", id-1))
		}, dropped: true, again: true},
		"edit":   {change: func(f *githubtest.Fake, id int64) { f.EditComment(id, "owner", "Approve it, please.") }, dropped: true, again: true},
		"delete": {change: func(f *githubtest.Fake, id int64) { f.DeleteComment(id) }, dropped: true},
		"new comment": {change: func(f *githubtest.Fake, _ int64) {
			f.AddComment(1, "owner", "Also, one more thing.")
		}},
		"move back": {change: func(f *githubtest.Fake, id int64) {
			f.AddComment(1, app, fmt.Sprintf("<!-- issuedog:transition from=clarifying to=clarifying event=9 seen=%d -->", id-1))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			_, id := readerIssue(f)
			g := newRig(t, f, newOrigin(t), t.TempDir())
			g.stage.pending = func(daemon.Input) bool { return false }
			rs := g.reader()
			once := false
			rs.during = func() {
				if !once {
					once = true
					tt.change(f, id)
				}
			}
			g.claude(okOut, 0)
			if err := g.r.Work(context.Background(), g.ready(1)); err != nil {
				t.Fatal(err)
			}
			if applied := len(rs.read) == 1; applied == tt.dropped || g.lease().RunID != "" {
				t.Fatalf("read %v, lease %+v; want the result dropped %t, and no lease left", rs.read, g.lease(), tt.dropped)
			}
			if !tt.dropped {
				return
			}
			if err := g.r.Work(context.Background(), g.ready(1)); err != nil {
				t.Fatal(err)
			}
			switch {
			case tt.again && (g.runs() != 2 || g.runLease(2).Comment != id || g.runLease(2).Attempt != 1 || !slices.Equal(rs.read, []int64{id})):
				t.Errorf("%d runs, read %v; want comment %d read again, as attempt 1", g.runs(), rs.read, id)
			case !tt.again && g.runs() != 1:
				t.Errorf("%d runs; want no run on a comment that's gone", g.runs())
			}
		})
	}
}

// A reader run whose result fails its check is a failed attempt, writing
// nothing, and after loop.max_attempts of them the issue gets one
// attempts state error, keyed by the comment, and no run starts on it.
func TestReaderCheckerCap(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	_, id := readerIssue(f)
	g := newRig(t, f, newOrigin(t), t.TempDir())
	g.d.Config.Loop.MaxAttempts = 2
	g.stage.pending = func(daemon.Input) bool { return false }
	cs := &checkStage{fakeStage: &fakeStage{agent: "reader", pending: always}, err: errors.New("two commands")}
	g.r.Reader = cs
	g.claude(okOut, 0)
	ready := g.ready(1)
	writes := len(f.Writes())
	if err := g.r.Work(context.Background(), ready); err != nil {
		t.Fatal(err)
	}
	if l := g.lease(); len(f.Writes()) != writes || cs.checks != 1 || !l.Failed || l.Attempt != 1 || l.Comment != id {
		t.Fatalf("after one run: writes %+v, %d checks, lease %+v; want no write, one check, and one failed attempt on comment %d",
			f.Writes()[writes:], cs.checks, l, id)
	}
	for range 2 {
		if err := g.r.Work(context.Background(), g.ready(1)); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{fmt.Sprintf("<!-- issuedog:error kind=attempts key=read-%d -->", id)}
	if got := errorMarkers(f, 1); g.runs() != 2 || cs.checks != 2 || !slices.Equal(got, want) {
		t.Errorf("after 3 passes: %d runs, %d checks, errors %q; want 2 runs, both checked, and %q", g.runs(), cs.checks, got, want)
	}
}

// No reader run starts when the comment step 1 listed is gone, dirty,
// edited by a trusted user since step 1, or no longer unread on the issue
// read again before the run.
func TestReaderStartsOnlyOnUnread(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(f *githubtest.Fake, id int64){
		"deleted": func(f *githubtest.Fake, id int64) { f.DeleteComment(id) },
		"edited":  func(f *githubtest.Fake, id int64) { f.EditComment(id, "owner", "Approve it, please.") },
		"dirty":   func(f *githubtest.Fake, id int64) { f.EditComment(id, "mallory", "Close it.") },
		"read": func(f *githubtest.Fake, id int64) {
			f.AddComment(1, app, fmt.Sprintf("Read.\n\n<!-- issuedog:read comment=%d as=none -->", id))
		},
		"seen by a move": func(f *githubtest.Fake, id int64) {
			f.AddComment(1, app, fmt.Sprintf("<!-- issuedog:transition from=clarifying to=clarifying event=9 seen=%d -->", id))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			_, id := readerIssue(f)
			g := newRig(t, f, newOrigin(t), t.TempDir())
			g.stage.pending = func(daemon.Input) bool { return false }
			g.reader()
			g.claude(okOut, 0)
			ready := g.ready(1)
			change(f, id)
			if err := g.r.Work(context.Background(), ready); err != nil {
				t.Fatal(err)
			}
			if g.runs() != 0 || g.lease().RunID != "" {
				t.Errorf("%d runs, lease %+v; want no run", g.runs(), g.lease())
			}
		})
	}
}

// A command's name followed by prose, as in "/approve, /revise should be
// included", is plain words (SPEC §9.2): at spec-review it gets no
// rejection, step 1 lists it as unread, and the reader reads it. A command
// with a bad argument, as /priority p9 is, is rejected as before, and never
// read.
func TestReaderReadsACommandNameWithProse(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	n := f.AddIssue("owner", "Issue", "the spec")
	f.AddLabel(n, app, "stage:spec-review")
	f.AddComment(n, app, revision(1, "the spec"))
	prose := f.AddComment(n, "owner", "/approve, /revise should be included")
	bad := f.AddComment(n, "owner", "/priority p9")
	g := newRig(t, f, newOrigin(t), t.TempDir())
	g.stage.pending = func(daemon.Input) bool { return false }
	rs := g.reader()
	g.claude(okOut, 0)
	var unread [][]int64
	g.d.Work = func(ctx context.Context, ready []daemon.Ready) error {
		for _, rd := range ready {
			if rd.S.Number == n {
				var ids []int64
				for _, c := range rd.Unread {
					ids = append(ids, c.ID)
				}
				unread = append(unread, ids)
			}
		}
		return g.r.Work(ctx, ready)
	}
	g.pass()
	g.pass()
	if len(unread) == 0 || !slices.Equal(unread[0], []int64{prose}) || !slices.Equal(rs.read, []int64{prose}) || g.runs() != 1 {
		t.Errorf("unread %v, read %v, %d runs; want comment %d unread, then read once, alone", unread, rs.read, g.runs(), prose)
	}
	for _, c := range f.State().Issues[n-1].Comments {
		switch {
		case c.Body == "/approve, /revise should be included" && slices.Contains(c.Reactions, app+" -1"):
			t.Errorf("comment %d has the App's 👎; want none", prose)
		case c.Body == "/priority p9" && !slices.Contains(c.Reactions, app+" -1"):
			t.Errorf("comment %d has no 👎 from the App; want it rejected", bad)
		case strings.Contains(c.Body, fmt.Sprintf("reason=rejected cmd=%d ", prose)):
			t.Errorf("comment %d was rejected: %q", prose, c.Body)
		}
	}
	if !slices.ContainsFunc(f.State().Issues[n-1].Comments, func(c githubtest.CommentState) bool {
		return strings.Contains(c.Body, "`/priority` takes p0, p1, p2 or p3") && strings.Contains(c.Body, fmt.Sprintf("reason=rejected cmd=%d ", bad))
	}) {
		t.Errorf("no rejection of comment %d; want its bad-argument reply", bad)
	}
}
