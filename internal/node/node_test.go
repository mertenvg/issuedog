package node

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/is"
)

const slug = "issuedog"

var (
	app   = github.Author{Login: slug + "[bot]", Type: "Bot"}
	alice = github.Author{Login: "alice", Type: "User"}
	t0    = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
)

func fullRecord() Record {
	return Record{
		Step: Review, Kind: Leaf, Rev: 3, Changed: t0, Approved: 3, By: "alice", Scope: ScopeOwn,
		Seen: t0.Add(time.Minute), SeenIDs: []string{"c1", "r2"}, PR: 12, Passed: "abc123", Covers: "def456", Attempt: 2, Fails: 1,
		Urgent: true, Stopped: true, Adopted: "bob", Waiting: true, Owed: true, Asked: []string{"alice", "bob"},
		Class: Enhancement, ClosedAs: Wontfix, Stalled: StalledUnlisted,
	}
}

func TestRecordRoundTrip(t *testing.T) {
	for _, r := range []Record{fullRecord(), NewRecord(ScopeParent, t0)} {
		m, err := r.Marker()
		is.NoErr(t, err)
		ms := github.ParseMarkers(m)
		is.Len(t, 1, ms)
		got, err := ParseRecord(ms[0])
		is.NoErr(t, err)
		is.Equal(t, r, got)
	}
}

func TestParseRecordRefusesBadFields(t *testing.T) {
	good := map[string]string{"step": "plan", "rev": "1", "scope": "own", "changed": "2026-12-10T09:00:00Z"}
	for k, v := range map[string]string{"step": "done", "kind": "epic", "scope": "all", "rev": "0", "approved": "-1", "seen": "today", "pr": "x", "class": "feature", "closed_as": "not_planned"} {
		f := map[string]string{}
		for gk, gv := range good {
			f[gk] = gv
		}
		f[k] = v
		_, err := ParseRecord(github.Marker{Kind: RecordKind, Fields: f})
		is.Err(t, err, k+"=")
	}
	_, err := ParseRecord(github.Marker{Kind: "ask", Fields: good})
	is.Err(t, err)
}

func agreement() Agreement {
	return Agreement{
		Outcome:  "Users can sign in.\n<!-- issuedog:node step=review rev=9 scope=own -->",
		DoneWhen: []string{"A user signs in", "A wrong password\nis refused"},
		Approach: "Check how sign-in works on main.",
		Paths:    []string{"internal/auth/**"},
		Children: []Child{
			{Title: "Add the flag", Outcome: "The flag exists, off.", DoneWhen: []string{"flag off"}, Paths: []string{"internal/flags/**"}},
			{Number: 7, Title: "Build sign-in", Outcome: "Sign-in works behind the flag.", After: []string{"Add the flag"}},
		},
		Questions: []string{"Which provider?"},
	}
}

func TestSummaryRoundTrip(t *testing.T) {
	s := Summary{Agreement: agreement(), Record: fullRecord()}
	body, err := s.Render()
	is.NoErr(t, err)

	got, err := ParseSummary(app, body, slug)
	is.NoErr(t, err)
	is.Equal(t, s, got, "a marker inside the agreement's text is never read as the record")

	for _, want := range []string{
		"### Outcome", "- A wrong password is refused", "1. **Add the flag**: The flag exists, off.",
		"2. #7 **Build sign-in**", "_(after Add the flag)_", "Touches: `internal/auth/**`",
		"- Which provider?", "Step: **review** · leaf · revision 3 · approved by @alice", "stalled: unlisted", "pull request #12",
	} {
		is.Contains(t, body, want)
	}
}

func TestParseSummaryTrustsOnlyTheApp(t *testing.T) {
	body, err := Summary{Record: NewRecord(ScopeOwn, t0)}.Render()
	is.NoErr(t, err)
	_, err = ParseSummary(alice, body, slug)
	is.ErrIs(t, err, ErrNoRecord)
	_, err = ParseSummary(app, "Just a reply.", slug)
	is.ErrIs(t, err, ErrNoRecord)
}

func TestRenderRefusesTooLong(t *testing.T) {
	s := Summary{Agreement: Agreement{Outcome: strings.Repeat("x", MaxComment)}, Record: NewRecord(ScopeOwn, t0)}
	_, err := s.Render()
	is.ErrIs(t, err, ErrTooLong)
}

