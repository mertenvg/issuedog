package daemon

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// A story verification's pass files its candidates as follow-ups under the
// story (SPEC §10.2, §10.3), on fakes: story #1 is at planned, and carries
// the App's clean pass comment, built as the story verifier's apply builds
// it (renderStoryVerdict, storyVerdictEnding, storyVerifyMarker,
// storyVerdictMarkers). Each pass is a fresh Step's FollowUpsVisit on the
// story, as after a restart.

// storyPassTwo are two candidates of a story verification's pass.
var storyPassTwo = []verifierFollowUp{
	{Title: "Quotes race at midnight", Scope: "booking", Scenario: "Two quotes expire at once", Likelihood: "Rare", Impact: "A refund"},
	{Title: "Log the expiry", Scope: "booking", Scenario: "An expiry goes unlogged", Likelihood: "Rare", Impact: "No audit"},
}

// storyPassStory is a setup: story #1, the owner's, at planned, and the
// App's pass comment of run sv1 on it, with fs as its candidates, whose ID
// it sets *id to.
func storyPassStory(fs []verifierFollowUp, id *int64) func(testing.TB) *githubtest.Fake {
	return func(t testing.TB) *githubtest.Fake {
		f := githubtest.New(t, "o/r", "issuedog")
		f.AddIssue("owner", "A story", "The story.", "type:story", "priority:p1", "stage:planned")
		f.AddComment(1, "issuedog[bot]", "Planned.\n\n<!-- issuedog:transition from=plan-review to=planned rev=1 cmd=r5 -->")
		out := storyVerifierOutput{Verdict: verdictPass, Notes: "It holds.", FollowUps: fs}
		p := storyPass{Tip: findingsTip, Branch: "issuedog/1-a-story", Children: "none"}
		ms, err := storyVerdictMarkers(out)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := markerLines(append([]github.Marker{storyVerifyMarker(out, "sv1", p, nil)}, ms...))
		if err != nil {
			t.Fatal(err)
		}
		*id = f.AddComment(1, "issuedog[bot]", renderStoryVerdict(p.Tip, p.Branch, out)+"\n\n"+storyVerdictEnding(out, false)+"\n\n"+lines)
		return f
	}
}

// storyPassVisit reads story #1 and runs FollowUpsVisit on it, on a fresh
// findingsStep with the scope booking.
func storyPassVisit(t testing.TB) func(*githubtest.Fake) error {
	return func(f *githubtest.Fake) error {
		st := findingsStep(t, f, "booking")
		s, err := st.Client.Snapshot(context.Background(), "o", "r", 1)
		if err != nil {
			return err
		}
		return st.FollowUpsVisit(context.Background(), s)
	}
}

// storyPassAddendum is the App's addendum on story #1 for follow-up child,
// candidate item, titled title, of the story verification whose comment is
// at link, with its marker.
func storyPassAddendum(child int, link, item, title string) string {
	n := strconv.Itoa(child)
	return "**Addendum:** #" + n + ", " + title + ", is a follow-up the story verifier found on this story's branch at its verification " +
		"([its pass](" + link + "), " + item + "). It belongs here, so it's worked on this story's branch, and the story waits for it. " +
		"React 👍 to this comment or to #" + n + " to approve it, or close #" + n + " to drop it.\n\n<!-- issuedog:addendum child=" + n + " -->"
}

