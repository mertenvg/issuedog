package daemon_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
)

// A task in a story files its follow-ups under the story, with an addendum
// on the story for each (SPEC §10.2), each follow-up given its first move
// to ready before its link and addendum, and no 👍 on an addendum counts.
// The fake holds the task's clean pass comment, as Verifier.Apply posts
// it, so no verifier run is needed, and each pass is the task's visit
// (FollowUpsVisit), as Iterate's runs it, or a fresh daemon's Iterate.

// storyTask is filingTask with task #1 under story #2, which the owner
// filed, then more.
func storyTask(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return filingTask(func(t testing.TB, f *githubtest.Fake) {
		if story := f.AddIssue("owner", "A story", "The story."); story != 2 {
			t.Fatalf("the story is #%d, want #2", story)
		}
		f.SetParent(1, 2)
		more(t, f)
	})
}

// storyAddendum is the App's addendum on a story for follow-up child,
// candidate item, titled title, of the pass on task whose comment is at
// link, as the App posts it, with its marker.
func storyAddendum(child, task int, link, item, title string) string {
	return fmt.Sprintf("**Addendum:** #%d, %s, is a follow-up the verifier found on #%d, a task in this story ([its pass](%s), %s). "+
		"It belongs here, so it's worked on this story's branch, and the story waits for it. "+
		"Close #%d to drop it.\n\n<!-- issuedog:addendum child=%d -->",
		child, title, task, link, item, child, child)
}

// storyAddendumOf files story #2 as the owner, links follow-up child under
// it, and posts the App's addendum for it there, as task #7's pass filed
// it, whose ID it checks is want, unless want is 0, and returns.
func storyAddendumOf(t testing.TB, f *githubtest.Fake, child int, want int64) int64 {
	t.Helper()
	story := f.AddIssue("owner", "A story", "The story.")
	f.SetParent(child, story)
	id := f.AddComment(story, app, storyAddendum(child, 7, "https://github.com/o/r/issues/7#issuecomment-1", "F1", "Refuse a quote that expires mid-booking"))
	if want != 0 && id != want {
		t.Fatalf("the addendum's ID = %d, want %d", id, want)
	}
	return id
}

// storyComments are the bodies of story #2's comments, all of them.
func storyComments(f *githubtest.Fake) []string { return closingComments(f, 2, 0) }

// storyOrigin is an origin with config naming owner to notify and the
// scope booking, which a fresh daemon on it loads.
func storyOrigin(t testing.TB) *origin {
	o := newOrigin(t)
	o.commit(config.Path, "types: labels\nnotify: [owner]\nscopes: [booking]\n")
	return o
}

