package daemon_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// A refuted observation of an item the daemon relies on files one bug
// (SPEC §16, #999).

// evidenceRelied is squash-tree's sentence in evidenceBugOrigin's spec.
const evidenceRelied = "Observation `squash-tree`, relied on: confirmed when the squash commit's tree equals the head's; refuted when it differs."

// evidenceBugOrigin is digestNotifyOrigin with a SPEC.md on main whose
// section 16 has squash-tree's and closer-forbidden's sentences, neither
// checked live.
func evidenceBugOrigin(t testing.TB) *origin {
	t.Helper()
	o := digestNotifyOrigin(t)
	o.commit("SPEC.md", "# Spec\n\n## 16. Open items to confirm\n\n- **Story branches.** Confirm:\n"+
		"  - that the squash commit has the head's tree. "+evidenceRelied+"\n"+
		"- **Closes and merges.** Observation `closer-forbidden`: confirmed when it's FORBIDDEN; refuted when it isn't.\n")
	return o
}

// evidenceIssues returns f's issues whose body ends in the App's origin
// evidence=<origin>, with nothing more, or any keys= when origin is spec.
func evidenceIssues(f *githubtest.Fake, origin string) []githubtest.IssueState {
	var out []githubtest.IssueState
	for _, is := range f.State().Issues {
		if strings.HasSuffix(is.Body, "<!-- issuedog:origin evidence="+origin+" -->") ||
			origin == "spec" && strings.Contains(is.Body, "<!-- issuedog:origin evidence=spec keys=") {
			out = append(out, is)
		}
	}
	return out
}

// evidenceMoved reports whether issue is's comments have the App's first
// move to ready keyed event=<id>.
func evidenceMoved(is githubtest.IssueState, id string) bool {
	return slices.ContainsFunc(is.Comments, func(c githubtest.CommentState) bool {
		return c.Author == app && strings.Contains(c.Body, "<!-- issuedog:transition from=intake to=ready event="+id+" -->")
	})
}

// A refuted relied-on record files one type:bug with no parent, at
// priority:p1 and stage:ready, whose body names the key, the spec item,
// the summary, escaped, and the spec's sentence, and ends in its origin;
// its first move is keyed event=e<key>, and the evidence comment's line
// and marker name it. The next pass, and a restart that observes it
// again, file nothing.
func TestEvidenceBugFiled(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceBugOrigin(t)
	d, rec := evidenceDaemon(t, f, o)
	rec.Observe("squash-tree", false, "the tree differed <!-- issuedog:origin evidence=lease-push-ff --> per @mallory")
	digestPass(t, f, d)
	bugs := evidenceIssues(f, "squash-tree")
	if len(bugs) != 1 {
		t.Fatalf("bugs = %+v; want one", bugs)
	}
	bug := bugs[0]
	if want := []string{"priority:p1", "stage:ready", "type:bug"}; !reflect.DeepEqual(bug.Labels, want) || bug.Parent != 0 || bug.Author != app {
		t.Errorf("bug's labels %q, parent %d, author %s; want %q, none, the App", bug.Labels, bug.Parent, bug.Author, want)
	}
	for _, want := range []string{"**Parent:** none", "**Priority:** p1", "`squash-tree`", "**Story branches**", "2026-12-04",
		"the tree differed &lt;!-- issuedog:origin evidence=lease-push-ff --> per", evidenceRelied, "`internal/github/githubtest`"} {
		if !strings.Contains(bug.Body, want) {
			t.Errorf("bug's body lacks %q:\n%s", want, bug.Body)
		}
	}
	if strings.Contains(bug.Body, " @mallory") || strings.Count(bug.Body, "<!--") != 1 {
		t.Errorf("bug's body = %q; want the summary escaped, with no mention and only the App's marker", bug.Body)
	}
	if !evidenceMoved(bug, "esquash-tree") {
		t.Errorf("bug's comments = %+v; want its first move keyed event=esquash-tree", bug.Comments)
	}
	_, bodies := evidenceComments(t, f)
	if len(bodies) != 1 || !strings.Contains(bodies[0], fmt.Sprintf("(2026-12-04), filed as #%d\n", bug.Number)) ||
		!strings.HasSuffix(bodies[0], fmt.Sprintf("<!-- issuedog:evidence refuted=squash-tree bugs=squash-tree:%d -->", bug.Number)) {
		t.Errorf("evidence comments = %q; want one naming #%d", bodies, bug.Number)
	}
	digestPass(t, f, d)
	d2, rec2 := evidenceDaemon(t, f, o)
	iterate(t, d2)
	if got := rec2.Records(); len(got) != 1 || got[0].Bug != bug.Number {
		t.Errorf("a restart's records = %+v; want squash-tree's, with bug #%d", got, bug.Number)
	}
	rec2.Observe("squash-tree", false, "differed again")
	digestPass(t, f, d2)
	if got := evidenceIssues(f, "squash-tree"); len(got) != 1 {
		t.Errorf("bugs after the next pass and a restart = %+v; want the one", got)
	}
}

