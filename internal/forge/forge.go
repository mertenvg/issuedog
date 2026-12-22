// Package forge is GitHub as the v2 loops need it, for one repo: a narrow
// port, so the loops can be tested against a fake and never hold a client
// (docs/README.md, Rules that hold everywhere).
package forge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	Labels  []string
	Open    bool
	Merged  bool
	// ClosedAt is when it closed or merged; zero while it is open.
	ClosedAt time.Time
}

// Review states, as GitHub names them, in lower case.
const (
	Approved         = "approved"
	ChangesRequested = "changes_requested"
	Commented        = "commented"
	Dismissed        = "dismissed"
)

// Review is one submitted review of a pull request.
type Review struct {
	ID     int64
	Author github.Author
	State  string
	// Commit is the commit the review was given on.
	Commit string
	At     time.Time
	Body   string
	// Edit is who last edited the review's body, and when; the zero Edit
	// means never edited.
	Edit github.Edit
}

// PRComment is a comment on a pull request: on its conversation, or, with
// Path set, on its diff: on Line of the file, or on the whole file when
// Line is 0. At is when it was written, or for one on the diff, when its
// review was submitted if that is later.
type PRComment struct {
	ID     int64
	Author github.Author
	Body   string
	At     time.Time
	Path   string
	Line   int
	// Edit is who last edited the comment, and when; the zero Edit means
	// never edited.
	Edit github.Edit
}

// Forge reads and writes one repo's issues. Every write is the daemon's own
// and is made as the App.
type Forge interface {
	// Now is the time by GitHub's clock.
	Now() time.Time
	// OpenIssues are the numbers of the repo's open issues, pull requests
	// left out, oldest first.
	OpenIssues(ctx context.Context) ([]int, error)
	// Snapshot reads one issue with its whole thread. The error for an
	// issue GitHub says doesn't exist matches ErrNoIssue.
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
	// CommentURL is the web address of a comment on an issue or a pull
	// request, built without asking GitHub.
	CommentURL(number int, comment int64) string
	// React adds the App's reaction, such as "eyes" or "+1", to a comment
	// on an issue's or a pull request's conversation, or with onLine to a
	// review comment on a line of a pull request, and returns its ID. One
	// the App has there already is no error, and its ID is returned.
	// Unreact removes one of the App's reactions from such a comment by
	// its ID; one that is gone already is no error.
	React(ctx context.Context, comment int64, onLine bool, content string) (int64, error)
	Unreact(ctx context.Context, comment int64, onLine bool, reaction int64) error
	// OpenChild files a new issue as a sub-issue of parent and returns its
	// number. It isn't idempotent: the caller looks for the child first.
	OpenChild(ctx context.Context, parent int, title, body string) (int, error)
	// Block makes number blocked by the issue by. A link that exists
	// already is no error. Unblock removes that link; one that is gone
	// already is no error.
	Block(ctx context.Context, number, by int) error
	Unblock(ctx context.Context, number, by int) error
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
	// ClosePR closes a pull request without merging it. One that is
	// closed already is no error.
	ClosePR(ctx context.Context, number int) error
	// Reviews lists a pull request's submitted reviews, oldest first, and
	// PRComments its comments, both kinds, oldest first. Each comes with
	// its last edit: anyone with write access can edit another's words,
	// which are then the editor's. One gone by the time its edit is read,
	// as a comment deleted since it was listed, is left out.
	Reviews(ctx context.Context, number int) ([]Review, error)
	PRComments(ctx context.Context, number int) ([]PRComment, error)
	// ReviewComment posts a review comment on path of pull request pr at
	// commit sha, its head, and returns its ID: on the whole file when line
	// is 0, else on that line of the file as the diff at sha has it.
	// DeleteReviewComment deletes one of the App's review comments; one
	// that is gone already is no error.
	ReviewComment(ctx context.Context, pr int, sha, path string, line int, body string) (int64, error)
	DeleteReviewComment(ctx context.Context, id int64) error
	// Merge squash-merges a pull request whose head is still sha, with the
	// pull request's title as the commit's subject. GitHub refusing it,
	// as for a missing approval or a failing required check, is an error
	// matching github.ErrNotMergeable.
	Merge(ctx context.Context, number int, sha string) error
	// Passed posts the daemon's check on a commit that passed the verify
	// commands, and the verifier when it ran, so a ruleset can require it.
	// A commit that has the check already is no error.
	Passed(ctx context.Context, sha, summary string) error
	// DeleteBranch deletes a branch; one that is gone already is no error.
	DeleteBranch(ctx context.Context, branch string) error
	// Tag creates the lightweight tag name on commit sha, as the App. A
	// name the repo has a tag of already, on sha or another commit, is an
	// error matching github.ErrTagExists, and moves nothing.
	Tag(ctx context.Context, name, sha string) error
	// BlobURL is the URL of the file at path in commit sha, raw, as an
	// image in a comment can show it.
	BlobURL(sha, path string) string
}

