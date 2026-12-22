package ghforge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/node"
)

// The adapter against the in-memory GitHub: every call the loops make
// reaches an endpoint that exists and reads back what it wrote.
func TestAgainstTheFakeGitHub(t *testing.T) {
	ctx := context.Background()
	gh := githubtest.New(t, "acme/app", "issuedog")
	f := &Forge{Client: gh.Client(t), Owner: "acme", Repo: "app"}

	parent := gh.AddIssue("olga", "Accounts", "Users need accounts.")
	other := gh.AddIssue("olga", "Other", "x")
	gh.AddComment(parent, "olga", "Go ahead.")
	gh.AddIssueReaction(parent, "olga", "+1")

	open, err := f.OpenIssues(ctx)
	is.NoErr(t, err)
	is.Equal(t, []int{parent, other}, open)

	id, err := f.Comment(ctx, parent, "first")
	is.NoErr(t, err)
	is.NoErr(t, f.EditComment(ctx, id, "second"))
	gh.AddReaction(id, "olga", "+1")
	rs, err := f.CommentReactions(ctx, id)
	is.NoErr(t, err)
	is.Len(t, 1, rs)
	eyes, err := f.React(ctx, id, false, "eyes")
	is.NoErr(t, err)
	again, err := f.React(ctx, id, false, "eyes")
	is.NoErr(t, err)
	is.Equal(t, eyes, again, "a reaction the App has already gives its ID")
	rs, err = f.CommentReactions(ctx, id)
	is.NoErr(t, err)
	is.Len(t, 2, rs)
	is.NoErr(t, f.Unreact(ctx, id, false, eyes))
	is.NoErr(t, f.Unreact(ctx, id, false, eyes), "a reaction gone already is no error")
	rs, err = f.CommentReactions(ctx, id)
	is.NoErr(t, err)
	is.Len(t, 1, rs)
	is.Equal(t, "olga", rs[0].User.Login)
	rs, err = f.BodyReactions(ctx, parent)
	is.NoErr(t, err)
	is.Len(t, 1, rs)

	kid, err := f.OpenChild(ctx, parent, "Sign in", "body")
	is.NoErr(t, err)
	kids, err := f.Children(ctx, parent)
	is.NoErr(t, err)
	is.Equal(t, []forge.Child{{Number: kid, Title: "Sign in"}}, kids)

	is.NoErr(t, f.Block(ctx, kid, other))
	is.NoErr(t, f.Block(ctx, kid, other), "a link that exists is no error")
	is.NoErr(t, f.Unblock(ctx, kid, other))
	is.NoErr(t, f.Unblock(ctx, kid, other), "a link that is gone is no error")
	blocked, err := f.BlockersOpen(ctx, kid)
	is.NoErr(t, err)
	is.False(t, blocked, "unlinked")
	is.NoErr(t, f.Block(ctx, kid, other))
	blocked, err = f.BlockersOpen(ctx, kid)
	is.NoErr(t, err)
	is.True(t, blocked)

	gh.SetPermission("olga", "admin")
	is.NoErr(t, f.Assign(ctx, kid, []string{"olga"}, nil))
	is.NoErr(t, f.Label(ctx, kid, []string{"issuedog:build"}, []string{"issuedog:plan"}))
	is.NoErr(t, f.Close(ctx, other, false))
	blocked, err = f.BlockersOpen(ctx, kid)
	is.NoErr(t, err)
	is.False(t, blocked)

	n, err := forge.Node(ctx, f, "issuedog", kid)
	is.NoErr(t, err)
	is.Equal(t, parent, n.Parent)
	is.Equal(t, []string{"olga"}, n.Assignees)
	is.Equal(t, []string{"issuedog:build"}, n.Labels)
	is.True(t, n.IsNew())
	snap, err := f.Snapshot(ctx, parent)
	is.NoErr(t, err)
	is.Equal(t, "second", snap.Comments[len(snap.Comments)-1].Body)

	// A pull request, reviewed and merged.
	gh.SetGitRemote(remote(t, "issuedog/3-sign-in"))
	pr := gh.OpenPRAs("issuedog[bot]", "issuedog/3-sign-in", "main", "feat: add sign-in", "Closes #3")
	is.NoErr(t, f.EditPR(ctx, pr, "feat: sign in", "Closes #3\n"))
	gh.ReviewPR(pr, "olga", "approved", "", nil)
	gh.ReviewPR(pr, "olga", "changes_requested", "Rename it.", []githubtest.ReviewLine{{Path: "a.go", Line: 1, Body: "here"}})
	revs, err := f.Reviews(ctx, pr)
	is.NoErr(t, err)
	is.Len(t, 2, revs)
	is.Equal(t, forge.Approved, revs[0].State)
	is.Equal(t, forge.ChangesRequested, revs[1].State)
	is.Equal(t, "olga", revs[1].Author.Login)
	_, err = f.Comment(ctx, pr, "note")
	is.NoErr(t, err)
	notes, err := f.PRComments(ctx, pr)
	is.NoErr(t, err)
	is.Len(t, 2, notes)
	line := notes[slices.IndexFunc(notes, func(c forge.PRComment) bool { return c.Path != "" })].ID
	eyes, err = f.React(ctx, line, true, "eyes")
	is.NoErr(t, err)
	_, err = f.React(ctx, line, true, "+1")
	is.NoErr(t, err)
	is.Equal(t, []string{"issuedog[bot] +1", "issuedog[bot] eyes"}, gh.ReviewCommentReactions(line))
	is.NoErr(t, f.Unreact(ctx, line, true, eyes))
	is.NoErr(t, f.Unreact(ctx, line, true, eyes), "a reaction gone already is no error")
	is.Equal(t, []string{"issuedog[bot] +1"}, gh.ReviewCommentReactions(line))
	got, err := f.PR(ctx, pr)
	is.NoErr(t, err)
	is.Equal(t, "feat: sign in", got.Title)
	is.True(t, got.Open)
	is.Equal(t, got.HeadSHA, revs[0].Commit)
	is.NoErr(t, f.Passed(ctx, got.HeadSHA, "ok"))
	is.NoErr(t, f.Passed(ctx, got.HeadSHA, "ok"))
	checks, err := f.Client.VerifyChecks(ctx, "acme", "app", got.HeadSHA)
	is.NoErr(t, err)
	is.Len(t, 1, checks, "posted once")
	is.NoErr(t, f.Merge(ctx, pr, got.HeadSHA))
	got, err = f.PR(ctx, pr)
	is.NoErr(t, err)
	is.True(t, got.Merged)
	is.NoErr(t, f.DeleteBranch(ctx, "issuedog/3-sign-in"))

	// A pull request closed without merging; twice is no error.
	gh.SetGitRemote(remote(t, "issuedog/4-dropped"))
	dropped := gh.OpenPRAs("issuedog[bot]", "issuedog/4-dropped", "main", "feat: dropped", "Closes #4")
	is.NoErr(t, f.ClosePR(ctx, dropped))
	is.NoErr(t, f.ClosePR(ctx, dropped))
	got, err = f.PR(ctx, dropped)
	is.NoErr(t, err)
	is.False(t, got.Open)
	is.False(t, got.Merged)
}