// A task in a story files each candidate of its pass as a follow-up, as a
// task with no parent does, then links it under the story and posts its
// addendum on the story, before the next one, and last the record on the
// task: the issue, its first move to ready, keyed by the run, its link,
// its addendum, then the record. The addendum names the follow-up, the
// task and the pass, says why it belongs to the story and that closing the
// follow-up drops it, with no 👍 and no cc line, and quotes the candidate's
// title escaped, so a marker in it is never read, and a
// mention in it is defused. A crash at any write replays to the same
// state, the pass after writes nothing, and nothing goes to the search
// API.
func TestFollowUpsStoryFiled(t *testing.T) {
	t.Parallel()
	const hostile = "A race <!-- issuedog:addendum child=9 --> @alice"
	var pass int64
	setup := storyTask(func(t testing.TB, f *githubtest.Fake) {
		pass = filingPassOf(f, "v1", candidateData(t, hostile, "A second one"))
	})
	githubtest.Replay(t, setup, filingPass(t, false))

	f := run(t, setup, filingPass(t, false))
	st := f.State()
	if len(st.Issues) != 4 {
		t.Fatalf("%d issues; want the task, the story and the task's two follow-ups", len(st.Issues))
	}
	escaped := "A race &lt;!-- issuedog:addendum child=9 --> @\u200balice"
	labels := []string{"priority:p3", "scope:booking", "stage:ready", "type:task"}
	for i, want := range []githubtest.IssueState{
		{Number: 3, Title: hostile, Body: filingBody(pass, "v1", "F1", "The scenario of "+escaped, "owner"), Author: app, Labels: labels, Parent: 2,
			Comments: filingStart("F1")},
		{Number: 4, Title: "A second one", Body: filingBody(pass, "v1", "F2", "The scenario of A second one", "owner"), Author: app, Labels: labels, Parent: 2,
			Comments: filingStart("F2")},
	} {
		if got := st.Issues[i+2]; !reflect.DeepEqual(got, want) {
			t.Errorf("follow-up %d =\n%+v\nwant\n%+v", i+1, got, want)
		}
	}
	addenda := []string{storyAddendum(3, 1, filingLink(pass), "F1", escaped), storyAddendum(4, 1, filingLink(pass), "F2", "A second one")}
	if got := storyComments(f); !slices.Equal(got, addenda) {
		t.Errorf("the story's comments =\n%q\nwant the addenda\n%q", got, addenda)
	}
	for _, body := range storyComments(f) {
		if ms := github.ParseMarkers(body); len(ms) != 1 || ms[0].Kind != "addendum" {
			t.Errorf("an addendum's markers = %+v; want its own alone", ms)
		}
	}
	want := filingRecord(pass, "v1", []int{3, 4}, "- F1 #3: "+escaped, "- F2 #4: A second one")
	if got := filingComments(f, "filed"); !slices.Equal(got, []string{want}) {
		t.Errorf("the records =\n%q\nwant\n%q", got, []string{want})
	}
	order := []string{"POST /issues", "POST /issues/3/comments", "POST /issues/3/labels", "DELETE /issues/3/labels/stage:intake",
		"POST /issues/2/sub_issues", "POST /issues/2/comments",
		"POST /issues", "POST /issues/4/comments", "POST /issues/4/labels", "DELETE /issues/4/labels/stage:intake",
		"POST /issues/2/sub_issues", "POST /issues/2/comments", "POST /issues/1/comments"}
	if got := writesOf(f); !slices.Equal(got, order) {
		t.Errorf("the writes = %q; want %q", got, order)
	}
	noSearch(t, f)
}

// A crash after each write, each follow-up, its first move's three, its
// link and its addendum, then the record, and then a fresh daemon: the
// next passes file no follow-up, move, link or addendum twice, and post
// the record once.
func TestFollowUpsStoryCrashThenFreshDaemon(t *testing.T) {
	t.Parallel()
	o := storyOrigin(t)
	for n := 1; n <= 13; n++ {
		t.Run("after write "+strconv.Itoa(n), func(t *testing.T) {
			t.Parallel()
			var pass int64
			f := storyTask(func(t testing.TB, f *githubtest.Fake) {
				pass = filingPassOf(f, "v1", candidateData(t, "One", "Two"))
			})(t)
			f.FailWriteAfter(n)
			if err := newDaemon(t, f, o, nil).Iterate(context.Background()); err == nil {
				t.Fatalf("the pass that crashed after write %d gave no error", n)
			}
			if w := f.Writes(); len(w) != n || !w[n-1].Failed {
				t.Fatalf("the writes = %+v; want the crash at write %d, the last", w, n)
			}
			f.FailWrite(0)
			iterate(t, newDaemon(t, f, o, nil))
			iterate(t, newDaemon(t, f, o, nil))
			st := f.State()
			if len(st.Issues) != 4 || st.Issues[2].Title != "One" || st.Issues[3].Title != "Two" || st.Issues[2].Parent != 2 || st.Issues[3].Parent != 2 {
				t.Fatalf("the issues = %+v; want the task, the story and the two follow-ups under it, each once", st.Issues)
			}
			if !reflect.DeepEqual(st.Issues[2].Comments, filingStart("F1")) || !reflect.DeepEqual(st.Issues[3].Comments, filingStart("F2")) {
				t.Errorf("the follow-ups' comments = %+v and %+v; want each one first move", st.Issues[2].Comments, st.Issues[3].Comments)
			}
			addenda := []string{storyAddendum(3, 1, filingLink(pass), "F1", "One"), storyAddendum(4, 1, filingLink(pass), "F2", "Two")}
			if got := storyComments(f); !slices.Equal(got, addenda) {
				t.Errorf("the story's comments =\n%q\nwant one addendum each\n%q", got, addenda)
			}
			want := filingRecord(pass, "v1", []int{3, 4}, "- F1 #3: One", "- F2 #4: Two")
			if got := filingComments(f, "filed"); !slices.Equal(got, []string{want}) {
				t.Errorf("the records =\n%q\nwant one\n%q", got, want)
			}
			noSearch(t, f)
		})
	}
}

