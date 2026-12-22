package shadow

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/mertenvg/issuedog/internal/forge"
)

// Repos is the repos beside the daemon's own, written to nowhere: an issue
// it would file is logged and kept in memory, so it is listed and read as
// open later, and a link it would make is logged.
type Repos struct {
	// Real is read from, never written to.
	Real forge.Repos

	mu    sync.Mutex
	filed map[string][]filed // by repo, in lower case
	made  int
}

// filed is an issue the shadow filed.
type filed struct {
	number      int
	title, body string
}

var _ forge.Repos = (*Repos)(nil)

func (r *Repos) Installed(ctx context.Context, repo string) (bool, error) {
	return r.Real.Installed(ctx, repo)
}

func (r *Repos) File(_ context.Context, repo, title, body string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.filed == nil {
		r.filed = map[string][]filed{}
	}
	r.made++
	number := firstIssue + r.made
	key := strings.ToLower(repo)
	r.filed[key] = append(r.filed[key], filed{number, title, body})
	would("file in %s: %s, shown here as #%d:\n%s", repo, title, number, body)
	return number, nil
}

func (r *Repos) Filed(ctx context.Context, repo, marker string) ([]forge.Filed, error) {
	out, err := r.Real.Filed(ctx, repo, marker)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out = slices.Clone(out)
	for _, f := range r.filed[strings.ToLower(repo)] {
		if strings.Contains(f.body, marker) {
			out = append(out, forge.Filed{Number: f.number, Title: f.title, State: forge.StateOpen})
		}
	}
	return out, nil
}

func (r *Repos) State(ctx context.Context, repo string, number int) (forge.IssueState, error) {
	r.mu.Lock()
	mine := slices.ContainsFunc(r.filed[strings.ToLower(repo)], func(f filed) bool { return f.number == number })
	r.mu.Unlock()
	if mine {
		return forge.StateOpen, nil
	}
	return r.Real.State(ctx, repo, number)
}

func (r *Repos) MovedTo(ctx context.Context, repo string, number int) (string, error) {
	r.mu.Lock()
	mine := slices.ContainsFunc(r.filed[strings.ToLower(repo)], func(f filed) bool { return f.number == number })
	r.mu.Unlock()
	if mine {
		return "", nil
	}
	return r.Real.MovedTo(ctx, repo, number)
}

func (r *Repos) BlockBy(_ context.Context, number int, repo string, by int) error {
	would("make #%d blocked by %s#%d", number, repo, by)
	return nil
}

func (r *Repos) UnblockBy(_ context.Context, number int, repo string, by int) error {
	would("remove the link that makes #%d blocked by %s#%d", number, repo, by)
	return nil
}
