package daemon_test

import (
	"maps"
	"net/http"
	"strconv"
	"testing"

	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// The daemon's observations of its merges and its PRs (SPEC §16), on the
// story merge's rig (storyMergeReady), with a recorder of its own as the
// client's Observer from the pass that merges on.

// prObserved sets a recorder of its own as v's client's Observer, and
// returns it.
func prObserved(v *verdictRig) *evidence.Recorder {
	rec := &evidence.Recorder{}
	v.d.Step.Client.Observer = rec
	return rec
}

// prRecorded is rec's records, each key to its result.
func prRecorded(rec *evidence.Recorder) map[string]string {
	got := map[string]string{}
	for _, r := range rec.Records() {
		got[string(r.Key)] = string(r.Result)
	}
	return got
}

// The App's squash merge of a task's PR into its story branch, read the
// pass after, confirms that the task stayed open with the PR merged into
// the story branch, the merge answer's shape, against the PR read again
// and the bare clone, the squash commit's tree, the head's, and the App's
// delete of the task's branch.
func TestPRMergeEvidence(t *testing.T) {
	t.Parallel()
	_, v, _, _, _ := storyMergeReady(t)
	rec := prObserved(v)
	v.pass()
	v.pass()
	want := map[string]string{"story-merge-no-close": "confirmed", "merge-result-shape": "confirmed", "squash-tree": "confirmed",
		"app-bypass-delete": "confirmed"}
	if got := prRecorded(rec); !maps.Equal(got, want) {
		t.Errorf("the merge and the pass after recorded %v; want %v", got, want)
	}
}

// A task that's closed after the App's squash merge, as GitHub would close
// it on a merge into the default branch, refutes story-merge-no-close
// when the poll lists it closed.
func TestPRMergeEvidenceClosed(t *testing.T) {
	t.Parallel()
	f, v, _, _, _ := storyMergeReady(t)
	rec := prObserved(v)
	v.pass()
	f.Close(1)
	v.pass()
	if got := prRecorded(rec); got["story-merge-no-close"] != "refuted" {
		t.Errorf("the pass that listed the task closed recorded %v; want story-merge-no-close refuted", got)
	}
}

// A merge at a head a person's push moved past, just before it, answers
// 409, which confirms merge-sha-409. A merge of a PR the owner closed just
// before it answers 405, which confirms merge-closed-405 once the poll
// lists the PR closed before the refusal.
func TestPRMergeEvidenceRefused(t *testing.T) {
	t.Parallel()
	for key, before := range map[string]func(*githubtest.Fake, *verdictRig, string, int){
		"merge-sha-409":    func(_ *githubtest.Fake, v *verdictRig, head string, _ int) { prHeadPush(t, v.o, head, "person.txt") },
		"merge-closed-405": func(f *githubtest.Fake, _ *verdictRig, _ string, pr int) { f.ClosePR(pr, wholeRunOwner) },
	} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			f, v, _, head, pr := storyMergeReady(t)
			rec := prObserved(v)
			f.BeforeRequest(func(r githubtest.Request) bool { return r.Method == http.MethodPut && r.Path == storyMergePath(pr) },
				func() { before(f, v, head, pr) })
			v.pass()
			v.pass()
			if got := prRecorded(rec); got[key] != "confirmed" || len(storyMerges(f, 0, pr)) != 1 {
				t.Errorf("the refused merge recorded %v, with merges %+v; want %s confirmed, by one", got, storyMerges(f, 0, pr), key)
			}
		})
	}
}

// The owner's review with a line comment on a task's PR the poll lists
// confirms that the review moved the PR's updated_at, the reviewed
// event's shape and the comment's line field. A person's push to the
// task's branch, found by the pass whose poll lists the PR, confirms that
// the push moved the PR's updated_at.
func TestPRReviewEvidence(t *testing.T) {
	t.Parallel()
	for key, act := range map[string]func(*origin, *githubtest.Fake){
		"review-moves-pr-updated": func(_ *origin, f *githubtest.Fake) {
			f.ReviewPR(2, digestRunOwner, github.ReviewChangesRequested, "Rename it.", []githubtest.ReviewLine{{Path: "quote.go", Line: 3, Body: "Not here."}})
		},
		"push-moves-pr-updated": func(o *origin, _ *githubtest.Fake) {
			prHeadPush(t, o, gitIn(t, o.url, "rev-parse", "refs/heads/"+prBranch), "person.txt")
		},
	} {
		o, f, d := prReconcileRig(t)
		rec := &evidence.Recorder{}
		d.Step.Client.Observer = rec
		act(o, f)
		iterate(t, d)
		iterate(t, d)
		want := map[string]string{key: "confirmed"}
		if key == "review-moves-pr-updated" {
			want["reviewed-event-shape"], want["review-comment-line"] = "confirmed", "confirmed"
		}
		if got := prRecorded(rec); !maps.Equal(got, want) {
			t.Errorf("%s: recorded %v; want %v", key, got, want)
		}
	}
}

