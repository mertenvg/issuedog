package daemon_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// A pass's candidates filed as follow-ups through whole runs (SPEC §8.1,
// §10.2), on a rig wired as main's, with real temporary repos and a fake
// claude.

// filingPassID is the ID of the comment on task n carrying the verify
// marker of run.
func filingPassID(t *testing.T, f *githubtest.Fake, n int, run string) int64 {
	t.Helper()
	s, err := f.Client(t).Snapshot(context.Background(), "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range s.Comments {
		if strings.Contains(c.Body, "<!-- issuedog:verify verdict=pass ") && strings.Contains(c.Body, " run="+run+" ") {
			return c.ID
		}
	}
	t.Fatalf("issue %d has no pass of run %s", n, run)
	return 0
}

// filingFollowUps are the issues of f whose body carries a follow-up's
// origin marker.
func filingFollowUps(f *githubtest.Fake) []githubtest.IssueState {
	var found []githubtest.IssueState
	for _, is := range f.State().Issues {
		if strings.Contains(is.Body, "<!-- issuedog:origin verify=") {
			found = append(found, is)
		}
	}
	return found
}

// A whole run: the implementer commits and moves the task to verifying, the
// next pass runs the checks, and the pass after runs the verifier, which
// passes the head with two candidates and files nothing. The pass after
// that files both, in step 1, in the pass's order: each a task the App
// filed, titled as the candidate, with type:task, priority:p3, its scope
// and stage:intake, whose body names the pass, gives the candidate's
// fields, says how to approve it, ends in the cc line and has its origin
// last, then the record on the task, naming both. The pass after reads
// what it wrote: the digest, #2, lists both follow-ups, and notify is
// assigned to each, and with the record standing, the task's PR opens,
// with its priority label, the head gets its check, and the task moves to
// pr-open (pr_open.go). The pass after that reads those writes, and lists
// the PR on the digest, with the cc line under it, and assigns notify to
// it (prs.go), with no comment on the digest. The pass after that reads
// those, and writes nothing, and each unchanged pass after makes no
// request but 304s, writes nothing and starts no run. claude ran twice in
// all, the implementer and the verifier, so no other Stage ran, triage, the
// Unlabeled stage, included, on the follow-ups or anything else.
func TestFollowUpsWholeRun(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newVerdictRig(t, f, 3)
	v.out(1, ivResult(t, implementerOutput(t, "commits")))
	v.out(2, ivResult(t, verifierCandidateOutput("A quote that expires mid-booking", "A refund after the quote expires")))
	n := f.AddIssue(wholeRunOwner, "Refuse an expired quote", "Booking an expired quote returns 410.", "type:task", "priority:p1", "scope:booking")
	f.AddLabel(n, wholeRunOwner, "stage:in-progress")
	if n != 1 {
		t.Fatalf("the task is #%d, want #1", n)
	}

	v.passes(3)
	if v.runs() != 2 || len(passComments(f, n)) != 1 || pickStage(f, n) != "stage:verifying" {
		t.Fatalf("after the verifier's pass: %d runs, verdicts %q, at %s; want two, one, verifying", v.runs(), passComments(f, n), pickStage(f, n))
	}
	if got := filingFollowUps(f); len(got) != 0 {
		t.Fatalf("the verifier's pass filed %+v; want nothing, as filing is the next pass's step 1", got)
	}
	issues := len(f.State().Issues)
	run := v.leaseOf("2").RunID
	pass := filingPassID(t, f, n, run)

	v.pass()
	got := filingFollowUps(f)
	if len(got) != 2 || len(f.State().Issues) != issues+2 {
		t.Fatalf("the follow-ups = %+v; want two, and no other issue", got)
	}
	labels := []string{"priority:p3", "scope:booking", "stage:intake", "type:task"}
	for i, want := range []githubtest.IssueState{
		{Number: issues + 1, Title: "A quote that expires mid-booking", Author: app, Labels: labels,
			Body: filingBody(pass, run, "F1", "The scenario of A quote that expires mid-booking", wholeRunOwner)},
		{Number: issues + 2, Title: "A refund after the quote expires", Author: app, Labels: labels,
			Body: filingBody(pass, run, "F2", "The scenario of A refund after the quote expires", wholeRunOwner)},
	} {
		if g := got[i]; g.Number != want.Number || g.Title != want.Title || g.Author != want.Author || g.Body != want.Body ||
			!slices.Equal(g.Labels, want.Labels) || g.Parent != 0 || g.Closed {
			t.Errorf("follow-up %d =\n%+v\nwant\n%+v, open, with no parent", i+1, g, want)
		}
	}
	record := filingRecord(pass, run, []int{issues + 1, issues + 2},
		"- F1 #"+strconv.Itoa(issues+1)+": A quote that expires mid-booking", "- F2 #"+strconv.Itoa(issues+2)+": A refund after the quote expires")
	if got := filingComments(f, "filed"); !slices.Equal(got, []string{record}) {
		t.Errorf("the records =\n%q\nwant\n%q", got, []string{record})
	}
	if comments := f.State().Issues[n-1].Comments; comments[len(comments)-1].Body != record {
		t.Errorf("the task's last comment =\n%s\nwant the record, the filing's last write", comments[len(comments)-1].Body)
	}

	// The pass after reads the follow-ups, each waiting for its approval:
	// the digest lists both, and notify is assigned to each, with no cc
	// line under either, as each body's cc line mentioned notify (SPEC §9.4,
	// §9.6). It reads the record too, so the task's PR opens, the next
	// issue's number, with its priority label, then the head's check, and
	// the task's move to pr-open.
	writes := len(f.Writes())
	v.pass()
	pr := issues + 3
	if got, want := writesOf(f)[writes:], []string{"PATCH /issues/2", "POST /issues/" + strconv.Itoa(issues+1) + "/assignees",
		"POST /issues/" + strconv.Itoa(issues+2) + "/assignees", "POST /pulls", "POST /issues/" + strconv.Itoa(pr) + "/labels",
		"POST /check-runs", "POST /issues/1/comments", "POST /issues/1/labels", "DELETE /issues/1/labels/stage:verifying"}; !slices.Equal(got, want) {
		t.Errorf("the pass after the filing wrote %q, want %q", got, want)
	}
	digest := f.State().Issues[1].Body
	if items := digestRunItems(digest); !slices.Equal(items, []string{"#" + strconv.Itoa(issues+1) + " Follow-up p3 1", "#" + strconv.Itoa(issues+2) + " Follow-up p3 1"}) {
		t.Errorf("the digest lists %q; want the two follow-ups", items)
	}
	for _, fu := range []int{issues + 1, issues + 2} {
		if got := assignees(f, fu); !slices.Equal(got, []string{wholeRunOwner}) {
			t.Errorf("follow-up #%d's assignees = %q; want %s", fu, got, wholeRunOwner)
		}
	}
	if strings.Contains(digest, "cc @") {
		t.Errorf("the digest =\n%s\nwant no cc line under the follow-ups", digest)
	}
	// The pass after that reads the move to pr-open and the PR: the
	// digest lists the PR's item with the cc line under it, as the move
	// has none, in the one edit, with no comment, and notify is assigned
	// to the PR, whose body gets the cc line (SPEC §9, §9.4, §9.6).
	writes = len(f.Writes())
	v.pass()
	if got, want := writesOf(f)[writes:], []string{"PATCH /issues/2", "PATCH /issues/" + strconv.Itoa(pr), "POST /issues/" + strconv.Itoa(pr) + "/assignees"}; !slices.Equal(got, want) {
		t.Errorf("the pass that reads the move to pr-open wrote %q, want %q", got, want)
	}
	digest = f.State().Issues[1].Body
	if items := digestRunItems(digest); !slices.Contains(items, "#1 Pull request p1 1") {
		t.Errorf("the digest lists %q; want the task's PR among them", items)
	}
	if mention := "- Answer here: https://github.com/o/r/pull/" + strconv.Itoa(pr) + "\n\ncc @" + wholeRunOwner + "\n\n"; !strings.Contains(digest, mention) || strings.Count(digest, "cc @") != 1 {
		t.Errorf("the digest =\n%s\nwant the cc line under the PR's item only", digest)
	}
	if n := len(digestComments(f, 2)); n != 0 {
		t.Errorf("the digest has %d comments; want none", n)
	}
	if got := assignees(f, pr); !slices.Equal(got, []string{wholeRunOwner}) {
		t.Errorf("the PR's assignees = %q; want %s", got, wholeRunOwner)
	}
	writes = len(f.Writes())
	v.pass()
	if got := f.Writes()[writes:]; len(got) != 0 {
		t.Errorf("the pass that reads the PR's item and assignees wrote %+v, want nothing", got)
	}
	for _, step := range []string{"first", "second"} {
		v.quietPass(step)
	}
	if v.runs() != 2 {
		t.Errorf("claude ran %d times, want twice: the implementer and the verifier", v.runs())
	}
	for _, is := range filingFollowUps(f) {
		if !slices.Contains(is.Labels, "stage:intake") || len(is.Comments) != 0 {
			t.Errorf("follow-up #%d has labels %q and comments %q; want stage:intake, and none", is.Number, is.Labels, is.Comments)
		}
	}
}

