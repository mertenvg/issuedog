package forgetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/mertenvg/issuedog/internal/forge"
)

// Other is one issue of another repo that Repos holds.
type Other struct {
	Number int
	Title  string
	Body   string
	// Author is its author's login, "<slug>[bot]" for one the App filed.
	Author string
	State  forge.IssueState
	// MovedTo is the repo it was moved to, for one whose State is
	// StateMoved (Move).
	MovedTo string
}

// Repos is the repos beside the fake's own, in memory, for forge.Repos.
// The zero value isn't usable; see NewRepos.
type Repos struct {
	mu    sync.Mutex
	App   string // the App's slug
	repos map[string]*otherRepo
	// Log lists the writes made through Repos, such as "file in o/n: Title"
	// or "block #3 by o/n#7".
	Log []string
	// Fail, when set, fails the write whose log line it returns an error
	// for.
	Fail func(write string) error
}

// otherRepo is one repo Repos holds.
type otherRepo struct {
	installed bool
	refuse    bool // see RefuseLinks
	issues    []*Other
	links     map[int][]int // the daemon's issues it blocks, by its number
}

// NewRepos returns no repos, for an App whose slug is appSlug.
func NewRepos(appSlug string) *Repos {
	return &Repos{App: appSlug, repos: map[string]*otherRepo{}}
}

var _ forge.Repos = (*Repos)(nil)

// errNotInstalled is wrapped by the error of a call about a repo the App
// isn't installed on.
var errNotInstalled = errors.New("the App isn't installed there")

// of returns repo, named in any case, made on first use. The caller holds mu.
func (r *Repos) of(repo string) *otherRepo {
	key := strings.ToLower(repo)
	o := r.repos[key]
	if o == nil {
		o = &otherRepo{links: map[int][]int{}}
		r.repos[key] = o
	}
	return o
}

// installed returns repo if the App is installed there. The caller holds mu.
func (r *Repos) installed(repo string) (*otherRepo, error) {
	o := r.of(repo)
	if !o.installed {
		return nil, fmt.Errorf("%s: %w", repo, errNotInstalled)
	}
	return o, nil
}

// Install installs the App on repo.
func (r *Repos) Install(repo string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.of(repo).installed = true
}

// Add files an issue in repo as login, open, and returns its number. One
// by "<slug>[bot]" is as though the App had filed it.
func (r *Repos) Add(repo, login, title, body string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.add(r.of(repo), login, title, body)
}

func (r *Repos) add(o *otherRepo, login, title, body string) int {
	n := len(o.issues) + 1
	o.issues = append(o.issues, &Other{Number: n, Title: title, Body: body, Author: login, State: forge.StateOpen})
	return n
}

// SetState sets what became of issue number of repo, as a human or GitHub
// would: closed, deleted or moved.
func (r *Repos) SetState(repo string, number int, state forge.IssueState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.of(repo).issues[number-1].State = state
}

// Move moves issue number of repo to the repo to, as a human would
// transfer it: its state reads as moved.
func (r *Repos) Move(repo string, number int, to string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	is := r.of(repo).issues[number-1]
	is.State, is.MovedTo = forge.StateMoved, to
}

// RefuseLinks makes repo's issues refused as blockers of the daemon's own,
// as GitHub may refuse a link between two repos.
func (r *Repos) RefuseLinks(repo string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.of(repo).refuse = true
}

// Issue returns a copy of issue number of repo, or nil.
func (r *Repos) Issue(repo string, number int) *Other {
	r.mu.Lock()
	defer r.mu.Unlock()
	o := r.of(repo)
	if number < 1 || number > len(o.issues) {
		return nil
	}
	cp := *o.issues[number-1]
	return &cp
}

// BlockedBy lists the issues of repo that block the daemon's issue number,
// in the order linked.
func (r *Repos) BlockedBy(repo string, number int) []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.of(repo).links[number])
}

func (r *Repos) write(format string, args ...any) error {
	line := fmt.Sprintf(format, args...)
	if r.Fail != nil {
		if err := r.Fail(line); err != nil {
			return err
		}
	}
	r.Log = append(r.Log, line)
	return nil
}

func (r *Repos) Installed(_ context.Context, repo string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.of(repo).installed, nil
}

func (r *Repos) File(_ context.Context, repo, title, body string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, err := r.installed(repo)
	if err != nil {
		return 0, err
	}
	if err := r.write("file in %s: %s", repo, title); err != nil {
		return 0, err
	}
	return r.add(o, r.App+"[bot]", title, body), nil
}

// Filed lists the issues the App filed in repo whose body holds marker, by
// number. A gone or moved issue isn't listed, as GitHub wouldn't list it.
func (r *Repos) Filed(_ context.Context, repo, marker string) ([]forge.Filed, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, err := r.installed(repo)
	if err != nil {
		return nil, err
	}
	var out []forge.Filed
	for _, is := range o.issues {
		if is.Author == r.App+"[bot]" && strings.Contains(is.Body, marker) && is.State != forge.StateGone && is.State != forge.StateMoved {
			out = append(out, forge.Filed{Number: is.Number, Title: is.Title, State: is.State})
		}
	}
	return out, nil
}

// State reads an issue's state; one repo never had is gone, as GitHub's
// 404 says.
func (r *Repos) State(_ context.Context, repo string, number int) (forge.IssueState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, err := r.installed(repo)
	if err != nil {
		return "", err
	}
	if number < 1 || number > len(o.issues) {
		return forge.StateGone, nil
	}
	return o.issues[number-1].State, nil
}

func (r *Repos) MovedTo(_ context.Context, repo string, number int) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, err := r.installed(repo)
	if err != nil {
		return "", err
	}
	if number < 1 || number > len(o.issues) {
		return "", fmt.Errorf("read %s#%d: %w", repo, number, forge.ErrNoIssue)
	}
	return o.issues[number-1].MovedTo, nil
}

func (r *Repos) BlockBy(_ context.Context, number int, repo string, by int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	o := r.of(repo)
	if slices.Contains(o.links[number], by) {
		return nil
	}
	switch {
	case !o.installed || o.refuse:
		return fmt.Errorf("make #%d blocked by %s#%d: %w", number, repo, by, forge.ErrBlockRefused)
	case by < 1 || by > len(o.issues):
		return fmt.Errorf("read %s#%d: %w", repo, by, forge.ErrNoIssue)
	}
	if err := r.write("block #%d by %s#%d", number, repo, by); err != nil {
		return err
	}
	o.links[number] = append(o.links[number], by)
	return nil
}

func (r *Repos) UnblockBy(_ context.Context, number int, repo string, by int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	o := r.of(repo)
	i := slices.Index(o.links[number], by)
	if i < 0 {
		return nil
	}
	if err := r.write("unblock #%d by %s#%d", number, repo, by); err != nil {
		return err
	}
	o.links[number] = slices.Delete(o.links[number], i, i+1)
	return nil
}
