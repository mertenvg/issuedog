// Package forgetest is an in-memory forge.Forge for tests.
package forgetest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
)

// Issue is one issue the fake holds.
type Issue struct {
	Number     int
	Title      string
	Body       string
	Author     github.Author
	Closed     bool
	NotPlanned bool
	Parent     int
	Labels     []string
	Assignees  []string
	CreatedAt  time.Time
	Comments   []github.Comment
	BlockedBy  []int
}

// Tag is a lightweight tag the fake holds: its name and the commit it is on.
type Tag struct {
	Name, SHA string
}

// Fake is a repo in memory. Its clock moves a second with every write, so
// events order as they happened. The zero value isn't usable; see New.
type Fake struct {
	mu        sync.Mutex
	App       string // the App's slug
	Clock     time.Time
	issues    map[int]*Issue
	order     []int
	nextID    int64
	reactions map[string][]github.Reaction // by "body:N", "comment:ID", or "line:ID" for a review comment on a line
	prs       map[int]*forge.PR
	reviews   map[int][]forge.Review
	prNotes   map[int][]forge.PRComment
	// Refuse makes Merge refuse a pull request, as branch protection would.
	Refuse map[int]bool
	// Checks are the commits Passed was called for.
	Checks []string
	// Deleted are the branches DeleteBranch removed.
	Deleted []string
	// Tags are the tags Tag created, in order.
	Tags []Tag
	// Log lists the writes made through the Forge, such as "comment #3".
	Log []string
	// Fail, when set, fails the write whose log line it returns an error
	// for.
	Fail func(write string) error
	// FailRead, when set, fails the read it returns an error for, such
	// as "snapshot #3".
	FailRead func(read string) error
}

// New returns an empty repo whose App is appSlug.
func New(appSlug string) *Fake {
	return &Fake{
		App: appSlug, Clock: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		issues: map[int]*Issue{}, prs: map[int]*forge.PR{}, reviews: map[int][]forge.Review{}, prNotes: map[int][]forge.PRComment{}, Refuse: map[int]bool{}, reactions: map[string][]github.Reaction{}, nextID: 100,
	}
}

func (f *Fake) tick() time.Time {
	f.Clock = f.Clock.Add(time.Second)
	return f.Clock
}

func (f *Fake) app() github.Author { return github.Author{Login: f.App + "[bot]", Type: "Bot"} }

func user(login string) github.Author { return github.Author{Login: login, Type: "User"} }

// Open files an issue as login, a human, and returns its number.
func (f *Fake) Open(login, title, body string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open(user(login), title, body, 0)
}

func (f *Fake) open(author github.Author, title, body string, parent int) int {
	n := len(f.order) + 1
	f.issues[n] = &Issue{Number: n, Title: title, Body: body, Author: author, Parent: parent, CreatedAt: f.tick()}
	f.order = append(f.order, n)
	return n
}

// OpenUnder files a sub-issue of parent as login, a human.
func (f *Fake) OpenUnder(parent int, login, title, body string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open(user(login), title, body, parent)
}

// Say posts a comment as login, a human, and returns its ID.
func (f *Fake) Say(number int, login, body string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.comment(number, user(login), body)
}

func (f *Fake) comment(number int, author github.Author, body string) int64 {
	f.nextID++
	is := f.issues[number]
	is.Comments = append(is.Comments, github.Comment{ID: f.nextID, Author: author, Body: body, CreatedAt: f.tick()})
	return f.nextID
}

// Rewrite edits a comment as login, a human, whoever wrote it.
func (f *Fake) Rewrite(comment int64, login, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.issues {
		for i := range is.Comments {
			if is.Comments[i].ID == comment {
				at := f.tick()
				is.Comments[i].Body, is.Comments[i].UpdatedAt = body, at
				is.Comments[i].Edit = github.Edit{By: user(login), At: at}
			}
		}
	}
}

// Delete deletes a comment, as a human would.
func (f *Fake) Delete(comment int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.issues {
		is.Comments = slices.DeleteFunc(is.Comments, func(c github.Comment) bool { return c.ID == comment })
	}
	f.tick()
}

// ThumbBody and ThumbComment add a 👍 as login.
func (f *Fake) ThumbBody(number int, login string) { f.react(fmt.Sprintf("body:%d", number), login) }
func (f *Fake) ThumbComment(comment int64, login string) {
	f.react(fmt.Sprintf("comment:%d", comment), login)
}