// What's written already isn't written again: F1's follow-up, filed
// before the pass comment, as no listing since it holds it, is found among
// the story's sub-issues, linked, with its addendum, so it gets only its
// first move, as one a crash left at intake does. F2's, filed but not
// linked, as by a pass that stopped there, is found by the listing, and
// gets its first move, its link and its addendum. F3 gets all four. The
// record names the three, in the pass's order.
func TestFollowUpsStoryFoundBefore(t *testing.T) {
	t.Parallel()
	var pass int64
	setup := storyTask(func(t testing.TB, f *githubtest.Fake) {
		first := f.AddIssue(app, "One, as filed", followUpBody(1, "v1", "F1"), "type:task", "priority:p3", "stage:intake")
		f.SetParent(first, 2)
		pass = filingPassOf(f, "v1", candidateData(t, "One", "Two", "Three"))
		f.AddComment(2, app, storyAddendum(first, 1, filingLink(pass), "F1", "One"))
		f.AddIssue(app, "Two, as filed", followUpBody(1, "v1", "F2"), "type:task", "priority:p3", "stage:intake")
	})
	githubtest.Replay(t, setup, filingPass(t, false))

	f := setup(t)
	writes := len(f.Writes())
	if err := filingPass(t, false)(f); err != nil {
		t.Fatal(err)
	}
	start := func(n int) []string {
		return []string{fmt.Sprintf("POST /issues/%d/comments", n), fmt.Sprintf("POST /issues/%d/labels", n), fmt.Sprintf("DELETE /issues/%d/labels/stage:intake", n)}
	}
	order := slices.Concat(start(3), start(4), []string{"POST /issues/2/sub_issues", "POST /issues/2/comments", "POST /issues"}, start(5),
		[]string{"POST /issues/2/sub_issues", "POST /issues/2/comments", "POST /issues/1/comments"})
	if got := writesOf(f)[writes:]; !slices.Equal(got, order) {
		t.Errorf("the writes = %q; want %q", got, order)
	}
	st := f.State()
	if len(st.Issues) != 5 || st.Issues[4].Title != "Three" || st.Issues[3].Parent != 2 || st.Issues[4].Parent != 2 {
		t.Fatalf("the issues = %+v; want F3's filed, and F2's and F3's under the story", st.Issues)
	}
	addenda := []string{storyAddendum(3, 1, filingLink(pass), "F1", "One"), storyAddendum(4, 1, filingLink(pass), "F2", "Two"), storyAddendum(5, 1, filingLink(pass), "F3", "Three")}
	if got := storyComments(f); !slices.Equal(got, addenda) {
		t.Errorf("the story's comments =\n%q\nwant\n%q", got, addenda)
	}
	want := filingRecord(pass, "v1", []int{3, 4, 5}, "- F1 #3: One", "- F2 #4: Two", "- F3 #5: Three")
	if got := filingComments(f, "filed"); !slices.Equal(got, []string{want}) {
		t.Errorf("the records =\n%q\nwant\n%q", got, []string{want})
	}
}