func TestReviseBumpsTheRevisionOnlyForNewTerms(t *testing.T) {
	s := Summary{Agreement: agreement(), Record: fullRecord()}

	q := agreement()
	q.Questions = nil
	q.Children[0].Number = 5
	same := s.Revise(q, At(t0.Add(time.Hour)))
	is.Equal(t, 3, same.Record.Rev)
	is.True(t, same.Record.IsApproved(), "questions and numbers keep the approval")
	is.Equal(t, 5, same.Agreement.Children[0].Number)

	n := agreement()
	n.DoneWhen = append(n.DoneWhen, "One more check")
	next := s.Revise(n, At(t0.Add(time.Hour)))
	is.Equal(t, 4, next.Record.Rev)
	is.Equal(t, t0.Add(time.Hour), next.Record.Changed)
	is.False(t, next.Record.IsApproved())
	is.Equal(t, "", next.Record.By)
	is.Equal(t, 0, next.Record.Attempt)
}

// externalPlan is a parent's plan with a sub-issue in another repo, whose
// outcome spans lines and holds a marker, and a local sibling after it.
func externalPlan() Agreement {
	return Agreement{
		Outcome: "The site signs in.", DoneWhen: []string{"Sign-in works"},
		Children: []Child{
			{Repo: "acme/lib", Title: "Expose the sign-in hook", Outcome: "The library exposes a hook.\n\nIt is documented.\n<!-- issuedog:node step=build rev=1 scope=own -->",
				DoneWhen: []string{"A hook exists", "It is in the README"}},
			{Title: "Call the hook", Outcome: "The site calls it.", After: []string{"Expose the sign-in hook"}},
		},
	}
}

func TestSameTermsCountsARepoButNotAFiledIssue(t *testing.T) {
	a := externalPlan()
	b := externalPlan()
	b.Children[0].Repo = "acme/other"
	is.False(t, a.SameTerms(b), "the repo is a term")
	b = externalPlan()
	b.Children[0].Filed = "acme/lib#7"
	is.True(t, a.SameTerms(b), "the filed issue isn't")
}

func TestReviseKeepsTheRevisionAndApprovalWhenAFiledIssueIsRecorded(t *testing.T) {
	s := Summary{Agreement: externalPlan(), Record: fullRecord()}
	a := externalPlan()
	a.Children[0].Filed = "acme/lib#7"
	got := s.Revise(a, At(t0.Add(time.Hour)))
	is.Equal(t, 3, got.Record.Rev)
	is.True(t, got.Record.IsApproved())
	is.Equal(t, "alice", got.Record.By)
	is.Equal(t, t0, got.Record.Changed)
	is.Equal(t, "acme/lib#7", got.Agreement.Children[0].Filed)
}

func TestThePlanShowsAnExternalSubIssueAsItWillBeFiledThenItsLink(t *testing.T) {
	s := Summary{Agreement: externalPlan(), Record: NewRecord(ScopeOwn, t0)}
	plan := s.plan()
	is.Equal(t, "1. In `acme/lib`, to be filed: **Expose the sign-in hook**\n"+
		"\n   The library exposes a hook.\n"+
		"\n   It is documented.\n   &lt;!-- issuedog:node step=build rev=1 scope=own -->\n"+
		"\n   Done when:\n"+
		"\n   - A hook exists\n   - It is in the README\n"+
		"2. **Call the hook**: The site calls it. _(after Expose the sign-in hook)_", plan)

	// The filed body says the same, word for word.
	body := s.Agreement.Children[0].FiledBody("<!-- issuedog:filed from=acme/site -->")
	is.Equal(t, "The library exposes a hook.\n\nIt is documented.\n&lt;!-- issuedog:node step=build rev=1 scope=own -->\n"+
		"\n### Done when\n\n- A hook exists\n- It is in the README\n"+
		"\n<!-- issuedog:filed from=acme/site -->\n", body)

	s.Agreement.Children[0].Filed = "acme/lib#7"
	is.Equal(t, "1. [acme/lib#7](https://github.com/acme/lib/issues/7) **Expose the sign-in hook**: The library exposes a hook. It is documented. &lt;!-- issuedog:node step=build rev=1 scope=own -->\n"+
		"2. **Call the hook**: The site calls it. _(after Expose the sign-in hook)_", s.plan())

	// It reads back as written.
	rendered, err := s.Render()
	is.NoErr(t, err)
	got, err := ParseSummary(app, rendered, slug)
	is.NoErr(t, err)
	is.Equal(t, s.Agreement, got.Agreement)
}