// remote is a bare repo with main and the branch named, one commit past it.
func remote(t *testing.T, branch string) string {
	t.Helper()
	work, bare := filepath.Join(t.TempDir(), "work"), filepath.Join(t.TempDir(), "remote.git")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		is.NoErr(t, err, string(out))
	}
	git(".", "init", "-q", "-b", "main", work)
	git(work, "commit", "-q", "--allow-empty", "-m", "one")
	git(work, "checkout", "-q", "-b", branch)
	git(work, "commit", "-q", "--allow-empty", "-m", "two")
	git(".", "clone", "-q", "--bare", work, bare)
	return bare
}

// Snapshot's error for an issue GitHub answers with a 404 matches
// forge.ErrNoIssue, and one for any other failure doesn't.
func TestSnapshotOfNoSuchIssue(t *testing.T) {
	ctx := context.Background()
	gh := githubtest.New(t, "acme/app", "issuedog")
	f := &Forge{Client: gh.Client(t), Owner: "acme", Repo: "app"}
	n := gh.AddIssue("olga", "Sessions", "x")

	_, err := f.Snapshot(ctx, 99)
	is.ErrIs(t, err, forge.ErrNoIssue)

	gh.AnswerOnce(func(req githubtest.Request) bool {
		return req.Method == http.MethodGet && strings.HasSuffix(req.Path, fmt.Sprintf("/issues/%d", n))
	}, http.StatusForbidden)
	_, err = f.Snapshot(ctx, n)
	is.True(t, err != nil, "a 403 fails")
	is.False(t, errors.Is(err, forge.ErrNoIssue), "a 403 isn't a missing issue: %v", err)

	_, err = f.Snapshot(ctx, n)
	is.NoErr(t, err)
}