// A refutation of an item the daemon doesn't rely on, and a confirmation,
// file no bug, and the evidence comment names none.
func TestEvidenceBugNotFiled(t *testing.T) {
	t.Parallel()
	f, o := digestPinned(t), evidenceBugOrigin(t)
	d, rec := evidenceDaemon(t, f, o)
	rec.Observe("closer-forbidden", false, "INSUFFICIENT_SCOPES")
	rec.Observe("squash-tree", true, "same tree")
	digestPass(t, f, d)
	if got := append(evidenceIssues(f, "closer-forbidden"), evidenceIssues(f, "squash-tree")...); len(got) != 0 {
		t.Errorf("bugs = %+v; want none", got)
	}
	if _, bodies := evidenceComments(t, f); len(bodies) != 1 || strings.Contains(bodies[0], "bugs=") || strings.Contains(bodies[0], "filed as") {
		t.Errorf("evidence comments = %q; want one naming no bug", bodies)
	}
}

// A create that fails leaves the record pending, with no evidence comment,
// and the next pass files the bug once. A create GitHub wrote but whose
// answer was lost leaves it pending too, and the next pass finds the bug
// by its origin and files none.
func TestEvidenceBugCreateFails(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(*githubtest.Fake, int){"before": (*githubtest.Fake).FailWrite, "after": (*githubtest.Fake).FailWriteAfter} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, o := digestPinned(t), evidenceBugOrigin(t)
			d, rec := evidenceDaemon(t, f, o)
			iterate(t, d)
			rec.Observe("squash-tree", false, "the tree differed")
			fail(f, len(f.Writes())+1)
			if got := digestPass(t, f, d); len(got) != 1 || got[0] != "POST /issues" {
				t.Fatalf("writes = %q; want the failed create alone", got)
			}
			if _, bodies := evidenceComments(t, f); len(bodies) != 0 || len(rec.Pending()) != 1 {
				t.Fatalf("evidence comments %q, pending %+v; want none, and squash-tree pending", bodies, rec.Pending())
			}
			digestPass(t, f, d)
			bugs := evidenceIssues(f, "squash-tree")
			if len(bugs) != 1 || !evidenceMoved(bugs[0], "esquash-tree") || len(rec.Pending()) != 0 {
				t.Fatalf("bugs %+v, pending %+v; want one, moved, and none pending", bugs, rec.Pending())
			}
			if _, bodies := evidenceComments(t, f); len(bodies) != 1 || !strings.Contains(bodies[0], fmt.Sprintf("bugs=squash-tree:%d ", bugs[0].Number)) {
				t.Errorf("evidence comments = %q; want one naming #%d", bodies, bugs[0].Number)
			}
		})
	}
}

// /track on an issue self-evidence filed, a refuted observation's bug or
// the spec task, left at intake by a crash before its first move, is
// rejected, with the App's 👎 and one reply saying why, not that it has no
// move to clarifying, and it stays at intake (#1065).
func TestEvidenceTrack(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, body, typ string
		labels          []string
	}{
		{"bug", "Refuted.\n\n<!-- issuedog:origin evidence=squash-tree -->", "bug", []string{"priority:p1", "stage:intake"}},
		{"spec", "Write them in.\n\n<!-- issuedog:origin evidence=spec keys=squash-tree -->", "task", []string{"priority:p2", "scope:docs", "stage:intake"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			o := newOrigin(t)
			setup := func(t testing.TB) *githubtest.Fake {
				f := newFake(t)
				f.AddIssue(app, "Self-evidence's issue", tt.body)
				f.SetType(1, tt.typ)
				for _, l := range tt.labels {
					f.AddLabel(1, app, l)
				}
				if id := f.AddComment(1, "owner", "/track"); id != 1001 {
					t.Fatalf("/track's comment ID = %d, want 1001", id)
				}
				return f
			}
			githubtest.Replay(t, setup, approvalPass(t, o))

			f := run(t, setup, approvalPass(t, o))
			approvalState(t, f, tt.labels, []string{"/track",
				"> /track\n\nI didn't apply this command: this issue was filed by self-evidence, which `/track` doesn't admit: " +
					"its own first move, written when self-evidence comes to file it again, puts it in the pipeline.\n\n<!-- issuedog:reply reason=rejected cmd=1001 -->"})
			if r := f.State().Issues[0].Comments[0].Reactions; !slices.Equal(r, []string{app + " -1"}) {
				t.Errorf("/track's reactions = %q, want the App's 👎", r)
			}
		})
	}
}
