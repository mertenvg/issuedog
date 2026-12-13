package converse

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/forge/forgetest"
	"github.com/mertenvg/issuedog/internal/forge/shadow"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/node"
)

// filedForge shows the issues in filed as opened by the App, as a daemon
// in another repo files them, and those in edited with their body last
// edited by a human since.
type filedForge struct {
	*forgetest.Fake
	filed, edited map[int]bool
}

func (f *filedForge) Snapshot(ctx context.Context, number int) (*github.Snapshot, error) {
	s, err := f.Fake.Snapshot(ctx, number)
	if err != nil {
		return nil, err
	}
	if f.filed[number] {
		s.Author = github.Author{Login: slug + "[bot]", Type: "Bot"}
	}
	if f.edited[number] {
		s.BodyEdit = github.Edit{By: github.Author{Login: "olga", Type: "User"}, At: s.CreatedAt.Add(time.Minute)}
	}
	return s, nil
}

// file opens an issue as the App would file it from the repo from, and
// returns its number.
func (w *world) file(f *filedForge, from string) int {
	w.t.Helper()
	m, err := node.FiledMarker(from)
	is.NoErr(w.t, err)
	n := w.f.Open("nobody", "Expose the sign-in hook", "The site can call sign-in.\n\n- A hook exists\n\n"+m)
	f.filed[n] = true
	return n
}

func newFiledWorld(t *testing.T, repos ...string) (*world, *filedForge) {
	t.Helper()
	w := newWorld(t)
	f := &filedForge{Fake: w.f, filed: map[int]bool{}, edited: map[int]bool{}}
	w.loop.Forge = f
	w.loop.Repos = repos
	return w, f
}

