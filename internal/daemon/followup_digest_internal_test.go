package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
)

// followUpDigestSnap is open issue 1, a follow-up the App filed at intake,
// typed typ, its body ending in the origin marker origin, under parent, or
// none for 0.
func followUpDigestSnap(typ, origin string, parent int, labels ...string) *github.Snapshot {
	s := waitSnap(1, append([]string{"priority:p3"}, labels...))
	s.Author, s.Type, s.Parent = waitApp, typ, parent
	s.Body = "Refuse it.\n\ncc @owner\n\n" + origin
	return s
}

// followUpDigestOrigin is a follow-up's origin marker, naming verify #7.
const followUpDigestOrigin = "<!-- issuedog:origin verify=#7 run=run3 item=F1 -->"

// A follow-up is no item, wherever it is (SPEC §9.4): not one at intake
// before its first move, with no parent or in a story, nor one at ready,
// by its first move, nor a closed one. One retyped as a bug has only the
// type check's state error, and a plan's task at intake has none either.
func TestWaitFindFollowUpNone(t *testing.T) {
	t.Parallel()
	closed := followUpDigestSnap("task", followUpDigestOrigin, 0, "stage:intake")
	closed.Closed = true
	started := followUpDigestSnap("task", followUpDigestOrigin, 2, "stage:ready")
	started.Comments = []github.Comment{{ID: 101, Author: waitApp, Body: "<!-- issuedog:transition from=intake to=ready run=run3 -->"}}
	for name, s := range map[string]*github.Snapshot{
		"at intake":          followUpDigestSnap("task", followUpDigestOrigin, 0, "stage:intake"),
		"at intake in story": followUpDigestSnap("task", followUpDigestOrigin, 2, "stage:intake"),
		"at ready":           started,
		"retyped":            followUpDigestSnap("bug", followUpDigestOrigin, 0, "stage:intake"),
		"closed":             closed,
		"plan task":          followUpDigestSnap("task", "<!-- issuedog:origin plan=#9 rev=1 item=T1 -->", 0, "stage:intake"),
	} {
		items, err := waitFind(waitIn(s, Dirt{}))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if slices.ContainsFunc(items, func(it waitItem) bool { return it.Kind != waitError || strings.HasPrefix(it.Key, "followup") }) {
			t.Errorf("%s: the items are %+v; want no follow-up's, and no item but a state error", name, items)
		}
		if name != "retyped" && len(items) != 0 {
			t.Errorf("%s: the items are %+v; want none", name, items)
		}
	}
}
