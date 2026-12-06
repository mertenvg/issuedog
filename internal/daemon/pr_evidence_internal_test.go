package daemon

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogithub "github.com/google/go-github/v92/github"

	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/repo"
)

// evRemote is a bare repo standing in for GitHub, and the daemon's bare
// clone of it, with A on main, B and C each a child of A changing a file
// of its own, and three squashes onto A: S with B's tree, S2 with C's, and
// S3 with B's tree and C as a second parent, each on a branch of its own.
type evRemote struct {
	url, work          string
	clone              *repo.Repo
	A, B, C, S, S2, S3 string
	git                func(dir string, args ...string) string
	sync               func()
}

func newEvRemote(t *testing.T) *evRemote {
	t.Helper()
	dir := t.TempDir()
	r := &evRemote{url: filepath.Join(dir, "origin.git"), work: filepath.Join(dir, "work")}
	r.git = func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	r.git(dir, "init", "--bare", "--quiet", "--initial-branch=main", r.url)
	r.git(dir, "init", "--quiet", "--initial-branch=main", r.work)
	r.git(r.work, "commit", "--quiet", "--allow-empty", "-m", "A")
	r.A = r.git(r.work, "rev-parse", "HEAD")
	child := func(file string) string {
		r.git(r.work, "checkout", "--quiet", "-B", "side", r.A)
		if err := os.WriteFile(filepath.Join(r.work, file), []byte(file+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r.git(r.work, "add", file)
		r.git(r.work, "commit", "--quiet", "-m", file)
		return r.git(r.work, "rev-parse", "HEAD")
	}
	r.B, r.C = child("b.txt"), child("c.txt")
	r.S = r.git(r.work, "commit-tree", r.B+"^{tree}", "-p", r.A, "-m", "S")
	r.S2 = r.git(r.work, "commit-tree", r.C+"^{tree}", "-p", r.A, "-m", "S2")
	r.S3 = r.git(r.work, "commit-tree", r.B+"^{tree}", "-p", r.A, "-p", r.C, "-m", "S3")
	r.git(r.work, "push", "--quiet", r.url, r.A+":refs/heads/main", r.B+":refs/heads/b", r.C+":refs/heads/c",
		r.S+":refs/heads/s", r.S2+":refs/heads/s2", r.S3+":refs/heads/s3")
	r.clone = repo.New(r.url, filepath.Join(dir, "clone.git"))
	r.sync = func() {
		t.Helper()
		if err := r.clone.Sync(context.Background(), ""); err != nil {
			t.Fatalf("Sync: %v", err)
		}
	}
	r.sync()
	return r
}

// evDaemon is a daemon on r's clone whose client, on a fake of o/r,
// reports to a recorder of its own, which it returns.
func evDaemon(t *testing.T, r *evRemote) (*Daemon, *evidence.Recorder) {
	t.Helper()
	a, rec := observedApplier(t, githubtest.New(t, "o/r", "issuedog"))
	return &Daemon{Step: &Step{Applier: a}, Clone: r.clone}, rec
}

// evRecorded is rec's records, each key to its result.
func evRecorded(rec *evidence.Recorder) map[string]string {
	got := map[string]string{}
	for _, r := range rec.Records() {
		got[string(r.Key)] = string(r.Result)
	}
	return got
}

// The read of the App's squash merge confirms its shape and tree when the
// squash commit has the head's tree and the tip as its only parent, and
// the PR names it, merged by the App at the head. A squash with another
// tree, one with a second parent, a PR naming another commit, merged by
// someone else or at another head, each refute their keys. A head not
// based on the tip observes no squash-tree.
func TestPRMergedEvidenceInternal(t *testing.T) {
	t.Parallel()
	r := newEvRemote(t)
	pr := func(head, commit, by string) prMerge {
		return prMerge{PR: github.PullRequest{Number: 5, Base: "issuedog/2-story", HeadSHA: head, Merged: true, MergedBy: by, MergeCommitSHA: commit},
			App: by == "issuedog[bot]"}
	}
	for _, tt := range []struct {
		name string
		sq   prSquash
		mg   prMerge
		want map[string]string
	}{
		{"the squash", prSquash{1, r.B, r.A, "issuedog/2-story", r.S}, pr(r.B, r.S, "issuedog[bot]"),
			map[string]string{"story-merge-no-close": "confirmed", "merge-result-shape": "confirmed", "squash-tree": "confirmed"}},
		{"another tree", prSquash{1, r.B, r.A, "issuedog/2-story", r.S2}, pr(r.B, r.S2, "issuedog[bot]"),
			map[string]string{"story-merge-no-close": "confirmed", "merge-result-shape": "confirmed", "squash-tree": "refuted"}},
		{"a second parent", prSquash{1, r.B, r.A, "issuedog/2-story", r.S3}, pr(r.B, r.S3, "issuedog[bot]"),
			map[string]string{"story-merge-no-close": "confirmed", "merge-result-shape": "refuted", "squash-tree": "confirmed"}},
		{"another commit named", prSquash{1, r.B, r.A, "issuedog/2-story", r.S}, pr(r.B, r.S2, "issuedog[bot]"),
			map[string]string{"story-merge-no-close": "confirmed", "merge-result-shape": "refuted", "squash-tree": "confirmed"}},
		{"merged at another head by someone else", prSquash{1, r.B, r.A, "issuedog/2-story", r.S}, pr(r.C, r.S, "owner"),
			map[string]string{"story-merge-no-close": "confirmed", "merge-result-shape": "refuted", "squash-tree": "confirmed", "merge-sha-409": "refuted"}},
		{"a head not on the tip", prSquash{1, r.A, r.B, "issuedog/2-story", r.S}, pr(r.A, r.S, "issuedog[bot]"),
			map[string]string{"story-merge-no-close": "confirmed", "merge-result-shape": "refuted"}},
	} {
		d, rec := evDaemon(t, r)
		keep(&d.prEv.squashed, 5, tt.sq)
		d.prMergedEvidence(context.Background(), tt.mg)
		d.prMergedEvidence(context.Background(), tt.mg)
		if got := evRecorded(rec); !maps.Equal(got, tt.want) {
			t.Errorf("%s: recorded %v; want %v", tt.name, got, tt.want)
		}
	}
}

// A squash merge read merged before the bare clone has its commit observes
// merge-result-shape and squash-tree only after a sync brings the commit,
// once. One no sync brings is dropped after maxUnsyncedSyncs, observing
// nothing.
func TestPRMergedEvidenceUnsynced(t *testing.T) {
	t.Parallel()
	r := newEvRemote(t)
	ctx := context.Background()
	s4 := r.git(r.work, "commit-tree", r.B+"^{tree}", "-p", r.A, "-m", "S4")
	s5 := r.git(r.work, "commit-tree", r.C+"^{tree}", "-p", r.A, "-m", "S5")
	d, rec := evDaemon(t, r)
	keep(&d.prEv.squashed, 5, prSquash{1, r.B, r.A, "issuedog/2-story", s4})
	keep(&d.prEv.squashed, 6, prSquash{2, r.C, r.A, "issuedog/2-story", s5})
	for pr, commit := range map[int]string{5: s4, 6: s5} {
		d.prMergedEvidence(ctx, prMerge{PR: github.PullRequest{Number: pr, Base: "issuedog/2-story", HeadSHA: map[int]string{5: r.B, 6: r.C}[pr],
			Merged: true, MergedBy: "issuedog[bot]", MergeCommitSHA: commit}, App: true})
	}
	d.prUnsyncedEvidence(ctx)
	if got, want := evRecorded(rec), map[string]string{"story-merge-no-close": "confirmed"}; !maps.Equal(got, want) {
		t.Fatalf("before the sync brings the commit, recorded %v; want %v", got, want)
	}
	r.git(r.work, "push", "--quiet", r.url, s4+":refs/heads/s4")
	r.sync()
	d.prUnsyncedEvidence(ctx)
	if got, want := evRecorded(rec), map[string]string{"story-merge-no-close": "confirmed", "merge-result-shape": "confirmed", "squash-tree": "confirmed"}; !maps.Equal(got, want) {
		t.Errorf("after the sync brings the commit, recorded %v; want %v", got, want)
	}
	if _, ok := d.prEv.unsynced[5]; ok {
		t.Error("a squash merge observed after the sync is still kept")
	}
	for i := 3; i < maxUnsyncedSyncs; i++ {
		d.prUnsyncedEvidence(ctx)
	}
	if _, ok := d.prEv.unsynced[6]; !ok {
		t.Fatalf("a squash merge no sync brought is dropped before %d syncs", maxUnsyncedSyncs)
	}
	d.prUnsyncedEvidence(ctx)
	if len(d.prEv.unsynced) != 0 {
		t.Errorf("after %d syncs, kept %v; want none", maxUnsyncedSyncs, d.prEv.unsynced)
	}
}

// A squash merge whose task the next poll lists closed refutes
// story-merge-no-close, and a conflict bug's PR listed open after its
// fast-forward, or read merged by someone else, refutes
// ff-push-marks-merged.
func TestPRMergedEvidenceRefuted(t *testing.T) {
	t.Parallel()
	r := newEvRemote(t)
	d, rec := evDaemon(t, r)
	keep(&d.prEv.squashed, 5, prSquash{Task: 1})
	keep(&d.closedListed, 1, true)
	d.prPolled()
	keep(&d.prEv.ff, 6, true)
	d.prListed(listedPR{Number: 6, Open: true}, listedPR{Number: 6})
	if got, want := evRecorded(rec), map[string]string{"story-merge-no-close": "refuted", "ff-push-marks-merged": "refuted"}; !maps.Equal(got, want) {
		t.Errorf("recorded %v; want %v", got, want)
	}
	d, rec = evDaemon(t, r)
	keep(&d.prEv.ff, 6, true)
	d.prMergedEvidence(context.Background(), prMerge{PR: github.PullRequest{Number: 6, Merged: true, MergedBy: "owner"}})
	if got, want := evRecorded(rec), map[string]string{"ff-push-marks-merged": "refuted"}; !maps.Equal(got, want) {
		t.Errorf("a fast-forwarded PR merged by someone else recorded %v; want %v", got, want)
	}
}

// A 409 for a head that moved confirms merge-sha-409, and one for a base
// that moved observes nothing. A refused merge of a PR the next poll lists
// closed before the refusal confirms merge-closed-405 for a 405, and
// refutes it for a 409. A PR listed closed after the refusal, or open,
// observes nothing.
func TestPRMergeRefusalEvidence(t *testing.T) {
	t.Parallel()
	refusal := func(status int, wrap error, message string) error {
		return fmt.Errorf("merge: %w: %w", wrap, &gogithub.ErrorResponse{Response: &http.Response{StatusCode: status}, Message: message})
	}
	headMoved := refusal(http.StatusConflict, github.ErrHeadMoved, "Head branch was modified. Review and try the merge again.")
	for _, tt := range []struct {
		name   string
		err    error
		closed time.Duration
		want   map[string]string
	}{
		{"a head that moved", headMoved, time.Hour, map[string]string{"merge-sha-409": "confirmed"}},
		{"a base that moved", refusal(http.StatusConflict, github.ErrHeadMoved, "Base branch was modified. Review and try the merge again."), time.Hour, map[string]string{}},
		{"a closed PR's 405", refusal(http.StatusMethodNotAllowed, github.ErrNotMergeable, "Pull Request is not mergeable"), -time.Hour,
			map[string]string{"merge-closed-405": "confirmed"}},
		{"a closed PR's 409", headMoved, -time.Hour, map[string]string{"merge-sha-409": "confirmed", "merge-closed-405": "refuted"}},
	} {
		d, rec := evDaemon(t, newEvRemote(t))
		d.prMergeRefusal(5, tt.err)
		d.prListed(listedPR{Number: 5, ClosedAt: d.Step.Client.Now().Add(tt.closed)}, listedPR{Number: 5})
		d.prListed(listedPR{Number: 5, ClosedAt: d.Step.Client.Now().Add(-time.Hour)}, listedPR{Number: 5})
		if got := evRecorded(rec); !maps.Equal(got, tt.want) {
			t.Errorf("%s: recorded %v; want %v", tt.name, got, tt.want)
		}
	}
}

// A review or a new head found on a pass whose poll didn't list its PR,
// or past the PR's listing, waits for the next poll: it's confirmed when
// that lists the PR, and refuted when it doesn't. A review from before the
// listing before, or found with no listing before, is no find.
func TestPRFoundEvidence(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)
	p := listedPR{Number: 5, UpdatedAt: at}
	for _, tt := range []struct {
		name   string
		listed bool
		review time.Time
		next   bool
		want   map[string]string
	}{
		{"a review the poll listed", true, at.Add(-time.Second), false, map[string]string{"review-moves-pr-updated": "confirmed"}},
		{"a review past the listing, listed next", true, at.Add(time.Second), true, map[string]string{"review-moves-pr-updated": "confirmed"}},
		{"a review past the listing, not listed next", true, at.Add(time.Second), false, map[string]string{"review-moves-pr-updated": "refuted"}},
		{"a review on a pass that didn't list the PR", false, at.Add(time.Second), false, map[string]string{"review-moves-pr-updated": "refuted"}},
		{"a review from before the listing before", true, at.Add(-time.Hour), false, map[string]string{}},
		{"a head on a pass that didn't list the PR", false, time.Time{}, false, map[string]string{"push-moves-pr-updated": "refuted"}},
		{"a head on a pass that listed the PR", true, time.Time{}, false, map[string]string{"push-moves-pr-updated": "confirmed"}},
	} {
		d, rec := evDaemon(t, newEvRemote(t))
		if tt.listed {
			d.prListed(p, listedPR{Number: 5, UpdatedAt: at.Add(-time.Minute)})
		}
		key := "review-moves-pr-updated"
		if tt.review.IsZero() {
			key = "push-moves-pr-updated"
		}
		d.prFound(p, key, "1", tt.review)
		d.prEv.listed = nil
		if tt.next {
			d.prListed(listedPR{Number: 5, UpdatedAt: at.Add(time.Minute)}, p)
		}
		d.prPolled()
		if got := evRecorded(rec); !maps.Equal(got, tt.want) {
			t.Errorf("%s: recorded %v; want %v", tt.name, got, tt.want)
		}
	}
	d, rec := evDaemon(t, newEvRemote(t))
	d.prListed(p, listedPR{})
	d.prFound(p, "review-moves-pr-updated", "1", at)
	if got := evRecorded(rec); len(got) != 0 {
		t.Errorf("a review on the PR's first listing recorded %v; want nothing", got)
	}
}

// The App's pushes: a create, a story branch's fast-forward and a force
// update each confirm their key once they land, and refute it when the
// remote's hook refuses them. A push leased at a tip the branch moved from
// confirms lease-push-stale.
func TestPushEvidence(t *testing.T) {
	t.Parallel()
	for _, refuse := range []bool{false, true} {
		r := newEvRemote(t)
		r.git(r.work, "push", "--quiet", r.url, r.A+":refs/heads/issuedog/2-story", r.B+":refs/heads/issuedog/3-task")
		r.sync()
		if refuse {
			hook := filepath.Join(r.url, "hooks", "pre-receive")
			if err := os.WriteFile(hook, []byte("#!/bin/sh\necho refused by a rule >&2\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		d, rec := evDaemon(t, r)
		ctx := context.Background()
		_ = d.push(ctx, "", r.A, "issuedog/4-new", "", false)
		_ = d.push(ctx, "", r.B, "issuedog/2-story", r.A, true)
		_ = d.push(ctx, "", r.C, "issuedog/3-task", r.B, false)
		want := map[string]string{"app-bypass-create": "confirmed", "lease-push-ff": "confirmed", "app-bypass-force": "confirmed"}
		if refuse {
			want = map[string]string{"app-bypass-create": "refuted", "lease-push-ff": "refuted", "app-bypass-force": "refuted"}
		}
		if got := evRecorded(rec); !maps.Equal(got, want) {
			t.Errorf("pushes refused %t recorded %v; want %v", refuse, got, want)
		}
	}
	r := newEvRemote(t)
	d, rec := evDaemon(t, r)
	if err := d.push(context.Background(), "", r.C, "issuedog/2-story", r.B, true); err == nil {
		t.Fatal("a push leased at a branch that isn't there landed")
	}
	if got, want := evRecorded(rec), map[string]string{"lease-push-stale": "confirmed"}; !maps.Equal(got, want) {
		t.Errorf("a stale push recorded %v; want %v", got, want)
	}
}

// The App's reopen of a PR whose branch only moved on confirms
// reopen-moved-ok, and a 422 to it refutes it. Its reopen of one whose
// branch was pushed past its head by force confirms reopen-forced-422 on a
// 422, and success refutes it. A branch still at the head, another
// failure, or a head the bare clone lacks observe nothing.
func TestReopenEvidence(t *testing.T) {
	t.Parallel()
	r := newEvRemote(t)
	refused := fmt.Errorf("reopen: %w", github.ErrReopenRefused)
	for _, tt := range []struct {
		name      string
		head, tip string
		err       error
		want      map[string]string
	}{
		{"moved on, reopened", r.A, r.B, nil, map[string]string{"reopen-moved-ok": "confirmed"}},
		{"moved on, refused", r.A, r.B, refused, map[string]string{"reopen-moved-ok": "refuted"}},
		{"forced, refused", r.B, r.C, refused, map[string]string{"reopen-forced-422": "confirmed"}},
		{"forced, reopened", r.B, r.C, nil, map[string]string{"reopen-forced-422": "refuted"}},
		{"unmoved", r.B, r.B, nil, map[string]string{}},
		{"another failure", r.B, r.C, fmt.Errorf("reopen: a 500"), map[string]string{}},
		{"a head the clone lacks", strings.Repeat("1", 40), r.C, refused, map[string]string{}},
	} {
		d, rec := evDaemon(t, r)
		d.prReopened(context.Background(), 5, tt.head, tt.tip, tt.err)
		if got := evRecorded(rec); !maps.Equal(got, tt.want) {
			t.Errorf("%s: recorded %v; want %v", tt.name, got, tt.want)
		}
	}
}

// After a trusted user's merge, a task's branch gone confirms
// auto-delete-head-branch, and one the App's delete removed refutes it.
// After the App's merge, nothing is observed.
func TestAutoDeleteEvidence(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		trusted, gone bool
		want          map[string]string
	}{
		{true, true, map[string]string{"auto-delete-head-branch": "confirmed"}},
		{true, false, map[string]string{"auto-delete-head-branch": "refuted"}},
		{false, true, map[string]string{}},
	} {
		d, rec := evDaemon(t, newEvRemote(t))
		d.prAutoDeleted(1, tt.trusted, tt.gone)
		if got := evRecorded(rec); !maps.Equal(got, tt.want) {
			t.Errorf("trusted %t, gone %t: recorded %v; want %v", tt.trusted, tt.gone, got, tt.want)
		}
	}
}