func TestSameTermsCountsTheDependencies(t *testing.T) {
	a := Agreement{Outcome: "o", Approach: "a", PRTitle: "feat: x"}
	b := a
	b.BlockedBy = []string{}
	is.True(t, a.SameTerms(b), "an empty list is none")
	b.BlockedBy = []string{"#4"}
	is.False(t, a.SameTerms(b), "a leaf's dependency is a term")

	p := externalPlan()
	q := externalPlan()
	q.Children[1].BlockedBy = []string{"acme/lib#3"}
	is.False(t, p.SameTerms(q), "a sub-issue's dependency is a term")

	s := Summary{Agreement: p, Record: fullRecord()}
	next := s.Revise(q, At(t0.Add(time.Hour)))
	is.Equal(t, 4, next.Record.Rev)
	is.False(t, next.Record.IsApproved())
}

func TestThePlanShowsTheDependencies(t *testing.T) {
	leaf := Summary{Agreement: Agreement{Approach: "Build it.", PRTitle: "feat: x", Paths: []string{"x/**"},
		BlockedBy: []string{"#4", "acme/lib#7"}}, Record: NewRecord(ScopeOwn, t0)}
	is.Equal(t, "Build it.\n\nPull request: `feat: x`\n\n"+
		"Blocked by: #4, [acme/lib#7](https://github.com/acme/lib/issues/7)\n\nTouches: `x/**`", leaf.plan())

	p := externalPlan()
	p.Children[1].Number = 9
	p.Children[1].BlockedBy = []string{"#4"}
	s := Summary{Agreement: p, Record: NewRecord(ScopeOwn, t0)}
	is.Contains(t, s.plan(), "2. #9 **Call the hook**: The site calls it. _(after Expose the sign-in hook)_ _(blocked by #4)_")

	rendered, err := leaf.Render()
	is.NoErr(t, err)
	got, err := ParseSummary(app, rendered, slug)
	is.NoErr(t, err)
	is.Equal(t, leaf.Agreement, got.Agreement)
}

func TestParseDependency(t *testing.T) {
	repo, n, ok := ParseDependency("#12")
	is.True(t, ok)
	is.Equal(t, "", repo)
	is.Equal(t, 12, n)
	repo, n, ok = ParseDependency("acme/lib#7")
	is.True(t, ok)
	is.Equal(t, "acme/lib", repo)
	is.Equal(t, 7, n)
	for _, bad := range []string{"", "12", "#", "#0", "#-1", "#+3", "#012", "#x", " #3", "#3 ", "acme#7", "a/b/c#7",
		"acme/lib#0", "acme/lib", "acme/my lib#7", "/lib#7", "acme/#7", "https://github.com/acme/lib/issues/7"} {
		_, _, ok := ParseDependency(bad)
		is.False(t, ok, bad)
	}
}

func TestParseFiled(t *testing.T) {
	repo, n, ok := ParseFiled(FiledRef("acme/lib", 7))
	is.True(t, ok)
	is.Equal(t, "acme/lib", repo)
	is.Equal(t, 7, n)
	for _, bad := range []string{"", "acme/lib", "acme/lib#", "acme/lib#0", "acme/lib#x", "acme#7", "a/b/c#7", "#7"} {
		_, _, ok := ParseFiled(bad)
		is.False(t, ok, bad)
	}
}

func TestUnseenAndSaw(t *testing.T) {
	ev := func(id string, d time.Duration) Event { return Event{ID: id, Time: t0.Add(d)} }
	r := Record{Seen: t0, SeenIDs: []string{"c1"}}
	all := []Event{ev("c3", time.Second), ev("c1", 0), ev("c2", 0), ev("c0", -time.Second)}

	unseen := r.Unseen(all)
	is.Len(t, 2, unseen)
	is.Equal(t, []string{"c2", "c3"}, []string{unseen[0].ID, unseen[1].ID})

	r = r.Saw([]Event{ev("c2", 0)})
	is.Equal(t, []string{"c1", "c2"}, r.SeenIDs)
	is.Len(t, 1, r.Unseen(all))

	r = r.Saw(all)
	is.Equal(t, t0.Add(time.Second), r.Seen)
	is.Equal(t, []string{"c3"}, r.SeenIDs)
	is.Len(t, 0, r.Unseen(all))

	edited := ev("c1", time.Minute)
	is.Len(t, 1, r.Unseen([]Event{edited}), "an edit is a new event")
}

