package release

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/repo"
)

// git runs git in dir, with no inherited GIT_* variables and no system or
// global config, and returns its trimmed stdout.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// remote is a local bare repo standing in for GitHub, with a work tree that
// commits and tags, and the daemon's bare clone of it.
type remote struct {
	t    *testing.T
	url  string
	work string
	bare *repo.Repo
}

func newRemote(t *testing.T) *remote {
	t.Helper()
	dir := t.TempDir()
	r := &remote{t: t, url: filepath.Join(dir, "remote.git"), work: filepath.Join(dir, "work")}
	git(t, dir, "init", "--bare", "--quiet", "--initial-branch=main", r.url)
	git(t, dir, "init", "--quiet", "--initial-branch=main", r.work)
	r.bare = repo.New(r.url, filepath.Join(dir, "bare.git"))
	return r
}

// commit makes an empty commit with subject on the work tree's HEAD and
// returns its SHA.
func (r *remote) commit(subject string) string {
	r.t.Helper()
	git(r.t, r.work, "commit", "--quiet", "--allow-empty", "-m", subject)
	return git(r.t, r.work, "rev-parse", "HEAD")
}

// tag tags the work tree's HEAD with name, lightweight.
func (r *remote) tag(name string) {
	r.t.Helper()
	git(r.t, r.work, "tag", name)
}

// next pushes main and every tag to the remote, syncs the bare clone and
// returns the next version for main's tip, or "none".
func (r *remote) next() string {
	r.t.Helper()
	ctx := context.Background()
	git(r.t, r.work, "push", "--quiet", "--tags", r.url, "main")
	if err := r.bare.Sync(ctx, ""); err != nil {
		r.t.Fatalf("Sync: %v", err)
	}
	tip, err := r.bare.Resolve(ctx, "main")
	if err != nil {
		r.t.Fatal(err)
	}
	v, ok, err := Next(ctx, r.bare, tip)
	if err != nil {
		r.t.Fatalf("Next: %v", err)
	}
	if !ok {
		return "none"
	}
	return v.String()
}

func TestNext(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		build func(r *remote)
		want  string
	}{
		{"no tag, feat", func(r *remote) {
			r.commit("chore: start")
			r.commit("feat: add it")
			r.commit("fix: mend it")
		}, "v0.1.0"},
		{"no tag, no feat", func(r *remote) {
			r.commit("chore: start")
			r.commit("fix: mend it")
		}, "v0.0.1"},
		{"tag, feat after", func(r *remote) {
			r.commit("feat: start")
			r.tag("v1.2.3")
			r.commit("fix: mend it")
			r.commit("feat: add it")
		}, "v1.3.0"},
		{"tag, fix and chore after", func(r *remote) {
			r.commit("feat: start")
			r.tag("v1.2.3")
			r.commit("fix: mend it")
			r.commit("chore: tidy")
			r.commit("update the docs, feat: none")
		}, "v1.2.4"},
		{"feat before the tag only", func(r *remote) {
			r.commit("feat: start")
			r.tag("v0.4.0")
			r.commit("fix: mend it")
		}, "v0.4.1"},
		{"major never moves", func(r *remote) {
			r.commit("feat: start")
			r.tag("v1.9.9")
			r.commit("feat: add it")
		}, "v1.10.0"},
		{"annotated tag", func(r *remote) {
			r.commit("chore: start")
			git(r.t, r.work, "tag", "--annotate", "-m", "release", "v0.3.0")
			r.commit("feat: add it")
		}, "v0.4.0"},
		{"tagged tip", func(r *remote) {
			r.commit("feat: start")
			r.tag("v0.1.0")
		}, "none"},
		{"tagged tip, annotated", func(r *remote) {
			r.commit("feat: start")
			git(r.t, r.work, "tag", "--annotate", "-m", "release", "v0.1.0")
		}, "none"},
		{"tip tagged below the latest", func(r *remote) {
			r.commit("feat: start")
			r.tag("v1.0.0")
			r.commit("fix: mend it")
			r.tag("v0.9.0")
		}, "none"},
		{"tip tagged with a v* tag that isn't a version", func(r *remote) {
			r.commit("feat: start")
			r.tag("v0.1.0")
			r.commit("fix: mend it")
			r.tag("v0.1.1-rc1")
		}, "none"},
		{"tip tagged with another tag", func(r *remote) {
			r.commit("feat: start")
			r.tag("v0.1.0")
			r.commit("fix: mend it")
			r.tag("stable")
		}, "v0.1.1"},
		{"tag off the tip's history", func(r *remote) {
			start := r.commit("feat: start")
			r.tag("v0.2.0")
			r.commit("fix: mend it")
			git(r.t, r.work, "checkout", "--quiet", "--detach", start)
			r.commit("feat: elsewhere")
			r.tag("v5.0.0")
			git(r.t, r.work, "checkout", "--quiet", "main")
		}, "v0.2.1"},
		{"only tag off the tip's history", func(r *remote) {
			r.commit("fix: start")
			git(r.t, r.work, "checkout", "--quiet", "--detach")
			r.commit("feat: elsewhere")
			r.tag("v5.0.0")
			git(r.t, r.work, "checkout", "--quiet", "main")
		}, "v0.0.1"},
		{"versions that aren't vMAJOR.MINOR.PATCH beside one that is", func(r *remote) {
			r.commit("feat: start")
			r.tag("v0.2.0")
			r.tag("v2")
			r.tag("v3.0")
			r.tag("v1.0.0-rc1")
			r.tag("v9.0.0.0")
			r.tag("version-9")
			r.commit("fix: mend it")
		}, "v0.2.1"},
		{"highest, not latest", func(r *remote) {
			r.commit("feat: start")
			r.tag("v0.10.0")
			r.commit("fix: mend it")
			r.tag("v0.9.0")
			r.commit("fix: mend it again")
		}, "v0.10.1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRemote(t)
			tt.build(r)
			if got := r.next(); got != tt.want {
				t.Errorf("Next = %s, want %s", got, tt.want)
			}
		})
	}
}

