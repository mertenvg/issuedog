// Package forge is GitHub as the v2 loops need it, for one repo: a narrow
// port, so the loops can be tested against a fake and never hold a client
// (docs/v2/README.md, Rules that hold everywhere).
package forge

import (
	"context"
	"fmt"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/node"
)

// Child is one sub-issue of a node, as GitHub lists it.
type Child struct {
	Number int
	Title  string
	Closed bool
}

// PR is a pull request as the loops read it.
type PR struct {
	Number  int
	Head    string // the head branch
	HeadSHA string
	Base    string
	Title   string
	Body    string
	Open    bool
	Merged  bool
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

	// BlockersOpen reports whether an open issue blocks number.
	BlockersOpen(ctx context.Context, number int) (bool, error)
	// OpenPR opens a pull request from the branch head into base and
	// returns its number. PR reads one, and EditPR rewrites its title and
	// body. Assign and Comment take a pull request's number too.
	OpenPR(ctx context.Context, head, base, title, body string) (int, error)
	PR(ctx context.Context, number int) (PR, error)
	EditPR(ctx context.Context, number int, title, body string) error
}

// Nodes reads every open issue as a node, and returns them by number with
// the numbers in GitHub's order. An issue that can't be read is logged and
// left out, so one bad thread doesn't stop a pass.
func Nodes(ctx context.Context, f Forge, appSlug string) (map[int]*node.Node, []int, error) {
	numbers, err := f.OpenIssues(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list the open issues: %w", err)
	}
	nodes := map[int]*node.Node{}
	var order []int
	for _, num := range numbers {
		n, err := Node(ctx, f, appSlug, num)
		if err != nil {
			logr.Errorf("%v", err)
			continue
		}
		nodes[num] = n
		order = append(order, num)
	}
	return nodes, order, nil
}

// Node reads one issue as a node.
func Node(ctx context.Context, f Forge, appSlug string, number int) (*node.Node, error) {
	snap, err := f.Snapshot(ctx, number)
	if err != nil {
		return nil, fmt.Errorf("read #%d: %w", number, err)
	}
	n, err := node.FromSnapshot(snap, appSlug)
	if err != nil {
		return nil, err
	}
	return &n, nil
}
