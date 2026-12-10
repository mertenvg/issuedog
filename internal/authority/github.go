package authority

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	gogithub "github.com/google/go-github/v92/github"
)

// GitHub is Access over the GitHub API for one repo.
type GitHub struct {
	API         *gogithub.Client
	Owner, Repo string
}

func notFound(resp *gogithub.Response) bool {
	return resp != nil && resp.StatusCode == http.StatusNotFound
}

// Permission implements Access.
func (g GitHub) Permission(ctx context.Context, login string) (string, bool, error) {
	p, resp, err := g.API.Repositories.GetPermissionLevel(ctx, g.Owner, g.Repo, login)
	if notFound(resp) {
		return "none", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("permission of %s on %s/%s: %w", login, g.Owner, g.Repo, err)
	}
	role := p.GetRoleName()
	if role == "" {
		role = p.GetPermission()
	}
	return role, p.GetUser().GetType() == "Bot", nil
}

// TeamMembers implements Access.
func (g GitHub) TeamMembers(ctx context.Context, team string) ([]string, error) {
	org, slug, _ := strings.Cut(team, "/")
	r, resp, err := g.API.Teams.IsTeamRepoBySlug(ctx, org, slug, g.Owner, g.Repo)
	if notFound(resp) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("access of @%s to %s/%s: %w", team, g.Owner, g.Repo, err)
	}
	if !r.GetPermissions().GetPush() && !r.GetPermissions().GetAdmin() {
		return nil, nil
	}
	var members []string
	opts := &gogithub.TeamListTeamMembersOptions{ListOptions: gogithub.ListOptions{PerPage: 100}}
	for {
		users, resp, err := g.API.Teams.ListTeamMembersBySlug(ctx, org, slug, opts)
		if notFound(resp) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("list members of @%s: %w", team, err)
		}
		for _, u := range users {
			members = append(members, u.GetLogin())
		}
		if resp.NextPage == 0 {
			return members, nil
		}
		opts.Page = resp.NextPage
	}
}

// Admins implements Access.
func (g GitHub) Admins(ctx context.Context) ([]string, error) {
	var admins []string
	opts := &gogithub.ListCollaboratorsOptions{Permission: "admin", ListOptions: gogithub.ListOptions{PerPage: 100}}
	for {
		users, resp, err := g.API.Repositories.ListCollaborators(ctx, g.Owner, g.Repo, opts)
		if err != nil {
			return nil, fmt.Errorf("list admins of %s/%s: %w", g.Owner, g.Repo, err)
		}
		for _, u := range users {
			admins = append(admins, u.GetLogin())
		}
		if resp.NextPage == 0 {
			return admins, nil
		}
		opts.Page = resp.NextPage
	}
}