func TestAnIssueFiledFromAListedRepoWaitsForAdoption(t *testing.T) {
	w, f := newFiledWorld(t, "Acme/Site")
	n := w.file(f, "acme/site")

	is.Equal(t, 0, w.pass(), "the App's own body is no event")
	r := w.rec(n)
	is.True(t, r.Waiting)
	is.Equal(t, node.ScopeOwn, r.Scope)
	is.False(t, r.Owed, "nothing is planned while it waits")
	is.Equal(t, []string{"olga"}, r.Asked)
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
	is.Equal(t, []string{"issuedog:discuss"}, w.f.Issue(n).Labels)

	w.f.Say(n, "wes", "Which hook?")
	w.script(n, interpret.Decision{Decision: interpret.Revise, Agreement: &node.Agreement{Outcome: "The site can call sign-in."}})
	w.pass()
	is.Len(t, 1, w.claude.turns, "Claude may discuss it")
	is.True(t, w.rec(n).Waiting)

	w.f.ThumbBody(n, "olga")
	w.script(n, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.pass()
	r = w.rec(n)
	is.False(t, r.Waiting)
	is.Equal(t, "olga", r.Adopted)
	is.Equal(t, node.Plan, r.Step)
}

func TestAnIssueFiledFromAnUnlistedRepoIsLeftAlone(t *testing.T) {
	w, f := newFiledWorld(t, "acme/site")
	n := w.file(f, "evil/elsewhere")

	is.Equal(t, 0, w.pass())
	is.Equal(t, 0, w.pass())
	is.Len(t, 0, w.f.Issue(n).Comments, "no summary")
	is.Len(t, 0, w.f.Issue(n).Labels)
	is.Len(t, 0, w.f.Issue(n).Assignees)
	is.Len(t, 0, w.f.Log, "nothing is written")
	is.Len(t, 0, w.claude.turns, "Claude never sees it")

	w.loop.Repos = []string{"acme/site", "evil/elsewhere"}
	w.pass()
	is.True(t, w.rec(n).Waiting, "a listing on a later pass makes it a node")
}

func TestAFiledIssueWhoseBodyWasEditedWaitsUntrusted(t *testing.T) {
	w, f := newFiledWorld(t)
	n := w.file(f, "evil/elsewhere")
	f.edited[n] = true

	w.pass()
	r := w.rec(n)
	is.True(t, r.Waiting, "an App issue with no trusted marker waits as today")
	is.Equal(t, node.ScopeOwn, r.Scope)
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
}

// stalledParent is a parent at Build whose plan's sub-issue in acme/lib
// is filed as acme/lib#1, with its local sibling #2 built after it, and
// the pass quiet.
func stalledParent(t *testing.T) (*world, *forgetest.Repos, int) {
	t.Helper()
	w, repos := newExternalWorld(t)
	n := w.externalSplit()
	w.script(2, interpret.Decision{Decision: interpret.Build, Agreement: leafPlan()})
	w.settle()
	is.Equal(t, "acme/lib#1", w.node(n).Summary.Agreement.Children[0].Filed)
	is.Equal(t, node.Build, w.rec(n).Step)
	is.Len(t, 0, w.f.Issue(n).Assignees)
	return w, repos, n
}

// filedNotes are the App's comments on n that say a filed issue was closed
// without the work.
func filedNotes(w *world, n int) []string {
	var out []string
	for _, c := range w.f.AppComments(n) {
		if strings.Contains(c, "closed without the work") {
			out = append(out, c)
		}
	}
	return out
}

// A filed issue closed as not planned, gone, moved or unreadable is said
// once on the parent, with the owners assigned; later passes write nothing,
// and the outcome check doesn't start.
func TestAFiledIssueClosedWithoutTheWorkIsSaidOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		close func(w *world, repos *forgetest.Repos)
		said  string
	}{
		"not planned": {func(_ *world, r *forgetest.Repos) { r.SetState("acme/lib", 1, forge.StateNotPlanned) }, "was closed as not planned."},
		"gone":        {func(_ *world, r *forgetest.Repos) { r.SetState("acme/lib", 1, forge.StateGone) }, "can't be found"},
		"moved":       {func(_ *world, r *forgetest.Repos) { r.Move("acme/lib", 1, "acme/other") }, "was moved to `acme/other`."},
		"unreadable":  {func(w *world, _ *forgetest.Repos) { w.loop.Others = forgetest.NewRepos(slug) }, "couldn't be read: acme/lib: the App isn't installed there"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w, repos, n := stalledParent(t)
			tc.close(w, repos)
			w.f.Log = nil
			turns := len(w.claude.turns)

			is.Equal(t, 0, w.pass(), "no turn")
			is.Equal(t, []string{"assign #1 +[olga] -[]", "comment #1", "edit comment on #1"}, w.f.Log)
			said := w.last(n)
			is.Contains(t, said, "[acme/lib#1](https://github.com/acme/lib/issues/1) **Expose the sign-in hook** "+tc.said)
			is.Contains(t, said, "The sub-issues here that come after it stay blocked until the plan changes")
			is.Contains(t, said, "- drop the sub-issue from the plan;")
			is.Contains(t, said, "- file it again:")
			is.Contains(t, said, "- do the work here:")
			rec := w.rec(n)
			is.Equal(t, node.StalledFiled, rec.Stalled)
			is.Equal(t, []string{"olga"}, rec.Asked)
			is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)

			// Later passes say nothing more and assign nobody, though olga
			// took herself off, and the outcome check doesn't start once
			// every local sub-issue is closed.
			is.NoErr(t, w.f.Assign(ctx, n, nil, []string{"olga"}))
			w.f.SetClosed(2, true)
			w.f.Log = nil
			is.Equal(t, 0, w.pass())
			is.Equal(t, 0, w.pass())
			is.Len(t, 0, w.f.Log)
			is.Len(t, 1, filedNotes(w, n), "one comment in three passes")
			is.Len(t, 0, w.f.Issue(n).Assignees)
			is.Len(t, turns, w.claude.turns, "no outcome check")
			is.Equal(t, node.Build, w.rec(n).Step)
		})
	}
}

