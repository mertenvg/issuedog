package github

import (
	"net/http"
	"reflect"
	"strconv"
	"testing"
	"time"

	gogithub "github.com/google/go-github/v92/github"
)

// A listing that gives another App's run refutes check-runs-app-id-filter,
// one that leaves out one of the App's two runs posted refutes
// check-runs-filter-all, and a run that reads back another external_id
// refutes check-run-external-id.
func TestCheckRunEvidenceRefuted(t *testing.T) {
	t.Parallel()
	c, o := &Client{appID: 1}, &observations{}
	c.Observer = o
	c.evidencePosted("o", "r", "issuedog/2-story", CheckRun{ID: 10, HeadSHA: "abc", Name: TipCheck})
	c.evidencePosted("o", "r", "", CheckRun{ID: 11, HeadSHA: "abc", Name: TipCheck})
	c.evidenceCheckRuns("o", "r", "abc", TipCheck, []CheckRun{{ID: 10, AppID: 1, ExternalID: "issuedog/3-story"}, {ID: 12, AppID: 2}})
	want := []string{
		"check-runs-app-id-filter refuted: a check-run listing with the App's app_id gave 2 runs, 1 another App's",
		"check-run-external-id refuted: a check run of the App's posted with an external_id true read back one true, the same false",
		"check-runs-filter-all refuted: a commit with 2 of the App's runs of one name known listed 1",
	}
	if !reflect.DeepEqual(o.got, want) {
		t.Errorf("observed\n%q; want\n%q", o.got, want)
	}
}

// A reviewed event that carries actor and created_at, with an upper-case
// state, in place of user and submitted_at, refutes reviewed-event-shape,
// and a review comment that gives neither line nor original_line refutes
// review-comment-line. Another event, and a comment on the whole file,
// observe nothing.
func TestReviewEvidenceRefuted(t *testing.T) {
	t.Parallel()
	c, o := &Client{}, &observations{}
	c.Observer = o
	now := &gogithub.Timestamp{Time: time.Now()}
	c.evidenceReviewed(&gogithub.Timeline{ID: new(int64(1)), Event: new("reviewed"), Actor: &gogithub.User{}, State: new("APPROVED"), CreatedAt: now})
	c.evidenceReviewed(&gogithub.Timeline{ID: new(int64(2)), Event: new("closed"), Actor: &gogithub.User{}, CreatedAt: now})
	c.evidenceReviewComment(&gogithub.PullRequestComment{ID: new(int64(3)), SubjectType: new("line")})
	c.evidenceReviewComment(&gogithub.PullRequestComment{ID: new(int64(4)), SubjectType: new("file")})
	want := []string{
		"reviewed-event-shape refuted: a reviewed event carried user false, a lower-case state false, submitted_at false, actor true and created_at true",
		"review-comment-line refuted: a review comment gave line false and original_line false",
	}
	if !reflect.DeepEqual(o.got, want) {
		t.Errorf("observed\n%q; want\n%q", o.got, want)
	}
}

// A delete of one of the App's branches answered with a 403, or with a 422
// that isn't a validation error, refutes app-bypass-delete: a ruleset's
// "Repository rule violations found", or a refusal worded otherwise, as a
// changed or localised message. A validation error, a 422 whose message
// starts "Validation Failed" or whose errors name a field, observes
// nothing.
func TestDeleteEvidenceRefuted(t *testing.T) {
	t.Parallel()
	c, o := &Client{}, &observations{}
	c.Observer = o
	answer := func(status int, msg string, errs ...gogithub.Error) (*gogithub.Response, error) {
		resp := &gogithub.Response{Response: &http.Response{StatusCode: status}}
		return resp, &gogithub.ErrorResponse{Response: resp.Response, Message: msg, Errors: errs}
	}
	for i, a := range []struct {
		status int
		msg    string
		errs   []gogithub.Error
	}{
		{http.StatusUnprocessableEntity, "Validation Failed", nil},
		{http.StatusUnprocessableEntity, "Unprocessable", []gogithub.Error{{Resource: "Reference", Field: "ref", Code: "invalid"}}},
		{http.StatusUnprocessableEntity, "Repository rule violations found\n\nCannot delete this branch", nil},
		{http.StatusUnprocessableEntity, "Cannot delete this branch: a ruleset protects it", nil},
		{http.StatusUnprocessableEntity, "Violations des règles du dépôt", []gogithub.Error{{Message: "Impossible de supprimer cette branche"}}},
		{http.StatusForbidden, "Resource not accessible by integration", nil},
	} {
		resp, err := answer(a.status, a.msg, a.errs...)
		c.evidenceDelete("o/r issuedog/"+strconv.Itoa(i)+"-task", resp, err)
	}
	want := []string{
		"app-bypass-delete refuted: the App's delete of one of its branches answered 422",
		"app-bypass-delete refuted: the App's delete of one of its branches answered 422",
		"app-bypass-delete refuted: the App's delete of one of its branches answered 422",
		"app-bypass-delete refuted: the App's delete of one of its branches answered 403",
	}
	if !reflect.DeepEqual(o.got, want) {
		t.Errorf("observed\n%q; want\n%q", o.got, want)
	}
}