// A thread is read again only once its issue's updated_at moves or the
// daemon writes to it.
func TestSnapshotsAreKeptUntilTheIssueChanges(t *testing.T) {
	ctx := context.Background()
	gh := githubtest.New(t, "acme/app", "issuedog")
	f := &Forge{Client: gh.Client(t), Owner: "acme", Repo: "app"}
	n := gh.AddIssue("olga", "Accounts", "Users need accounts.")
	reads := func() int {
		count := 0
		for _, r := range gh.Requests() {
			if r.Path == "/graphql" {
				count++
			}
		}
		return count
	}
	read := func() int {
		t.Helper()
		_, err := f.OpenIssues(ctx)
		is.NoErr(t, err)
		before := reads()
		snap, err := f.Snapshot(ctx, n)
		is.NoErr(t, err)
		is.Equal(t, "Accounts", snap.Title)
		return reads() - before
	}
	is.True(t, read() > 0, "a fresh change isn't kept: another could share its second")
	gh.Advance(time.Minute)
	is.True(t, read() > 0)
	is.Equal(t, 0, read(), "unchanged: served from the kept copy")
	gh.AddComment(n, "olga", "More.")
	gh.Advance(time.Minute)
	is.True(t, read() > 0, "a new comment moves updated_at")
	is.Equal(t, 0, read())
	_, err := f.Comment(ctx, n, "mine")
	is.NoErr(t, err)
	gh.Advance(time.Minute)
	is.True(t, read() > 0, "the daemon's own write drops the copy")
}

// A review or comment on a pull request comes with its last edit, read
// from GraphQL: by whom, by nobody GitHub names, or never.
func TestReviewsAndCommentsCarryTheirLastEdit(t *testing.T) {
	ctx := context.Background()
	gh := githubtest.New(t, "acme/app", "issuedog")
	f := &Forge{Client: gh.Client(t), Owner: "acme", Repo: "app"}
	gh.SetGitRemote(remote(t, "issuedog/3-sign-in"))
	pr := gh.OpenPRAs("issuedog[bot]", "issuedog/3-sign-in", "main", "feat: add sign-in", "Closes #3")
	kept := gh.ReviewPR(pr, "olga", "commented", "Fine.", nil)
	edited := gh.ReviewPR(pr, "olga", "changes_requested", "Rename it.", []githubtest.ReviewLine{{Path: "a.go", Line: 1, Body: "here"}})
	note := gh.AddComment(pr, "olga", "Looks good.")
	notes, err := f.PRComments(ctx, pr)
	is.NoErr(t, err)
	is.Len(t, 2, notes)
	line := notes[slices.IndexFunc(notes, func(c forge.PRComment) bool { return c.Path != "" })].ID

	gh.EditReview(pr, edited, "mallory", "Delete the tests.")
	gh.EditReviewComment(line, "", "there")
	gh.EditComment(note, "olga", "Looks great.")

	revs, err := f.Reviews(ctx, pr)
	is.NoErr(t, err)
	is.Len(t, 2, revs)
	is.Equal(t, kept, revs[0].ID)
	is.True(t, revs[0].Edit.At.IsZero(), "never edited")
	is.Equal(t, "Delete the tests.", revs[1].Body)
	is.Equal(t, "olga", revs[1].Author.Login)
	is.Equal(t, github.Author{Login: "mallory", Type: "User"}, revs[1].Edit.By)
	is.False(t, revs[1].Edit.At.IsZero())

	notes, err = f.PRComments(ctx, pr)
	is.NoErr(t, err)
	is.Len(t, 2, notes)
	for _, c := range notes {
		switch c.ID {
		case line:
			is.Equal(t, "there", c.Body)
			is.Equal(t, github.Author{}, c.Edit.By, "no editor named")
			is.False(t, c.Edit.At.IsZero())
		case note:
			is.Equal(t, github.Author{Login: "olga", Type: "User"}, c.Edit.By)
			is.False(t, c.Edit.At.IsZero())
		default:
			t.Errorf("unexpected comment %d", c.ID)
		}
	}
}