// ThumbBodyAsApp adds a 👍 to an issue's body as the App.
func (f *Fake) ThumbBodyAsApp(number int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.add(fmt.Sprintf("body:%d", number), f.app(), "+1")
}

func (f *Fake) react(key, login string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.add(key, user(login), "+1")
}

// add adds a reaction by who, unless who has it there already, and returns
// its ID.
func (f *Fake) add(key string, who github.Author, content string) int64 {
	for _, r := range f.reactions[key] {
		if r.User == who && r.Content == content {
			return r.ID
		}
	}
	f.nextID++
	f.reactions[key] = append(f.reactions[key], github.Reaction{ID: f.nextID, User: who, Content: content, CreatedAt: f.tick()})
	return f.nextID
}

// commentKey is the reactions' key of a comment: of one on a line with
// onLine, else of one on a conversation.
func commentKey(comment int64, onLine bool) string {
	if onLine {
		return fmt.Sprintf("line:%d", comment)
	}
	return fmt.Sprintf("comment:%d", comment)
}

// AppReactions are the contents of the App's reactions to a comment, such
// as "eyes", oldest first: to a review comment on a line with onLine, else
// to a comment on an issue's or a pull request's conversation.
func (f *Fake) AppReactions(comment int64, onLine bool) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.reactions[commentKey(comment, onLine)] {
		if r.User == f.app() {
			out = append(out, r.Content)
		}
	}
	return out
}

// SetClosed closes or reopens an issue, as a human would.
func (f *Fake) SetClosed(number int, closed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues[number].Closed = closed
	f.tick()
}

// Issue returns a copy of an issue, or nil.
func (f *Fake) Issue(number int) *Issue {
	f.mu.Lock()
	defer f.mu.Unlock()
	is, ok := f.issues[number]
	if !ok {
		return nil
	}
	cp := *is
	cp.Comments = slices.Clone(is.Comments)
	cp.Labels = slices.Clone(is.Labels)
	cp.Assignees = slices.Clone(is.Assignees)
	cp.BlockedBy = slices.Clone(is.BlockedBy)
	return &cp
}

// AppComments are the bodies of the App's comments on an issue, oldest
// first.
func (f *Fake) AppComments(number int) []string {
	var out []string
	for _, c := range f.Issue(number).Comments {
		if c.Author == f.app() {
			out = append(out, c.Body)
		}
	}
	return out
}

func (f *Fake) write(format string, args ...any) error {
	line := fmt.Sprintf(format, args...)
	if f.Fail != nil {
		if err := f.Fail(line); err != nil {
			return err
		}
	}
	f.Log = append(f.Log, line)
	return nil
}

// read fails a read as FailRead says.
func (f *Fake) read(format string, args ...any) error {
	if f.FailRead == nil {
		return nil
	}
	return f.FailRead(fmt.Sprintf(format, args...))
}

func (f *Fake) get(number int) (*Issue, error) {
	is, ok := f.issues[number]
	if !ok {
		return nil, fmt.Errorf("issue #%d: %w", number, forge.ErrNoIssue)
	}
	return is, nil
}

var _ forge.Forge = (*Fake)(nil)

func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Clock
}

func (f *Fake) OpenIssues(context.Context) ([]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []int
	for _, n := range f.order {
		if !f.issues[n].Closed {
			out = append(out, n)
		}
	}
	return out, nil
}

func (f *Fake) Snapshot(_ context.Context, number int) (*github.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.read("snapshot #%d", number); err != nil {
		return nil, err
	}
	is, err := f.get(number)
	if err != nil {
		return nil, err
	}
	return &github.Snapshot{
		Number: is.Number, Closed: is.Closed, Title: is.Title, Body: is.Body, Author: is.Author,
		CreatedAt: is.CreatedAt, Labels: slices.Clone(is.Labels), Assignees: slices.Clone(is.Assignees),
		Parent: is.Parent, Comments: slices.Clone(is.Comments),
	}, nil
}

func (f *Fake) BodyReactions(_ context.Context, number int) ([]github.Reaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reactions[fmt.Sprintf("body:%d", number)]), nil
}