func snapshot(t *testing.T, sum Summary) *github.Snapshot {
	t.Helper()
	body, err := sum.Render()
	is.NoErr(t, err)
	ask, err := AskMarker(sum.Record.Rev)
	is.NoErr(t, err)
	return &github.Snapshot{
		Number: 4, Title: "Sign in", Body: "Please add sign-in.", Author: alice, CreatedAt: t0, Parent: 2,
		Labels: []string{"bug", "issuedog:discuss", "issuedog:urgent"},
		Comments: []github.Comment{
			{ID: 1, Author: alice, Body: "First thought", CreatedAt: t0.Add(time.Minute)},
			{ID: 2, Author: app, Body: body, CreatedAt: t0.Add(2 * time.Minute)},
			{ID: 3, Author: app, Body: "Please approve. " + ask, CreatedAt: t0.Add(3 * time.Minute)},
			{ID: 4, Author: alice, Body: "ok", CreatedAt: t0.Add(4 * time.Minute), UpdatedAt: t0.Add(5 * time.Minute)},
			{ID: 5, Author: github.Author{Login: "ci[bot]", Type: "Bot"}, Body: "built", CreatedAt: t0.Add(6 * time.Minute)},
			{ID: 6, Author: alice, Body: body, CreatedAt: t0.Add(7 * time.Minute)},
		},
	}
}

func TestFromSnapshot(t *testing.T) {
	sum := Summary{Agreement: agreement(), Record: Record{Step: Plan, Kind: Leaf, Rev: 2, Changed: t0, Scope: ScopeOwn}}
	n, err := FromSnapshot(snapshot(t, sum), slug)
	is.NoErr(t, err)

	is.False(t, n.IsNew())
	is.Equal(t, int64(2), n.SummaryID)
	is.Equal(t, sum, n.Summary)
	is.Len(t, 5, n.Thread)

	events := n.ThreadEvents()
	is.Len(t, 4, events, "the body and alice's three comments; no bot's")
	is.Equal(t, Event{ID: "b4", Kind: Opened, Author: "alice", Time: t0, Text: "Sign in\n\nPlease add sign-in."}, events[0])
	is.Equal(t, "c4", events[2].ID)
	is.Equal(t, t0.Add(5*time.Minute), events[2].Time, "an edited comment's time is its edit's")

	id, ok := n.AskComment(2)
	is.True(t, ok)
	is.Equal(t, int64(3), id)
	_, ok = n.AskComment(1)
	is.False(t, ok)

	add, remove := n.StepLabels()
	is.Equal(t, []string{"issuedog:plan", "issuedog:subtask"}, add)
	is.Equal(t, []string{"issuedog:discuss", "issuedog:urgent"}, remove)
}

func TestFromSnapshotNewNodeAndBrokenSummary(t *testing.T) {
	s := &github.Snapshot{Number: 1, Author: alice, CreatedAt: t0, Labels: []string{"issuedog:plan"}}
	n, err := FromSnapshot(s, slug)
	is.NoErr(t, err)
	is.True(t, n.IsNew())
	add, remove := n.StepLabels()
	is.Len(t, 0, add)
	is.Equal(t, []string{"issuedog:plan"}, remove)

	s.Comments = []github.Comment{{ID: 9, Author: app, Body: "<!-- issuedog:node step=nowhere rev=1 scope=own -->"}}
	_, err = FromSnapshot(s, slug)
	is.Err(t, err, "comment 9")
}

func TestStepLabelsRemovesOldLabels(t *testing.T) {
	s := snapshot(t, Summary{Agreement: agreement(), Record: Record{Step: Build, Kind: Leaf, Rev: 2, Changed: t0, Scope: ScopeOwn}})
	s.Labels = []string{"bug", "node:build", "node:urgent"}
	n, err := FromSnapshot(s, slug)
	is.NoErr(t, err)
	add, remove := n.StepLabels()
	is.Equal(t, []string{"issuedog:build", "issuedog:subtask"}, add)
	is.Equal(t, []string{"node:build", "node:urgent"}, remove)

	s.Closed = true
	n, err = FromSnapshot(s, slug)
	is.NoErr(t, err)
	add, remove = n.StepLabels()
	is.Len(t, 0, add)
	is.Equal(t, []string{"node:build", "node:urgent"}, remove)
}