// TestNextNoSubjects gives no version when no commit lies between the
// latest tag and the commit, which git gives only for a tagged commit, so
// a fake history stands in.
func TestNextNoSubjects(t *testing.T) {
	t.Parallel()
	h := fakeHistory{tags: []repo.Tag{{Name: "v0.1.0", Commit: strings.Repeat("a", 40)}}}
	if v, ok, err := Next(context.Background(), h, strings.Repeat("b", 40)); ok || err != nil {
		t.Errorf("Next = %s, %t, %v; want none", v, ok, err)
	}
	h.tags = nil
	if v, ok, err := Next(context.Background(), h, strings.Repeat("b", 40)); ok || err != nil {
		t.Errorf("Next with no tags = %s, %t, %v; want none", v, ok, err)
	}
}

// fakeHistory answers Next with fixed tags and subjects.
type fakeHistory struct {
	tags     []repo.Tag
	subjects []string
}

func (h fakeHistory) Tags(context.Context, string) ([]repo.Tag, error) { return h.tags, nil }

func (h fakeHistory) Subjects(context.Context, string, string) ([]string, error) {
	return h.subjects, nil
}

func TestParse(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		in   string
		want Version
	}{
		{"v0.0.0", Version{}},
		{"v1.2.3", Version{1, 2, 3}},
		{"v10.20.300", Version{10, 20, 300}},
	} {
		got, err := Parse(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("Parse(%q) = %v, %v; want %v", tt.in, got, err, tt.want)
		}
		if got.String() != tt.in {
			t.Errorf("Parse(%q).String() = %q", tt.in, got.String())
		}
	}
	for _, in := range []string{
		"", "v", "v2", "v1.2", "1.2.3", "V1.2.3", "v1.2.3.4", "v1.0.0-rc1", "v1.0.0+build",
		"v01.2.3", "v1.02.3", "v1..3", "v1.2.", "v-1.2.3", "v+1.2.3", "v1.2.3 ", " v1.2.3",
		"vv1.2.3", "v1.2.99999999999999999999",
	} {
		if got, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %v, want an error", in, got)
		}
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	ordered := []Version{{0, 0, 0}, {0, 0, 9}, {0, 1, 0}, {0, 9, 0}, {0, 10, 0}, {1, 0, 0}, {1, 0, 1}, {2, 0, 0}}
	for i, v := range ordered {
		for j, w := range ordered {
			want := 0
			switch {
			case i < j:
				want = -1
			case i > j:
				want = 1
			}
			if got := v.Compare(w); got != want {
				t.Errorf("%s.Compare(%s) = %d, want %d", v, w, got, want)
			}
		}
	}
}
