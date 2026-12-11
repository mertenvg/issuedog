package githubtest

import (
	"net/http"
	"slices"
	"strconv"

	gogithub "github.com/google/go-github/v92/github"
)

// RemoveReaction removes a reaction from a comment, as the user who made it
// can, and reports whether it was there. A comment the fake hasn't got
// fails the test (fakeCommentID).
func (f *Fake) RemoveReaction(commentID, reactionID int64) bool {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.fakeCommentID(commentID)
	n := len(c.reactions)
	c.reactions = slices.DeleteFunc(c.reactions, func(r *gogithub.Reaction) bool { return r.GetID() == reactionID })
	return len(c.reactions) < n
}

// deleteReaction removes reaction {reaction} from comment {id}, answering
// 204, or 404 for one the comment hasn't got
// (DELETE /repos/{owner}/{repo}/issues/comments/{comment_id}/reactions/{reaction_id}).
func (f *Fake) deleteReaction(c *call) (int, any) {
	return unreact(c, &c.comment.reactions)
}

// unreact removes reaction {reaction} from reactions, answering 204, or 404
// for one that isn't there.
func unreact(c *call, reactions *[]*gogithub.Reaction) (int, any) {
	id, err := strconv.ParseInt(c.r.PathValue("reaction"), 10, 64)
	n := len(*reactions)
	*reactions = slices.DeleteFunc(*reactions, func(r *gogithub.Reaction) bool { return err == nil && r.GetID() == id })
	if len(*reactions) == n {
		return http.StatusNotFound, message("Not Found")
	}
	return http.StatusNoContent, nil
}

// Line comments' reactions. A review comment on a line takes reactions on
// its own endpoints, kept on its review by the comment's ID. Only a
// submitted review's comments are found there, as only they are served.

// lineComment finds the submitted review that has line comment {line}, or
// answers 404.
func (f *Fake) lineComment(c *call) (*review, int64, bool) {
	id, err := strconv.ParseInt(c.r.PathValue("line"), 10, 64)
	if err != nil {
		return nil, 0, false
	}
	for _, is := range f.issues {
		if is.pr == nil {
			continue
		}
		for _, r := range is.pr.submitted() {
			if slices.ContainsFunc(r.comments, func(cm *gogithub.PullRequestComment) bool { return cm.GetID() == id }) {
				return r, id, true
			}
		}
	}
	return nil, 0, false
}

// addLineReaction answers 201 for a new reaction to line comment {line},
// and 200 for one the App has already
// (POST /repos/{owner}/{repo}/pulls/comments/{comment_id}/reactions).
func (f *Fake) addLineReaction(c *call) (int, any) {
	r, id, ok := f.lineComment(c)
	if !ok {
		return http.StatusNotFound, message("Not Found")
	}
	var req struct{ Content string }
	if status, msg := c.decode(&req); msg != nil {
		return status, msg
	}
	if r.reactions == nil {
		r.reactions = map[int64][]*gogithub.Reaction{}
	}
	reactions := r.reactions[id]
	added, created := f.react(&reactions, f.slug+"[bot]", req.Content)
	r.reactions[id] = reactions
	if created {
		return http.StatusCreated, added
	}
	return http.StatusOK, added
}

// deleteLineReaction removes reaction {reaction} from line comment {line},
// answering 204, or 404 for one it hasn't got
// (DELETE /repos/{owner}/{repo}/pulls/comments/{comment_id}/reactions/{reaction_id}).
func (f *Fake) deleteLineReaction(c *call) (int, any) {
	r, id, ok := f.lineComment(c)
	if !ok {
		return http.StatusNotFound, message("Not Found")
	}
	reactions := r.reactions[id]
	status, v := unreact(c, &reactions)
	r.reactions[id] = reactions
	return status, v
}

// ReviewCommentReactions are the reactions to line comment id of a
// submitted review, as "<login> <content>", sorted. A line comment the fake
// hasn't got fails the test, naming it.
func (f *Fake) ReviewCommentReactions(id int64) []string {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.issues {
		if is.pr == nil {
			continue
		}
		for _, r := range is.pr.submitted() {
			if !slices.ContainsFunc(r.comments, func(cm *gogithub.PullRequestComment) bool { return cm.GetID() == id }) {
				continue
			}
			var out []string
			for _, re := range r.reactions[id] {
				out = append(out, re.GetUser().GetLogin()+" "+re.GetContent())
			}
			slices.Sort(out)
			return out
		}
	}
	f.fakeFail("githubtest: no review comment %d", id)
	return nil
}
