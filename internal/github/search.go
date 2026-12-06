package github

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"

	gogithub "github.com/google/go-github/v92/github"
)

// readyBlockedQuery is the issue search for owner/repo's open issues at
// stage:ready that have an open blocker (8.1). The label is quoted, as its
// name has a colon.
func readyBlockedQuery(owner, repo string) string {
	return fmt.Sprintf(`repo:%s/%s is:issue is:open label:"stage:ready" is:blocked`, owner, repo)
}

// ReadyBlocked lists the open issues of owner/repo at stage:ready that the
// issue search's `is:blocked` matches, as a set of their numbers: those with
// an open blocked-by link (8.1). It asks advanced search, which `is:blocked`
// is a qualifier of, reading every page, 100 to a page, through the client's
// ETag cache, as IssuesSince reads, so a repeat with nothing changed is a 304
// for each page. It sorts by creation, oldest first, as best match, the
// default, can move an issue from one page to another between reads, so
// one could be missed on both. A pull request in the answer is skipped,
// though `is:issue` leaves them out. Search lags behind dependency writes
// and closes, so a caller confirms a candidate through Blockers before
// acting on it (8.1). It observes whether the search accepts its query, and
// whether a page of two or more is oldest first (SPEC §16), and keeps the
// set for Blockers' observation of a hit's blockers, a copy of its own, so
// a caller adding to the set it returns adds no hit.
func (c *Client) ReadyBlocked(ctx context.Context, owner, repo string) (map[int]bool, error) {
	q := readyBlockedQuery(owner, repo)
	opts := &gogithub.SearchOptions{Sort: "created", Order: "asc", AdvancedSearch: new(true), ListOptions: gogithub.ListOptions{PerPage: 100}}
	blocked := map[int]bool{}
	for {
		res, resp, err := c.Search.Issues(ctx, q, opts)
		if resp != nil && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) {
			c.observe("search-blocked-accepts", false, fmt.Sprintf("the blocked search with advanced_search=true answered %d", resp.StatusCode))
		}
		if err != nil {
			return nil, fmt.Errorf("search %s/%s for blocked ready tasks, page %d: %w", owner, repo, max(opts.Page, 1), err)
		}
		c.observe("search-blocked-accepts", true, "the blocked search with advanced_search=true answered 200")
		c.observeOrder(res.Issues)
		for _, is := range res.Issues {
			if !is.IsPullRequest() {
				blocked[is.GetNumber()] = true
			}
		}
		if resp.NextPage == 0 {
			c.hitsMu.Lock()
			c.hits = map[string]map[int]bool{strings.ToLower(owner + "/" + repo): maps.Clone(blocked)}
			c.hitsMu.Unlock()
			return blocked, nil
		}
		opts.Page = resp.NextPage
	}
}

// observeOrder observes whether a page of the blocked search, of two or
// more hits, is in ascending created order (SPEC §16).
func (c *Client) observeOrder(page []*gogithub.Issue) {
	if len(page) < 2 {
		return
	}
	for i := 1; i < len(page); i++ {
		if a, b := page[i-1], page[i]; b.GetCreatedAt().Before(a.GetCreatedAt().Time) {
			c.observe("search-blocked-order", false, fmt.Sprintf("hit #%d, created %s, came after #%d, created %s, on a page of %d",
				b.GetNumber(), b.GetCreatedAt().UTC().Format("2006-01-02T15:04:05Z"), a.GetNumber(), a.GetCreatedAt().UTC().Format("2006-01-02T15:04:05Z"), len(page)))
			return
		}
	}
	c.observe("search-blocked-order", true, fmt.Sprintf("a page of %d hits was in ascending created order", len(page)))
}

// searchHit reports whether the last ReadyBlocked of owner/repo found
// issue number.
func (c *Client) searchHit(owner, repo string, number int) bool {
	c.hitsMu.Lock()
	defer c.hitsMu.Unlock()
	return c.hits[strings.ToLower(owner+"/"+repo)][number]
}
