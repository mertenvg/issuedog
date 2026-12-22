// Package ghforge is the forge port over the GitHub App's client, for one
// repo (docs/README.md, Rules that hold everywhere).
package ghforge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
)

// Forge is one repo on GitHub, written to as the App.
type Forge struct {
	Client *github.Client
	Owner  string
	Repo   string

	// A snapshot is kept until its issue's updated_at moves, as the list
	// of open issues gives it, or the daemon writes to the issue. Reading
	// every thread again on every pass would use up GitHub's rate limit
	// on a repo with many open issues.
	mu      sync.Mutex
	updated map[int]time.Time // by issue, as of the last OpenIssues
	kept    map[int]*github.Snapshot
	// writes counts the daemon's writes. A snapshot read while one was
	// made may be from before it, so it isn't kept.
	writes int
}

// settle is how old an issue's last update must be before its snapshot is
// kept. updated_at counts in seconds, so a second change within the same
// second as a read wouldn't move it.
const settle = 10 * time.Second

// forget drops the kept snapshots of the issues named, or all of them.
func (f *Forge) forget(numbers ...int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	if len(numbers) == 0 {
		f.kept = nil
	}
	for _, n := range numbers {
		delete(f.kept, n)
	}
}

var _ forge.Forge = (*Forge)(nil)

func (f *Forge) at(number int) string { return fmt.Sprintf("%s/%s#%d", f.Owner, f.Repo, number) }

func (f *Forge) Now() time.Time { return f.Client.Now() }

func (f *Forge) OpenIssues(ctx context.Context) ([]int, error) {
	opts := &gogithub.IssueListByRepoOptions{State: "open", Sort: "created", Direction: "asc"}
	opts.ListOptions.PerPage = 100
	var numbers []int
	updated := map[int]time.Time{}
	for is, err := range f.Client.Issues.ListByRepoIter(ctx, f.Owner, f.Repo, opts) {
		if err != nil {
			return nil, fmt.Errorf("list the open issues of %s/%s: %w", f.Owner, f.Repo, err)
		}
		if !is.IsPullRequest() {
			numbers = append(numbers, is.GetNumber())
			updated[is.GetNumber()] = is.GetUpdatedAt().Time
		}
	}
	f.mu.Lock()
	f.updated = updated
	f.mu.Unlock()
	return numbers, nil
}

func (f *Forge) Snapshot(ctx context.Context, number int) (*github.Snapshot, error) {
	f.mu.Lock()
	listed, ok := f.updated[number]
	have := f.kept[number]
	writes := f.writes
	f.mu.Unlock()
	if ok && have != nil && have.UpdatedAt.Equal(listed) {
		return clone(have), nil
	}
	read := f.Client.Now()
	snap, err := f.Client.Snapshot(ctx, f.Owner, f.Repo, number)
	if er := (*gogithub.ErrorResponse)(nil); errors.As(err, &er) && er.Response != nil &&
		(er.Response.StatusCode == http.StatusNotFound || er.Response.StatusCode == http.StatusGone) {
		return nil, fmt.Errorf("%w: %w", forge.ErrNoIssue, err)
	}
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if read.Sub(snap.UpdatedAt) > settle && f.writes == writes {
		if f.kept == nil {
			f.kept = map[int]*github.Snapshot{}
		}
		f.kept[number] = clone(snap)
	} else {
		delete(f.kept, number)
	}
	return snap, nil
}

// clone copies a snapshot far enough that a caller may change its copy.
func clone(s *github.Snapshot) *github.Snapshot {
	c := *s
	c.Labels, c.Assignees, c.Comments = slices.Clone(s.Labels), slices.Clone(s.Assignees), slices.Clone(s.Comments)
	return &c
}

func (f *Forge) BodyReactions(ctx context.Context, number int) ([]github.Reaction, error) {
	return f.Client.IssueReactions(ctx, f.Owner, f.Repo, number)
}

func (f *Forge) CommentReactions(ctx context.Context, comment int64) ([]github.Reaction, error) {
	return f.Client.Reactions(ctx, f.Owner, f.Repo, comment)
}

func (f *Forge) Children(ctx context.Context, number int) ([]forge.Child, error) {
	subs, err := f.Client.SubIssues(ctx, f.Owner, f.Repo, number)
	if err != nil {
		return nil, err
	}
	var kids []forge.Child
	for _, s := range subs {
		// A sub-issue in another repo isn't a node of this one.
		if url := s.GetRepositoryURL(); url != "" && !strings.HasSuffix(strings.ToLower(url), strings.ToLower("/"+f.Owner+"/"+f.Repo)) {
			continue
		}
		kids = append(kids, forge.Child{Number: s.GetNumber(), Title: s.GetTitle(), Closed: s.GetState() == "closed"})
	}
	return kids, nil
}

