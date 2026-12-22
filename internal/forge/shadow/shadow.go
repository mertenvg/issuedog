// Package shadow wraps a forge so that nothing is written: every write is
// logged and kept in memory, and later reads show it, so the conversation
// loop sees its own summary and goes on as it would have
// (docs/build-order.md, Shadow run).
package shadow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
)

// ErrShadow is what the writes a shadow run never makes return: those of
// the work loop and the merge queue, which a shadow run doesn't start.
var ErrShadow = errors.New("not done in a shadow run")

// The numbers and IDs of what exists only in the shadow start here, far
// above any real one.
const (
	firstIssue   = 900_000_000
	firstComment = int64(1) << 60
)

// Forge is a forge whose writes go nowhere.
type Forge struct {
	// Real is read from, never written to.
	Real    forge.Forge
	AppSlug string
	// Only, when set, are the only real issues the shadow shows.
	Only []int

	mu       sync.Mutex
	issues   map[int]*issue // what the shadow changed, by issue; made-up issues too
	edits    map[int64]string
	comments int64
	made     int
}

// issue is what the shadow holds for one issue.
type issue struct {
	made      *github.Snapshot // a sub-issue that exists only here
	comments  []github.Comment
	labels    map[string]bool // true added, false removed
	assignees map[string]bool
	closed    bool
	kids      []forge.Child
}

var _ forge.Forge = (*Forge)(nil)

func (f *Forge) app() github.Author { return github.Author{Login: f.AppSlug + "[bot]", Type: "Bot"} }

// of returns the shadow's state for an issue, made on first use. The caller
// holds mu.
func (f *Forge) of(number int) *issue {
	if f.issues == nil {
		f.issues, f.edits = map[int]*issue{}, map[int64]string{}
	}
	is := f.issues[number]
	if is == nil {
		is = &issue{labels: map[string]bool{}, assignees: map[string]bool{}}
		f.issues[number] = is
	}
	return is
}

func would(format string, args ...any) {
	logr.Infof("shadow: would "+format, args...)
}

func (f *Forge) Now() time.Time { return f.Real.Now() }

