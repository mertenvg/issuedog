package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	gogithub "github.com/google/go-github/v92/github"
)

// Assignees (SPEC §9.6, #191). Snapshot reads them from the issue GET it
// makes anyway, so they cost no request of their own. Adding and removing
// are the assignee endpoints, a POST and a DELETE of
// /repos/{owner}/{repo}/issues/{n}/assignees, which a replay may repeat
// safely: adding a login that's assigned already, or removing one that
// isn't, changes nothing.
//
// GitHub silently leaves out a login it can't assign, such as a user with
// no access to the repo, and answers with no error. So each returns the
// issue's assignees as GitHub answered them after the write, and the
// caller compares.

// AddAssignees assigns logins to issue number, and returns its assignees
// after, as GitHub answered (assignAnswer).
func (c *Client) AddAssignees(ctx context.Context, owner, repo string, number int, logins []string) ([]string, error) {
	is, resp, err := c.Issues.AddAssignees(ctx, owner, repo, number, logins)
	c.assignEvidence(resp, logins, is)
	got, err := assignAnswer(owner, repo, is, err)
	if err != nil {
		return nil, fmt.Errorf("assign %s to %s/%s#%d: %w", strings.Join(logins, ", "), owner, repo, number, err)
	}
	return got, nil
}

// RemoveAssignees unassigns logins from issue number, and returns its
// assignees after, as GitHub answered (assignAnswer).
func (c *Client) RemoveAssignees(ctx context.Context, owner, repo string, number int, logins []string) ([]string, error) {
	is, resp, err := c.Issues.RemoveAssignees(ctx, owner, repo, number, logins)
	c.assignEvidence(resp, nil, nil)
	got, err := assignAnswer(owner, repo, is, err)
	if err != nil {
		return nil, fmt.Errorf("unassign %s from %s/%s#%d: %w", strings.Join(logins, ", "), owner, repo, number, err)
	}
	return got, nil
}

// assignAnswer returns the assignees of is, GitHub's answer to an assignee
// write with error err, or err, wrapped. GitHub answers a write to a
// transferred issue with a 301, and Go follows it with a GET, which may
// succeed with the moved issue: so, as Snapshot does, an issue whose
// repository_url names another repo is ErrTransferred (IssueMoved), and
// the write wrote nothing.
func assignAnswer(owner, repo string, is *gogithub.Issue, err error) ([]string, error) {
	if err != nil {
		return nil, fmt.Errorf("send the write: %w", err)
	}
	if err := IssueMoved(owner, repo, nil, is); err != nil {
		return nil, fmt.Errorf("check the answer's repo: %w", err)
	}
	return assignLogins(is.Assignees), nil
}

// assignLogins is the logins of users, in GitHub's order, or nil for none.
func assignLogins(users []*gogithub.User) []string {
	var logins []string
	for _, u := range users {
		if l := u.GetLogin(); l != "" {
			logins = append(logins, l)
		}
	}
	return logins
}

// bareIssue matches the path of an issue itself.
var bareIssue = regexp.MustCompile(`/issues/\d+$`)

// assignEvidence observes what resp, GitHub's answer to an assignee write,
// shows (SPEC §16): a 301, which Go followed, for a transferred issue, by
// where its Location points; and of an add of logins, answered with is, a
// 201 that leaves one of them out, or a 422.
func (c *Client) assignEvidence(resp *gogithub.Response, logins []string, is *gogithub.Issue) {
	if resp == nil || resp.Response == nil || resp.Request == nil {
		return
	}
	path := resp.Request.URL.Path
	if moved := resp.Request.Response; moved != nil && moved.StatusCode == http.StatusMovedPermanently {
		shape := "another path"
		switch u, err := url.Parse(moved.Header.Get("Location")); {
		case err != nil:
		case strings.HasSuffix(u.Path, "/assignees"):
			shape = "a sub-path, the moved issue's assignees"
		case bareIssue.MatchString(u.Path):
			shape = "the bare moved issue"
		}
		c.Observe("transferred-write-301", path, true, "a write to a transferred issue answered 301, with Location at "+shape)
		return
	}
	switch {
	case logins == nil:
	case resp.StatusCode == http.StatusUnprocessableEntity:
		c.Observe("assign-unassignable", path, false, "assigning a login answered 422")
	case resp.StatusCode == http.StatusCreated && is != nil:
		got := assignLogins(is.Assignees)
		for _, l := range logins {
			if !slices.ContainsFunc(got, func(g string) bool { return strings.EqualFold(g, l) }) {
				c.Observe("assign-unassignable", path, true, "assigning a login GitHub can't assign answered 201 with the login left out")
				return
			}
		}
	}
}