func (f *Forge) Comment(ctx context.Context, number int, body string) (int64, error) {
	defer f.forget(number)
	c, _, err := f.Client.Issues.CreateComment(ctx, f.Owner, f.Repo, number, gogithub.IssueCommentRequest{Body: body})
	if err != nil {
		return 0, fmt.Errorf("comment on %s: %w", f.at(number), err)
	}
	return c.GetID(), nil
}

func (f *Forge) EditComment(ctx context.Context, comment int64, body string) error {
	defer f.forget() // the comment's issue isn't named here
	if _, _, err := f.Client.Issues.UpdateComment(ctx, f.Owner, f.Repo, comment, gogithub.IssueCommentRequest{Body: body}); err != nil {
		return fmt.Errorf("edit comment %d of %s/%s: %w", comment, f.Owner, f.Repo, err)
	}
	return nil
}

// CommentURL is the comment's address on github.com; GitHub sends one under
// /issues/ on to /pull/ for a pull request.
func (f *Forge) CommentURL(number int, comment int64) string {
	return fmt.Sprintf("https://github.com/%s/%s/issues/%d#issuecomment-%d", f.Owner, f.Repo, number, comment)
}

// React moves no issue's updated_at, as no reaction does, so it keeps the
// snapshots. GitHub answers a reaction the App has already with that one.
func (f *Forge) React(ctx context.Context, comment int64, onLine bool, content string) (int64, error) {
	create, kind := f.Client.Client.Reactions.CreateIssueCommentReaction, "comment"
	if onLine {
		create, kind = f.Client.Client.Reactions.CreatePullRequestCommentReaction, "review comment"
	}
	r, _, err := create(ctx, f.Owner, f.Repo, comment, content)
	if err != nil {
		return 0, fmt.Errorf("react %s to %s %d of %s/%s: %w", content, kind, comment, f.Owner, f.Repo, err)
	}
	return r.GetID(), nil
}

func (f *Forge) Unreact(ctx context.Context, comment int64, onLine bool, reaction int64) error {
	remove, kind := f.Client.Client.Reactions.DeleteIssueCommentReaction, "comment"
	if onLine {
		remove, kind = f.Client.Client.Reactions.DeletePullRequestCommentReaction, "review comment"
	}
	resp, err := remove(ctx, f.Owner, f.Repo, comment, reaction)
	if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
		return fmt.Errorf("remove reaction %d from %s %d of %s/%s: %w", reaction, kind, comment, f.Owner, f.Repo, err)
	}
	return nil
}

func (f *Forge) OpenChild(ctx context.Context, parent int, title, body string) (int, error) {
	defer f.forget(parent)
	is, err := f.Client.CreateChild(ctx, f.Owner, f.Repo, github.NewChild{Title: title, Body: body})
	if err != nil {
		return 0, err
	}
	if err := f.Client.AddSubIssue(ctx, f.Owner, f.Repo, parent, is.GetID()); err != nil {
		return 0, err
	}
	return is.GetNumber(), nil
}

func (f *Forge) Block(ctx context.Context, number, by int) error {
	defer f.forget(number, by)
	have, err := f.Client.Blockers(ctx, f.Owner, f.Repo, number)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(have, func(b github.Blocker) bool { return b.Number == by }) {
		return nil
	}
	is, _, err := f.Client.Issues.Get(ctx, f.Owner, f.Repo, by)
	if err != nil {
		return fmt.Errorf("read %s: %w", f.at(by), err)
	}
	return f.Client.AddBlockedBy(ctx, f.Owner, f.Repo, number, is.GetID())
}

// Unblock finds the blocker's ID among number's blockers, matching this
// repo by the blocker's repository URL, and removes the link by it.
func (f *Forge) Unblock(ctx context.Context, number, by int) error {
	defer f.forget(number, by)
	return unblock(ctx, f.Client, f.Owner, f.Repo, number, f.Owner+"/"+f.Repo, by)
}

// unblock removes the link that makes owner/repo#number blocked by issue by
// of byRepo, as owner/name, if it has one, by the blocker's ID as
// BlockedBy lists it.
func unblock(ctx context.Context, c *github.Client, owner, repo string, number int, byRepo string, by int) error {
	have, err := c.BlockedBy(ctx, owner, repo, number)
	if err != nil {
		return err
	}
	for _, b := range have {
		if b.GetNumber() == by && inRepo(b, byRepo) {
			return c.RemoveBlockedBy(ctx, owner, repo, number, b.GetID())
		}
	}
	return nil
}

