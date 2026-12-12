package githubtest

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/issuedog/internal/github"
)

// Reviews. ReviewPR submits a review on an open pull request the fake
// opened, as a person does from the web page: the pull request's timeline
// then gives it as a `reviewed` event, which, as GitHub's does, carries the
// reviewer as its user and the time as its submitted_at, not an actor and
// a created_at, and its state lower case. The review's ID is its event's.
// Its line comments are served on GET /pulls/{n}/reviews/{review}/comments,
// oldest first, paged. A review moves the pull request's updated_at, as
// GitHub is believed to (SPEC §16), so a poll lists it. DraftReview starts
// a pending review instead, whose line comments carry the time they were
// drafted; neither it nor its comments are served until SubmitReview
// submits it. A review and its line comments carry node IDs (reviewNode,
// reviewCommentNode), by which the GraphQL nodes query answers their last
// edits (EditReview, EditReviewComment). The App posts a review comment of
// its own on POST /pulls/{n}/comments, which files it as a review of its
// own, and deletes one on DELETE /pulls/comments/{id}.

// review is one review on a pull request: its `reviewed` timeline event,
// and its line comments, oldest first, with the last edit of its body and
// of each line comment, by the comment's ID. A pending one isn't submitted
// yet: its event has no state, body or submitted_at.
type review struct {
	event     *gogithub.Timeline
	comments  []*gogithub.PullRequestComment
	commit    string // the pull request's head when it was submitted
	pending   bool
	lastEdit  lastEdit
	lineEdits map[int64]lastEdit
	reactions map[int64][]*gogithub.Reaction // to each line comment, by its ID (reaction.go)
}

// submitted is a pull request's submitted reviews, oldest first.
func (p *pullRequest) submitted() []*review {
	return slices.DeleteFunc(slices.Clone(p.reviews), func(r *review) bool { return r.pending })
}

// reviewNode and reviewCommentNode are a review's and a line comment's node IDs.
func reviewNode(id int64) string        { return fmt.Sprintf("PRR_%d", id) }
func reviewCommentNode(id int64) string { return fmt.Sprintf("PRRC_%d", id) }

// ReviewLine is one line comment of a review ReviewPR or DraftReview makes:
// the file it's on, its line in that file, or 0 for a comment on the whole
// file, and its text.
type ReviewLine struct {
	Path string
	Line int
	Body string
}

// reviewStates are the states ReviewPR takes, as a review's `reviewed`
// event gives them. A dismissed one stands for a review dismissed since.
var reviewStates = []string{github.ReviewCommented, github.ReviewChangesRequested, github.ReviewApproved, github.ReviewDismissed}

// handleReviews registers the review routes.
func (f *Fake) handleReviews() {
	f.handle("GET /pulls/{n}/reviews/{review}/comments", f.reviewComments)
	f.handle("GET /pulls/{n}/reviews", f.listReviews)
	// The repo itself, for its default branch, which is main here.
	f.handle("GET ", func(*call) (int, any) {
		return http.StatusOK, &gogithub.Repository{Name: new(f.repo[strings.Index(f.repo, "/")+1:]), DefaultBranch: new("main")}
	})
	f.handle("GET /pulls/{n}/comments", f.listReviewComments)
	f.handle("POST /pulls/{n}/comments", f.addReviewComment)
	f.handle("DELETE /pulls/comments/{line}", f.deleteReviewComment)
	f.handle("POST /pulls/comments/{line}/reactions", f.addLineReaction)
	f.handle("DELETE /pulls/comments/{line}/reactions/{reaction}", f.deleteLineReaction)
}

// listReviews serves pull request {n}'s submitted reviews, oldest first,
// paged, as GitHub's list does: each with its state in upper case and the
// commit it was submitted on.
func (f *Fake) listReviews(c *call) (int, any) {
	if c.issue.pr == nil {
		return http.StatusNotFound, message("Not Found")
	}
	var out []*gogithub.PullRequestReview
	for _, r := range c.issue.pr.submitted() {
		e := r.event
		out = append(out, &gogithub.PullRequestReview{ID: e.ID, NodeID: new(reviewNode(e.GetID())), User: e.User, Body: e.Body, SubmittedAt: e.SubmittedAt,
			State: new(strings.ToUpper(e.GetState())), CommitID: new(r.commit)})
	}
	return page(c, out)
}

// listReviewComments serves every line comment on pull request {n}, of all
// its submitted reviews, oldest first, paged.
func (f *Fake) listReviewComments(c *call) (int, any) {
	if c.issue.pr == nil {
		return http.StatusNotFound, message("Not Found")
	}
	var out []*gogithub.PullRequestComment
	for _, r := range c.issue.pr.submitted() {
		out = append(out, r.comments...)
	}
	return page(c, out)
}

