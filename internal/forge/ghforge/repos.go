package ghforge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	gogithub "github.com/google/go-github/v92/github"

	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
)

// Repos is the repos beside the daemon's own, each reached through the
// App's installation there, which GitHub's repository-installation lookup
// finds with the App's JWT, so no setting names it.
type Repos struct {
	// Client is the daemon's, for its own repo, Owner/Repo.
	Client *github.Client
	Owner  string
	Repo   string
	// AppSlug is the App's; the issues it files are by "<slug>[bot]".
	AppSlug string

	// A repo's installation is looked up the first time the repo is
	// reached, and a client is kept for each installation for the
	// daemon's lifetime, so its token is minted once and renewed.
	mu       sync.Mutex
	installs map[string]int64 // by repo, in lower case
	clients  map[int64]*github.Client
}

var _ forge.Repos = (*Repos)(nil)

// errNotInstalled is wrapped by the error for a repo the App isn't
// installed on, or that doesn't exist.
var errNotInstalled = errors.New("the App isn't installed there")

// split reads repo as owner/name.
func split(repo string) (owner, name string, err error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("repo %q: not owner/name", repo)
	}
	return owner, name, nil
}

// Installed asks GitHub every time, so an installation added or removed
// since is seen.
func (r *Repos) Installed(ctx context.Context, repo string) (bool, error) {
	owner, name, err := split(repo)
	if err != nil {
		return false, err
	}
	id, err := r.Client.RepositoryInstallation(ctx, owner, name)
	if err != nil {
		return false, err
	}
	return id != 0, nil
}

// client returns the client for repo's installation, looking it up the
// first time the repo is reached. A repo with no installation is an error
// wrapping errNotInstalled, and isn't kept, so it's looked up again.
func (r *Repos) client(ctx context.Context, repo string) (*github.Client, error) {
	key := strings.ToLower(repo)
	r.mu.Lock()
	id := r.installs[key]
	r.mu.Unlock()
	if id == 0 {
		owner, name, err := split(repo)
		if err != nil {
			return nil, err
		}
		if id, err = r.Client.RepositoryInstallation(ctx, owner, name); err != nil {
			return nil, err
		}
		if id == 0 {
			return nil, fmt.Errorf("%s: %w", repo, errNotInstalled)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.installs == nil {
		r.installs, r.clients = map[string]int64{}, map[int64]*github.Client{}
	}
	r.installs[key] = id
	if c := r.clients[id]; c != nil {
		return c, nil
	}
	c, err := r.Client.ForInstallation(id)
	if err != nil {
		return nil, fmt.Errorf("a client for installation %d, on %s: %w", id, repo, err)
	}
	r.clients[id] = c
	return c, nil
}

func (r *Repos) File(ctx context.Context, repo, title, body string) (int, error) {
	owner, name, err := split(repo)
	if err != nil {
		return 0, err
	}
	c, err := r.client(ctx, repo)
	if err != nil {
		return 0, err
	}
	is, err := c.CreateChild(ctx, owner, name, github.NewChild{Title: title, Body: body})
	if err != nil {
		return 0, err
	}
	return is.GetNumber(), nil
}

// Filed lists repo's issues by the App, every page, pull requests left out.
func (r *Repos) Filed(ctx context.Context, repo, marker string) ([]forge.Filed, error) {
	owner, name, err := split(repo)
	if err != nil {
		return nil, err
	}
	c, err := r.client(ctx, repo)
	if err != nil {
		return nil, err
	}
	opts := &gogithub.IssueListByRepoOptions{State: "all", Creator: r.AppSlug + "[bot]"}
	opts.ListOptions.PerPage = 100
	var out []forge.Filed
	for is, err := range c.Issues.ListByRepoIter(ctx, owner, name, opts) {
		if err != nil {
			return nil, fmt.Errorf("list the issues the App filed in %s: %w", repo, err)
		}
		if is.IsPullRequest() || !strings.Contains(is.GetBody(), marker) {
			continue
		}
		out = append(out, forge.Filed{Number: is.GetNumber(), Title: is.GetTitle(), State: stateOf(is)})
	}
	return out, nil
}

// stateOf is an issue's state as GitHub gives it: open, or closed as
// completed, or else as not planned.
func stateOf(is *gogithub.Issue) forge.IssueState {
	switch {
	case is.GetState() != "closed":
		return forge.StateOpen
	case is.GetStateReason() == "completed":
		return forge.StateCompleted
	}
	return forge.StateNotPlanned
}

// State reads the issue through repo's installation. GitHub answers for a
// transferred issue with a 301, which the client follows to the issue in
// its new repo (github.IssueMoved).
func (r *Repos) State(ctx context.Context, repo string, number int) (forge.IssueState, error) {
	owner, name, err := split(repo)
	if err != nil {
		return "", err
	}
	c, err := r.client(ctx, repo)
	if err != nil {
		return "", err
	}
	is, resp, err := c.Issues.Get(ctx, owner, name, number)
	if resp != nil && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone) {
		return forge.StateGone, nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s#%d: %w", repo, number, err)
	}
	if github.IssueMoved(owner, name, resp, is) != nil {
		return forge.StateMoved, nil
	}
	return stateOf(is), nil
}

// MovedTo reads the issue as State does, and names its new repo from the
// repository_url GitHub answers it with.
func (r *Repos) MovedTo(ctx context.Context, repo string, number int) (string, error) {
	owner, name, err := split(repo)
	if err != nil {
		return "", err
	}
	c, err := r.client(ctx, repo)
	if err != nil {
		return "", err
	}
	is, resp, err := c.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return "", fmt.Errorf("read %s#%d: %w", repo, number, err)
	}
	if github.IssueMoved(owner, name, resp, is) == nil {
		return "", nil
	}
	u := is.GetRepositoryURL()
	i := strings.LastIndex(u, "/repos/")
	if i < 0 {
		return "", fmt.Errorf("read %s#%d: it was moved, and GitHub doesn't say where: %q", repo, number, u)
	}
	return u[i+len("/repos/"):], nil
}