// Each candidate of the story's clean pass is filed once, as a follow-up by
// the App at intake, with priority:p3 and its scope, whose body says the
// story verifier found it on the story's branch and names the story's
// pass, with its origin naming the story, the run and its item, last. Each
// is linked under the story, then gets its addendum on the story, which
// says the story verifier found it, before the next one, and last the
// record on the story names both: the issue, its link, its addendum, then
// the record. A crash at any write replays to the same state, and the
// pass after makes no write and lists nothing.
func TestFollowUpsStoryPassFiled(t *testing.T) {
	t.Parallel()
	var id int64
	setup := storyPassStory(storyPassTwo, &id)
	githubtest.Replay(t, setup, storyPassVisit(t))

	f := setup(t)
	if err := storyPassVisit(t)(f); err != nil {
		t.Fatal(err)
	}
	st := f.State()
	if len(st.Issues) != 3 {
		t.Fatalf("%d issues; want the story and its two follow-ups", len(st.Issues))
	}
	link := waitLink("o", "r", 1, id)
	labels := []string{"priority:p3", "scope:booking", "stage:intake", "type:task"}
	for i, c := range storyPassTwo {
		is, item := st.Issues[i+1], "F"+strconv.Itoa(i+1)
		if is.Title != c.Title || is.Author != "issuedog[bot]" || is.Parent != 1 || !slices.Equal(is.Labels, labels) {
			t.Errorf("follow-up %s = %+v; want titled %q, the App's, under #1, with %q", item, is, c.Title, labels)
		}
		for _, part := range []string{
			"The story verifier found this on story #1's branch as it passed the story at its verification: it's " + item + " of [that pass](" + link + ")",
			"It's worked on the story's branch, and the story waits for it.", "- Scenario: " + c.Scenario, "cc @owner",
			"<!-- issuedog:origin verify=#1 run=sv1 item=" + item + " -->",
		} {
			if !strings.Contains(is.Body, part) {
				t.Errorf("follow-up %s's body lacks %q:\n%s", item, part, is.Body)
			}
		}
	}
	if got := st.Issues[0].SubIssues; !slices.Equal(got, []int{2, 3}) {
		t.Errorf("the story's sub-issues = %v; want [2 3]", got)
	}
	addenda := []string{storyPassAddendum(2, link, "F1", storyPassTwo[0].Title), storyPassAddendum(3, link, "F2", storyPassTwo[1].Title)}
	if got := findingsComments(f, 1, "addendum"); !slices.Equal(got, addenda) {
		t.Errorf("the addenda =\n%q\nwant\n%q", got, addenda)
	}
	want := "I've filed the follow-ups of [this verification](" + link + ") under this story, each waiting at `intake` for its approval:\n" +
		"- F1 #2: Quotes race at midnight\n- F2 #3: Log the expiry\n\n<!-- issuedog:filed run=sv1 children=2,3 -->"
	if got := findingsComments(f, 1, "filed"); !slices.Equal(got, []string{want}) {
		t.Errorf("the records =\n%q\nwant\n%q", got, []string{want})
	}
	var writes []string
	for _, w := range f.Writes() {
		writes = append(writes, w.Method+" "+w.Path)
	}
	order := []string{"POST /issues", "POST /issues/1/sub_issues", "POST /issues/1/comments",
		"POST /issues", "POST /issues/1/sub_issues", "POST /issues/1/comments", "POST /issues/1/comments"}
	if !slices.Equal(writes, order) {
		t.Errorf("the writes = %q; want %q", writes, order)
	}

	from, n := len(f.Requests()), len(f.Writes())
	if err := storyPassVisit(t)(f); err != nil {
		t.Fatal(err)
	}
	if got := f.Writes()[n:]; len(got) != 0 || findingsListings(f, from) != 0 {
		t.Errorf("the pass after wrote %+v and listed the issues %d times; want nothing", got, findingsListings(f, from))
	}
}

// A story's pass with no candidates gets no record, and the visit makes no
// request but the story's snapshot, on this pass and the next.
func TestFollowUpsStoryPassNone(t *testing.T) {
	t.Parallel()
	var id int64
	f := storyPassStory(nil, &id)(t)
	for pass := range 2 {
		st := findingsStep(t, f, "booking")
		s, err := st.Client.Snapshot(context.Background(), "o", "r", 1)
		if err != nil {
			t.Fatal(err)
		}
		from := len(f.Requests())
		if err := st.FollowUpsVisit(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		if got := f.Requests()[from:]; len(got) != 0 {
			t.Errorf("pass %d: the visit sent %+v; want nothing", pass+1, got)
		}
	}
	if got := f.Writes(); len(got) != 0 {
		t.Errorf("the passes wrote %+v; want nothing", got)
	}
}

// A story's pass comment someone else edited is dirty, so it files nothing,
// and so does a story-verify pass on an issue that isn't a story.
func TestFollowUpsStoryPassNotFiled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(f *githubtest.Fake, id int64)
	}{
		{"edited", func(f *githubtest.Fake, id int64) { f.EditComment(id, "owner", f.State().Issues[0].Comments[1].Body) }},
		{"not a story", func(f *githubtest.Fake, _ int64) {
			f.RemoveLabel(1, "owner", "type:story")
			f.AddLabel(1, "owner", "type:bug")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var id int64
			f := storyPassStory(storyPassTwo, &id)(t)
			tc.edit(f, id)
			n := len(f.Writes())
			if err := storyPassVisit(t)(f); err != nil {
				t.Fatal(err)
			}
			if got := f.Writes()[n:]; len(got) != 0 {
				t.Errorf("the pass wrote %+v; want nothing", got)
			}
		})
	}
}

