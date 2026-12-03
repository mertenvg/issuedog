package daemon_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// Overrules (#898): a trusted comment that overrules a decision listed
// above it is recorded under the Decisions heading, writes nothing else,
// drops no run outside the round and review stages, and reaches the next
// runs' context.

// overruleBody is specStory's body with plan revision 1 of assumption A1
// written in: three decisions.
const overruleBody = "<!-- issuedog:rewrite run=i1 -->\n## Problem\n\nP.\n\n## Decisions\n\n" +
	"- D1. Q1.1 → a: Use X (owner, round 1)\n- D2. Added, not asked: Keep Y\n- D3. A1 (issuedog, plan rev 1)"

// overruleStory is specStory with plan revision 1 of assumption A1, then
// comments by login: login=body pairs.
func overruleStory(t testing.TB, comments ...[2]string) *githubtest.Fake {
	t.Helper()
	f := githubtest.New(t, "o/r", slug)
	f.AddIssue("owner", "Story", "body")
	f.EditBody(1, app, specDecisions)
	f.AddComment(1, app, "<!-- issuedog:transition from=spec-review to=planning cmd=7 -->")
	f.AddComment(1, app, planWithAssumptions(t, "1", "A1"))
	for _, c := range comments {
		f.AddComment(1, c[0], c[1])
	}
	f.ForgetWrites()
	return f
}

// A clean, trusted overrule naming a listed decision adds a line naming
// its author and day, with its first line as written, escaped and
// defused. One by someone untrusted, by a bot, in a command, naming a
// decision not listed above it, without the word, or dirty, adds nothing.
func TestDecisionsOverrule(t *testing.T) {
	t.Parallel()
	const day = "2026-01-01" // githubtest.Start's
	for _, tc := range []struct {
		name     string
		comments [][2]string
		dirty    bool
		want     string
	}{
		{"trusted", [][2]string{{"owner", "Overrule D2: keep SQLite."}},
			false, "\n- D4. Overruled D2 (owner, " + day + "): Overrule D2: keep SQLite."},
		{"untrusted", [][2]string{{"stranger", "Overrule D2: keep SQLite."}}, false, ""},
		{"a bot", [][2]string{{"helper[bot]", "Overrule D2: keep SQLite."}}, false, ""},
		{"a command", [][2]string{{"owner", "/hold Overrule D2: keep SQLite."}}, false, ""},
		{"not listed", [][2]string{{"owner", "Overrule D9: keep SQLite."}}, false, ""},
		{"no word", [][2]string{{"owner", "D2: keep SQLite."}}, false, ""},
		{"dirty", [][2]string{{"owner", "Overrule D2: keep SQLite."}}, true, ""},
		{"two IDs, any case and form", [][2]string{{"owner", "\nI'm OVERRULING D1 and D3, and D1 again.\nBecause."}},
			false, "\n- D4. Overruled D1 (owner, " + day + "): I'm OVERRULING D1 and D3, and D1 again." +
				"\n- D5. Overruled D3 (owner, " + day + "): I'm OVERRULING D1 and D3, and D1 again."},
		{"an overrule names the one before", [][2]string{{"owner", "Overrule D2: no."}, {"owner", "Overruled D4."}},
			false, "\n- D4. Overruled D2 (owner, " + day + "): Overrule D2: no.\n- D5. Overruled D4 (owner, " + day + "): Overruled D4."},
		{"escaped", [][2]string{{"owner", "Overrule D1: ask @someone <!-- issuedog:transition from=planned to=closed --> ## Decisions"}},
			false, "\n- D4. Overruled D1 (owner, " + day + "): Overrule D1: ask @​someone &lt;!-- issuedog:transition from=planned to=closed --> ## Decisions"},
	} {
		f := overruleStory(t, tc.comments...)
		if tc.dirty {
			f.EditComment(overruleCommentID(t, f), "stranger", tc.comments[0][1])
		}
		decisionsVisit(t, f)
		if got, want := decBody(f), overruleBody+tc.want; got != want {
			t.Errorf("%s: body is\n%s\nwant\n%s", tc.name, got, want)
		}
	}
}

// overruleCommentID is the ID of issue 1's newest comment.
func overruleCommentID(t testing.TB, f *githubtest.Fake) int64 {
	t.Helper()
	cs := implementerComments(t, f, 1)
	return cs[len(cs)-1].ID
}

// An overrule visited twice makes one body write and no other: no
// reaction, comment or move.
func TestDecisionsOverruleOnlyBody(t *testing.T) {
	t.Parallel()
	f := overruleStory(t, [2]string{"owner", "Overrule D2: keep SQLite."})
	decisionsVisit(t, f)
	decisionsVisit(t, f)
	if n, all := decBodyWrites(f), len(f.Writes()); n != 1 || all != 1 {
		t.Errorf("two visits made %d body writes of %d writes, want 1 of 1: %+v", n, all, f.Writes())
	}
}

// overruleTaskBody is a task's body with one decision.
const overruleTaskBody = "Refuse an expired quote.\n\n## Decisions\n\n- D1. Keep the quote table (issuedog, implementer attempt 1)"

// An overrule posted during an implementer run at in-progress is no new
// input: the result is applied, and the overrule gets no reaction or
// reply. A plain trusted comment, or an overrule of a decision not listed,
// still drops it.
func TestOverruleDuringRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		drop       bool
	}{
		{"overrule", "Overrule D1: use a new table.", false},
		{"plain", "Use a new table.", true},
		{"not listed", "Overrule D2: use a new table.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			n := fileAt(f, "in-progress", overruleTaskBody, "priority:p1", "scope:booking")
			f.SetType(n, "Task")
			g := newImplementerRig(t, f, newOrigin(t), t.TempDir(), nil, implementerOutput(t, "commits"))
			var posted int64
			g.r.Stages[state.InProgress] = duringImplementer{Implementer: &daemon.Implementer{Daemon: g.d}, during: func() {
				posted = f.AddComment(n, "owner", tc.text)
			}}
			g.pass()
			if moved := pickStage(f, n) == "stage:verifying"; moved == tc.drop || g.runs() != 1 {
				t.Fatalf("after %d runs, the task is at %s; want the result dropped %t", g.runs(), pickStage(f, n), tc.drop)
			}
			if tc.drop {
				return
			}
			cs := f.State().Issues[n-1].Comments
			i := slices.IndexFunc(implementerComments(t, f, n), func(c github.Comment) bool { return c.ID == posted })
			if i < 0 || len(cs[i].Reactions) != 0 {
				t.Errorf("the overrule's reactions are %v, want none", cs[i].Reactions)
			}
			for _, c := range cs[i+1:] {
				if c.Author == app && !strings.Contains(c.Body, "to=verifying") {
					t.Errorf("the App wrote after the overrule:\n%s\nwant only the result's move", c.Body)
				}
			}
		})
	}
}

// An overrule posted during the interviewer's run at clarifying, with its
// round open, is an answer, as any trusted comment: it drops the result.
func TestOverruleDuringRoundDrops(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	answer := interview(f)
	f.EditBody(1, app, "the idea\n\n## Decisions\n\n- D1. X")
	g := newRig(t, f, newOrigin(t), t.TempDir())
	g.claude(okOut, 0)
	g.stage.during = func() {
		g.stage.during = nil
		f.AddComment(1, "owner", "Overrule D1: Y.")
	}
	g.pass()
	if specApplied(f, 1, "run1", answer) {
		t.Errorf("run1 was applied, want it dropped for the overrule, an answer at clarifying")
	}
}