// inRepo reports whether the issue is of repo, as owner/name, by its
// repository URL.
func inRepo(is *gogithub.Issue, repo string) bool {
	return strings.HasSuffix(strings.ToLower(is.GetRepositoryURL()), strings.ToLower("/repos/"+repo))
}

func (f *Forge) Assign(ctx context.Context, number int, add, remove []string) error {
	defer f.forget(number)
	if len(add) > 0 {
		if _, err := f.Client.AddAssignees(ctx, f.Owner, f.Repo, number, add); err != nil {
			return err
		}
	}
	if len(remove) > 0 {
		if _, err := f.Client.RemoveAssignees(ctx, f.Owner, f.Repo, number, remove); err != nil {
			return err
		}
	}
	return nil
}

func (f *Forge) Label(ctx context.Context, number int, add, remove []string) error {
	defer f.forget(number)
	if len(add) > 0 {
		if _, _, err := f.Client.Issues.AddLabelsToIssue(ctx, f.Owner, f.Repo, number, add); err != nil {
			return fmt.Errorf("label %s: %w", f.at(number), err)
		}
	}
	for _, l := range remove {
		resp, err := f.Client.Issues.RemoveLabelForIssue(ctx, f.Owner, f.Repo, number, l)
		if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
			return fmt.Errorf("remove the label %s from %s: %w", l, f.at(number), err)
		}
	}
	return nil
}

func (f *Forge) Close(ctx context.Context, number int, done bool) error {
	defer f.forget(number)
	reason := "not_planned"
	if done {
		reason = "completed"
	}
	state := "closed"
	req := gogithub.UpdateIssueRequest{State: &state, StateReason: &reason}
	if _, _, err := f.Client.Issues.Update(ctx, f.Owner, f.Repo, number, req); err != nil {
		return fmt.Errorf("close %s: %w", f.at(number), err)
	}
	return nil
}

func (f *Forge) BlockersOpen(ctx context.Context, number int) (bool, error) {
	blockers, err := f.Client.Blockers(ctx, f.Owner, f.Repo, number)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(blockers, func(b github.Blocker) bool { return !b.Closed }), nil
}

// OpenPR opens the pull request, or returns the open one that head has
// into base already, as after a crash between opening it and recording it.
// It looks for that one first, so a pass that is tried again reads, which
// is tried again on GitHub's 5xx, where opening isn't.
func (f *Forge) OpenPR(ctx context.Context, head, base, title, body string) (int, error) {
	have, err := f.Client.PullRequestsByHead(ctx, f.Owner, f.Repo, head)
	if err != nil {
		return 0, err
	}
	for _, p := range have {
		if p.State == "open" && p.Base == base {
			return p.Number, f.EditPR(ctx, p.Number, title, body)
		}
	}
	pr, err := f.Client.CreatePullRequest(ctx, f.Owner, f.Repo, github.NewPullRequest{Title: title, Head: head, Base: base, Body: body})
	if err == nil {
		return pr.Number, nil
	}
	if !errors.Is(err, github.ErrPullRequestExists) {
		return 0, err
	}
	prs, lerr := f.Client.PullRequestsByHead(ctx, f.Owner, f.Repo, head)
	if lerr != nil {
		return 0, lerr
	}
	for _, p := range prs {
		if p.State == "open" && p.Base == base {
			return p.Number, f.EditPR(ctx, p.Number, title, body)
		}
	}
	return 0, err
}

func (f *Forge) PR(ctx context.Context, number int) (forge.PR, error) {
	p, err := f.Client.PullRequest(ctx, f.Owner, f.Repo, number)
	if err != nil {
		return forge.PR{}, err
	}
	return forge.PR{Number: p.Number, Head: p.Head, HeadSHA: p.HeadSHA, Base: p.Base, Title: p.Title, Body: p.Body, Labels: p.Labels,
		Open: p.State == "open", Merged: p.Merged, ClosedAt: p.ClosedAt}, nil
}

func (f *Forge) EditPR(ctx context.Context, number int, title, body string) error {
	_, err := f.Client.UpdatePullRequest(ctx, f.Owner, f.Repo, number, &title, &body, nil)
	return err
}

func (f *Forge) ClosePR(ctx context.Context, number int) error {
	state := "closed"
	_, err := f.Client.UpdatePullRequest(ctx, f.Owner, f.Repo, number, nil, nil, &state)
	return err
}

func author(u *gogithub.User) github.Author {
	return github.Author{Login: u.GetLogin(), Type: u.GetType()}
}

