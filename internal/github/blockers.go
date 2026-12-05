package github

import (
	"context"
	"fmt"
)

// Blocker is one issue blocking another: its number, which is its own
// repo's, as a blocker may be in another repo, and whether it's closed.
type Blocker struct {
	Number int
	Closed bool
}

// Blockers lists the issues blocking issue number, open and closed, in the
// order GitHub lists them, each with whether it's closed, reading every page
// through BlockedBy. A repeat of an unchanged listing is a 304, which costs
// no rate limit, and a blocker closed or reopened since changes the listing.
// It observes whether every entry has its state, and, for an issue the last
// ReadyBlocked found, whether one of its blockers is open (SPEC §16).
func (c *Client) Blockers(ctx context.Context, owner, repo string, number int) ([]Blocker, error) {
	issues, err := c.BlockedBy(ctx, owner, repo, number)
	if err != nil {
		return nil, fmt.Errorf("blockers: %w", err)
	}
	blockers := make([]Blocker, 0, len(issues))
	stateless, open := 0, 0
	for _, is := range issues {
		blockers = append(blockers, Blocker{Number: is.GetNumber(), Closed: is.GetState() == "closed"})
		switch {
		case is.State == nil:
			stateless++
		case is.GetState() == "open":
			open++
		}
	}
	if len(issues) > 0 {
		summary := fmt.Sprintf("each of %d blocked_by entries carried a state", len(issues))
		if stateless > 0 {
			summary = fmt.Sprintf("%d of %d blocked_by entries carried no state", stateless, len(issues))
		}
		c.observe("blocked-by-state", stateless == 0, summary)
	}
	if open > 0 && c.searchHit(owner, repo, number) {
		c.observe("search-blocked-finds", true, fmt.Sprintf("search hit #%d has %d open of %d blockers", number, open, len(issues)))
	}
	return blockers, nil
}
