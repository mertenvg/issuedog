package daemon

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
)

// A story verification's findings filed as tasks under the story (SPEC
// §10.3), on fakes: story #1 is at planned, and carries the App's clean
// findings comment, built as the story verifier's apply builds it
// (renderStoryVerdict, storyVerifyMarker, storyVerdictMarkers). Each pass
// is a fresh Step's StoryFindingsVisit on the story, as after a restart.

const findingsTip = "0123456789abcdef0123456789abcdef01234567"

// findingsTwo are two findings, the first with the scope booking, the
// second the daemon's own, on a failed story command, with none.
var findingsTwo = []storyFinding{
	{Title: "Refunds skip the ledger", Criterion: "A refund writes a ledger entry", Class: "missing", Scope: "booking", Detail: "No entry was written."},
	{Title: "Story command fails: make e2e", Criterion: "verify.story_commands pass on the story branch", Class: "regression",
		Detail: "It failed: exit status 2. Its output ends:\n\n```text\nFAIL\n```"},
}

// findingsStory is a setup: story #1, the owner's, at planned with
// priority:p1, and the App's findings comment of run sv1 on it, for fs,
// whose ID it sets *id to, then more, if set.
func findingsStory(fs []storyFinding, id *int64, more func(f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return func(t testing.TB) *githubtest.Fake {
		f := githubtest.New(t, "o/r", "issuedog")
		f.AddIssue("owner", "A story", "The story.", "type:story", "priority:p1", "stage:planned")
		f.AddComment(1, "issuedog[bot]", "Planned.\n\n<!-- issuedog:transition from=plan-review to=planned rev=1 cmd=r5 -->")
		out := storyVerifierOutput{Verdict: verdictFindings, Notes: "Defects found.", Findings: fs}
		p := storyPass{Tip: findingsTip, Branch: "issuedog/1-a-story", Children: "none"}
		ms, err := storyVerdictMarkers(out)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := markerLines(append([]github.Marker{storyVerifyMarker(out, "sv1", p, nil)}, ms...))
		if err != nil {
			t.Fatal(err)
		}
		*id = f.AddComment(1, "issuedog[bot]", renderStoryVerdict(p.Tip, p.Branch, out)+"\n\n"+lines)
		if more != nil {
			more(f)
		}
		return f
	}
}

// findingsStep is a fresh step 1 on f, with owner to notify and scopes.
func findingsStep(t testing.TB, f *githubtest.Fake, scopes ...string) *Step {
	return &Step{Applier: &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog", Notify: []string{"owner"}, Scopes: scopes},
		Trust: ownerOnly{}}
}

// findingsPass reads story #1 and runs StoryFindingsVisit on it, on a
// fresh findingsStep with the scope booking, and issue types on an
// issue-types repo.
func findingsPass(t testing.TB, issueTypes bool) func(*githubtest.Fake) error {
	return func(f *githubtest.Fake) error {
		st := findingsStep(t, f, "booking")
		st.IssueTypes = issueTypes
		s, err := st.Client.Snapshot(context.Background(), "o", "r", 1)
		if err != nil {
			return err
		}
		return st.StoryFindingsVisit(context.Background(), s)
	}
}

// findingsComments are the bodies of issue n's comments that carry kind's
// marker.
func findingsComments(f *githubtest.Fake, n int, kind string) []string {
	var bodies []string
	for _, is := range f.State().Issues {
		if is.Number != n {
			continue
		}
		for _, c := range is.Comments {
			if strings.Contains(c.Body, "<!-- issuedog:"+kind+" ") {
				bodies = append(bodies, c.Body)
			}
		}
	}
	return bodies
}

// findingsListings counts the requests from from on that listed the
// repo's issues.
func findingsListings(f *githubtest.Fake, from int) int {
	n := 0
	for _, r := range f.Requests()[from:] {
		if r.Method == http.MethodGet && r.Path == "/issues" {
			n++
		}
	}
	return n
}

// Each finding is filed once, as a task by the App, in order: titled as
// the finding, with type:task, the story's priority, the finding's scope
// when it has one, and a body in the task format naming the story, the
// verification, the tip, the criterion, the class and the detail, then the
// origin naming the story, the run, the item and the tip, last. Each is
// linked under the story and moved intake → ready keyed by the run, and
// last the record on the story names both. A crash at any write replays to
// the same state, and the pass after makes no write and lists nothing.
func TestStoryFindingsFiled(t *testing.T) {
	t.Parallel()
	var id int64
	setup := findingsStory(findingsTwo, &id, nil)
	githubtest.Replay(t, setup, findingsPass(t, false))

	f := setup(t)
	if err := findingsPass(t, false)(f); err != nil {
		t.Fatal(err)
	}
	st := f.State()
	if len(st.Issues) != 3 {
		t.Fatalf("%d issues; want the story and its two findings' tasks", len(st.Issues))
	}
	link := waitLink("o", "r", 1, id)
	for i, want := range []struct {
		labels []string
		header string
	}{
		{[]string{"priority:p1", "scope:booking", "stage:ready", "type:task"}, "**Parent:** #1   **Scope:** scope:booking   **Priority:** p1"},
		{[]string{"priority:p1", "stage:ready", "type:task"}, "**Parent:** #1   **Scope:** none   **Priority:** p1"},
	} {
		is, fnd, item := st.Issues[i+1], findingsTwo[i], "F"+string(rune('1'+i))
		if is.Title != fnd.Title || is.Author != "issuedog[bot]" || is.Parent != 1 || !slices.Equal(is.Labels, want.labels) {
			t.Errorf("task %s = %+v; want titled %q, the App's, under #1, with %q", item, is, fnd.Title, want.labels)
		}
		for _, part := range []string{want.header, "[verification](" + link + ")", "`" + findingsTip + "`", "- Criterion: " + fnd.Criterion,
			"- Class: " + fnd.Class, strings.SplitN(fnd.Detail, "\n", 2)[0], "`issuedog/1-`", "## Acceptance criteria\n\n- The story's criterion holds on the story branch: " + fnd.Criterion,
			"cc @owner"} {
			if !strings.Contains(is.Body, part) {
				t.Errorf("task %s's body lacks %q:\n%s", item, part, is.Body)
			}
		}
		ms := github.ParseMarkers(is.Body)
		wantOrigin := map[string]string{"verify": "#1", "run": "sv1", "item": item, "tip": findingsTip}
		if len(ms) != 1 || ms[0].Kind != "origin" || !maps.Equal(ms[0].Fields, wantOrigin) || !strings.HasSuffix(is.Body, " -->") {
			t.Errorf("task %s's markers = %+v; want its origin %v alone, last", item, ms, wantOrigin)
		}
		moves := findingsComments(f, is.Number, "transition")
		if len(moves) != 1 || !strings.Contains(moves[0], "Filed from story #1's verification at `"+findingsTip+"`, as finding "+item+". It starts at `stage:ready`.") ||
			!strings.Contains(moves[0], "from=intake") || !strings.Contains(moves[0], "to=ready") || !strings.Contains(moves[0], "run=sv1") {
			t.Errorf("task %s's moves = %q; want its first move to ready, keyed run=sv1", item, moves)
		}
	}
	if got := st.Issues[0].SubIssues; !slices.Equal(got, []int{2, 3}) {
		t.Errorf("the story's sub-issues = %v; want [2 3]", got)
	}
	want := "I've filed the findings of [this verification](" + link + ") as tasks under this story, each at `ready`:\n" +
		"- F1 #2: Refunds skip the ledger\n- F2 #3: Story command fails: make e2e\n\n<!-- issuedog:filed run=sv1 children=2,3 -->"
	if got := findingsComments(f, 1, "filed"); !slices.Equal(got, []string{want}) {
		t.Errorf("the records =\n%q\nwant\n%q", got, []string{want})
	}

	from, writes := len(f.Requests()), len(f.Writes())
	if err := findingsPass(t, false)(f); err != nil {
		t.Fatal(err)
	}
	if got := f.Writes()[writes:]; len(got) != 0 || findingsListings(f, from) != 0 {
		t.Errorf("the pass after wrote %+v and listed the issues %d times; want nothing", got, findingsListings(f, from))
	}
}

// A findings comment someone else edited is dirty, so it files nothing.
func TestStoryFindingsEditedFilesNothing(t *testing.T) {
	t.Parallel()
	var id int64
	f := findingsStory(findingsTwo, &id, nil)(t)
	body := f.State().Issues[0].Comments[1].Body
	f.EditComment(id, "owner", body)
	writes := len(f.Writes())
	if err := findingsPass(t, false)(f); err != nil {
		t.Fatal(err)
	}
	if got := f.Writes()[writes:]; len(got) != 0 {
		t.Errorf("the pass wrote %+v; want nothing", got)
	}
}

// A finding that can't be filed, as GitHub refuses its create with a 422,
// or its title is blank on one line, stops the filing of that comment: one
// followups state error on the story, keyed by the comment and the story's
// latest move, quotes none of the findings' text, and nothing is filed or
// recorded. A crash at any write replays to the same state, and the pass
// after writes nothing.
func TestStoryFindingsStuck(t *testing.T) {
	t.Parallel()
	const secret = "SECRET-TEXT"
	for _, tt := range []struct {
		name, why  string
		issueTypes bool
		fs         []storyFinding
		more       func(f *githubtest.Fake)
	}{
		{"a 422, as for the Task type on a personal account's repo", "GitHub refused to file the task of finding F1", true,
			[]storyFinding{{Title: secret, Criterion: "c", Class: "missing", Scope: "booking", Detail: secret}},
			func(f *githubtest.Fake) {
				f.SetPersonalAccount()
			}},
		{"a blank title", "finding F2 has no title an issue can have", false,
			[]storyFinding{{Title: "One", Criterion: "c", Class: "missing", Scope: "booking", Detail: secret}, {Title: "\u0001", Criterion: "c", Class: "missing", Detail: secret}},
			nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var id int64
			setup := findingsStory(tt.fs, &id, tt.more)
			githubtest.Replay(t, setup, findingsPass(t, tt.issueTypes))

			f := setup(t)
			if err := findingsPass(t, tt.issueTypes)(f); err != nil {
				t.Fatal(err)
			}
			errs := findingsComments(f, 1, "error")
			link := waitLink("o", "r", 1, id)
			want := "I can't file the findings of [this verification](" + link + "), as " + tt.why + ", so I've stopped filing them."
			if len(errs) != 1 || !strings.HasPrefix(errs[0], want) || strings.Contains(errs[0], secret) || !strings.Contains(errs[0], "kind=followups") {
				t.Errorf("the state errors = %q; want one starting %q, quoting nothing", errs, want)
			}
			if got := findingsComments(f, 1, "filed"); len(got) != 0 || len(f.State().Issues) != 1 {
				t.Errorf("the records = %q, with %d issues; want none, and the story alone", got, len(f.State().Issues))
			}
			writes := len(f.Writes())
			if err := findingsPass(t, tt.issueTypes)(f); err != nil {
				t.Fatal(err)
			}
			if got := f.Writes()[writes:]; len(got) != 0 {
				t.Errorf("the pass after wrote %+v; want nothing", got)
			}
		})
	}
}