// Several filed issues closed without the work are said in one comment.
func TestFiledIssuesClosedWithoutTheWorkAreSaidTogether(t *testing.T) {
	w, repos := newExternalWorld(t)
	n := w.f.Open("olga", "Sign in on the site", "The site needs sign-in.")
	plan := externalPlan()
	plan.Children[0].Filed = "acme/lib#1"
	plan.Children = append(plan.Children, node.Child{Repo: "acme/lib", Title: "Document the hook", Outcome: "o", Filed: "acme/lib#2"})
	repos.Add("acme/lib", slug+"[bot]", "Expose the sign-in hook", "x")
	repos.Add("acme/lib", slug+"[bot]", "Document the hook", "y")
	repos.SetState("acme/lib", 1, forge.StateNotPlanned)
	repos.SetState("acme/lib", 2, forge.StateGone)
	rec := node.Record{Step: node.Build, Kind: node.Parent, Rev: 2, Approved: 2, By: "olga", Scope: node.ScopeOwn, Changed: w.f.Now(),
		Seen: w.f.Now(), SeenIDs: []string{node.BodyID(n)}}
	body, err := node.Summary{Record: rec, Agreement: plan}.Render()
	is.NoErr(t, err)
	_, err = w.f.Comment(context.Background(), n, body)
	is.NoErr(t, err)

	w.pass()
	said := w.last(n)
	is.Contains(t, said, "Issues filed in other repos for sub-issues of this plan were closed without the work")
	is.Contains(t, said, "**Expose the sign-in hook** was closed as not planned.")
	is.Contains(t, said, "**Document the hook** can't be found")
	is.Contains(t, said, "come after them stay blocked")
	is.Len(t, 1, filedNotes(w, n))
}

// A stall whose filed issue is reopened is taken back: the owners it
// assigned are unassigned, anyone else stays, and the outcome check starts
// once the issue is closed as completed.
func TestAFiledStallIsTakenBackWhenTheIssueIsReopened(t *testing.T) {
	ctx := context.Background()
	w, repos, n := stalledParent(t)
	repos.SetState("acme/lib", 1, forge.StateNotPlanned)
	w.pass()
	is.Equal(t, node.StalledFiled, w.rec(n).Stalled)
	is.NoErr(t, w.f.Assign(ctx, n, []string{"carl"}, nil)) // by hand

	repos.SetState("acme/lib", 1, forge.StateOpen)
	w.f.Log = nil
	is.Equal(t, 0, w.pass())
	is.Equal(t, []string{"assign #1 +[] -[olga]", "edit comment on #1"}, w.f.Log)
	rec := w.rec(n)
	is.Equal(t, "", rec.Stalled)
	is.Len(t, 0, rec.Asked)
	is.Equal(t, []string{"carl"}, w.f.Issue(n).Assignees, "carl, whom the daemon didn't assign, stays")
	is.Len(t, 1, filedNotes(w, n), "the take-back says nothing")

	repos.SetState("acme/lib", 1, forge.StateCompleted)
	w.f.SetClosed(2, true)
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		is.Equal(t, interpret.CheckOutcome, turn.Task)
		return interpret.Decision{Decision: interpret.Met}
	})
	w.settle()
	is.True(t, w.f.Issue(n).Closed)
}

