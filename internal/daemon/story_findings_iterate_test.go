package daemon_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// storyFindingsComment is the App's findings comment of run sv1 on story
// #1's tip, with two findings, its markers written as the story verifier's
// apply writes them.
func storyFindingsComment(t testing.TB) string {
	whole := `"criterion":"A refund writes a ledger entry","class":"missing","scope":"booking","detail":"No entry."`
	data := filingData(t, `[{"title":"One",`+whole+`},{"title":"Two",`+whole+`}]`)
	return "Story verification found 2 defects.\n\n" +
		"<!-- issuedog:story-verify verdict=findings run=sv1 tip=" + strings.Repeat("a", 40) + " children=none -->\n" +
		"<!-- issuedog:story-verify-data v=1 data=" + data + " -->"
}

// Step 1 files a story's findings on its visit in Iterate: a crash after
// each write, then a fresh daemon, files each finding's task once, under
// the story at ready, and posts the record on the story once.
func TestStoryFindingsIterate(t *testing.T) {
	t.Parallel()
	o := storyOrigin(t)
	setup := func(t testing.TB) *githubtest.Fake {
		f := newFake(t)
		tipStoryAt(f, "A story", "planned", "type:story")
		f.AddComment(1, app, storyFindingsComment(t))
		return f
	}
	clean := setup(t)
	iterate(t, newDaemon(t, clean, o, nil))
	if got := len(clean.State().Issues); got != 3 {
		t.Fatalf("the clean pass left %d issues; want the story and two tasks", got)
	}
	for n := 1; n <= len(clean.Writes()); n++ {
		t.Run("after write "+strconv.Itoa(n), func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.FailWriteAfter(n)
			_ = newDaemon(t, f, o, nil).Iterate(context.Background())
			f.FailWrite(0)
			iterate(t, newDaemon(t, f, o, nil))
			iterate(t, newDaemon(t, f, o, nil))
			st := f.State()
			if len(st.Issues) != 3 {
				t.Fatalf("the issues = %+v; want the story and two tasks", st.Issues)
			}
			for i, title := range []string{"One", "Two"} {
				is := st.Issues[i+1]
				if is.Title != title || is.Parent != 1 || !slices.Contains(is.Labels, "stage:ready") || len(filingCommentsOf(f, i+1, "transition")) != 1 {
					t.Errorf("task %d = %+v; want %q under #1, at ready by one move", i+1, is, title)
				}
			}
			if got := filingCommentsOf(f, 0, "filed"); len(got) != 1 || !strings.Contains(got[0], "<!-- issuedog:filed run=sv1 children=2,3 -->") {
				t.Errorf("the records = %q; want one naming #2 and #3", got)
			}
			noSearch(t, f)
		})
	}
}

// filingCommentsOf are the bodies of the comments of the ith issue in f's
// state that carry kind's marker.
func filingCommentsOf(f *githubtest.Fake, i int, kind string) []string {
	var bodies []string
	for _, c := range f.State().Issues[i].Comments {
		if strings.Contains(c.Body, "<!-- issuedog:"+kind+" ") {
			bodies = append(bodies, c.Body)
		}
	}
	return bodies
}
