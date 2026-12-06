package daemon_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// The owner is mentioned on each item's own issue or PR (#1103, SPEC §9):
// a finished story says so in a comment of its own, and a PR waiting at
// pr-open gets the cc line in its body, each once.

// storyDonePass is a restart's first pass: a fresh daemon of o's on the
// fake, with the digest and assignment off, so its writes are the
// finished comment's alone.
func storyDonePass(t *testing.T, o *origin) func(*githubtest.Fake) error {
	return func(f *githubtest.Fake) error {
		return newDaemon(t, f, o, nil).Iterate(t.Context())
	}
}

// Replay passes for the finished comment of a story whose children have
// all closed, whatever write a crash comes at: one comment, and a pass
// after it, a restart's, posts nothing more.
func TestStoryDoneReplay(t *testing.T) {
	t.Parallel()
	o := digestNotifyOrigin(t)
	setup := doneReplayFake(0, nil)
	clean := setup(t)
	if err := storyDonePass(t, o)(clean); err != nil {
		t.Fatal(err)
	}
	if got, want := writesOf(clean), []string{"POST /issues/1/comments"}; !slices.Equal(got, want) {
		t.Errorf("the clean pass wrote %q; want %q", got, want)
	}
	doneFinished(t, clean, 1, "the clean pass")
	clean.ForgetWrites()
	if err := storyDonePass(t, o)(clean); err != nil {
		t.Fatal(err)
	}
	if got := writesOf(clean); len(got) != 0 {
		t.Errorf("a restart wrote %q; want nothing", got)
	}
	githubtest.Replay(t, setup, storyDonePass(t, o))
}

// A story with a child still open says nothing.
func TestStoryDoneChildOpen(t *testing.T) {
	t.Parallel()
	f := doneReplayFake(3, nil)(t)
	if err := storyDonePass(t, digestNotifyOrigin(t))(f); err != nil {
		t.Fatal(err)
	}
	if got := writesOf(f); len(got) != 0 {
		t.Errorf("with #3 open, the pass wrote %q; want nothing", got)
	}
}

// prCCPass is a restart's first pass: a fresh daemon of o's on the fake,
// with assignment on and the digest off.
func prCCPass(t *testing.T, o *origin) func(*githubtest.Fake) error {
	return func(f *githubtest.Fake) error {
		d := prItemDaemon(t, f, o)
		d.Digest = false
		return d.Iterate(t.Context())
	}
}

// Replay passes for the cc line of a PR waiting at pr-open, whatever write
// a crash comes at: its body gets the line once, beside notify's assign,
// and a pass after it, a restart's, writes nothing more.
func TestPRCCReplay(t *testing.T) {
	t.Parallel()
	o := prItemOrigin(t)
	setup := func(tb testing.TB) *githubtest.Fake { return prItemFake(tb, o) }
	clean := setup(t)
	if err := prCCPass(t, o)(clean); err != nil {
		t.Fatal(err)
	}
	if got, want := writesOf(clean), []string{"PATCH /issues/2", "POST /issues/2/assignees"}; !slices.Equal(got, want) {
		t.Errorf("the clean pass wrote %q; want %q", got, want)
	}
	if got, want := clean.State().PRs[0].Body, "Closes #1\n\nWhat changed.\n\ncc @"+digestRunOwner; got != want {
		t.Errorf("the PR's body =\n%s\nwant\n%s", got, want)
	}
	clean.ForgetWrites()
	if err := prCCPass(t, o)(clean); err != nil {
		t.Fatal(err)
	}
	if got := writesOf(clean); len(got) != 0 {
		t.Errorf("a restart wrote %q; want nothing", got)
	}
	githubtest.Replay(t, setup, prCCPass(t, o))
}