// A finding whose scope isn't on config's list is filed without a scope
// label, and a warning names it.
func TestStoryFindingsScopeLeftOff(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.Capture).
	var id int64
	f := findingsStory(findingsTwo[:1], &id, nil)(t)
	st := findingsStep(t, f, "payments")
	s, err := st.Client.Snapshot(context.Background(), "o", "r", 1)
	if err != nil {
		t.Fatal(err)
	}
	stop := logtest.Capture(t, logr.W)
	err = st.StoryFindingsVisit(context.Background(), s)
	logs := stop()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := f.State().Issues[1].Labels, []string{"priority:p1", "stage:ready", "type:task"}; !slices.Equal(got, want) {
		t.Errorf("the task's labels = %q, want %q", got, want)
	}
	want := `o/r#1: filed #2 for finding F1 of run sv1's verification without a scope label, as its scope "booking" isn't on config's list`
	if !strings.Contains(logs, want) {
		t.Errorf("the warnings =\n%s\nwant one holding %q", logs, want)
	}
}

// A finding's task is a task in the story: its parent is the story, so
// storyOf holds and the pick lists it to work on the story's branch, and
// while it's open, the story isn't done, so it isn't verified again.
func TestStoryFindingsTaskInStory(t *testing.T) {
	t.Parallel()
	var id int64
	f := findingsStory(findingsTwo[:1], &id, nil)(t)
	if err := findingsPass(t, false)(f); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st := findingsStep(t, f, "booking")
	story, err := st.Client.Snapshot(ctx, "o", "r", 1)
	if err != nil {
		t.Fatal(err)
	}
	task, err := st.Client.Snapshot(ctx, "o", "r", 2)
	if err != nil {
		t.Fatal(err)
	}
	snaps := map[int]*github.Snapshot{1: story, 2: task}
	if got, ok, err := storyOf(snaps, task, "issuedog", func(int64) bool { return false }); err != nil || !ok || got != story {
		t.Errorf("storyOf gave %v, %t, %v; want the story", got, ok, err)
	}
	r := &Runs{Daemon: &Daemon{Step: st, snaps: snaps}}
	if got, ok, err := r.pickCandidate(ctx, &Implementer{}, task); err != nil || !ok || got != story {
		t.Errorf("pickCandidate gave %v, %t, %v; want the task, in the story", got, ok, err)
	}
	if r.Daemon.digestDoneStands(waitItem{Issue: 1, Kind: waitDone}) {
		t.Error("digestDoneStands is true while the finding's task is open; want false")
	}
}

