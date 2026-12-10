// Package authority answers who may do what on a repo in v2
// (docs/v2/roles.md): each user's role, which paths a codeowner owns, and
// whether the people behind a decision may make it.
package authority

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/hmarr/codeowners"
	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/repo"
)

// Role is what a user is on the repo, from least to most.
type Role int

const (
	// Outsider: no triage access or more, or a bot. Nothing an outsider
	// does counts, and Claude isn't shown what they write.
	Outsider Role = iota
	// Collaborator: triage access or more. Their input counts once an owner
	// or codeowner adopts it.
	Collaborator
	// Codeowner: named in CODEOWNERS, directly or through a team, with
	// write access.
	Codeowner
	// Owner: the admin role.
	Owner
)

func (r Role) String() string {
	return [...]string{"outsider", "collaborator", "codeowner", "owner"}[r]
}

// Need is what a decision needs from the people behind it (docs/v2/turns.md,
// Decisions).
type Need int

const (
	// NeedNothing: Claude's own proposal, or an action that is easy to undo.
	NeedNothing Need = iota
	// NeedSteer: any owner or codeowner.
	NeedSteer
	// NeedApproval: an owner, or a codeowner matching the plan's paths.
	NeedApproval
)

// Locations is the order GitHub looks for CODEOWNERS in. The first file
// found is the only one read.
var Locations = []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

// FileReader reads a file from the base branch. A missing file gives an
// error matching repo.ErrNotFound. *repo.Repo satisfies it.
type FileReader interface {
	ReadFile(ctx context.Context, path string) ([]byte, error)
}

// Access is what the roster asks GitHub.
type Access interface {
	// Permission is login's role name on the repo ("admin", "maintain",
	// "write", "triage", "read" or "none") and whether the account is a
	// bot. A login GitHub has no record of has the role "none".
	Permission(ctx context.Context, login string) (role string, bot bool, err error)
	// TeamMembers are the members of a team ("org/slug") that has write
	// access to the repo, or nil for a team without it or one that doesn't
	// exist.
	TeamMembers(ctx context.Context, team string) ([]string, error)
	// Admins are the logins of the users whose role on the repo is admin.
	Admins(ctx context.Context) ([]string, error)
}

// Roster answers role questions for one repo as of one read of CODEOWNERS.
// Make a new one each pass: roles are never remembered across passes
// (docs/v2/roles.md, Who is who). It is safe for both loops to share.
type Roster struct {
	access Access
	rules  codeowners.Ruleset

	mu    sync.Mutex
	perms map[string]perm
	teams map[string][]string
}

type perm struct {
	role string
	bot  bool
}

// Load reads CODEOWNERS from the base branch. A repo without one has no
// codeowners, only owners and collaborators.
func Load(ctx context.Context, files FileReader, access Access) (*Roster, error) {
	r := &Roster{access: access, perms: map[string]perm{}, teams: map[string][]string{}}
	for _, path := range Locations {
		data, err := files.ReadFile(ctx, path)
		if errors.Is(err, repo.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("load roles: read %s: %w", path, err)
		}
		r.rules = parse(path, data)
		break
	}
	return r, nil
}

// parse reads CODEOWNERS line by line, skipping a line that doesn't parse,
// as GitHub does.
func parse(path string, data []byte) codeowners.Ruleset {
	var rules codeowners.Ruleset
	for i, line := range strings.Split(string(data), "\n") {
		r, err := codeowners.ParseFile(strings.NewReader(line))
		if err != nil {
			logr.Warnf("%s: skipping line %d, as GitHub does: %v", path, i+1, err)
			continue
		}
		rules = append(rules, r...)
	}
	return rules
}