func (f *Forge) Reviews(ctx context.Context, number int) ([]forge.Review, error) {
	var out []forge.Review
	var nodes []string
	for r, err := range f.Client.PullRequests.ListReviewsIter(ctx, f.Owner, f.Repo, number, &gogithub.ListOptions{PerPage: 100}) {
		if err != nil {
			return nil, fmt.Errorf("list the reviews of %s: %w", f.at(number), err)
		}
		state := strings.ToLower(r.GetState())
		if state == "pending" {
			continue // not submitted yet
		}
		out = append(out, forge.Review{ID: r.GetID(), Author: author(r.GetUser()), State: state,
			Commit: r.GetCommitID(), At: r.GetSubmittedAt().Time, Body: r.GetBody()})
		nodes = append(nodes, r.GetNodeID())
	}
	edits, err := f.lastEdits(ctx, number, nodes)
	if err != nil {
		return nil, err
	}
	out = withEdits(out, nodes, edits, func(r *forge.Review, e github.Edit) { r.Edit = e })
	slices.SortStableFunc(out, func(a, b forge.Review) int { return a.At.Compare(b.At) })
	return out, nil
}

// PRComments times a line comment by its review's submission when that is
// later than its created_at: a comment drafted in a pending review is
// created when drafted but seen only once the review is submitted, so
// timed by its draft it could fall behind a record's seen
// (docs/record.md, Rules).
//
// Only a comment whose updated_at is later than its created_at is asked
// for its last edit, so a pull request with none edited costs no GraphQL
// request; the others keep the zero Edit (docs/decisions.md, 107).
//
// A comment on a line that a later push made outdated has no line any
// more, so it keeps its original line: only one on a whole file has Line 0.
func (f *Forge) PRComments(ctx context.Context, number int) ([]forge.PRComment, error) {
	submitted := map[int64]time.Time{}
	for r, err := range f.Client.PullRequests.ListReviewsIter(ctx, f.Owner, f.Repo, number, &gogithub.ListOptions{PerPage: 100}) {
		if err != nil {
			return nil, fmt.Errorf("list the reviews of %s: %w", f.at(number), err)
		}
		submitted[r.GetID()] = r.GetSubmittedAt().Time
	}
	var out []forge.PRComment
	var nodes []string // the node ID of each of out, or "" for one not asked for its last edit
	var asked []string
	ask := func(node string, created, updated time.Time) {
		if !updated.After(created) {
			nodes = append(nodes, "")
			return
		}
		nodes, asked = append(nodes, node), append(asked, node)
	}
	iopts := &gogithub.IssueListCommentsOptions{}
	iopts.PerPage = 100
	for c, err := range f.Client.Issues.ListCommentsIter(ctx, f.Owner, f.Repo, number, iopts) {
		if err != nil {
			return nil, fmt.Errorf("list the comments of %s: %w", f.at(number), err)
		}
		out = append(out, forge.PRComment{ID: c.GetID(), Author: author(c.GetUser()), Body: c.GetBody(), At: c.GetCreatedAt().Time})
		ask(c.GetNodeID(), c.GetCreatedAt().Time, c.GetUpdatedAt().Time)
	}
	popts := &gogithub.PullRequestListCommentsOptions{}
	popts.PerPage = 100
	for c, err := range f.Client.PullRequests.ListCommentsIter(ctx, f.Owner, f.Repo, number, popts) {
		if err != nil {
			return nil, fmt.Errorf("list the review comments of %s: %w", f.at(number), err)
		}
		at := c.GetCreatedAt().Time
		if s := submitted[c.GetPullRequestReviewID()]; s.After(at) {
			at = s
		}
		line := 0
		if c.GetSubjectType() != "file" {
			line = cmp.Or(c.GetLine(), c.GetOriginalLine())
		}
		out = append(out, forge.PRComment{ID: c.GetID(), Author: author(c.GetUser()), Body: c.GetBody(), At: at, Path: c.GetPath(), Line: line})
		ask(c.GetNodeID(), c.GetCreatedAt().Time, c.GetUpdatedAt().Time)
	}
	edits, err := f.lastEdits(ctx, number, asked)
	if err != nil {
		return nil, err
	}
	out = withEdits(out, nodes, edits, func(c *forge.PRComment, e github.Edit) { c.Edit = e })
	slices.SortStableFunc(out, func(a, b forge.PRComment) int { return a.At.Compare(b.At) })
	return out, nil
}