func (f *Forge) OpenIssues(ctx context.Context) ([]int, error) {
	numbers, err := f.Real.OpenIssues(ctx)
	if err != nil {
		return nil, err
	}
	if len(f.Only) > 0 {
		numbers = slices.DeleteFunc(numbers, func(n int) bool { return !slices.Contains(f.Only, n) })
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	numbers = slices.DeleteFunc(numbers, func(n int) bool { return f.issues[n] != nil && f.issues[n].closed })
	var made []int
	for n, is := range f.issues {
		if is.made != nil && !is.closed {
			made = append(made, n)
		}
	}
	slices.Sort(made)
	return append(numbers, made...), nil
}

func toggle(have []string, changes map[string]bool) []string {
	out := slices.DeleteFunc(slices.Clone(have), func(s string) bool {
		on, ok := changes[s]
		return ok && !on
	})
	var add []string
	for s, on := range changes {
		if on && !slices.Contains(out, s) {
			add = append(add, s)
		}
	}
	slices.Sort(add)
	return append(out, add...)
}

func (f *Forge) Snapshot(ctx context.Context, number int) (*github.Snapshot, error) {
	f.mu.Lock()
	is := f.issues[number]
	made := is != nil && is.made != nil
	f.mu.Unlock()
	var snap *github.Snapshot
	if made {
		c := *is.made
		snap = &c
	} else {
		var err error
		if snap, err = f.Real.Snapshot(ctx, number); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	snap.Comments = slices.Clone(snap.Comments)
	if is != nil {
		snap.Comments = append(snap.Comments, is.comments...)
		snap.Labels = toggle(snap.Labels, is.labels)
		snap.Assignees = toggle(snap.Assignees, is.assignees)
		snap.Closed = snap.Closed || is.closed
	}
	for i, c := range snap.Comments {
		if body, ok := f.edits[c.ID]; ok {
			snap.Comments[i].Body = body
		}
	}
	return snap, nil
}

func (f *Forge) BodyReactions(ctx context.Context, number int) ([]github.Reaction, error) {
	if number >= firstIssue {
		return nil, nil
	}
	return f.Real.BodyReactions(ctx, number)
}

func (f *Forge) CommentReactions(ctx context.Context, comment int64) ([]github.Reaction, error) {
	if comment >= firstComment {
		return nil, nil // nobody can react to a comment that was never posted
	}
	return f.Real.CommentReactions(ctx, comment)
}

func (f *Forge) Children(ctx context.Context, number int) ([]forge.Child, error) {
	var kids []forge.Child
	if number < firstIssue {
		var err error
		if kids, err = f.Real.Children(ctx, number); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if is := f.issues[number]; is != nil {
		kids = append(slices.Clone(kids), is.kids...)
	}
	for i, k := range kids {
		if is := f.issues[k.Number]; is != nil && is.closed {
			kids[i].Closed = true
		}
	}
	return kids, nil
}

func (f *Forge) Comment(_ context.Context, number int, body string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.comments++
	id := firstComment + f.comments
	now := f.Real.Now()
	is := f.of(number)
	is.comments = append(is.comments, github.Comment{ID: id, Author: f.app(), Body: body, CreatedAt: now, UpdatedAt: now})
	would("comment on #%d:\n%s", number, body)
	return id, nil
}

func (f *Forge) EditComment(_ context.Context, comment int64, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.of(0) // makes the maps
	f.edits[comment] = body
	would("rewrite its comment %d:\n%s", comment, body)
	return nil
}

func (f *Forge) CommentURL(number int, comment int64) string {
	return f.Real.CommentURL(number, comment)
}

func (f *Forge) React(_ context.Context, comment int64, onLine bool, content string) (int64, error) {
	would("react %s to %s %d", content, commentKind(onLine), comment)
	return 0, nil
}

func (f *Forge) Unreact(_ context.Context, comment int64, onLine bool, reaction int64) error {
	would("remove its reaction %d from %s %d", reaction, commentKind(onLine), comment)
	return nil
}

func commentKind(onLine bool) string {
	if onLine {
		return "review comment"
	}
	return "comment"
}

func (f *Forge) OpenChild(_ context.Context, parent int, title, body string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.made++
	number := firstIssue + f.made
	now := f.Real.Now()
	f.of(number).made = &github.Snapshot{Number: number, Title: title, Body: body, Author: f.app(), CreatedAt: now, UpdatedAt: now, Parent: parent}
	p := f.of(parent)
	p.kids = append(p.kids, forge.Child{Number: number, Title: title})
	would("open the sub-issue %q under #%d, shown here as #%d:\n%s", title, parent, number, body)
	return number, nil
}

func (f *Forge) Block(_ context.Context, number, by int) error {
	would("make #%d blocked by #%d", number, by)
	return nil
}

func (f *Forge) Unblock(_ context.Context, number, by int) error {
	would("remove the link that makes #%d blocked by #%d", number, by)
	return nil
}

func (f *Forge) change(number int, what string, add, remove []string, pick func(*issue) map[string]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := pick(f.of(number))
	for _, s := range add {
		m[s] = true
	}
	for _, s := range remove {
		m[s] = false
	}
	if len(add) > 0 {
		would("add the %s %s to #%d", what, strings.Join(add, ", "), number)
	}
	if len(remove) > 0 {
		would("remove the %s %s from #%d", what, strings.Join(remove, ", "), number)
	}
}

func (f *Forge) Assign(_ context.Context, number int, add, remove []string) error {
	f.change(number, "assignees", add, remove, func(is *issue) map[string]bool { return is.assignees })
	return nil
}

func (f *Forge) Label(_ context.Context, number int, add, remove []string) error {
	f.change(number, "labels", add, remove, func(is *issue) map[string]bool { return is.labels })
	return nil
}

func (f *Forge) Close(_ context.Context, number int, done bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.of(number).closed = true
	as := "not planned"
	if done {
		as = "completed"
	}
	would("close #%d as %s", number, as)
	return nil
}

func (f *Forge) BlockersOpen(ctx context.Context, number int) (bool, error) {
	if number >= firstIssue {
		return false, nil
	}
	return f.Real.BlockersOpen(ctx, number)
}

func (f *Forge) PR(ctx context.Context, number int) (forge.PR, error) { return f.Real.PR(ctx, number) }

func (f *Forge) Reviews(ctx context.Context, number int) ([]forge.Review, error) {
	return f.Real.Reviews(ctx, number)
}

func (f *Forge) PRComments(ctx context.Context, number int) ([]forge.PRComment, error) {
	return f.Real.PRComments(ctx, number)
}

func (f *Forge) ReviewComment(_ context.Context, pr int, _, path string, _ int, _ string) (int64, error) {
	return 0, fmt.Errorf("comment on %s of pull request #%d: %w", path, pr, ErrShadow)
}

func (f *Forge) DeleteReviewComment(_ context.Context, id int64) error {
	return fmt.Errorf("delete review comment %d: %w", id, ErrShadow)
}

func (f *Forge) OpenPR(_ context.Context, head, base, _, _ string) (int, error) {
	return 0, fmt.Errorf("open a pull request from %s into %s: %w", head, base, ErrShadow)
}

func (f *Forge) EditPR(_ context.Context, number int, _, _ string) error {
	return fmt.Errorf("edit pull request #%d: %w", number, ErrShadow)
}

func (f *Forge) ClosePR(_ context.Context, number int) error {
	return fmt.Errorf("close pull request #%d: %w", number, ErrShadow)
}

func (f *Forge) Merge(_ context.Context, number int, _ string) error {
	return fmt.Errorf("merge pull request #%d: %w", number, ErrShadow)
}

func (f *Forge) Passed(_ context.Context, sha, _ string) error {
	return fmt.Errorf("post the check on %s: %w", sha, ErrShadow)
}

func (f *Forge) DeleteBranch(_ context.Context, branch string) error {
	return fmt.Errorf("delete %s: %w", branch, ErrShadow)
}

// Tag logs the tag it would create and creates none. As Close, it is no
// error, so the loop that tags goes on as it would have.
func (f *Forge) Tag(_ context.Context, name, sha string) error {
	would("tag %s at %s", name, sha)
	return nil
}

func (f *Forge) BlobURL(sha, path string) string { return f.Real.BlobURL(sha, path) }
