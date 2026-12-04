package github

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	gogithub "github.com/google/go-github/v92/github"
)

// checkRunsKey keys the check runs named name on commit sha of owner/repo
// (clientEvidence.posted).
func checkRunsKey(owner, repo, sha, name string) string {
	return strings.ToLower(owner+"/"+repo) + " " + sha + " " + name
}

// evidencePosted keeps r, a check run the App just posted in owner/repo,
// with ext, the external_id it was posted with, till the next listing of
// its commit's runs of its name observes it (evidenceCheckRuns).
func (c *Client) evidencePosted(owner, repo, ext string, r CheckRun) {
	c.ev.mu.Lock()
	defer c.ev.mu.Unlock()
	k := checkRunsKey(owner, repo, r.HeadSHA, r.Name)
	if c.ev.posted == nil {
		c.ev.posted = map[string]map[int64]string{}
	}
	if c.ev.posted[k] == nil {
		c.ev.posted[k] = map[int64]string{}
	}
	c.ev.posted[k][r.ID] = ext
}

// evidenceCheckRuns observes what runs, the App's check runs named name
// on commit sha of owner/repo as CheckRuns listed them, show (SPEC §16):
// check-runs-app-id-filter, whether each is the App's, and of the ones the
// App posted since the last listing, check-run-external-id, whether each
// reads back the external_id it was posted with, and with two or more,
// check-runs-filter-all, whether all are listed.
func (c *Client) evidenceCheckRuns(owner, repo, sha, name string, runs []CheckRun) {
	k := checkRunsKey(owner, repo, sha, name)
	listed, other := map[int64]CheckRun{}, 0
	for _, r := range runs {
		listed[r.ID] = r
		if r.AppID != c.appID {
			other++
		}
	}
	if len(runs) > 0 {
		c.Observe("check-runs-app-id-filter", k, other == 0, fmt.Sprintf("a check-run listing with the App's app_id gave %d runs, %d another App's", len(runs), other))
	}
	c.ev.mu.Lock()
	posted := c.ev.posted[k]
	delete(c.ev.posted, k)
	c.ev.mu.Unlock()
	missing := 0
	for id, ext := range posted {
		r, ok := listed[id]
		if !ok {
			missing++
		} else {
			c.Observe("check-run-external-id", strconv.FormatInt(id, 10), r.ExternalID == ext, fmt.Sprintf(
				"a check run of the App's posted with an external_id %t read back one %t, the same %t", ext != "", r.ExternalID != "", r.ExternalID == ext))
		}
	}
	if len(posted) > 1 {
		c.Observe("check-runs-filter-all", k, missing == 0, fmt.Sprintf("a commit with %d of the App's runs of one name listed %d", len(posted), len(posted)-missing))
	}
}

// evidenceDelete observes, of GitHub's answer to the App's delete of one
// of its branches, resp with err, delete-ref-gone-422, confirmed by a gone
// branch's 422 and refuted by a 404, and app-bypass-delete, confirmed by
// a delete done and refuted by a 403, or a 422 for a branch not gone.
func (c *Client) evidenceDelete(subject string, resp *gogithub.Response, err error) {
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	switch {
	case branchGone(resp, err):
		c.Observe("delete-ref-gone-422", subject, status == http.StatusUnprocessableEntity, fmt.Sprintf("the App's delete of a gone branch answered %d", status))
	case err == nil || status == http.StatusForbidden || status == http.StatusUnprocessableEntity:
		c.Observe("app-bypass-delete", subject, err == nil, fmt.Sprintf("the App's delete of one of its branches answered %d", status))
	}
}

// evidenceReviewed observes reviewed-event-shape of e, if it's a reviewed
// event: whether it carries user, a lower-case state and submitted_at,
// and no actor or created_at.
func (c *Client) evidenceReviewed(e *gogithub.Timeline) {
	if e.GetEvent() == "reviewed" {
		lower := e.State != nil && strings.ToLower(e.GetState()) == e.GetState()
		c.Observe("reviewed-event-shape", strconv.FormatInt(e.GetID(), 10), e.User != nil && lower && e.SubmittedAt != nil && e.Actor == nil && e.CreatedAt == nil,
			fmt.Sprintf("a reviewed event carried user %t, a lower-case state %t, submitted_at %t, actor %t and created_at %t",
				e.User != nil, lower, e.SubmittedAt != nil, e.Actor != nil, e.CreatedAt != nil))
	}
}

// evidenceReviewComment observes review-comment-line of cm, a review's
// comment, unless it's on the whole file, its subject_type file: whether
// it gives line or original_line.
func (c *Client) evidenceReviewComment(cm *gogithub.PullRequestComment) {
	if cm.GetSubjectType() != "file" {
		c.Observe("review-comment-line", strconv.FormatInt(cm.GetID(), 10), cm.Line != nil || cm.OriginalLine != nil,
			fmt.Sprintf("a review comment gave line %t and original_line %t", cm.Line != nil, cm.OriginalLine != nil))
	}
}