// The App's push of a story branch's merge of main, a fast-forward,
// confirms lease-push-ff, and one leased at a tip a person's push moved
// since the sync confirms lease-push-stale.
func TestStoryMainPushEvidence(t *testing.T) {
	t.Parallel()
	for key, stale := range map[string]bool{"lease-push-ff": false, "lease-push-stale": true} {
		f := newFake(t)
		v := newVerdictRig(t, f, 3)
		v.storyMainReady()
		v.storyMainMoved("main.txt", "main moved\n")
		rec := prObserved(v)
		if stale {
			f.BeforeRequest(func(r githubtest.Request) bool { return r.Method == http.MethodGet && r.Path == "/issues" }, func() {
				v.tipPush(tipBranch, map[string]string{"person.txt": "a person's change\n"})
			})
		}
		v.pass()
		if got := prRecorded(rec); got[key] != "confirmed" || len(got) != 1 && !stale {
			t.Errorf("the merge's push recorded %v; want %s confirmed", got, key)
		}
	}
}

// The PR step's push of a task's head creates its branch, which confirms
// app-bypass-create, and the check it posts on the head, listed once main
// moves, reads back its external_id.
func TestPRPushEvidence(t *testing.T) {
	t.Parallel()
	_, v, _, _, _, _ := storyPRReady(t)
	rec := prObserved(v)
	v.pass()
	if got := prRecorded(rec); got["app-bypass-create"] != "confirmed" {
		t.Errorf("the PR step's pass recorded %v; want app-bypass-create confirmed", got)
	}
}

// A conflict bug's fast-forward onto its story branch confirms
// lease-push-ff, and its PR, read merged by the App the pass after,
// confirms ff-push-marks-merged.
func TestConflictFFEvidence(t *testing.T) {
	t.Parallel()
	c := conflictFFReady(t, false)
	rec := prObserved(c.v)
	c.v.passes(2)
	got := prRecorded(rec)
	for _, key := range []string{"lease-push-ff", "ff-push-marks-merged", "app-bypass-delete"} {
		if got[key] != "confirmed" {
			t.Errorf("the fast-forward and the pass after recorded %v; want %s confirmed", got, key)
		}
	}
}

// Three stories' branches cut at one commit, each tip checked on a pass of
// its own, which lists the App's issuedog/tip runs on the commit before it
// posts its own: the third story's listing confirms that the first two's
// runs are both listed, which no listing before it could show, and an
// answer that leaves them out refutes it.
func TestTipCheckRunsEvidence(t *testing.T) {
	t.Parallel()
	for _, empty := range []bool{false, true} {
		f := newFake(t)
		v := newVerdictRig(t, f, 3)
		tipStory(t, f)
		second := "issuedog/" + strconv.Itoa(tipStoryAt(f, "Quote refunds", "planned", "type:story")) + "-quote-refunds"
		third := "issuedog/" + strconv.Itoa(tipStoryAt(f, "Quote holds", "planned", "type:story")) + "-quote-holds"
		tip := v.tipCut(tipBranch)
		v.tipCut(second)
		v.tipCut(third)
		rec := prObserved(v)
		v.tipJudged(tip, 1, []githubtest.CheckRunState{tipCheck(tip, tipBranch, "success")})
		v.tipJudged(tip, 1, []githubtest.CheckRunState{tipCheck(tip, tipBranch, "success"), tipCheck(tip, second, "success")})
		if got := prRecorded(rec); got["check-runs-filter-all"] != "" || got["check-run-external-id"] != "confirmed" {
			t.Fatalf("the first two tips' checks recorded %v; want check-run-external-id confirmed, and no check-runs-filter-all", got)
		}
		want := "confirmed"
		if empty {
			f.AnswerOnce(func(r githubtest.Request) bool { return r.Path == "/commits/"+tip+"/check-runs" }, http.StatusOK)
			want = "refuted"
		}
		v.pass()
		if got := prRecorded(rec); got["check-runs-filter-all"] != want || len(tipRuns(f)) != 3 {
			t.Errorf("the third tip's check, its first listing empty %t, recorded %v, and left the tip checks %+v; want check-runs-filter-all %s, and three",
				empty, got, tipRuns(f), want)
		}
	}
}