func TestStepLabelsLeaveKindLabelsAlone(t *testing.T) {
	// The record says bug; the issue carries another kind label, or none,
	// as a human left it.
	for _, labels := range [][]string{{"issuedog:build", "issuedog:subtask", "enhancement"}, {"issuedog:build", "issuedog:subtask"}} {
		for _, closed := range []bool{false, true} {
			s := snapshot(t, Summary{Agreement: agreement(), Record: Record{Step: Build, Kind: Leaf, Rev: 2, Changed: t0, Scope: ScopeOwn, Class: Bug}})
			s.Labels, s.Closed = labels, closed
			n, err := FromSnapshot(s, slug)
			is.NoErr(t, err)
			add, remove := n.StepLabels()
			for _, c := range Classes {
				is.False(t, slices.Contains(add, string(c)), fmt.Sprintf("%v closed=%v: adds %s", labels, closed, c))
				is.False(t, slices.Contains(remove, string(c)), fmt.Sprintf("%v closed=%v: removes %s", labels, closed, c))
			}
		}
	}
}

func TestStepLabelsLeaveDropLabelsAlone(t *testing.T) {
	// A dropped sub-issue loses its step and subtask labels, and keeps its
	// drop and kind labels, whatever the record says or the human left.
	for _, labels := range [][]string{{"issuedog:plan", "issuedog:subtask", "wontfix", "bug"}, {"issuedog:plan", "issuedog:subtask", "invalid", "bug"}} {
		s := snapshot(t, Summary{Agreement: agreement(), Record: Record{Step: Plan, Kind: Leaf, Rev: 2, Changed: t0, Scope: ScopeOwn, Class: Bug, ClosedAs: Wontfix}})
		s.Labels, s.Closed = labels, true
		n, err := FromSnapshot(s, slug)
		is.NoErr(t, err)
		add, remove := n.StepLabels()
		is.Len(t, 0, add)
		is.Equal(t, []string{"issuedog:plan", "issuedog:subtask"}, remove)
	}

	// An open node with no drop label gets none.
	s := snapshot(t, Summary{Agreement: agreement(), Record: Record{Step: Plan, Kind: Leaf, Rev: 2, Changed: t0, Scope: ScopeOwn, ClosedAs: Duplicate}})
	s.Labels = []string{"issuedog:plan", "issuedog:subtask"}
	n, err := FromSnapshot(s, slug)
	is.NoErr(t, err)
	add, remove := n.StepLabels()
	for _, r := range DropReasons {
		is.False(t, slices.Contains(add, string(r)), "adds "+string(r))
		is.False(t, slices.Contains(remove, string(r)), "removes "+string(r))
	}
}

func TestStepLabelsSubtask(t *testing.T) {
	s := snapshot(t, Summary{Agreement: agreement(), Record: Record{Step: Build, Kind: Leaf, Rev: 2, Changed: t0, Scope: ScopeOwn}})
	s.Labels = []string{"issuedog:build"}
	n, err := FromSnapshot(s, slug)
	is.NoErr(t, err)
	add, remove := n.StepLabels()
	is.Equal(t, []string{"issuedog:subtask"}, add, "a sub-issue gets the label")
	is.Len(t, 0, remove)

	s.Labels = []string{"issuedog:build", "issuedog:subtask"}
	n, err = FromSnapshot(s, slug)
	is.NoErr(t, err)
	add, remove = n.StepLabels()
	is.Len(t, 0, add, "and keeps it")
	is.Len(t, 0, remove)

	s.Parent = 0
	n, err = FromSnapshot(s, slug)
	is.NoErr(t, err)
	add, remove = n.StepLabels()
	is.Len(t, 0, add)
	is.Equal(t, []string{"issuedog:subtask"}, remove, "a root issue loses it")

	s.Parent, s.Closed = 2, true
	n, err = FromSnapshot(s, slug)
	is.NoErr(t, err)
	add, remove = n.StepLabels()
	is.Len(t, 0, add)
	is.Equal(t, []string{"issuedog:build", "issuedog:subtask"}, remove, "a closed sub-issue loses it")

	n, err = FromSnapshot(&github.Snapshot{Number: 5, Author: alice, CreatedAt: t0, Parent: 4}, slug)
	is.NoErr(t, err)
	is.True(t, n.IsNew())
	add, remove = n.StepLabels()
	is.Equal(t, []string{"issuedog:subtask"}, add, "a new sub-issue gets it on its first pass")
	is.Len(t, 0, remove)
}