// ReviewComment posts the comment on its own, which GitHub files as a
// submitted review of the App's in the state commented. GitHub takes a
// comment on a whole file only with subject_type file, and one on a line
// on the side of the diff that the head has.
func (f *Forge) ReviewComment(ctx context.Context, pr int, sha, path string, line int, body string) (int64, error) {
	req := gogithub.CreatePullRequestCommentRequest{Body: body, CommitID: sha, Path: path, SubjectType: new("file")}
	if line != 0 {
		req.Line, req.Side, req.SubjectType = &line, new("RIGHT"), nil
	}
	c, _, err := f.Client.PullRequests.CreateComment(ctx, f.Owner, f.Repo, pr, req)
	if err != nil {
		return 0, fmt.Errorf("comment on %s of %s: %w", path, f.at(pr), err)
	}
	return c.GetID(), nil
}

func (f *Forge) DeleteReviewComment(ctx context.Context, id int64) error {
	resp, err := f.Client.PullRequests.DeleteComment(ctx, f.Owner, f.Repo, id)
	if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
		return fmt.Errorf("delete review comment %d of %s/%s: %w", id, f.Owner, f.Repo, err)
	}
	return nil
}

// lastEdits reads the last edit of each review or comment of pull request
// number, by the node IDs REST listed. REST says when one was edited but
// not who edited it, which GraphQL says. A node ID REST left out would
// leave the words with their author's, so it fails the read. A node GitHub
// can't resolve, as for a comment deleted since it was listed, is logged
// and left out of the edits, so its review or comment is left out of the
// read (withEdits): a deletion racing a poll doesn't fail it.
func (f *Forge) lastEdits(ctx context.Context, number int, nodes []string) (map[string]github.Edit, error) {
	if slices.Contains(nodes, "") {
		return nil, fmt.Errorf("the edits of %s: a review or comment with no node ID", f.at(number))
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	edits, err := f.Client.LastEdits(ctx, nodes)
	if gone := (*github.LastEditsGoneError)(nil); errors.As(err, &gone) {
		for _, n := range gone.Nodes {
			logr.Infof("the edits of %s: GitHub can't resolve review or comment %s, gone since it was listed, so it's left out", f.at(number), n)
		}
		return gone.Read, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the edits of %s: %w", f.at(number), err)
	}
	return edits, nil
}

// withEdits sets each item's last edit, by the node ID at its index in
// nodes, with set, and leaves out each item whose node edits hasn't got,
// which GitHub couldn't resolve (lastEdits). An item whose node is "", not
// asked for its last edit, is kept with the zero Edit.
func withEdits[T any](items []T, nodes []string, edits map[string]github.Edit, set func(*T, github.Edit)) []T {
	kept := items[:0]
	for i, it := range items {
		if nodes[i] != "" {
			e, ok := edits[nodes[i]]
			if !ok {
				continue
			}
			set(&it, e)
		}
		kept = append(kept, it)
	}
	return kept
}

func (f *Forge) Merge(ctx context.Context, number int, sha string) error {
	pr, err := f.Client.PullRequest(ctx, f.Owner, f.Repo, number)
	if err != nil {
		return err
	}
	// The pull request's body is its What, Why and Checks: the squashed
	// commit's message.
	_, err = f.Client.MergePullRequest(ctx, f.Owner, f.Repo, number, sha, fmt.Sprintf("%s (#%d)", pr.Title, number), pr.Body)
	return err
}

func (f *Forge) DeleteBranch(ctx context.Context, branch string) error {
	return f.Client.DeleteBranch(ctx, f.Owner, f.Repo, branch)
}

func (f *Forge) Tag(ctx context.Context, name, sha string) error {
	return f.Client.CreateTag(ctx, f.Owner, f.Repo, name, sha)
}

// Passed posts the issuedog/verify check as a success on sha, unless the
// commit has one from this App already.
func (f *Forge) Passed(ctx context.Context, sha, summary string) error {
	have, err := f.Client.VerifyChecks(ctx, f.Owner, f.Repo, sha)
	if err != nil {
		return err
	}
	for _, c := range have {
		if c.Conclusion == "success" {
			return nil
		}
	}
	_, err = f.Client.PostVerifyCheck(ctx, f.Owner, f.Repo, github.NewCheckRun{
		HeadSHA: sha, Conclusion: "success", Title: "Verified", Summary: summary,
	})
	return err
}

// BlobURL is github.com's page of the file at path in commit sha, with
// ?raw=true, which redirects to the raw file. GitHub renders an image from
// it in a comment on a private repo too, for anyone who can read the repo.
func (f *Forge) BlobURL(sha, path string) string {
	segs := strings.Split(path, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return fmt.Sprintf("https://github.com/%s/%s/blob/%s/%s?raw=true", url.PathEscape(f.Owner), url.PathEscape(f.Repo), url.PathEscape(sha), strings.Join(segs, "/"))
}
