package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// An overrule is a run's new input only at the round and review stages.
func TestOverruleInput(t *testing.T) {
	t.Parallel()
	input := []state.Stage{state.Clarifying, state.Planning, state.SpecReview, state.PlanReview}
	for _, s := range []state.Stage{state.Intake, state.Clarifying, state.SpecReview, state.Planning, state.PlanReview, state.Planned,
		state.Ready, state.InProgress, state.Verifying, state.PROpen, state.NeedsHuman, state.Held} {
		if got, want := overruleInput(s), slices.Contains(input, s); got != want {
			t.Errorf("overruleInput(%s) = %v, want %v", s, got, want)
		}
	}
}

// overruleOf keeps the listed IDs named in a comment with the word, each
// once, and nothing of a command's or a bot's.
func TestOverruleOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body string
		bot  bool
		want []int
	}{
		{"Overrule D2: keep SQLite.", false, []int{2}},
		{"overrules D3, D1, D3 and D9", false, []int{3, 1}},
		{"Overruled: D10", false, nil},
		{"I'm overrulingD2", false, nil},
		{"D2 is wrong", false, nil},
		{"/hold Overrule D2", false, nil},
		{"Overrule D2", true, nil},
	} {
		c := github.Comment{Body: tc.body, Author: github.Author{Login: "owner"}}
		if tc.bot {
			c.Author.Type = "Bot"
		}
		if got, ok := overruleOf(c, 3); !slices.Equal(got, tc.want) || ok != (tc.want != nil) {
			t.Errorf("overruleOf(%q) = %v, %v, want %v", tc.body, got, ok, tc.want)
		}
	}
}

// A child's run reads its parent's overrules from the snapshot the daemon
// holds of it, at no request, and reads the parent only when it holds
// none, or the parent is to be read again.
func TestOverrulesForHeldParent(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	p := f.AddIssue("issuedog[bot]", "Story", "## Decisions\n\n- D1. Use X")
	f.AddComment(p, "owner", "Overrule D1: use Y.")
	n := f.AddIssue("owner", "Task", "Do it.")
	f.SetParent(n, p)
	f.AddComment(n, "issuedog[bot]", "<!-- issuedog:transition from=ready to=in-progress run=p1 -->")
	c := f.Client(t)
	ctx := context.Background()
	ps, err := c.Snapshot(ctx, "o", "r", p)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Snapshot(ctx, "o", "r", n)
	if err != nil {
		t.Fatal(err)
	}
	st := &Step{Applier: &Applier{Client: c, Owner: "o", Repo: "r", AppSlug: "issuedog"}, Trust: contextTestTrust{"owner": true}}
	d := &Daemon{Step: st, snaps: map[int]*github.Snapshot{p: ps}, stale: map[int]bool{}}
	is := state.Derive(s, "issuedog", func(int64) bool { return false })
	want := "D1 on #1, Use X, overruled by owner on 2026-01-01: Overrule D1: use Y."
	for _, stale := range []bool{false, true} {
		d.stale[p] = stale
		from := len(f.Requests())
		lines, err := overrulesFor(ctx, d, s, is, Dirt{}, trustCache{st: st, verdicts: map[string]bool{}}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(lines, []string{want}) {
			t.Errorf("stale %v: lines %q, want %q", stale, lines, want)
		}
		read := slices.ContainsFunc(f.Requests()[from:], func(r githubtest.Request) bool { return strings.HasPrefix(r.Path, "/issues/1") })
		if read != stale {
			t.Errorf("stale %v: the parent was read %v, want %v", stale, read, stale)
		}
	}
}

// A child's run reads no overrules from a parent that's the digest or an
// evidence issue, which someone made its parent, and makes no request for
// it, as neither is in the pipeline (SPEC §9.4, #527, #1183).
func TestOverrulesForKeptParent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		keep func(g *digestState, n int)
	}{
		{"the digest", func(g *digestState, n int) { g.issues = map[int]digestSeen{n: {}} }},
		{"the evidence issue", func(g *digestState, n int) { g.evIssues = map[int]bool{n: false} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := githubtest.New(t, "o/r", "issuedog")
			p := f.AddIssue("issuedog[bot]", "issuedog evidence", "## Decisions\n\n- D1. Use X")
			f.AddComment(p, "owner", "Overrule D1: use Y.")
			n := f.AddIssue("owner", "Task", "Do it.")
			f.SetParent(n, p)
			f.AddComment(n, "issuedog[bot]", "<!-- issuedog:transition from=ready to=in-progress run=p1 -->")
			c := f.Client(t)
			ctx := context.Background()
			s, err := c.Snapshot(ctx, "o", "r", n)
			if err != nil {
				t.Fatal(err)
			}
			st := &Step{Applier: &Applier{Client: c, Owner: "o", Repo: "r", AppSlug: "issuedog"}, Trust: contextTestTrust{"owner": true}}
			d := &Daemon{Step: st, snaps: map[int]*github.Snapshot{}, stale: map[int]bool{}}
			tc.keep(&d.digest, p)
			is := state.Derive(s, "issuedog", func(int64) bool { return false })
			from := len(f.Requests())
			lines, err := overrulesFor(ctx, d, s, is, Dirt{}, trustCache{st: st, verdicts: map[string]bool{}}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(lines) != 0 {
				t.Errorf("lines %q, want none", lines)
			}
			if rs := f.Requests()[from:]; len(rs) != 0 {
				t.Errorf("requests %+v, want none", rs)
			}
		})
	}
}