func TestFromSnapshotTamperedSummary(t *testing.T) {
	s := snapshot(t, Summary{Record: NewRecord(ScopeOwn, t0)})
	at := t0.Add(8 * time.Minute)
	s.Comments[1].Edit = github.Edit{By: alice, At: at}
	_, err := FromSnapshot(s, slug)
	is.ErrIs(t, err, ErrTampered)
	var te *TamperedError
	is.True(t, errors.As(err, &te))
	is.Equal(t, TamperedError{Issue: 4, Comment: 2, Editor: "alice", At: at}, *te)
	is.Err(t, err, "#4", "summary comment 2", "@alice", "2026-12-10T09:08:00Z")

	s.Comments[1].Edit = github.Edit{At: at}
	_, err = FromSnapshot(s, slug)
	is.ErrIs(t, err, ErrTampered)
	is.Err(t, err, "someone GitHub doesn't name")

	s.Comments[1].Edit = github.Edit{By: app, At: at}
	_, err = FromSnapshot(s, slug)
	is.NoErr(t, err, "the daemon's own edit is no tampering")
}

func TestStalledMarkers(t *testing.T) {
	m, err := StalledMarker(OnTampered, 42, []string{"olga", "carl"})
	is.NoErr(t, err)
	is.Equal(t, "<!-- issuedog:stalled asked=olga,carl comment=42 on=tampered -->", m)
	other, err := StalledMarker(OnTampered, 7, []string{"bob"})
	is.NoErr(t, err)
	none, err := StalledMarker(OnTampered, 8, nil)
	is.NoErr(t, err)

	comments := []github.Comment{
		{ID: 1, Author: alice, Body: "Forged. " + other},
		{ID: 2, Author: app, Body: "Stopped. " + m},
		{ID: 3, Author: app, Body: "Stopped. " + none},
	}
	asked, ok := Stalled(comments, slug, OnTampered, 42)
	is.True(t, ok)
	is.Equal(t, []string{"olga", "carl"}, asked)
	asked, ok = Stalled(comments, slug, OnTampered, 8)
	is.True(t, ok)
	is.Len(t, 0, asked)
	_, ok = Stalled(comments, slug, OnTampered, 7)
	is.False(t, ok, "a marker anyone else wrote isn't read")
	_, ok = Stalled(comments, slug, "unlisted", 42)
	is.False(t, ok)

	comments[1].Edit = github.Edit{By: alice, At: t0}
	_, ok = Stalled(comments, slug, OnTampered, 42)
	is.False(t, ok, "nor one in a comment of the daemon's that someone else edited")

	comments[1].Edit = github.Edit{}
	n := Node{Thread: append(comments, github.Comment{ID: 4, Author: app, Body: other}), appSlug: slug}
	is.Equal(t, []string{"olga", "carl", "bob"}, n.TamperedAsked())
}

func TestFiledMarker(t *testing.T) {
	m, err := FiledMarker("acme/site")
	is.NoErr(t, err)
	is.Equal(t, "<!-- issuedog:filed from=acme/site -->", m)
	_, err = FiledMarker("")
	is.Err(t, err, "filed marker")

	s := &github.Snapshot{Number: 1, Author: app, Body: "Outcome.\n\n" + m, CreatedAt: t0}
	n, err := FromSnapshot(s, slug)
	is.NoErr(t, err)
	from, ok := n.FiledFrom()
	is.True(t, ok)
	is.Equal(t, "acme/site", from)
	_, ok = n.Born()
	is.False(t, ok, "a filed issue is no sub-issue")

	s.BodyEdit = github.Edit{By: alice, At: t0.Add(time.Minute)}
	n, err = FromSnapshot(s, slug)
	is.NoErr(t, err)
	_, ok = n.FiledFrom()
	is.False(t, ok, "a body someone edited since isn't the daemon's word")

	s.BodyEdit = github.Edit{By: app, At: t0.Add(time.Minute)}
	n, err = FromSnapshot(s, slug)
	is.NoErr(t, err)
	_, ok = n.FiledFrom()
	is.True(t, ok, "the daemon's own edit keeps it")

	s.BodyEdit = github.Edit{}
	s.Author = alice
	n, err = FromSnapshot(s, slug)
	is.NoErr(t, err)
	_, ok = n.FiledFrom()
	is.False(t, ok, "a human's copy of the marker is no marker")

	s.Author = app
	for _, bad := range []string{"acme", "acme/", "/site", "acme/site/x"} {
		s.Body = "<!-- issuedog:filed from=" + bad + " -->"
		n, err = FromSnapshot(s, slug)
		is.NoErr(t, err)
		_, ok = n.FiledFrom()
		is.False(t, ok, bad)
	}
	s.Body = "<!-- issuedog:filed -->"
	n, err = FromSnapshot(s, slug)
	is.NoErr(t, err)
	_, ok = n.FiledFrom()
	is.False(t, ok, "no from")
}