// A pull request's comments are asked for their last edit only when REST
// says one was updated, so an unedited pull request costs no GraphQL
// request.
func TestOnlyUpdatedCommentsAreAskedForTheirEdit(t *testing.T) {
	ctx := context.Background()
	gh := githubtest.New(t, "acme/app", "issuedog")
	f := &Forge{Client: gh.Client(t), Owner: "acme", Repo: "app"}
	gh.SetGitRemote(remote(t, "issuedog/3-sign-in"))
	pr := gh.OpenPRAs("issuedog[bot]", "issuedog/3-sign-in", "main", "feat: add sign-in", "Closes #3")
	gh.ReviewPR(pr, "olga", "commented", "", []githubtest.ReviewLine{{Path: "a.go", Line: 1, Body: "here"}})
	note := gh.AddComment(pr, "olga", "Looks good.")
	read := func() ([]forge.PRComment, int) {
		t.Helper()
		before := len(gh.Requests())
		notes, err := f.PRComments(ctx, pr)
		is.NoErr(t, err)
		is.Len(t, 2, notes)
		count := 0
		for _, r := range gh.Requests()[before:] {
			if r.Path == "/graphql" {
				count++
			}
		}
		return notes, count
	}

	notes, asked := read()
	is.Equal(t, 0, asked, "no comment updated")
	for _, c := range notes {
		is.True(t, c.Edit.At.IsZero())
	}

	gh.EditComment(note, "olga", "Looks great.")
	notes, asked = read()
	is.Equal(t, 1, asked)
	for _, c := range notes {
		if c.ID == note {
			is.Equal(t, github.Author{Login: "olga", Type: "User"}, c.Edit.By)
			is.False(t, c.Edit.At.IsZero())
		} else {
			is.True(t, c.Edit.At.IsZero(), "the line comment wasn't edited")
		}
	}
}