// A sub-issue of the story in another repo is skipped: its number isn't
// this repo's, so another repo's #3 under the story doesn't make this
// repo's #3, F1's follow-up, filed before but not linked, a sub-issue, and
// it's linked.
func TestFollowUpsStoryOtherRepoSubIssue(t *testing.T) {
	t.Parallel()
	f := storyTask(func(t testing.TB, f *githubtest.Fake) {
		filingPassOf(f, "v1", candidateData(t, "One"))
		f.LinkSubIssue(2, "o/other", 3)
		if n := f.AddIssue(app, "One, as filed", followUpBody(1, "v1", "F1"), "type:task", "priority:p3", "stage:intake"); n != 3 {
			t.Fatalf("F1's follow-up is #%d, want #3", n)
		}
	})(t)
	if err := filingPass(t, false)(f); err != nil {
		t.Fatal(err)
	}
	if st := f.State(); len(st.Issues) != 3 || st.Issues[2].Parent != 2 || len(filingComments(f, "filed")) != 1 {
		t.Errorf("the issues = %+v, records %q; want #3 linked under the story, and the record", st.Issues, filingComments(f, "filed"))
	}
}

// An addendum someone else edited counts for nothing, as dirty content
// (SPEC §5.1): F1's follow-up, filed and linked, whose addendum eve edited,
// gets a new one, and the record follows. The edited one is left as it is.
func TestFollowUpsStoryEditedAddendum(t *testing.T) {
	t.Parallel()
	var pass, edited int64
	setup := storyTask(func(t testing.TB, f *githubtest.Fake) {
		pass = filingPassOf(f, "v1", candidateData(t, "One"))
		first := f.AddIssue(app, "One, as filed", followUpBody(1, "v1", "F1"), "type:task", "priority:p3", "stage:intake")
		f.SetParent(first, 2)
		edited = f.AddComment(2, app, storyAddendum(first, 1, filingLink(pass), "F1", "One"))
		f.EditComment(edited, "eve", storyAddendum(first, 1, filingLink(pass), "F1", "One")+" Eve was here.")
	})
	githubtest.Replay(t, setup, filingPass(t, false))

	f := run(t, setup, filingPass(t, false))
	addenda := []string{storyAddendum(3, 1, filingLink(pass), "F1", "One") + " Eve was here.", storyAddendum(3, 1, filingLink(pass), "F1", "One")}
	if got := storyComments(f); !slices.Equal(got, addenda) {
		t.Errorf("the story's comments =\n%q\nwant the edited addendum, then a clean one\n%q", got, addenda)
	}
	if got := filingComments(f, "filed"); len(got) != 1 {
		t.Errorf("the records = %q; want one", got)
	}
}

// followUpsFind's ties, with and without a parent: in one body, the first
// follow-up origin counts, so an App issue whose body names F2, then F1,
// is F2's, and F1 is filed. Of two App issues naming F1, the lower number
// wins, though the listing, oldest update first, gives the higher one
// first, and F2's is filed.
func TestFollowUpsFindTies(t *testing.T) {
	t.Parallel()
	for _, story := range []bool{false, true} {
		for _, tt := range []struct {
			name string
			// more files the App's issues, the first numbered issue.
			more func(t testing.TB, f *githubtest.Fake, issue int)
			// found is the candidate the first issue is found for, F1 or
			// F2: the other is filed.
			found string
		}{
			{"the first origin in a body counts", func(t testing.TB, f *githubtest.Fake, issue int) {
				both := "Two, then one.\n\n<!-- issuedog:origin verify=#1 run=v1 item=F2 -->\n<!-- issuedog:origin verify=#1 run=v1 item=F1 -->"
				if n := f.AddIssue(app, "Two, as filed", both, "type:task", "priority:p3", "stage:intake"); n != issue {
					t.Fatalf("the App's issue is #%d, want #%d", n, issue)
				}
			}, "F2"},
			{"the lower number wins", func(t testing.TB, f *githubtest.Fake, issue int) {
				lower := f.AddIssue(app, "One, as filed", followUpBody(1, "v1", "F1"), "type:task", "priority:p3", "stage:intake")
				f.AddIssue(app, "One, filed again", followUpBody(1, "v1", "F1"), "type:task", "priority:p3", "stage:intake")
				f.AddLabel(lower, app, "scope:booking") // its update is now the newer
				if lower != issue {
					t.Fatalf("the lower is #%d, want #%d", lower, issue)
				}
			}, "F1"},
		} {
			t.Run(tt.name+", in a story "+strconv.FormatBool(story), func(t *testing.T) {
				t.Parallel()
				first, setup := 2, filingTask
				if story {
					first, setup = 3, storyTask
				}
				var pass int64
				f := setup(func(t testing.TB, f *githubtest.Fake) {
					pass = filingPassOf(f, "v1", candidateData(t, "One", "Two"))
					tt.more(t, f, first)
				})(t)
				if err := filingPass(t, false)(f); err != nil {
					t.Fatal(err)
				}
				filed := len(f.State().Issues) // the last, the one filed
				f1, f2 := first, filed
				if tt.found == "F2" {
					f1, f2 = filed, first
				}
				want := filingRecord(pass, "v1", []int{f1, f2}, "- F1 #"+strconv.Itoa(f1)+": One", "- F2 #"+strconv.Itoa(f2)+": Two")
				if got := filingComments(f, "filed"); !slices.Equal(got, []string{want}) {
					t.Errorf("the records =\n%q\nwant\n%q", got, []string{want})
				}
			})
		}
	}
}

