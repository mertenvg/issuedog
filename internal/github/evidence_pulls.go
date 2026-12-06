package github

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	gogithub "github.com/google/go-github/v92/github"
)

// checkRunsKey keys the check runs named name on commit sha of owner/repo
// (clientEvidence.runs).
func checkRunsKey(owner, repo, sha, name string) string {
	return strings.ToLower(owner+"/"+repo) + " " + sha + " " + name
}

// runsOf is the App's check runs known by checkRunsKey k, made if need be,
// which is read and written holding c.ev.mu. It keeps the runs of only the
// newest maxTold keys made, forgetting the oldest key's runs as it makes one
// more, so a long-running daemon's memory doesn't grow with each commit: a
// forgotten key's runs are known again from its next listing on.
func (c *Client) runsOf(k string) map[int64]*string {
	if m, ok := c.ev.runs[k]; ok {
		return m
	}
	if c.ev.runs == nil {
		c.ev.runs = map[string]map[int64]*string{}
	}
	if _, forgot, oldest := c.ev.runKeys.add(k); forgot {
		delete(c.ev.runs, oldest)
	}
	m := map[int64]*string{}
	c.ev.runs[k] = m
	return m
}

// evidencePosted keeps r, a check run the App just posted in owner/repo,
// with ext, the external_id it was posted with, for the listings of its
// commit's runs of its name to observe (evidenceCheckRuns).
func (c *Client) evidencePosted(owner, repo, ext string, r CheckRun) {
	c.ev.mu.Lock()
	defer c.ev.mu.Unlock()
	c.runsOf(checkRunsKey(owner, repo, r.HeadSHA, r.Name))[r.ID] = &ext
}

// evidenceCheckRuns observes what runs, the App's check runs named name
// on commit sha of owner/repo as CheckRuns listed them, show (SPEC §16):
// check-runs-app-id-filter, whether each is the App's; of the ones the App
// posted, check-run-external-id, whether each reads back the external_id
// it was posted with; and once two or more of the App's are known there,
// posted or listed, this listing's too, check-runs-filter-all, whether
// all are listed. It keeps the App's runs it lists for the listings after.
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
	known := c.runsOf(k)
	before := maps.Clone(known)
	for _, r := range runs {
		if _, ok := known[r.ID]; !ok && r.AppID == c.appID {
			known[r.ID] = nil
		}
	}
	n := len(known)
	c.ev.mu.Unlock()
	missing := 0
	for id, ext := range before {
		switch r, ok := listed[id]; {
		case !ok:
			missing++
		case ext != nil:
			c.Observe("check-run-external-id", strconv.FormatInt(id, 10), r.ExternalID == *ext, fmt.Sprintf(
				"a check run of the App's posted with an external_id %t read back one %t, the same %t", *ext != "", r.ExternalID != "", r.ExternalID == *ext))
		}
	}
	if n > 1 {
		c.Observe("check-runs-filter-all", k, missing == 0, fmt.Sprintf("a commit with %d of the App's runs of one name known listed %d", n, n-missing))
	}
}

// evidenceDelete observes, of GitHub's answer to the App's delete of one
// of its branches, resp with err, delete-ref-gone-422, confirmed by a gone
// branch's 422 and refuted by a 404, and app-bypass-delete, confirmed by
// a delete done and refuted by a refusal: a 403, or a 422 that isn't a
// validation error (validationFailed), as a ruleset's, however worded. A
// validation error says nothing of the bypass, so it observes nothing.
func (c *Client) evidenceDelete(subject string, resp *gogithub.Response, err error) {
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	var er *gogithub.ErrorResponse
	ruled := status == http.StatusUnprocessableEntity && errors.As(err, &er) && !validationFailed(er)
	switch {
	case branchGone(resp, err):
		c.Observe("delete-ref-gone-422", subject, status == http.StatusUnprocessableEntity, fmt.Sprintf("the App's delete of a gone branch answered %d", status))
	case err == nil || status == http.StatusForbidden || ruled:
		c.Observe("app-bypass-delete", subject, err == nil, fmt.Sprintf("the App's delete of one of its branches answered %d", status))
	}
}

// validationFailed reports whether er, a 422, is GitHub's validation error
// rather than a refusal: its message starts "Validation Failed", or one of
// its errors names a field, and its message names no rule violation, as a
// ruleset's "Repository rule violations found" does.
func validationFailed(er *gogithub.ErrorResponse) bool {
	msg := strings.ToLower(er.Message)
	if strings.Contains(msg, "rule violation") {
		return false
	}
	return strings.HasPrefix(msg, "validation failed") || slices.ContainsFunc(er.Errors, func(e gogithub.Error) bool { return e.Field != "" })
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