func (f *Fake) CommentReactions(_ context.Context, comment int64) ([]github.Reaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reactions[fmt.Sprintf("comment:%d", comment)]), nil
}

func (f *Fake) Children(_ context.Context, number int) ([]forge.Child, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []forge.Child
	for _, n := range f.order {
		if is := f.issues[n]; is.Parent == number {
			out = append(out, forge.Child{Number: n, Title: is.Title, Closed: is.Closed})
		}
	}
	return out, nil
}

func (f *Fake) Comment(_ context.Context, number int, body string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.get(number); err != nil {
		return 0, err
	}
	if err := f.write("comment #%d", number); err != nil {
		return 0, err
	}
	return f.comment(number, f.app(), body), nil
}

func (f *Fake) EditComment(_ context.Context, comment int64, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.issues {
		for i := range is.Comments {
			if is.Comments[i].ID == comment {
				if err := f.write("edit comment on #%d", is.Number); err != nil {
					return err
				}
				// An edit by the App to its own comment doesn't move the
				// thread's clock for anyone else.
				is.Comments[i].Body = body
				is.Comments[i].Edit = github.Edit{By: f.app(), At: f.Clock}
				return nil
			}
		}
	}
	return fmt.Errorf("comment %d: not found", comment)
}

// CommentURL is an address in the fake's own repo, owner/repo.
func (f *Fake) CommentURL(number int, comment int64) string {
	return fmt.Sprintf("https://github.com/owner/repo/issues/%d#issuecomment-%d", number, comment)
}

func (f *Fake) React(_ context.Context, comment int64, onLine bool, content string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := commentKey(comment, onLine)
	if err := f.write("react %s to %s", content, strings.Replace(key, ":", " ", 1)); err != nil {
		return 0, err
	}
	return f.add(key, f.app(), content), nil
}

func (f *Fake) Unreact(_ context.Context, comment int64, onLine bool, reaction int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := commentKey(comment, onLine)
	if err := f.write("unreact %d from %s", reaction, strings.Replace(key, ":", " ", 1)); err != nil {
		return err
	}
	f.reactions[key] = slices.DeleteFunc(f.reactions[key], func(r github.Reaction) bool { return r.ID == reaction && r.User == f.app() })
	return nil
}

func (f *Fake) OpenChild(_ context.Context, parent int, title, body string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.get(parent); err != nil {
		return 0, err
	}
	if err := f.write("open child of #%d: %s", parent, title); err != nil {
		return 0, err
	}
	return f.open(f.app(), title, body, parent), nil
}

func (f *Fake) Block(_ context.Context, number, by int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	is, err := f.get(number)
	if err != nil {
		return err
	}
	if slices.Contains(is.BlockedBy, by) {
		return nil
	}
	// GitHub can't link an issue that doesn't exist, nor one to itself.
	if _, err := f.get(by); err != nil {
		return fmt.Errorf("make #%d blocked by #%d: %w", number, by, err)
	}
	if by == number {
		return fmt.Errorf("make #%d blocked by itself", number)
	}
	if err := f.write("block #%d by #%d", number, by); err != nil {
		return err
	}
	is.BlockedBy = append(is.BlockedBy, by)
	return nil
}

func (f *Fake) Unblock(_ context.Context, number, by int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	is, err := f.get(number)
	if err != nil {
		return err
	}
	i := slices.Index(is.BlockedBy, by)
	if i < 0 {
		return nil
	}
	if err := f.write("unblock #%d by #%d", number, by); err != nil {
		return err
	}
	is.BlockedBy = slices.Delete(is.BlockedBy, i, i+1)
	return nil
}

