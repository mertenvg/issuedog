package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/is"
)

// checkout makes a checkout holding .issuedog/config.yaml with repo and,
// unless local is "-", .issuedog/config.local.yaml with local.
func checkout(t *testing.T, repo, local string) string {
	t.Helper()
	dir := t.TempDir()
	is.NoErr(t, os.MkdirAll(filepath.Join(dir, ".issuedog"), 0o755))
	is.NoErr(t, os.WriteFile(filepath.Join(dir, config.Path), []byte(repo), 0o644))
	if local != "-" {
		is.NoErr(t, os.WriteFile(filepath.Join(dir, LocalPath), []byte(local), 0o644))
	}
	return dir
}

func TestMerge(t *testing.T) {
	is.Equal(t, []string{"a", "b", "c", "d", "e"}, merge(aptName, []string{"a", "b", "c"}, []string{"c", "d", "e"}), "two layers make a union in order")
	is.Equal(t, []string{"a@v1", "b@v1", "c@v2", "d@v1"}, merge(goModule, []string{"a@v1", "b@v1"}, []string{"b@v1", "c@v1"}, []string{"c@v2", "d@v1"}), "three layers, the settings line last")
	is.Equal(t, []string{"x.io/a@v1.0.0", "x.io/b@v1"}, merge(goModule, []string{"x.io/a@v2.0.0", "x.io/b@v1"}, []string{"x.io/a@v1.0.0"}), "the later layer's version wins in place, even when it is lower")
	is.Equal(t, []string{"jq", "curl=8.0", "git"}, merge(aptName, []string{"jq", "curl"}, []string{"curl=8.0", "git"}), "an apt package is matched by its name before =")
	is.Equal(t, []string{"jq", "curl"}, merge(aptName, []string{"jq", "curl=8.0"}, nil, []string{"curl"}), "a bare name replaces a pinned one")
	is.Len(t, 0, merge(aptName, nil, nil, nil), "no layer names nothing")
}

func TestMerged(t *testing.T) {
	dir := checkout(t, `
image:
  apt_packages: [a, b, c]
  go_tools: [x.io/a@v1, x.io/b@v1]
`, `
image:
  apt_packages: [c, d, e]
  go_tools: [x.io/b@v1, x.io/c@v1]
`)
	got, err := merged(dir, "", "x.io/c@v2  x.io/d@v1\n")
	is.NoErr(t, err)
	is.Equal(t, []string{"a", "b", "c", "d", "e"}, got.AptPackages, "the two files' union")
	is.Equal(t, []string{"x.io/a@v1", "x.io/b@v1", "x.io/c@v2", "x.io/d@v1"}, got.GoTools, "the three layers in order, the settings line winning")

	got, err = merged(dir, "e=1.0 f", "")
	is.NoErr(t, err)
	is.Equal(t, []string{"a", "b", "c", "d", "e=1.0", "f"}, got.AptPackages, "the settings line's package replaces the local file's")

	dir = checkout(t, "image: { go_tools: [x.io/a@v9] }", "image: { go_tools: [x.io/a@v1] }")
	got, err = merged(dir, "", "")
	is.NoErr(t, err)
	is.Equal(t, []string{"x.io/a@v1"}, got.GoTools, "the local file wins over the repo file, whatever the versions")
	is.Len(t, 0, got.AptPackages)

	dir = checkout(t, "image: { apt_packages: [jq], go_tools: [x.io/a@v1] }", "-")
	got, err = merged(dir, "", "")
	is.NoErr(t, err)
	is.Equal(t, config.Image{AptPackages: []string{"jq"}, GoTools: []string{"x.io/a@v1"}}, got, "no local file and empty lines add nothing")

	dir = checkout(t, "base_branch: main", "# nothing yet\n")
	got, err = merged(dir, "", "")
	is.NoErr(t, err)
	is.Len(t, 0, got.AptPackages, "no image section anywhere names nothing")
	is.Len(t, 0, got.GoTools)

	dir = checkout(t, "image: { apt_packages: [jq] }", "image: { go_tools: [x.io/a@v1] }")
	got, err = merged(dir, "", "")
	is.NoErr(t, err)
	is.Equal(t, config.Image{AptPackages: []string{"jq"}, GoTools: []string{"x.io/a@v1"}}, got, "a key missing from a file adds nothing to it")
}

func TestMergedRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ repo, local, apt, goTools, want, also string }{
		"a repo tool with no version":     {"image: { go_tools: [x.io/a] }", "-", "", "", `validate .issuedog/config.yaml: image.go_tools has "x.io/a", which is not module@version`, ""},
		"a local tool with no version":    {"", "image: { go_tools: [x.io/a] }", "", "", `validate .issuedog/config.local.yaml: image.go_tools has "x.io/a", which is not module@version`, ""},
		"a settings tool with no version": {"", "-", "", "x.io/a@v1 x.io/b", `IMAGE_GO_TOOLS has "x.io/b", which is not module@version`, ""},
		"a settings tool with an empty @": {"", "-", "", "x.io/b@", `IMAGE_GO_TOOLS has "x.io/b@", which is not module@version`, ""},
		"an unknown key in the repo file": {"image: { npm: [x] }", "-", "", "", "parse .issuedog/config.yaml", "field npm not found"},
		"an unknown image key locally":    {"", "image: { npm: [x] }", "", "", "parse .issuedog/config.local.yaml", "field npm not found"},
		"another top-level key locally":   {"", "image: {}\nverify: { commands: [x] }", "", "", "parse .issuedog/config.local.yaml", "field verify not found"},
		"a local file that isn't YAML":    {"", "image: [", "", "", "parse .issuedog/config.local.yaml", ""},
		"two documents locally":           {"", "image: {}\n---\nimage: {}", "", "", "parse .issuedog/config.local.yaml: more than one YAML document", ""},
		"an empty local package":          {"", "image: { apt_packages: [''] }", "", "", `validate .issuedog/config.local.yaml: image.apt_packages has ""`, ""},
	} {
		t.Log(name)
		_, err := merged(checkout(t, tc.repo, tc.local), tc.apt, tc.goTools)
		is.Err(t, err, tc.want, tc.also)
	}
}

func TestRun(t *testing.T) {
	dir := checkout(t, "image: { apt_packages: [jq, curl], go_tools: [x.io/a@v1] }", "-")
	out := filepath.Join(t.TempDir(), "image")
	is.NoErr(t, run([]string{"-dir", dir, "-out", out, "-apt", "git", "-go", ""}))
	apt, err := os.ReadFile(filepath.Join(out, "apt-packages"))
	is.NoErr(t, err)
	is.Equal(t, "jq\ncurl\ngit\n", string(apt), "one entry per line")
	goTools, err := os.ReadFile(filepath.Join(out, "go-tools"))
	is.NoErr(t, err)
	is.Equal(t, "x.io/a@v1\n", string(goTools))

	dir = checkout(t, "", "-")
	is.NoErr(t, run([]string{"-dir", dir, "-out", out}))
	apt, err = os.ReadFile(filepath.Join(out, "apt-packages"))
	is.NoErr(t, err)
	is.Equal(t, "", string(apt), "no tools write an empty list")

	is.Err(t, run([]string{"-dir", dir}), "want -out")
	is.Err(t, run([]string{"-dir", dir, "-out", out, "-go", "x.io/a"}), `IMAGE_GO_TOOLS has "x.io/a"`)
}
