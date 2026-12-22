package ghforge

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/is"
)

// newRepos reaches other repos from the fake's own, acme/app, which the
// tests reach as the other repo too: the fake serves no other.
func newRepos(t *testing.T) (*githubtest.Fake, *Repos) {
	t.Helper()
	gh := githubtest.New(t, "acme/app", "issuedog")
	return gh, &Repos{Client: gh.Client(t), Owner: "acme", Repo: "app", AppSlug: "issuedog"}
}

// count is how many of the fake's requests so far match.
func count(gh *githubtest.Fake, match func(githubtest.Request) bool) int {
	n := 0
	for _, r := range gh.Requests() {
		if match(r) {
			n++
		}
	}
	return n
}

func lookup(r githubtest.Request) bool { return strings.HasSuffix(r.Path, "/installation") }

func mint(r githubtest.Request) bool {
	return r.Method == http.MethodPost && r.Path == "/app/installations/1/access_tokens"
}

// Installed asks GitHub's repository-installation lookup every time: a
// repo the App is installed on is, one it isn't on is not, with no error,
// and a name that isn't owner/name is an error.
func TestReposInstalled(t *testing.T) {
	ctx := context.Background()
	gh, r := newRepos(t)
	ok, err := r.Installed(ctx, "Acme/App")
	is.NoErr(t, err)
	is.True(t, ok)
	ok, err = r.Installed(ctx, "acme/other")
	is.NoErr(t, err)
	is.False(t, ok, "a repo with no installation")
	_, err = r.Installed(ctx, "acme")
	is.Err(t, err, "not owner/name")
	_, err = r.Installed(ctx, "acme/app/x")
	is.Err(t, err, "not owner/name")
	is.Equal(t, 2, count(gh, lookup))
	_, err = r.Installed(ctx, "acme/app")
	is.NoErr(t, err)
	is.Equal(t, 3, count(gh, lookup), "asked again, not kept")
	is.Equal(t, 0, count(gh, mint), "a lookup mints no token")
}

// File files the issue as the App through the repo's installation, and
// Filed lists the App's issues there whose body holds the marker, open and
// closed, leaving out a human's issue with the marker and the App's
// without it. The installation is looked up once, and its client, which
// mints one token, is kept.
func TestReposFileAndFiled(t *testing.T) {
	ctx := context.Background()
	gh, r := newRepos(t)
	const marker = "<!-- issuedog:filed from=acme/source -->"
	gh.AddIssue("olga", "Copied", "Words.\n"+marker)
	first, err := r.File(ctx, "acme/app", "Sign in", "Users sign in.\n"+marker)
	is.NoErr(t, err)
	second, err := r.File(ctx, "acme/app", "Sign out", "Users sign out.\n"+marker)
	is.NoErr(t, err)
	_, err = r.File(ctx, "acme/app", "Unmarked", "No marker here.")
	is.NoErr(t, err)
	gh.Close(second)

	filed, err := r.Filed(ctx, "acme/app", marker)
	is.NoErr(t, err)
	is.Equal(t, []forge.Filed{{Number: first, Title: "Sign in", State: forge.StateOpen}, {Number: second, Title: "Sign out", State: forge.StateCompleted}}, filed)
	for _, req := range gh.Requests() {
		if req.Method == http.MethodGet && req.Path == "/issues" {
			is.Contains(t, req.Query, "creator=issuedog%5Bbot%5D")
			is.Contains(t, req.Query, "state=all")
		}
	}
	is.Equal(t, 1, count(gh, lookup), "the installation is looked up once")
	is.Equal(t, 1, count(gh, mint), "one client, one token")

	_, err = r.File(ctx, "acme/other", "Sign in", "x")
	is.Err(t, err, "acme/other", "isn't installed")
	_, err = r.Filed(ctx, "acme/other", marker)
	is.Err(t, err, "acme/other", "isn't installed")
}

// State tells apart open, closed as completed, closed as not planned (a
// duplicate too), gone for GitHub's 404 or 410, and moved for an issue
// GitHub answers from another repo. Any other failure is an error.
func TestReposState(t *testing.T) {
	ctx := context.Background()
	gh, r := newRepos(t)
	open := gh.AddIssue("olga", "Open", "")
	done := gh.AddIssue("olga", "Done", "")
	dropped := gh.AddIssue("olga", "Dropped", "")
	dupe := gh.AddIssue("olga", "Dupe", "")
	moved := gh.AddIssue("olga", "Moved", "")
	vanished := gh.AddIssue("olga", "Vanished", "")
	deleted := gh.AddIssue("olga", "Deleted", "")
	gh.Close(done)
	gh.CloseAs(dropped, "olga", "not_planned")
	gh.CloseAs(dupe, "olga", "duplicate")
	gh.Transfer(moved, "acme/elsewhere")
	gh.DeleteIssue()
	gh.AnswerOnce(func(req githubtest.Request) bool { return req.Path == "/issues/"+strconv.Itoa(vanished) }, http.StatusGone)

	for number, want := range map[int]forge.IssueState{
		open: forge.StateOpen, done: forge.StateCompleted, dropped: forge.StateNotPlanned, dupe: forge.StateNotPlanned,
		moved: forge.StateMoved, vanished: forge.StateGone, deleted: forge.StateGone,
	} {
		got, err := r.State(ctx, "acme/app", number)
		is.NoErr(t, err, "#%d", number)
		is.Equal(t, want, got, "#%d", number)
	}

	gh.AnswerOnce(func(req githubtest.Request) bool { return req.Path == "/issues/"+strconv.Itoa(open) }, http.StatusForbidden)
	_, err := r.State(ctx, "acme/app", open)
	is.Err(t, err, "read acme/app#1")
	_, err = r.State(ctx, "acme/other", 1)
	is.Err(t, err, "isn't installed")
}

