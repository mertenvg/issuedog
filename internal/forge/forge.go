// Package forge is GitHub as the v2 loops need it, for one repo: a narrow
// port, so the loops can be tested against a fake and never hold a client
// (docs/v2/README.md, Rules that hold everywhere).
package forge

import (
	"context"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
)

// Child is one sub-issue of a node, as GitHub lists it.
type Child struct {
	Number int
	Title  string
	Closed bool
}

// Forge reads and writes one repo's issues. Every write is the daemon's own
// and is made as the App.
type Forge interface {
	// Now is the time by GitHub's clock.
	Now() time.Time
	// OpenIssues are the numbers of the repo's open issues, pull requests
	// left out, oldest first.
	OpenIssues(ctx context.Context) ([]int, error)
	// Snapshot reads one issue with its whole thread.
	Snapshot(ctx context.Context, number int) (*github.Snapshot, error)
	// BodyReactions and CommentReactions list the reactions to an issue's
	// body and to one comment.
	BodyReactions(ctx context.Context, number int) ([]github.Reaction, error)
	CommentReactions(ctx context.Context, comment int64) ([]github.Reaction, error)
	// Children lists a node's sub-issues, open and closed, in GitHub's
	// order.
	Children(ctx context.Context, number int) ([]Child, error)

	// Comment posts a comment and returns its ID. EditComment replaces a
	// comment's body.
	Comment(ctx context.Context, number int, body string) (int64, error)
	EditComment(ctx context.Context, comment int64, body string) error
	// OpenChild files a new issue as a sub-issue of parent and returns its
	// number. It isn't idempotent: the caller looks for the child first.
	OpenChild(ctx context.Context, parent int, title, body string) (int, error)
	// Block makes number blocked by the issue by. A link that exists
	// already is no error.
	Block(ctx context.Context, number, by int) error
	// Assign adds and removes assignees. Label adds and removes labels;
	// removing a label the issue doesn't carry is no error.
	Assign(ctx context.Context, number int, add, remove []string) error
	Label(ctx context.Context, number int, add, remove []string) error
	// Close closes an issue: as completed when done, else as not planned.
	Close(ctx context.Context, number int, done bool) error
}