// ReviewPR submits a review on open pull request number as login, with
// state, one of the github.Review* states, body as its text and comments as
// its line comments, and returns the review's ID. It moves the pull
// request's updated_at to its submitted_at. A pull request the fake didn't
// open, a closed one, and a state GitHub's event doesn't give fail the
// test, naming why.
func (f *Fake) ReviewPR(number int, login, state, body string, comments []ReviewLine) int64 {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	is := f.reviewable(number, state)
	now := f.tick()
	r := f.draft(is, login, comments, now)
	f.submit(is, r, state, body, now)
	return r.event.GetID()
}

// DraftReview starts a pending review on open pull request number as
// login, with comments as its line comments, created now, and returns the
// review's ID. Until SubmitReview submits it, neither the review nor its
// comments are served, and the pull request's updated_at stays. A pull
// request the fake didn't open and a closed one fail the test.
func (f *Fake) DraftReview(number int, login string, comments []ReviewLine) int64 {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	is := f.reviewable(number, github.ReviewCommented)
	return f.draft(is, login, comments, f.tick()).event.GetID()
}

// SubmitReview submits pending review id on pull request number now, with
// state and body, as ReviewPR does: its submitted_at is now and moves the
// pull request's updated_at, while its comments keep the time they were
// drafted. A review the pull request hasn't got pending, a closed pull
// request and a state GitHub's event doesn't give fail the test.
func (f *Fake) SubmitReview(number int, id int64, state, body string) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	is := f.reviewable(number, state)
	i := slices.IndexFunc(is.pr.reviews, func(r *review) bool { return r.pending && r.event.GetID() == id })
	if i < 0 {
		f.fakeFail("githubtest: submit review %d on #%d: it has no such pending review", id, number)
	}
	f.submit(is, is.pr.reviews[i], state, body, f.tick())
}

// reviewable is open pull request number, which the fake opened, to review
// with state, or fails the test naming why it can't be.
func (f *Fake) reviewable(number int, state string) *issue {
	f.t.Helper()
	is := f.fakePull(number)
	if is.GetState() != "open" {
		f.fakeFail("githubtest: review #%d: it's %s, and only an open pull request is reviewed here", number, is.GetState())
	}
	if !slices.Contains(reviewStates, state) {
		f.fakeFail("githubtest: review #%d: state %q is none of %q", number, state, reviewStates)
	}
	return is
}

// draft adds a pending review on is as login, with comments created at now.
func (f *Fake) draft(is *issue, login string, comments []ReviewLine, now *gogithub.Timestamp) *review {
	id := f.nextID()
	r := &review{pending: true, event: &gogithub.Timeline{ID: &id, Event: new("reviewed"), User: user(login)}}
	for _, l := range comments {
		cid := f.nextID()
		cm := &gogithub.PullRequestComment{ID: &cid, NodeID: new(reviewCommentNode(cid)), PullRequestReviewID: &id, User: user(login), Path: new(l.Path),
			Body: new(l.Body), CreatedAt: now, UpdatedAt: now, SubjectType: new("file")}
		if l.Line != 0 {
			cm.Line, cm.OriginalLine, cm.SubjectType = new(l.Line), new(l.Line), new("line")
		}
		r.comments = append(r.comments, cm)
	}
	is.pr.reviews = append(is.pr.reviews, r)
	return r
}

// submit submits pending review r on is at now, with state and body, on the
// pull request's head, and moves its updated_at to now.
func (f *Fake) submit(is *issue, r *review, state, body string, now *gogithub.Timestamp) {
	r.pending, r.commit = false, is.pr.headSHA
	r.event.State, r.event.Body, r.event.SubmittedAt = &state, &body, now
	is.UpdatedAt = now
}

// reviewComments serves the line comments of review {review} on pull
// request {n}, oldest first, paged, or a 404 for an issue the fake didn't
// open as a pull request and for a review that pull request hasn't got
// submitted.
func (f *Fake) reviewComments(c *call) (int, any) {
	id, err := strconv.ParseInt(c.r.PathValue("review"), 10, 64)
	if c.issue.pr == nil || err != nil {
		return http.StatusNotFound, message("Not Found")
	}
	reviews := c.issue.pr.submitted()
	i := slices.IndexFunc(reviews, func(r *review) bool { return r.event.GetID() == id })
	if i < 0 {
		return http.StatusNotFound, message("Not Found")
	}
	return page(c, reviews[i].comments)
}

// EditReview edits the body of review id on pull request number as login,
// as anyone with write access can on GitHub. An empty login means GitHub
// names no editor. A pull request the fake didn't open, and a review it
// hasn't got, fail the test, naming them.
func (f *Fake) EditReview(number int, id int64, login, body string) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	is := f.fakePull(number)
	i := slices.IndexFunc(is.pr.reviews, func(r *review) bool { return r.event.GetID() == id })
	if i < 0 {
		f.fakeFail("githubtest: no review %d on #%d: it has %d", id, number, len(is.pr.reviews))
	}
	r := is.pr.reviews[i]
	r.event.Body, r.lastEdit = &body, lastEdit{by: login, at: f.tick().Time}
}