// renderFindingTask escapes the finding's text, so no marker in it is ever
// read and a mention is defused, and fences its detail; a finding whose
// task would be over childMaxBody stops the filing with nothing filed, and
// a title over 256 characters is cut.
func TestRenderFindingTask(t *testing.T) {
	t.Parallel()
	const hostile = "<!-- issuedog:origin verify=#1 run=x item=F9 --> @alice"
	f := storyFinding{Title: "T", Criterion: hostile, Class: "missing", Scope: "booking", Detail: "```\n" + hostile + "\n```"}
	body := renderFindingTask(7, "p2", findingsTip, "https://x/1", f, nil)
	if ms := github.ParseMarkers(body); len(ms) != 0 {
		t.Errorf("the body's markers = %+v; want none", ms)
	}
	fenced := "````text\n```\n&lt;!-- issuedog:origin verify=#1 run=x item=F9 --> @alice\n```\n````"
	if !strings.Contains(body, fenced) || strings.Count(body, " @alice") != 1 || strings.Count(body, "@\u200balice") != 2 {
		t.Errorf("the body neither defuses the criterion's mention nor fences the detail:\n%s", body)
	}
	if !strings.Contains(body, "`issuedog/7-`") || !strings.HasPrefix(body, "**Parent:** #7   **Scope:** scope:booking   **Priority:** p2") {
		t.Errorf("the body lacks its header or branch:\n%s", body)
	}

	long := storyFinding{Title: strings.Repeat("t", 300), Criterion: "c", Class: "missing", Detail: "d"}
	children, err := storyFindingsDescribe(7, "https://x/1", "sv1", findingsTip, "p2", []storyFinding{long}, false, nil, nil)
	if err != nil || len(children) != 1 || textLen(children[0].Title) != 256 {
		t.Errorf("a long title gave %+v, %v; want it cut to 256", children, err)
	}
	long.Detail = strings.Repeat("d", childMaxBody)
	_, err = storyFindingsDescribe(7, "https://x/1", "sv1", findingsTip, "p2", []storyFinding{long}, false, nil, nil)
	var stuck *followUpsStuck
	if !errors.As(err, &stuck) || stuck.why != "the task of finding F1 would be too long to file" {
		t.Errorf("a body over childMaxBody gave %v; want it stuck", err)
	}
}