// BlockBy reads the other issue through its repo's installation for the ID
// GitHub's dependency write takes, the one Block uses, and writes the link
// through the daemon's client. A repo the App isn't installed on can't be
// read, so its link is refused too.
func (r *Repos) BlockBy(ctx context.Context, number int, repo string, by int) error {
	owner, name, err := split(repo)
	if err != nil {
		return err
	}
	have, err := r.Client.BlockedBy(ctx, r.Owner, r.Repo, number)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(have, func(b *gogithub.Issue) bool { return b.GetNumber() == by && inRepo(b, repo) }) {
		return nil
	}
	c, err := r.client(ctx, repo)
	if errors.Is(err, errNotInstalled) {
		return fmt.Errorf("make %s/%s#%d blocked by %s#%d: %w: %w", r.Owner, r.Repo, number, repo, by, forge.ErrBlockRefused, err)
	}
	if err != nil {
		return err
	}
	is, _, err := c.Issues.Get(ctx, owner, name, by)
	if err != nil {
		return fmt.Errorf("read %s#%d: %w", repo, by, err)
	}
	err = r.Client.AddBlockedBy(ctx, r.Owner, r.Repo, number, is.GetID())
	if er := (*gogithub.ErrorResponse)(nil); errors.As(err, &er) && er.Response != nil &&
		er.Response.StatusCode >= 400 && er.Response.StatusCode < 500 {
		return fmt.Errorf("%w: %w", forge.ErrBlockRefused, err)
	}
	return err
}

// UnblockBy finds the other issue's ID among the daemon's issue's
// blockers, matching its repo by the repository URL, and removes the link
// through the daemon's client, so the other repo isn't reached.
func (r *Repos) UnblockBy(ctx context.Context, number int, repo string, by int) error {
	if _, _, err := split(repo); err != nil {
		return err
	}
	return unblock(ctx, r.Client, r.Owner, r.Repo, number, repo, by)
}