// A revision of a stalled parent's plan clears the stall and unassigns the
// owners the stall assigned whom the revision doesn't want; the next pass at
// Build says nothing when no filed issue is closed without the work.
func TestARevisionClearsAFiledStall(t *testing.T) {
	w, repos, n := stalledParent(t)
	repos.SetState("acme/lib", 1, forge.StateNotPlanned)
	w.pass()
	is.Equal(t, node.StalledFiled, w.rec(n).Stalled)

	// The new plan drops the sub-issue in acme/lib and touches what carl
	// approves.
	plan := externalPlan()
	plan.Paths = []string{"internal/auth/**"}
	plan.Children = []node.Child{{Title: "Call the hook", Outcome: "The site calls it.", DoneWhen: []string{"ok"}, Number: 2}}
	w.f.Say(n, "olga", "Drop the hook; we'll do without it.")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		return interpret.Decision{Decision: interpret.Split, BasedOn: turn.EventIDs(), Agreement: &plan}
	})
	w.f.Log = nil
	is.Equal(t, 1, w.pass(), "the parent's turn is taken as usual")
	rec := w.rec(n)
	is.Equal(t, 3, rec.Rev)
	is.Equal(t, node.Plan, rec.Step)
	is.Equal(t, "", rec.Stalled)
	is.Equal(t, []string{"carl"}, rec.Asked)
	is.Contains(t, strings.Join(w.f.Log, "\n"), "assign #1 +[carl] -[olga]")
	is.Equal(t, []string{"carl"}, w.f.Issue(n).Assignees)

	w.f.ThumbComment(w.node(n).SummaryID, "carl")
	w.settle()
	is.Equal(t, node.Build, w.rec(n).Step)
	is.Equal(t, "", w.rec(n).Stalled)
	is.Len(t, 1, filedNotes(w, n), "not said again")
}

// A revision that keeps the sub-issue whose filed issue was closed without
// the work clears the stall, and the next pass at Build says so again.
func TestAFiledStallIsSaidAgainAfterARevisionThatKeepsTheIssue(t *testing.T) {
	w, repos, n := stalledParent(t)
	repos.SetState("acme/lib", 1, forge.StateNotPlanned)
	w.pass()
	repos.Log = nil

	plan := externalPlan()
	plan.Outcome = "The site signs in, with the hook."
	plan.Children[1].Number = 2
	w.f.Say(n, "olga", "Reword the outcome.")
	w.script(n, func(turn interpret.Turn) interpret.Decision {
		return interpret.Decision{Decision: interpret.Split, BasedOn: turn.EventIDs(), Agreement: &plan}
	})
	w.pass()
	rec := w.rec(n)
	is.Equal(t, 3, rec.Rev)
	is.Equal(t, "", rec.Stalled)
	is.Equal(t, []string{"olga"}, rec.Asked, "wanted for the approval")
	is.Equal(t, "acme/lib#1", w.node(n).Summary.Agreement.Children[0].Filed, "the filed issue is kept")

	// olga's 👍 on the summary is from the first revision.
	w.f.ThumbComment(w.node(n).SummaryID, "carl")
	w.settle()
	rec = w.rec(n)
	is.Equal(t, node.Build, rec.Step)
	is.Equal(t, node.StalledFiled, rec.Stalled)
	is.Equal(t, []string{"olga"}, rec.Asked)
	is.Equal(t, []string{"olga"}, w.f.Issue(n).Assignees)
	is.Len(t, 2, filedNotes(w, n), "said again for the new revision")
	is.Len(t, 0, repos.Log, "nothing is filed again")
}

// A shadow run logs the comment and the assignment once and writes
// nothing.
func TestAShadowRunSaysWhatItWouldOnAFiledStall(t *testing.T) {
	w, repos, n := stalledParent(t)
	repos.SetState("acme/lib", 1, forge.StateNotPlanned)
	w.f.Log = nil
	w.loop.Forge = &shadow.Forge{Real: w.f, AppSlug: slug}
	w.loop.Others = &shadow.Repos{Real: repos}

	var logs bytes.Buffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	w.pass()
	w.pass()
	stop()
	is.Equal(t, 1, strings.Count(logs.String(), fmt.Sprintf("shadow: would comment on #%d", n)), logs.String())
	is.Equal(t, 1, strings.Count(logs.String(), fmt.Sprintf("shadow: would add the assignees olga to #%d", n)), logs.String())
	is.Len(t, 0, w.f.Log, "nothing was written to the repo")
	is.Len(t, 0, filedNotes(w, n))
}