func edit(have, add, remove []string) []string {
	out := slices.DeleteFunc(slices.Clone(have), func(s string) bool { return slices.Contains(remove, s) })
	for _, a := range add {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

func (f *Fake) Assign(_ context.Context, number int, add, remove []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	is, err := f.get(number)
	if err != nil {
		return err
	}
	if err := f.write("assign #%d +%v -%v", number, add, remove); err != nil {
		return err
	}
	is.Assignees = edit(is.Assignees, add, remove)
	return nil
}

func (f *Fake) Label(_ context.Context, number int, add, remove []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	is, err := f.get(number)
	if err != nil {
		return err
	}
	if err := f.write("label #%d +%v -%v", number, add, remove); err != nil {
		return err
	}
	is.Labels = edit(is.Labels, add, remove)
	return nil
}

func (f *Fake) Close(_ context.Context, number int, done bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	is, err := f.get(number)
	if err != nil {
		return err
	}
	if err := f.write("close #%d done=%v", number, done); err != nil {
		return err
	}
	is.Closed, is.NotPlanned = true, !done
	f.tick()
	return nil
}

func (f *Fake) BlockersOpen(_ context.Context, number int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	is, err := f.get(number)
	if err != nil {
		return false, err
	}
	for _, b := range is.BlockedBy {
		if blocker, ok := f.issues[b]; ok && !blocker.Closed {
			return true, nil
		}
	}
	return false, nil
}

// A pull request shares the issues' numbers, as on GitHub, and takes
// comments and assignees like an issue.
func (f *Fake) OpenPR(_ context.Context, head, base, title, body string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, pr := range f.prs {
		if pr.Open && pr.Head == head && pr.Base == base {
			return 0, fmt.Errorf("open a pull request from %s: %w", head, github.ErrPullRequestExists)
		}
	}
	if err := f.write("open pull request %s -> %s: %s", head, base, title); err != nil {
		return 0, err
	}
	n := f.open(f.app(), title, body, 0)
	f.issues[n].Closed = true // not an open issue: OpenIssues leaves it out
	f.prs[n] = &forge.PR{Number: n, Head: head, Base: base, Title: title, Body: body, Open: true}
	return n, nil
}

func (f *Fake) PR(_ context.Context, number int) (forge.PR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr, ok := f.prs[number]
	if !ok {
		return forge.PR{}, fmt.Errorf("pull request #%d: not found", number)
	}
	// Its labels are its issue's, which Label sets.
	got := *pr
	got.Labels = slices.Clone(f.issues[number].Labels)
	return got, nil
}

func (f *Fake) EditPR(_ context.Context, number int, title, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr, ok := f.prs[number]
	if !ok {
		return fmt.Errorf("pull request #%d: not found", number)
	}
	if err := f.write("edit pull request #%d", number); err != nil {
		return err
	}
	pr.Title, pr.Body = title, body
	return nil
}

func (f *Fake) ClosePR(_ context.Context, number int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr, ok := f.prs[number]
	if !ok {
		return fmt.Errorf("pull request #%d: not found", number)
	}
	if !pr.Open {
		return nil
	}
	if err := f.write("close pull request #%d", number); err != nil {
		return err
	}
	pr.Open, pr.ClosedAt = false, f.tick()
	return nil
}

// SetPR changes a pull request as GitHub or a human would: its head's
// commit, or whether it is open or merged.
func (f *Fake) SetPR(number int, change func(*forge.PR)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.prs[number])
	f.tick()
}

// Review submits a review as login, a human, on the pull request's current
// head, and returns its ID.
func (f *Fake) Review(pr int, login, state, body string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.reviews[pr] = append(f.reviews[pr], forge.Review{
		ID: f.nextID, Author: user(login), State: state, Commit: f.prs[pr].HeadSHA, At: f.tick(), Body: body,
	})
	return f.nextID
}

// Note comments on a pull request as login, a human: on the file path of
// its diff, or on the conversation when path is "".
func (f *Fake) Note(pr int, login, path, body string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.prNotes[pr] = append(f.prNotes[pr], forge.PRComment{ID: f.nextID, Author: user(login), Body: body, At: f.tick(), Path: path})
	return f.nextID
}

// EditReview edits review id on a pull request as login, as anyone with
// write access can; "" is an editor GitHub doesn't name.
func (f *Fake) EditReview(pr int, id int64, login, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.IndexFunc(f.reviews[pr], func(r forge.Review) bool { return r.ID == id })
	f.reviews[pr][i].Body, f.reviews[pr][i].Edit = body, f.edit(login)
}

// EditNote edits comment id on a pull request as login, as anyone with
// write access can; "" is an editor GitHub doesn't name.
func (f *Fake) EditNote(pr int, id int64, login, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.IndexFunc(f.prNotes[pr], func(c forge.PRComment) bool { return c.ID == id })
	f.prNotes[pr][i].Body, f.prNotes[pr][i].Edit = body, f.edit(login)
}

// edit is an edit made now by login, or by nobody GitHub names for "".
func (f *Fake) edit(login string) github.Edit {
	e := github.Edit{At: f.tick()}
	if login != "" {
		e.By = user(login)
	}
	return e
}

func (f *Fake) Reviews(_ context.Context, number int) ([]forge.Review, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reviews[number]), nil
}

