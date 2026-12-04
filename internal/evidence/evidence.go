// Package evidence keeps the daemon's self-evidence (SPEC §16): the
// catalogue of the observations section 16 names, each by its key, and the
// recorder the GitHub client and the daemon report what they observe to.
// It imports nothing of the daemon's, so internal/github can report to it.
package evidence

// Key names one observation, as section 16's "Observation `<key>`" does.
type Key string

// Item is one observation the spec names: its key, the heading of the
// section 16 item it ends, whether the daemon relies on the behaviour, and
// whether it's confirm-only, one the daemon can see hold but never see fail.
type Item struct {
	Key         Key
	Section     string
	Relied      bool
	ConfirmOnly bool
}

// Catalogue is every observation section 16 names, in the spec's order. A
// test holds it to SPEC.md's keys, both ways.
var Catalogue = []Item{
	{Key: "sub-issue-removed-graphql", Section: "Edit history and link events", ConfirmOnly: true},
	{Key: "comment-deleted-event", Section: "Deleted-comment events", Relied: true, ConfirmOnly: true},
	{Key: "comment-deleted-author", Section: "Deleted-comment events", ConfirmOnly: true},
	{Key: "author-association-writers", Section: "Who holds an issue", Relied: true},
	{Key: "permission-none-404", Section: "Who holds an issue"},
	{Key: "custom-role-name", Section: "Who holds an issue", ConfirmOnly: true},
	{Key: "closed-event-node-id", Section: "Closes and merges", Relied: true},
	{Key: "closer-shape", Section: "Closes and merges", Relied: true},
	{Key: "closed-state-reason", Section: "Closes and merges", Relied: true},
	{Key: "closer-forbidden", Section: "Closes and merges"},
	{Key: "reopen-forced-422", Section: "Closes and merges"},
	{Key: "reopen-moved-ok", Section: "Closes and merges"},
	{Key: "review-moves-pr-updated", Section: "Closes and merges", Relied: true},
	{Key: "push-moves-pr-updated", Section: "Closes and merges", Relied: true},
	{Key: "reviewed-event-shape", Section: "Closes and merges", Relied: true},
	{Key: "review-comment-line", Section: "Closes and merges", Relied: true},
	{Key: "check-run-external-id", Section: "Closes and merges", Relied: true},
	{Key: "story-merge-no-close", Section: "Story branches", Relied: true},
	{Key: "squash-tree", Section: "Story branches", Relied: true},
	{Key: "lease-push-ff", Section: "Story branches", Relied: true},
	{Key: "lease-push-stale", Section: "Story branches", Relied: true},
	{Key: "merge-sha-409", Section: "Story branches", Relied: true},
	{Key: "merge-closed-405", Section: "Story branches"},
	{Key: "merge-result-shape", Section: "Story branches", Relied: true},
	{Key: "delete-ref-gone-422", Section: "Story branches", Relied: true},
	{Key: "ff-push-marks-merged", Section: "Story branches", Relied: true},
	{Key: "auto-delete-head-branch", Section: "The `issuedog branches` ruleset"},
	{Key: "rules-branches-answers", Section: "The `issuedog branches` ruleset", Relied: true},
	{Key: "app-bypass-create", Section: "The `issuedog branches` ruleset", Relied: true},
	{Key: "app-bypass-force", Section: "The `issuedog branches` ruleset", Relied: true},
	{Key: "app-bypass-delete", Section: "The `issuedog branches` ruleset", Relied: true},
	{Key: "assign-unassignable", Section: "Assigning a login GitHub can't assign"},
	{Key: "transferred-write-301", Section: "Writes to a transferred issue", ConfirmOnly: true},
	{Key: "create-writes-label-events", Section: "Creating children", Relied: true},
	{Key: "new-issue-listed", Section: "Creating children", Relied: true},
	{Key: "blocking-etag", Section: "Re-planning"},
	{Key: "blocked-by-delete", Section: "Re-planning", Relied: true},
	{Key: "sub-issues-state-reason", Section: "Re-planning", Relied: true},
	{Key: "patch-title-body-edit", Section: "Re-planning", Relied: true},
	{Key: "issue-type-removed-shape", Section: "A removal's issue type"},
	{Key: "check-runs-app-id-filter", Section: "Listing the App's check runs", Relied: true},
	{Key: "check-runs-filter-all", Section: "Listing the App's check runs", Relied: true},
	{Key: "check-run-no-branch", Section: "Listing the App's check runs"},
	{Key: "pin-issue-permission", Section: "Pinning the digest", Relied: true},
	{Key: "planner-schema-unions", Section: "Unions in the planner's schema", Relied: true},
	{Key: "json-schema-long-run", Section: "`--json-schema` in long runs", Relied: true, ConfirmOnly: true},
	{Key: "structured-output-retries", Section: "`--json-schema` in long runs", ConfirmOnly: true},
	{Key: "issue-types-personal-404", Section: "Human tasks' reads", Relied: true},
	{Key: "reactions-etag", Section: "Human tasks' reads"},
	{Key: "blocked-by-etag", Section: "Human tasks' reads"},
	{Key: "blocked-by-state", Section: "Human tasks' reads", Relied: true},
	{Key: "search-blocked-accepts", Section: "Blocked tasks", Relied: true},
	{Key: "search-blocked-order", Section: "Blocked tasks", Relied: true},
	{Key: "search-blocked-finds", Section: "Blocked tasks", Relied: true, ConfirmOnly: true},
	{Key: "search-etag", Section: "Blocked tasks"},
	{Key: "search-304-free", Section: "Blocked tasks"},
	{Key: "conditional-304-free", Section: "Free conditional reads", Relied: true},
	{Key: "usage-limit-text", Section: "Usage-limit text", Relied: true, ConfirmOnly: true},
}

// Lookup returns the catalogue's item for key, and whether there is one.
func Lookup(key Key) (Item, bool) {
	for _, it := range Catalogue {
		if it.Key == key {
			return it, true
		}
	}
	return Item{}, false
}