// Of two App issues naming one candidate, the one kept is logged as a
// warning, naming both. A follow-up both lists hold, the listing since the
// pass comment and the story's sub-issues, is one issue, so it's no twin
// of its own, and nothing is logged.
func TestFollowUpsFindTwinWarning(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.Capture).
	for _, tt := range []struct {
		name string
		more func(f *githubtest.Fake)
		want string // "" for no warning
	}{
		{"one issue in both lists", func(f *githubtest.Fake) {
			f.SetParent(f.AddIssue(app, "One, as filed", followUpBody(1, "v1", "F1"), "type:task", "priority:p3", "stage:intake"), 2)
		}, ""},
		{"two issues", func(f *githubtest.Fake) {
			f.AddIssue(app, "One, as filed", followUpBody(1, "v1", "F1"), "type:task", "priority:p3", "stage:intake")
			f.AddIssue(app, "One, filed again", followUpBody(1, "v1", "F1"), "type:task", "priority:p3", "stage:intake")
		}, "o/r: #3 and #4 are both the follow-up of candidate F1 of #1's pass in run v1, so #3 is the one kept"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := storyTask(func(t testing.TB, f *githubtest.Fake) {
				filingPassOf(f, "v1", candidateData(t, "One"))
				tt.more(f)
			})(t)
			stop := logtest.Capture(t, logr.W)
			err := filingPass(t, false)(f)
			logs := stop()
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(logs, "are both the follow-up"); got != (tt.want != "") || tt.want != "" && !strings.Contains(logs, tt.want) {
				t.Errorf("the warnings =\n%s\nwant %q", logs, tt.want)
			}
		})
	}
}

// A link GitHub refuses with a 422 is a failure no later pass gets past,
// as the followups state error, once: for a story with 100 sub-issues,
// GitHub's cap, and for a follow-up someone linked under another parent.
// The follow-up stays filed, gets no addendum, and no record is posted.
// The error names the follow-up and the story, and quotes nothing of
// GitHub's answer.
func TestFollowUpsStoryLinkRefused(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		more func(t testing.TB, f *githubtest.Fake)
	}{
		{"a story with 100 sub-issues", func(t testing.TB, f *githubtest.Fake) {
			for n := range 99 { // the task is the 100th
				f.LinkSubIssue(2, "o/other", n+1)
			}
		}},
		{"a follow-up under another parent", func(t testing.TB, f *githubtest.Fake) {
			found := f.AddIssue(app, "One, as filed", followUpBody(1, "v1", "F1"), "type:task", "priority:p3", "stage:intake")
			other := f.AddIssue("owner", "Another story", "Another.")
			f.SetParent(found, other)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var pass int64
			setup := storyTask(func(t testing.TB, f *githubtest.Fake) {
				pass = filingPassOf(f, "v1", candidateData(t, "One"))
				tt.more(t, f)
			})
			githubtest.Replay(t, setup, filingPass(t, false))

			f := run(t, setup, filingPass(t, false))
			if got, want := filingComments(f, "error"), []string{filingErr(pass, filingMove(t, f), "GitHub refused to link #3, the follow-up of candidate F1, under #2, its story")}; !slices.Equal(got, want) {
				t.Errorf("the state errors =\n%q\nwant\n%q", got, want)
			}
			if got := filingComments(f, "filed"); len(got) != 0 || len(storyComments(f)) != 0 || f.State().Issues[2].Parent == 2 {
				t.Errorf("the records = %q, the story's comments %q, #3 under #%d; want none, none, and not under the story",
					got, storyComments(f), f.State().Issues[2].Parent)
			}
		})
	}
}