// MovedTo names the repo a transferred issue is in now, from the issue
// GitHub answers with, and is empty for one that wasn't moved.
func TestReposMovedTo(t *testing.T) {
	ctx := context.Background()
	gh, r := newRepos(t)
	moved := gh.AddIssue("olga", "Moved", "")
	stayed := gh.AddIssue("olga", "Stayed", "")
	gh.Transfer(moved, "acme/elsewhere")

	to, err := r.MovedTo(ctx, "acme/app", moved)
	is.NoErr(t, err)
	is.Equal(t, "acme/elsewhere", to)
	to, err = r.MovedTo(ctx, "acme/app", stayed)
	is.NoErr(t, err)
	is.Equal(t, "", to)
	_, err = r.MovedTo(ctx, "acme/other", 1)
	is.Err(t, err, "isn't installed")
}

// BlockBy links the daemon's issue to the other repo's by the ID read
// through that repo's installation, written through the daemon's client.
// A link the issue has already is no error and writes nothing. A link
// into a repo the App isn't installed on, and one GitHub answers with a
// 4xx, match ErrBlockRefused.
func TestReposBlockBy(t *testing.T) {
	ctx := context.Background()
	gh, r := newRepos(t)
	local := gh.AddIssue("olga", "Local", "")
	other := gh.AddIssue("olga", "Local too", "")
	filed, err := r.File(ctx, "acme/app", "Filed", "x")
	is.NoErr(t, err)

	is.NoErr(t, r.BlockBy(ctx, local, "acme/app", filed))
	blockers, err := r.Client.Blockers(ctx, "acme", "app", local)
	is.NoErr(t, err)
	is.Equal(t, 1, len(blockers))
	is.Equal(t, filed, blockers[0].Number)
	writes := len(gh.Writes())
	is.NoErr(t, r.BlockBy(ctx, local, "Acme/App", filed), "a link that exists is no error")
	is.Equal(t, writes, len(gh.Writes()), "and writes nothing")

	err = r.BlockBy(ctx, local, "acme/other", 3)
	is.ErrIs(t, err, forge.ErrBlockRefused)
	is.Err(t, err, "acme/other#3")

	gh.AnswerOnce(func(req githubtest.Request) bool {
		return req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/dependencies/blocked_by")
	}, http.StatusUnprocessableEntity)
	is.ErrIs(t, r.BlockBy(ctx, other, "acme/app", filed), forge.ErrBlockRefused)
	gh.AnswerOnce(func(req githubtest.Request) bool {
		return req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/dependencies/blocked_by")
	}, http.StatusInternalServerError)
	err = r.BlockBy(ctx, other, "acme/app", filed)
	is.True(t, err != nil, "a 500 fails")
	is.False(t, errors.Is(err, forge.ErrBlockRefused), "a 500 isn't a refusal: %v", err)
}

// UnblockBy removes the link to the other repo's issue by the ID its
// listing gives, through the daemon's client, and leaves the issue's other
// blockers alone. One that is gone is no error and writes nothing, and so
// is the same number in another repo.
func TestReposUnblockBy(t *testing.T) {
	ctx := context.Background()
	gh, r := newRepos(t)
	local := gh.AddIssue("olga", "Local", "")
	keep := gh.AddIssue("olga", "Kept", "")
	filed, err := r.File(ctx, "acme/app", "Filed", "x")
	is.NoErr(t, err)
	is.NoErr(t, r.BlockBy(ctx, local, "acme/app", filed))
	gh.SetBlockedBy(local, keep)

	writes := len(gh.Writes())
	is.NoErr(t, r.UnblockBy(ctx, local, "acme/lib", filed), "not a blocker of that repo")
	is.Equal(t, writes, len(gh.Writes()))
	is.NoErr(t, r.UnblockBy(ctx, local, "Acme/App", filed))
	blockers, err := r.Client.Blockers(ctx, "acme", "app", local)
	is.NoErr(t, err)
	is.Equal(t, []github.Blocker{{Number: keep}}, blockers)
	writes = len(gh.Writes())
	is.NoErr(t, r.UnblockBy(ctx, local, "acme/app", filed), "a link that is gone is no error")
	is.Equal(t, writes, len(gh.Writes()), "and writes nothing")
	is.Err(t, r.UnblockBy(ctx, local, "acme", filed), "not owner/name")
}