// A PR whose body has a cc line already isn't edited, whoever it names,
// and one with a mention defused, as in agent text, or in a fence, as
// agent text may keep it (#1177), isn't a cc line. A fence the body ends
// inside is closed before the cc line, so a pass after it edits nothing.
func TestPRCCKept(t *testing.T) {
	t.Parallel()
	o := prItemOrigin(t)
	for _, tc := range []struct {
		name, body string
		edited     bool
		closer     string // what closes a fence the body ends inside
	}{
		{"a cc line", "Closes #1\n\nWhat changed.\n\ncc @someone", false, ""},
		{"a defused mention", "Closes #1\n\ncc @\u200bsomeone", true, ""},
		{"a fenced cc line", "Closes #1\n\n```text\ncc @someone\n```", true, ""},
		{"a tilde-fenced cc line", "Closes #1\n\n~~~\ncc @someone\n~~~", true, ""},
		{"a cc line after a fence", "Closes #1\n\n```\ncode\n```\n\ncc @someone", false, ""},
		{"a cc line in a fence left open", "Closes #1\n\n````\ncc @someone\n```", true, "\n````"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := prItemFake(t, o)
			if _, err := f.Client(t).UpdatePullRequest(context.Background(), "o", "r", 2, nil, &tc.body, nil); err != nil {
				t.Fatal(err)
			}
			f.ForgetWrites()
			if err := prCCPass(t, o)(f); err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(writesOf(f), "PATCH /issues/2"); got != tc.edited {
				t.Errorf("the PR's body was edited %t, with writes %q; want %t", got, writesOf(f), tc.edited)
			}
			want := tc.body
			if tc.edited {
				want += tc.closer + "\n\ncc @" + digestRunOwner
			}
			if got := f.State().PRs[0].Body; got != want {
				t.Errorf("the PR's body =\n%s\nwant\n%s", got, want)
			}
			f.ForgetWrites()
			if err := prCCPass(t, o)(f); err != nil {
				t.Fatal(err)
			}
			if got := writesOf(f); slices.Contains(got, "PATCH /issues/2") {
				t.Errorf("a pass after it wrote %q; want no edit of the PR's body", got)
			}
		})
	}
}

// A PR body edited after the poll listed it, before the cc line's write,
// keeps the edit under the line (#1176): the edit lands on the pass's
// first request to PR 2, which is the body's read just before the write.
func TestPRCCEditAfterPoll(t *testing.T) {
	t.Parallel()
	o := prItemOrigin(t)
	f := prItemFake(t, o)
	edited := "Closes #1\n\nWhat changed, edited."
	f.BeforeRequest(func(r githubtest.Request) bool {
		return r.Path == "/issues/2" && (r.Method == http.MethodGet || r.Method == http.MethodPatch)
	}, func() {
		if _, err := f.Client(t).UpdatePullRequest(context.Background(), "o", "r", 2, nil, &edited, nil); err != nil {
			t.Error(err)
		}
	})
	if err := prCCPass(t, o)(f); err != nil {
		t.Fatal(err)
	}
	if got, want := f.State().PRs[0].Body, edited+"\n\ncc @"+digestRunOwner; got != want {
		t.Errorf("the PR's body =\n%s\nwant\n%s", got, want)
	}
}

// A PR body given a cc line after the poll listed it, before the cc line's
// write, isn't written: the read just before the write finds the line.
func TestPRCCLineAfterPoll(t *testing.T) {
	t.Parallel()
	o := prItemOrigin(t)
	f := prItemFake(t, o)
	edited := "Closes #1\n\nWhat changed.\n\ncc @someone"
	f.BeforeRequest(func(r githubtest.Request) bool {
		return r.Path == "/issues/2" && (r.Method == http.MethodGet || r.Method == http.MethodPatch)
	}, func() {
		if _, err := f.Client(t).UpdatePullRequest(context.Background(), "o", "r", 2, nil, &edited, nil); err != nil {
			t.Error(err)
		}
	})
	if err := prCCPass(t, o)(f); err != nil {
		t.Fatal(err)
	}
	if got := f.State().PRs[0].Body; got != edited {
		t.Errorf("the PR's body =\n%s\nwant\n%s", got, edited)
	}
}

// A PR body edited after the poll listed it to end inside a fence gets
// that fence closed before the cc line, as the read just before the write
// answers it, not the polled body (#1176, #1177).
func TestPRCCOpenFenceAfterPoll(t *testing.T) {
	t.Parallel()
	o := prItemOrigin(t)
	f := prItemFake(t, o)
	edited := "Closes #1\n\n```text\ncode"
	f.BeforeRequest(func(r githubtest.Request) bool {
		return r.Path == "/issues/2" && (r.Method == http.MethodGet || r.Method == http.MethodPatch)
	}, func() {
		if _, err := f.Client(t).UpdatePullRequest(context.Background(), "o", "r", 2, nil, &edited, nil); err != nil {
			t.Error(err)
		}
	})
	if err := prCCPass(t, o)(f); err != nil {
		t.Fatal(err)
	}
	if got, want := f.State().PRs[0].Body, edited+"\n```\n\ncc @"+digestRunOwner; got != want {
		t.Errorf("the PR's body =\n%s\nwant\n%s", got, want)
	}
}