func (r *Roster) permission(ctx context.Context, login string) (perm, error) {
	login = strings.ToLower(login)
	if login == "" || strings.HasSuffix(login, "[bot]") {
		return perm{role: "none", bot: true}, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.perms[login]; ok {
		return p, nil
	}
	role, bot, err := r.access.Permission(ctx, login)
	if err != nil {
		return perm{}, fmt.Errorf("role of %s: %w", login, err)
	}
	p := perm{role: role, bot: bot}
	r.perms[login] = p
	return p, nil
}

func (r *Roster) team(ctx context.Context, team string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m, ok := r.teams[team]; ok {
		return m, nil
	}
	members, err := r.access.TeamMembers(ctx, team)
	if err != nil {
		return nil, fmt.Errorf("members of @%s: %w", team, err)
	}
	for i := range members {
		members[i] = strings.ToLower(members[i])
	}
	r.teams[team] = members
	return members, nil
}

// names reports whether rule names login, directly or through a team.
func (r *Roster) names(ctx context.Context, rule codeowners.Rule, login string) (bool, error) {
	for _, o := range rule.Owners {
		switch o.Type {
		case codeowners.UsernameOwner:
			if strings.EqualFold(o.Value, login) {
				return true, nil
			}
		case codeowners.TeamOwner:
			members, err := r.team(ctx, o.Value)
			if err != nil {
				return false, err
			}
			if slices.Contains(members, strings.ToLower(login)) {
				return true, nil
			}
		}
	}
	return false, nil
}

func writes(role string) bool { return role == "write" || role == "maintain" || role == "admin" }

// Role is login's role on the repo.
func (r *Roster) Role(ctx context.Context, login string) (Role, error) {
	p, err := r.permission(ctx, login)
	if err != nil {
		return Outsider, err
	}
	switch {
	case p.bot:
		return Outsider, nil
	case p.role == "admin":
		return Owner, nil
	case writes(p.role):
		for _, rule := range r.rules {
			named, err := r.names(ctx, rule, login)
			if err != nil {
				return Outsider, fmt.Errorf("role of %s: %w", login, err)
			}
			if named {
				return Codeowner, nil
			}
		}
		return Collaborator, nil
	case p.role == "triage":
		return Collaborator, nil
	}
	return Outsider, nil
}

// probe is a file path that stands for a plan's path, which may be a glob:
// each segment with a wildcard becomes a plain name, so CODEOWNERS can be
// matched against it. A real changed file is its own probe.
func probe(path string) string {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	for i, s := range segs {
		if strings.ContainsAny(s, "*?[") {
			segs[i] = strings.NewReplacer("**", "_", "*", "_", "?", "_", "[", "_", "]", "_").Replace(s)
		}
	}
	if strings.HasSuffix(path, "/") {
		segs = append(segs, "_")
	}
	return strings.Join(segs, "/")
}

// owners are the rule that decides each path, as CODEOWNERS' last match.
func (r *Roster) matching(paths []string) ([]codeowners.Rule, error) {
	var rules []codeowners.Rule
	for _, p := range paths {
		rule, err := r.rules.Match(probe(p))
		if err != nil {
			return nil, fmt.Errorf("match %q against CODEOWNERS: %w", p, err)
		}
		if rule != nil {
			rules = append(rules, *rule)
		}
	}
	return rules, nil
}

// MayApprove reports whether login may approve a node or pull request that
// touches paths: an owner always, and a codeowner when CODEOWNERS gives them
// at least one of the paths. With no paths named yet, any codeowner may.
func (r *Roster) MayApprove(ctx context.Context, login string, paths []string) (bool, error) {
	role, err := r.Role(ctx, login)
	if err != nil {
		return false, err
	}
	if role == Owner {
		return true, nil
	}
	if role != Codeowner {
		return false, nil
	}
	if len(paths) == 0 {
		return true, nil
	}
	rules, err := r.matching(paths)
	if err != nil {
		return false, err
	}
	for _, rule := range rules {
		named, err := r.names(ctx, rule, login)
		if err != nil {
			return false, err
		}
		if named {
			return true, nil
		}
	}
	return false, nil
}

// Allowed reports whether one of logins meets need for a node touching
// paths, and names the first who does.
func (r *Roster) Allowed(ctx context.Context, need Need, logins, paths []string) (bool, string, error) {
	if need == NeedNothing {
		return true, "", nil
	}
	for _, l := range logins {
		var ok bool
		if need == NeedApproval {
			var err error
			if ok, err = r.MayApprove(ctx, l, paths); err != nil {
				return false, "", err
			}
		} else {
			role, err := r.Role(ctx, l)
			if err != nil {
				return false, "", err
			}
			ok = role >= Codeowner
		}
		if ok {
			return true, l, nil
		}
	}
	return false, "", nil
}

// Owners are the repo's owners, sorted.
func (r *Roster) Owners(ctx context.Context) ([]string, error) {
	admins, err := r.access.Admins(ctx)
	if err != nil {
		return nil, fmt.Errorf("list owners: %w", err)
	}
	var out []string
	for _, a := range admins {
		role, err := r.Role(ctx, a)
		if err != nil {
			return nil, err
		}
		if role == Owner {
			out = append(out, a)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Approvers are the people to assign for an approval of paths: the
// codeowners CODEOWNERS gives those paths, or the owners when there are
// none (docs/v2/roles.md, Whom the daemon assigns). Sorted.
func (r *Roster) Approvers(ctx context.Context, paths []string) ([]string, error) {
	rules, err := r.matching(paths)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	add := func(login string) error {
		if seen[strings.ToLower(login)] {
			return nil
		}
		seen[strings.ToLower(login)] = true
		role, err := r.Role(ctx, login)
		if err != nil {
			return err
		}
		if role >= Codeowner {
			out = append(out, login)
		}
		return nil
	}
	for _, rule := range rules {
		for _, o := range rule.Owners {
			switch o.Type {
			case codeowners.UsernameOwner:
				if err := add(o.Value); err != nil {
					return nil, err
				}
			case codeowners.TeamOwner:
				members, err := r.team(ctx, o.Value)
				if err != nil {
					return nil, err
				}
				for _, m := range members {
					if err := add(m); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	if len(out) == 0 {
		return r.Owners(ctx)
	}
	slices.Sort(out)
	return out, nil
}