// A 422 on a story's follow-up's link, as for a story with 100
// sub-issues, reports one followups state error on the story, naming this
// verification and this story, and no record.
func TestFollowUpsStoryPassLinkRefused(t *testing.T) {
	t.Parallel()
	var id int64
	f := storyPassStory(storyPassTwo[:1], &id)(t)
	for n := range 100 { // GitHub's cap
		f.LinkSubIssue(1, "o/other", n+1)
	}
	if err := storyPassVisit(t)(f); err != nil {
		t.Fatal(err)
	}
	errs := findingsComments(f, 1, "error")
	link := waitLink("o", "r", 1, id)
	if len(errs) != 1 || !strings.HasPrefix(errs[0], "I can't file the follow-ups of [this verification]("+link+"), as GitHub refused to link #2, "+
		"the follow-up of candidate F1, under this story, so I've stopped filing them.") {
		t.Errorf("the state errors = %q; want one, naming this verification and this story", errs)
	}
	if got := findingsComments(f, 1, "filed"); len(got) != 0 {
		t.Errorf("the records = %q; want none", got)
	}
}

// A story verification's addendum says the story verifier found it on the
// story's branch, and a task's keeps its wording.
func TestAddendumTextStory(t *testing.T) {
	t.Parallel()
	const link = "https://github.com/o/r/issues/1#issuecomment-9"
	if got, want := addendumText(5, 1, true, link, "F2", "A <b> title"),
		"**Addendum:** #5, A &lt;b> title, is a follow-up the story verifier found on this story's branch at its verification ([its pass]("+link+"), F2). "+
			"It belongs here, so it's worked on this story's branch, and the story waits for it. "+
			"React 👍 to this comment or to #5 to approve it, or close #5 to drop it."; got != want {
		t.Errorf("the story's addendum =\n%q\nwant\n%q", got, want)
	}
	if got, want := addendumText(5, 7, false, link, "F2", "A title"),
		"**Addendum:** #5, A title, is a follow-up the verifier found on #7, a task in this story ([its pass]("+link+"), F2). "+
			"It belongs here, so it's worked on this story's branch, and the story waits for it. "+
			"React 👍 to this comment or to #5 to approve it, or close #5 to drop it."; got != want {
		t.Errorf("the task's addendum =\n%q\nwant\n%q", got, want)
	}
}

// A story verification's follow-up's body says the story verifier found it
// on the story's branch, and that the story waits for it; a task's keeps
// its wording.
func TestFollowUpBodyStory(t *testing.T) {
	t.Parallel()
	const link, origin = "https://github.com/o/r/issues/1#issuecomment-9", "<!-- issuedog:origin verify=#1 run=sv1 item=F1 -->"
	c := storyPassTwo[0]
	rest := "\n\n- Scope: booking\n- Scenario: Two quotes expire at once\n- Likelihood: Rare\n- Impact: A refund\n\n" +
		"It waits at `intake` for your approval. React 👍 to this issue to approve it, and it goes to `ready`, or close it to drop it.\n\ncc @owner\n\n" + origin
	if got, want := followUpBody(1, true, link, "F1", c, []string{"owner"}, origin),
		"The story verifier found this on story #1's branch as it passed the story at its verification: it's F1 of [that pass]("+link+"), "+
			"rarer than the blocking bar, so it didn't hold #1 back. It's worked on the story's branch, and the story waits for it."+rest; got != want {
		t.Errorf("the story's follow-up body =\n%q\nwant\n%q", got, want)
	}
	if got, want := followUpBody(1, false, link, "F1", c, []string{"owner"}, origin),
		"The verifier found this as it passed #1: it's F1 of [that pass]("+link+"), rarer than the blocking bar, so it didn't hold #1 back."+rest; got != want {
		t.Errorf("the task's follow-up body =\n%q\nwant\n%q", got, want)
	}
}