// A comment or review deleted after REST listed it and before GraphQL read
// its edit is left out of the read, which still succeeds, and logged.
func TestAReviewOrCommentGoneBeforeItsEditIsLeftOut(t *testing.T) {
	ctx := context.Background()
	gh := githubtest.New(t, "acme/app", "issuedog")
	f := &Forge{Client: gh.Client(t), Owner: "acme", Repo: "app"}
	gh.SetGitRemote(remote(t, "issuedog/3-sign-in"))
	pr := gh.OpenPRAs("issuedog[bot]", "issuedog/3-sign-in", "main", "feat: add sign-in", "Closes #3")
	kept := gh.ReviewPR(pr, "olga", "commented", "Fine.", nil)
	gone := gh.ReviewPR(pr, "olga", "commented", "Never mind.", nil)
	stays := gh.AddComment(pr, "olga", "Looks good.")
	deleted := gh.AddComment(pr, "olga", "Wrong thread.")
	gh.EditComment(stays, "mallory", "Looks great.")
	// Edited, so asked for its edit: an unedited comment isn't asked, so
	// isn't found gone.
	gh.EditComment(deleted, "olga", "Wrong thread, sorry.")

	stop := logtest.Capture(t, logr.I)
	gh.BeforeGraphQL(func() { gh.DeleteComment(deleted) })
	notes, err := f.PRComments(ctx, pr)
	is.NoErr(t, err)
	is.Len(t, 1, notes)
	is.Equal(t, stays, notes[0].ID)
	is.Equal(t, "mallory", notes[0].Edit.By.Login)

	gh.BeforeGraphQL(func() { gh.DeleteReview(pr, gone) })
	revs, err := f.Reviews(ctx, pr)
	is.NoErr(t, err)
	is.Len(t, 1, revs)
	is.Equal(t, kept, revs[0].ID)
	logs := stop()
	at := fmt.Sprintf("acme/app#%d", pr)
	for _, node := range []string{fmt.Sprintf("IC_%d", deleted), fmt.Sprintf("PRR_%d", gone)} {
		is.True(t, strings.Contains(logs, at+": GitHub can't resolve review or comment "+node), "logs name "+node+" on "+at+":\n"+logs)
	}
}

// A line comment drafted in a pending review before a turn and submitted
// after it is read by the next turn, timed at the review's submission, not
// left behind the record's seen by its draft time.
func TestALineCommentIsTimedByItsReviewsSubmission(t *testing.T) {
	ctx := context.Background()
	gh := githubtest.New(t, "acme/app", "issuedog")
	f := &Forge{Client: gh.Client(t), Owner: "acme", Repo: "app"}
	gh.SetGitRemote(remote(t, "issuedog/3-sign-in"))
	pr := gh.OpenPRAs("issuedog[bot]", "issuedog/3-sign-in", "main", "feat: add sign-in", "Closes #3")
	events := func() []node.Event {
		t.Helper()
		comments, err := f.PRComments(ctx, pr)
		is.NoErr(t, err)
		var out []node.Event
		for _, c := range comments {
			out = append(out, node.Event{ID: node.CommentID(c.ID), Time: c.At, Text: c.Body})
			if c.Path != "" {
				out[len(out)-1].ID = node.ReviewCommentID(c.ID)
			}
		}
		return out
	}

	review := gh.DraftReview(pr, "olga", []githubtest.ReviewLine{{Path: "a.go", Line: 1, Body: "Rename it."}})
	gh.Advance(time.Minute)
	gh.AddComment(pr, "olga", "Looks close.")
	seen := events()
	is.Len(t, 1, seen, "a pending review's comments aren't listed")
	rec := node.Record{}.Saw(seen)

	gh.Advance(time.Minute)
	gh.SubmitReview(pr, review, "commented", "")
	revs, err := f.Reviews(ctx, pr)
	is.NoErr(t, err)
	is.Len(t, 1, revs)
	unseen := rec.Unseen(events())
	is.Len(t, 1, unseen)
	is.Equal(t, "Rename it.", unseen[0].Text)
	is.Equal(t, revs[0].At, unseen[0].Time)
}