// A failing verdict files nothing: a request_changes with candidates moves
// the task back to in-progress, and no pass after files a follow-up, as its
// comment carries no pass and keeps no candidate.
func TestFollowUpsNotOnRequestChanges(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	v := newVerdictRig(t, f, 3)
	head := v.head()
	n, _ := verifierTask(f, head)
	out := verifierOutput(t, "request_changes")
	out["follow_ups"] = verifierCandidateOutput("A dropped candidate")["follow_ups"]
	v.out(1, ivResult(t, out))
	v.out(2, ivResult(t, implementerOutput(t, "commits")))

	v.passes(2)
	if v.runs() != 1 || pickStage(f, n) != "stage:in-progress" {
		t.Fatalf("after the verdict: %d runs, at %s; want one, in-progress", v.runs(), pickStage(f, n))
	}
	v.passes(2)
	if got := filingFollowUps(f); len(got) != 0 {
		t.Errorf("the follow-ups = %+v; want none", got)
	}
	for _, c := range f.State().Issues[n-1].Comments {
		for _, m := range github.ParseMarkers(c.Body) {
			if m.Kind == "verify-data" || m.Kind == "filed" {
				t.Errorf("the task has a %s marker, in\n%s\nwant none", m.Kind, c.Body)
			}
		}
	}
}