// A held task files its follow-ups as any other does, as its pass came
// before the hold, and in a story links each and posts its addendum too,
// so the record stands. The task stays held.
func TestFollowUpsStoryHeldTask(t *testing.T) {
	t.Parallel()
	var pass int64
	f := storyTask(func(t testing.TB, f *githubtest.Fake) {
		pass = filingPassOf(f, "v1", candidateData(t, "One"))
		f.AddComment(1, "owner", "/hold")
	})(t)
	if err := filingPass(t, false)(f); err != nil {
		t.Fatal(err)
	}
	if got := pickStage(f, 1); got != "stage:held" {
		t.Fatalf("the task is at %s, want stage:held", got)
	}
	if st := f.State(); len(st.Issues) != 3 || st.Issues[2].Parent != 2 {
		t.Fatalf("the issues = %+v; want the follow-up under the story", st.Issues)
	}
	if got, want := storyComments(f), []string{storyAddendum(3, 1, filingLink(pass), "F1", "One")}; !slices.Equal(got, want) {
		t.Errorf("the story's comments =\n%q\nwant\n%q", got, want)
	}
	if got := filingComments(f, "filed"); len(got) != 1 {
		t.Errorf("the records = %q; want one", got)
	}
}

// A candidate's title over GitHub's 256 characters, which GitHub refuses
// with a 422 on every try, is cut short to fit, ending in "…", in the
// issue's title, the record and the addendum, so the pass is filed.
func TestFollowUpsLongTitle(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 300)
	short := strings.Repeat("é", 255) + "…"
	var pass int64
	f := storyTask(func(t testing.TB, f *githubtest.Fake) {
		pass = filingPassOf(f, "v1", candidateData(t, long))
	})(t)
	if err := filingPass(t, false)(f); err != nil {
		t.Fatal(err)
	}
	if got := f.State().Issues[2].Title; got != short {
		t.Errorf("the follow-up's title = %q (%d runes); want %q", got, len([]rune(got)), short)
	}
	if got, want := storyComments(f), []string{storyAddendum(3, 1, filingLink(pass), "F1", short)}; !slices.Equal(got, want) {
		t.Errorf("the story's comments =\n%q\nwant\n%q", got, want)
	}
	if got, want := filingComments(f, "filed"), []string{filingRecord(pass, "v1", []int{3}, "- F1 #3: "+short)}; !slices.Equal(got, want) {
		t.Errorf("the records =\n%q\nwant\n%q", got, want)
	}
}

