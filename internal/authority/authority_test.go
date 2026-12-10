package authority

import (
	"context"
	"fmt"
	"testing"

	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/repo"
)

type files map[string]string

func (f files) ReadFile(_ context.Context, path string) ([]byte, error) {
	if s, ok := f[path]; ok {
		return []byte(s), nil
	}
	return nil, fmt.Errorf("%s: %w", path, repo.ErrNotFound)
}

type fake struct {
	roles map[string]string
	teams map[string][]string
	asked map[string]int
}

func (f *fake) Permission(_ context.Context, login string) (string, bool, error) {
	f.asked[login]++
	if login == "robot" {
		return "admin", true, nil
	}
	if r, ok := f.roles[login]; ok {
		return r, false, nil
	}
	return "none", false, nil
}

func (f *fake) TeamMembers(_ context.Context, team string) ([]string, error) {
	return f.teams[team], nil
}

func (f *fake) Admins(context.Context) ([]string, error) { return []string{"olga", "robot"}, nil }

const owners = `
* @olga
/internal/auth/ @Carl @acme/auth
*.md @dora @rita
this line [ is skipped
/docs/ @nobody
`

func roster(t *testing.T) (*Roster, *fake) {
	t.Helper()
	f := &fake{
		roles: map[string]string{"olga": "admin", "carl": "write", "tess": "maintain", "dora": "write",
			"rita": "read", "wes": "write", "trish": "triage"},
		teams: map[string][]string{"acme/auth": {"Tess"}},
		asked: map[string]int{},
	}
	r, err := Load(context.Background(), files{"CODEOWNERS": owners}, f)
	is.NoErr(t, err)
	return r, f
}

func TestRole(t *testing.T) {
	r, f := roster(t)
	ctx := context.Background()
	for login, want := range map[string]Role{
		"olga": Owner, "Carl": Codeowner, "tess": Codeowner, "dora": Codeowner,
		"rita": Outsider, "wes": Collaborator, "trish": Collaborator, "stranger": Outsider,
		"robot": Outsider, "issuedog[bot]": Outsider, "": Outsider,
	} {
		got, err := r.Role(ctx, login)
		is.NoErr(t, err)
		is.Equal(t, want, got, login)
	}
	_, err := r.Role(ctx, "olga")
	is.NoErr(t, err)
	is.Equal(t, 1, f.asked["olga"], "a role is asked for once per roster")
	is.Equal(t, 0, f.asked["issuedog[bot]"])
}

func TestMayApprove(t *testing.T) {
	r, _ := roster(t)
	ctx := context.Background()
	for _, c := range []struct {
		login string
		paths []string
		want  bool
	}{
		{"olga", []string{"anything"}, true},
		{"carl", []string{"internal/auth/**"}, true},
		{"tess", []string{"internal/auth/login.go"}, true},
		{"carl", []string{"internal/node/**"}, false},
		{"carl", []string{"internal/node/**", "internal/auth/x.go"}, true},
		{"carl", []string{"internal/auth/README.md"}, false},
		{"dora", []string{"internal/auth/README.md"}, true},
		{"dora", []string{"**/*.md"}, true},
		{"carl", nil, true},
		{"wes", nil, false},
		{"rita", []string{"x.md"}, false},
		{"stranger", nil, false},
	} {
		got, err := r.MayApprove(ctx, c.login, c.paths)
		is.NoErr(t, err)
		is.Equal(t, c.want, got, fmt.Sprintf("%s on %v", c.login, c.paths))
	}
}

func TestAllowed(t *testing.T) {
	r, _ := roster(t)
	ctx := context.Background()
	ok, by, err := r.Allowed(ctx, NeedNothing, nil, nil)
	is.NoErr(t, err)
	is.True(t, ok)
	is.Equal(t, "", by)

	ok, by, err = r.Allowed(ctx, NeedSteer, []string{"wes", "dora"}, []string{"internal/auth/x.go"})
	is.NoErr(t, err)
	is.True(t, ok, "any codeowner may steer")
	is.Equal(t, "dora", by)

	ok, _, err = r.Allowed(ctx, NeedApproval, []string{"wes", "dora"}, []string{"internal/auth/x.go"})
	is.NoErr(t, err)
	is.False(t, ok, "a codeowner of other paths may not approve")

	ok, by, err = r.Allowed(ctx, NeedApproval, []string{"wes", "dora", "olga"}, []string{"internal/auth/x.go"})
	is.NoErr(t, err)
	is.True(t, ok)
	is.Equal(t, "olga", by)
}

func TestApproversAndOwners(t *testing.T) {
	r, _ := roster(t)
	ctx := context.Background()

	got, err := r.Approvers(ctx, []string{"internal/auth/**", "README.md"})
	is.NoErr(t, err)
	is.Equal(t, []string{"Carl", "dora", "tess"}, got, "rita has no write access")

	got, err = r.Approvers(ctx, []string{"docs/guide.txt"})
	is.NoErr(t, err)
	is.Equal(t, []string{"olga"}, got, "nobody with access owns it, so the owners")

	got, err = r.Approvers(ctx, []string{"main.go"})
	is.NoErr(t, err)
	is.Equal(t, []string{"olga"}, got)

	got, err = r.Owners(ctx)
	is.NoErr(t, err)
	is.Equal(t, []string{"olga"}, got, "a bot admin is no owner")
}

func TestNoCodeowners(t *testing.T) {
	f := &fake{roles: map[string]string{"olga": "admin", "wes": "write"}, asked: map[string]int{}}
	r, err := Load(context.Background(), files{}, f)
	is.NoErr(t, err)
	role, err := r.Role(context.Background(), "wes")
	is.NoErr(t, err)
	is.Equal(t, Collaborator, role)
	got, err := r.Approvers(context.Background(), []string{"x"})
	is.NoErr(t, err)
	is.Equal(t, []string{"olga"}, got)
}