// V1Label is the prefix of v1's stage labels. An open issue that still
// carries one is v1's, and v2 leaves it alone until a human removes the
// label (docs/running.md, Cutover).
const V1Label = "stage:"

// Nodes reads every open issue as a node, and returns them by number with
// the numbers in GitHub's order. An issue that can't be read is logged and
// left out, so one bad thread doesn't stop a pass. An issue with a v1 stage
// label is left out too.
func Nodes(ctx context.Context, f Forge, appSlug string) (map[int]*node.Node, []int, error) {
	nodes, order, _, err := NodesAndTampered(ctx, f, appSlug)
	return nodes, order, err
}

// Tampered is an open issue whose summary comment someone other than the
// daemon edited last: FromSnapshot's error for it, and the snapshot it read.
type Tampered struct {
	Err  *node.TamperedError
	Snap *github.Snapshot
}

// NodesAndTampered reads the open issues as Nodes does, and also returns,
// in GitHub's order, those it left out because their summary comment was
// edited by someone else, for the conversation loop to say so on
// (docs/failures.md, Stalled nodes).
func NodesAndTampered(ctx context.Context, f Forge, appSlug string) (map[int]*node.Node, []int, []Tampered, error) {
	numbers, err := f.OpenIssues(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("list the open issues: %w", err)
	}
	nodes := map[int]*node.Node{}
	var order []int
	var tampered []Tampered
	for _, num := range numbers {
		snap, err := f.Snapshot(ctx, num)
		if err != nil {
			logr.Errorf("read #%d: %v", num, err)
			continue
		}
		v1 := slices.ContainsFunc(snap.Labels, func(l string) bool { return strings.HasPrefix(l, V1Label) })
		n, err := node.FromSnapshot(snap, appSlug)
		if err != nil {
			logr.Errorf("%v", err)
			var te *node.TamperedError
			if errors.As(err, &te) && !v1 {
				tampered = append(tampered, Tampered{Err: te, Snap: snap})
			}
			continue
		}
		if v1 {
			continue
		}
		nodes[num] = &n
		order = append(order, num)
	}
	return nodes, order, tampered, nil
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

// IssueState is what became of an issue in another repo, as Repos.State
// reads it.
type IssueState string

// The states of an issue in another repo. A closed issue whose
// state_reason isn't completed, as a duplicate, is StateNotPlanned.
// StateGone is GitHub's 404 or 410 for it, as for one deleted, and
// StateMoved is one GitHub answers from another repo, as for one
// transferred.
const (
	StateOpen       IssueState = "open"
	StateCompleted  IssueState = "completed"
	StateNotPlanned IssueState = "not planned"
	StateGone       IssueState = "gone"
	StateMoved      IssueState = "moved"
)

// Filed is an issue the App filed in another repo, as Repos.Filed lists
// it: StateOpen, StateCompleted or StateNotPlanned.
type Filed struct {
	Number int
	Title  string
	State  IssueState
}

// ErrBlockRefused is wrapped by the error of Repos.BlockBy when GitHub
// refuses the link, as it may between two repos, so a caller can log it
// and go on.
var ErrBlockRefused = errors.New("GitHub refused the blocked-by link")

// ErrNoIssue is wrapped by the error of Forge.Snapshot for an issue GitHub
// says doesn't exist, so a caller can tell it from a fault that may pass.
var ErrNoIssue = errors.New("no such issue")

// Repos reaches repos beside the daemon's own, each named as owner/name,
// through the App's installation there. Every write is the daemon's own
// and is made as the App.
type Repos interface {
	// Installed reports whether the App is installed on repo.
	Installed(ctx context.Context, repo string) (bool, error)
	// File files an issue in repo and returns its number. It isn't
	// idempotent: the caller looks for the issue first (Filed).
	File(ctx context.Context, repo, title, body string) (int, error)
	// Filed lists the issues, open and closed, that the App filed in repo
	// and whose body holds marker.
	Filed(ctx context.Context, repo, marker string) ([]Filed, error)
	// State reads what became of issue number of repo. A failure to read
	// it, other than its being gone or moved, is an error.
	State(ctx context.Context, repo string, number int) (IssueState, error)
	// MovedTo reads the repo, as owner/name, that issue number of repo
	// was moved to, which State says as StateMoved. It is "" for an issue
	// that wasn't moved.
	MovedTo(ctx context.Context, repo string, number int) (string, error)
	// BlockBy makes the daemon's own issue number blocked by issue by of
	// repo. A link that exists already is no error, and one GitHub
	// refuses is an error matching ErrBlockRefused.
	BlockBy(ctx context.Context, number int, repo string, by int) error
	// UnblockBy removes the link that makes the daemon's own issue number
	// blocked by issue by of repo. One that is gone already is no error.
	UnblockBy(ctx context.Context, number int, repo string, by int) error
}