// PRComments lists the comments posted on a pull request with Comment or
// Say, which are on its conversation, and those Note made, as GitHub lists
// both kinds, oldest first.
func (f *Fake) PRComments(_ context.Context, number int) ([]forge.PRComment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []forge.PRComment
	if _, ok := f.prs[number]; ok {
		for _, c := range f.issues[number].Comments {
			out = append(out, forge.PRComment{ID: c.ID, Author: c.Author, Body: c.Body, At: c.CreatedAt, Edit: c.Edit})
		}
	}
	out = append(out, f.prNotes[number]...)
	slices.SortStableFunc(out, func(a, b forge.PRComment) int { return a.At.Compare(b.At) })
	return out, nil
}

// ReviewComment posts a review comment of the App's on path of a pull
// request, on line, or on the whole file for 0. The fake keeps no diff, so
// any path and line are taken, and sha is only logged.
func (f *Fake) ReviewComment(_ context.Context, pr int, sha, path string, line int, body string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.prs[pr]; !ok {
		return 0, fmt.Errorf("pull request #%d: not found", pr)
	}
	if err := f.write("review comment on #%d %s:%d at %s", pr, path, line, sha); err != nil {
		return 0, err
	}
	f.nextID++
	f.prNotes[pr] = append(f.prNotes[pr], forge.PRComment{ID: f.nextID, Author: f.app(), Body: body, At: f.tick(), Path: path, Line: line})
	return f.nextID, nil
}

func (f *Fake) DeleteReviewComment(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for pr, notes := range f.prNotes {
		i := slices.IndexFunc(notes, func(c forge.PRComment) bool { return c.ID == id && c.Path != "" })
		if i < 0 {
			continue
		}
		if err := f.write("delete review comment %d on #%d", id, pr); err != nil {
			return err
		}
		f.prNotes[pr] = slices.Delete(notes, i, i+1)
		return nil
	}
	return nil
}

// AppReviewComments are the App's review comments on a pull request's
// diff, oldest first.
func (f *Fake) AppReviewComments(pr int) []forge.PRComment {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []forge.PRComment
	for _, c := range f.prNotes[pr] {
		if c.Path != "" && c.Author == f.app() {
			out = append(out, c)
		}
	}
	return out
}

func (f *Fake) Merge(_ context.Context, number int, sha string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr, ok := f.prs[number]
	switch {
	case !ok:
		return fmt.Errorf("pull request #%d: not found", number)
	case f.Refuse[number] || !pr.Open:
		return fmt.Errorf("merge #%d: %w", number, github.ErrNotMergeable)
	case pr.HeadSHA != sha:
		return fmt.Errorf("merge #%d: %w", number, github.ErrHeadMoved)
	}
	if err := f.write("merge #%d at %s", number, sha); err != nil {
		return err
	}
	pr.Open, pr.Merged, pr.ClosedAt = false, true, f.tick()
	return nil
}

func (f *Fake) DeleteBranch(_ context.Context, branch string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.write("delete branch %s", branch); err != nil {
		return err
	}
	f.Deleted = append(f.Deleted, branch)
	return nil
}

func (f *Fake) Tag(_ context.Context, name, sha string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := slices.IndexFunc(f.Tags, func(t Tag) bool { return t.Name == name }); i >= 0 {
		return fmt.Errorf("tag %s at %s: it is at %s: %w", name, sha, f.Tags[i].SHA, github.ErrTagExists)
	}
	if err := f.write("tag %s at %s", name, sha); err != nil {
		return err
	}
	f.Tags = append(f.Tags, Tag{Name: name, SHA: sha})
	return nil
}

func (f *Fake) Passed(_ context.Context, sha, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.write("check passed on %s", sha); err != nil {
		return err
	}
	if !slices.Contains(f.Checks, sha) {
		f.Checks = append(f.Checks, sha)
	}
	return nil
}

// BlobURL is the file's URL on a host of the fake's own, naming sha and
// path as they are.
func (f *Fake) BlobURL(sha, path string) string {
	return "https://forge.test/blob/" + sha + "/" + path
}