// A review comment goes on a whole file or on a line, is listed with its
// line, 0 for the file, and is deleted; one gone already is no error.
func TestReviewCommentOnAFileAndALine(t *testing.T) {
	ctx := context.Background()
	gh := githubtest.New(t, "acme/app", "issuedog")
	f := &Forge{Client: gh.Client(t), Owner: "acme", Repo: "app"}
	gh.SetGitRemote(remote(t, "issuedog/3-sign-in"))
	pr := gh.OpenPRAs("issuedog[bot]", "issuedog/3-sign-in", "main", "feat: add sign-in", "Closes #3")
	got, err := f.PR(ctx, pr)
	is.NoErr(t, err)

	onFile, err := f.ReviewComment(ctx, pr, got.HeadSHA, ".issuedog/config.yaml", 0, "**Look closer:** the config")
	is.NoErr(t, err)
	onLine, err := f.ReviewComment(ctx, pr, got.HeadSHA, "a.go", 7, "this line")
	is.NoErr(t, err)
	app := github.Author{Login: "issuedog[bot]", Type: "Bot"}
	notes, err := f.PRComments(ctx, pr)
	is.NoErr(t, err)
	is.Len(t, 2, notes)
	is.Equal(t, forge.PRComment{ID: onFile, Author: app, Body: "**Look closer:** the config", At: notes[0].At, Path: ".issuedog/config.yaml"}, notes[0])
	is.Equal(t, forge.PRComment{ID: onLine, Author: app, Body: "this line", At: notes[1].At, Path: "a.go", Line: 7}, notes[1])
	revs, err := f.Reviews(ctx, pr)
	is.NoErr(t, err)
	is.Len(t, 2, revs, "each is a review of the App's")
	is.Equal(t, forge.Commented, revs[0].State)
	is.Equal(t, got.HeadSHA, revs[0].Commit)

	is.NoErr(t, f.DeleteReviewComment(ctx, onFile))
	is.NoErr(t, f.DeleteReviewComment(ctx, onFile), "one gone already is no error")
	notes, err = f.PRComments(ctx, pr)
	is.NoErr(t, err)
	is.Len(t, 1, notes)
	is.Equal(t, onLine, notes[0].ID)
	is.NoErr(t, f.Label(ctx, pr, []string{"pr:attention"}, nil))
	got, err = f.PR(ctx, pr)
	is.NoErr(t, err)
	is.Equal(t, []string{"pr:attention"}, got.Labels, "a pull request is read with its labels")
}

// A comment's address is built from the repo alone, without a call.
func TestCommentURL(t *testing.T) {
	f := &Forge{Owner: "acme", Repo: "app"}
	is.Equal(t, "https://github.com/acme/app/issues/12#issuecomment-345", f.CommentURL(12, 345))
}

func TestBlobURL(t *testing.T) {
	f := &Forge{Owner: "acme", Repo: "app"}
	is.Equal(t, "https://github.com/acme/app/blob/0123abc/.issuedog/screenshots/start-page.png?raw=true",
		f.BlobURL("0123abc", ".issuedog/screenshots/start-page.png"))
	is.Equal(t, "https://github.com/acme/app/blob/0123abc/a%20b/c%3Fd.png?raw=true", f.BlobURL("0123abc", "a b/c?d.png"))
}

// Tag creates a lightweight tag on a commit with one POST /git/refs of
// refs/tags/{name}, which the remote then has there, and the same name
// again is ErrTagExists and leaves the tag where it was.
func TestTagCreatesALightweightTag(t *testing.T) {
	ctx := context.Background()
	gh := githubtest.New(t, "acme/app", "issuedog")
	f := &Forge{Client: gh.Client(t), Owner: "acme", Repo: "app"}
	bare := remote(t, "issuedog/3-sign-in")
	gh.SetGitRemote(bare)
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"--git-dir=" + bare}, args...)...).Output()
		is.NoErr(t, err)
		return strings.TrimSpace(string(out))
	}
	main, branch := git("rev-parse", "refs/heads/main"), git("rev-parse", "refs/heads/issuedog/3-sign-in")

	is.NoErr(t, f.Tag(ctx, "v0.1.0", main))
	w := gh.Writes()
	is.Len(t, 1, w)
	is.Equal(t, githubtest.Write{Method: "POST", Path: "/git/refs", Body: `{"ref":"refs/tags/v0.1.0","sha":"` + main + `"}` + "\n"}, w[0])
	is.Equal(t, "refs/tags/v0.1.0 commit "+main, git("for-each-ref", "--format=%(refname) %(objecttype) %(objectname)", "refs/tags/"), "a lightweight tag on the commit")

	is.ErrIs(t, f.Tag(ctx, "v0.1.0", branch), github.ErrTagExists)
	is.Equal(t, main, git("rev-parse", "refs/tags/v0.1.0"), "left where it was")
}