// DeleteReview drops review id from pull request number, with its line
// comments, so that neither REST nor GraphQL serves it any more: a review
// gone from GitHub, as between a list of the reviews and the read of their
// edits. A pull request the fake didn't open, and a review it hasn't got,
// fail the test, naming them.
func (f *Fake) DeleteReview(number int, id int64) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	is := f.fakePull(number)
	i := slices.IndexFunc(is.pr.reviews, func(r *review) bool { return r.event.GetID() == id })
	if i < 0 {
		f.fakeFail("githubtest: no review %d on #%d: it has %d", id, number, len(is.pr.reviews))
		return
	}
	is.pr.reviews = slices.Delete(is.pr.reviews, i, i+1)
}

// EditReviewComment edits line comment id of a review as login, as anyone
// with write access can on GitHub. An empty login means GitHub names no
// editor. A line comment the fake hasn't got fails the test, naming it.
func (f *Fake) EditReviewComment(id int64, login, body string) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.issues {
		if is.pr == nil {
			continue
		}
		for _, r := range is.pr.reviews {
			for _, cm := range r.comments {
				if cm.GetID() != id {
					continue
				}
				now := f.tick()
				cm.Body, cm.UpdatedAt = &body, now
				if r.lineEdits == nil {
					r.lineEdits = map[int64]lastEdit{}
				}
				r.lineEdits[id] = lastEdit{by: login, at: now.Time}
				return
			}
		}
	}
	f.fakeFail("githubtest: no review comment %d", id)
}

// addReviewComment posts a review comment of the App's on pull request {n}
// at the commit commit_id names: on the whole file with subject_type file,
// else on line of the side of the diff the head has, RIGHT. As GitHub does,
// it files the comment as a new review of the App's, submitted now in the
// state commented with no body, which moves the pull request's updated_at,
// so both are served with the others. The fake keeps no diff, so any path
// and line are taken; a comment with no body, path or commit, one on the
// whole file with a line, and one on a line with none or on the LEFT side
// get a 422 (POST /repos/{owner}/{repo}/pulls/{pull_number}/comments).
func (f *Fake) addReviewComment(c *call) (int, any) {
	if c.issue.pr == nil {
		return http.StatusNotFound, message("Not Found")
	}
	var req struct {
		Body        string
		CommitID    string `json:"commit_id"`
		Path        string
		Line        int
		Side        string
		SubjectType string `json:"subject_type"`
	}
	if status, msg := c.decode(&req); msg != nil {
		return status, msg
	}
	switch {
	case req.Body == "" || req.Path == "" || req.CommitID == "":
		return http.StatusUnprocessableEntity, message("Validation Failed: body, path and commit_id are required")
	case req.SubjectType == "file" && req.Line != 0:
		return http.StatusUnprocessableEntity, message("Validation Failed: a comment on a file takes no line")
	case req.SubjectType != "file" && (req.Line < 1 || (req.Side != "" && req.Side != "RIGHT")):
		return http.StatusUnprocessableEntity, message("githubtest: a comment on a line takes a line on the RIGHT side")
	}
	now := f.tick()
	id, cid := f.nextID(), f.nextID()
	cm := &gogithub.PullRequestComment{ID: &cid, NodeID: new(reviewCommentNode(cid)), PullRequestReviewID: &id, User: user(f.slug + "[bot]"),
		Path: &req.Path, Body: &req.Body, CommitID: &req.CommitID, CreatedAt: now, UpdatedAt: now, SubjectType: new("file")}
	if req.SubjectType != "file" {
		cm.Line, cm.OriginalLine, cm.Side, cm.SubjectType = new(req.Line), new(req.Line), new("RIGHT"), new("line")
	}
	state := github.ReviewCommented
	c.issue.pr.reviews = append(c.issue.pr.reviews, &review{commit: req.CommitID, comments: []*gogithub.PullRequestComment{cm},
		event: &gogithub.Timeline{ID: &id, Event: new("reviewed"), User: user(f.slug + "[bot]"), State: &state, Body: new(""), SubmittedAt: now}})
	c.issue.UpdatedAt = now
	return http.StatusCreated, cm
}

// deleteReviewComment deletes line comment {line} of a submitted review,
// answering 204, or 404 for one the fake hasn't got. Its review stays
// (DELETE /repos/{owner}/{repo}/pulls/comments/{comment_id}).
func (f *Fake) deleteReviewComment(c *call) (int, any) {
	r, id, ok := f.lineComment(c)
	if !ok {
		return http.StatusNotFound, message("Not Found")
	}
	r.comments = slices.DeleteFunc(r.comments, func(cm *gogithub.PullRequestComment) bool { return cm.GetID() == id })
	return http.StatusNoContent, nil
}