// A task whose parent is in another repo files nothing, as filing under a
// story there isn't built (SPEC §14): this repo's issue of that number
// isn't its story. The visit makes no request.
func TestFollowUpsParentElsewhere(t *testing.T) {
	t.Parallel()
	f := filingTask(func(t testing.TB, f *githubtest.Fake) {
		filingPassOf(f, "v1", candidateData(t, "One"))
	})(t)
	st := filingStep(t, f, false, "booking")
	s, err := st.Client.Snapshot(context.Background(), "o", "r", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	s.Parent, s.ParentRepo = 1, "o/other"
	from, writes := len(f.Requests()), len(f.Writes())
	if err := st.FollowUpsVisit(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if got := f.Requests()[from:]; len(got) != 0 || len(f.Writes()) != writes {
		t.Errorf("the visit sent %+v; want no request", got)
	}
}

// storyFollowUp is followFiled with follow-up #1 under story #2, whose
// addendum for it, comment 1001, the App posted, then more.
func storyFollowUp(more func(t testing.TB, f *githubtest.Fake)) func(testing.TB) *githubtest.Fake {
	return followFiled(func(t testing.TB, f *githubtest.Fake) {
		storyAddendumOf(t, f, 1, 1001)
		more(t, f)
	})
}

// /track on a follow-up in a story is rejected, with the App's 👎 and one
// reply saying how to drop it, as for one with no parent, and its first
// move then takes it to ready.
func TestFollowUpStoryTrack(t *testing.T) {
	t.Parallel()
	o := newOrigin(t)
	setup := storyFollowUp(func(t testing.TB, f *githubtest.Fake) {
		if id := f.AddComment(1, "owner", "/track"); id != 1002 {
			t.Fatalf("/track's comment ID = %d, want 1002", id)
		}
	})
	githubtest.Replay(t, setup, followPass(t, o))

	f := run(t, setup, followPass(t, o))
	followState(t, f, []string{"priority:p3", "stage:ready"}, []string{"/track",
		"> /track\n\nI didn't apply this command: this is a follow-up, which `/track` doesn't admit: its first move puts it at `ready`. " +
			"Close it to drop it.\n\n<!-- issuedog:reply reason=rejected cmd=1002 -->", startMove(7, "F1", "run3")})
}

// A trusted 👍 on a follow-up's addendum, or on the follow-up, writes
// nothing and is never read: a follow-up in a story at intake gets its
// first move, keyed by its run, not by any 👍, and once at ready, a 👍
// on either changes nothing.
func TestFollowUpAddendumThumbIgnored(t *testing.T) {
	t.Parallel()
	f := storyFollowUp(func(t testing.TB, f *githubtest.Fake) { f.AddReaction(1001, "owner", "+1") })(t)
	d := newStepDaemon(t, f)
	iterate(t, d)
	followState(t, f, []string{"priority:p3", "stage:ready"}, []string{startMove(7, "F1", "run3")})
	writes := len(f.Writes())
	f.AddReaction(1001, "owner2", "+1")
	f.AddIssueReaction(1, "owner", "+1")
	iterate(t, d)
	if got := f.Writes()[writes:]; len(got) != 0 {
		t.Errorf("the 👍s wrote %+v, want nothing", got)
	}
	for _, r := range f.Requests() {
		if strings.HasSuffix(r.Path, "/reactions") && (r.Path == "/issues/1/reactions" || strings.HasPrefix(r.Path, "/issues/comments/1001/")) {
			t.Errorf("read %s, a follow-up's or its addendum's reactions; want none", r.Path)
		}
	}
}

// A whole run on the daemon main builds (rig.wireAsMain), with triage as
// its Unlabeled stage and every stage registered: a follow-up in a story,
// at planned, filed at intake before its first move was written, gets it
// on its first visit. At ready it waits for the pick as a task in the
// story does, unpicked, as the branch the pick cuts for its story gets no
// tip check, with no checks wired here: no run starts, of triage or any
// stage, and it stays at ready. A pass where nothing changed sends only
// conditional GETs answered 304, and no read of a 👍 on it or on its
// addendum.
func TestFollowUpStoryWaitsRun(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	story := fileAt(f, "planned", "A story.")
	f.SetType(story, "Story")
	fu := f.AddIssue(app, "Refuse a quote that expires mid-booking", followBody)
	f.SetType(fu, "task")
	f.AddLabel(fu, app, "priority:p3")
	f.AddLabel(fu, app, "stage:intake")
	f.SetParent(fu, story)
	addendum := f.AddComment(story, app, storyAddendum(fu, 7, "https://github.com/o/r/issues/7#issuecomment-1", "F1", "Refuse a quote that expires mid-booking"))
	f.AddReaction(addendum, "owner", "+1")
	g := newRig(t, f, newOrigin(t), t.TempDir())
	if err := os.WriteFile(g.path("claude", "claude"), []byte(wholeRunClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	g.wireAsMain(g.d.Config)
	for range 3 {
		iterate(t, g.d)
	}
	if got := pickStage(f, fu); got != "stage:ready" {
		t.Errorf("the follow-up is at %s; want stage:ready, by its first move", got)
	}
	if got := closingComments(f, fu, 0); !slices.Equal(got, []string{startMove(7, "F1", "run3")}) {
		t.Errorf("the follow-up's comments = %q; want its first move alone", got)
	}
	if n := g.runs(); n != 0 {
		t.Errorf("%d claude runs with the follow-up at ready; want none, as it's in a story", n)
	}
	if l := g.lease(); l.RunID != "" {
		t.Errorf("the lease = %+v; want none", l)
	}
	from := len(f.Requests())
	iterate(t, g.d)
	for _, r := range f.Requests()[from:] {
		if r.Method != http.MethodGet || !r.Conditional || r.Status != http.StatusNotModified || strings.HasSuffix(r.Path, "/reactions") {
			t.Errorf("a pass where nothing changed sent %+v; want only conditional GETs answered 304, none for reactions", r)
		}
	}
}

// The pass whose step 1 files the follow-ups in a story touches what it
// writes to: the task, the story, which gets a link or an addendum, and
// F1's follow-up, filed before, if it's found unlinked, as it gets its
// link. Work gets none of them that pass, though the story and F1's
// follow-up come after the task, and the next pass reads them again and
// gives them to Work. The story is touched whichever of the two it gets.
func TestFollowUpsStoryTouched(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		linked  bool // F1's follow-up is under the story already
		posted  bool // and its addendum is on the story already
		touched []int
	}{
		{"F1 unlinked, F2 filed", false, false, []int{1, 2, 3}},
		{"F1 linked, with no addendum", true, false, []int{1, 2}},
		{"F1 unlinked, with its addendum", false, true, []int{1, 2, 3}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := storyTask(func(t testing.TB, f *githubtest.Fake) {
				titles := []string{"One", "Two"}
				if tt.linked || tt.posted { // F1 alone, so the story gets only what F1 lacks
					titles = titles[:1]
				}
				pass := filingPassOf(f, "v1", candidateData(t, titles...))
				first := f.AddIssue(app, "One, as filed", followUpBody(1, "v1", "F1"), "type:task", "priority:p3", "stage:intake")
				if tt.linked {
					f.SetParent(first, 2)
				}
				if tt.posted {
					f.AddComment(2, app, storyAddendum(first, 1, filingLink(pass), "F1", "One"))
				}
			})(t)
			d := newDaemon(t, f, storyOrigin(t), nil)
			var worked [][]int
			d.Work = func(_ context.Context, ready []daemon.Ready) error {
				var ns []int
				for _, r := range ready {
					ns = append(ns, r.S.Number)
				}
				worked = append(worked, ns)
				return nil
			}
			iterate(t, d)
			if len(filingComments(f, "filed")) != 1 {
				t.Fatalf("the records = %q; want one", filingComments(f, "filed"))
			}
			iterate(t, d)
			if len(worked) != 2 {
				t.Fatalf("Work got %v; want two passes", worked)
			}
			for _, n := range tt.touched {
				if slices.Contains(worked[0], n) || !slices.Contains(worked[1], n) {
					t.Errorf("Work got %v; want no #%d on the filing's pass, and #%d on the next", worked, n, n)
				}
			}
		})
	}
}

// Someone else's comment on the story carrying the follow-up's addendum
// marker, posted after the pass, where the filing looks, doesn't stand in
// for the App's: the filing still posts the real addendum.
func TestFollowUpsStoryForgedAddendum(t *testing.T) {
	t.Parallel()
	const forged = "Already done.\n\n<!-- issuedog:addendum child=3 -->"
	var pass int64
	f := storyTask(func(t testing.TB, f *githubtest.Fake) {
		pass = filingPassOf(f, "v1", candidateData(t, "One"))
		f.AddComment(2, "owner", forged)
	})(t)
	if err := filingPass(t, false)(f); err != nil {
		t.Fatal(err)
	}
	want := []string{forged, storyAddendum(3, 1, filingLink(pass), "F1", "One")}
	if got := storyComments(f); !slices.Equal(got, want) {
		t.Errorf("the story's comments =\n%q\nwant the App's addendum after the forged one\n%q", got, want)
	}
}
