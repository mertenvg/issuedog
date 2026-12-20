package imageconf

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mertenvg/issuedog/internal/is"
)

func TestParse(t *testing.T) {
	l, err := Parse(Path, []byte(`
apt_packages: [postgresql-client, protobuf-compiler=3.21.12-11]
go_tools: [google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6, golang.org/x/tools/cmd/stringer@latest]
`))
	is.NoErr(t, err)
	is.Equal(t, []string{"postgresql-client", "protobuf-compiler=3.21.12-11"}, l.AptPackages)
	is.Equal(t, []string{"google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6", "golang.org/x/tools/cmd/stringer@latest"}, l.GoTools)

	l, err = Parse(LocalPath, []byte("go_tools: [x.io/a@v1]"))
	is.NoErr(t, err)
	is.Equal(t, Lists{GoTools: []string{"x.io/a@v1"}}, l, "one key without the other")

	l, err = Parse(Path, nil)
	is.NoErr(t, err)
	is.Equal(t, Lists{}, l, "an empty file names nothing")

	l, err = Parse(Path, []byte("# nothing yet\napt_packages: []\ngo_tools: []\n"))
	is.NoErr(t, err)
	is.Len(t, 0, l.AptPackages, "empty lists name nothing")
	is.Len(t, 0, l.GoTools)
}

func TestParseRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ file, yaml, want, also string }{
		"an unknown key":           {Path, "npm_packages: [x]", "parse image.conf.yaml", "field npm_packages not found"},
		"a daemon key":             {LocalPath, "verify: { commands: [x] }", "parse local.conf.yaml", "field verify not found"},
		"invalid YAML":             {LocalPath, "apt_packages: [", "parse local.conf.yaml", ""},
		"two documents":            {Path, "apt_packages: []\n---\ngo_tools: []", "parse image.conf.yaml: more than one YAML document", ""},
		"packages as a string":     {Path, "apt_packages: jq", "parse image.conf.yaml", "cannot unmarshal"},
		"an empty package":         {Path, "apt_packages: [jq, '']", `image.conf.yaml: apt_packages has "", which is empty or holds whitespace`, ""},
		"a package with a space":   {LocalPath, "apt_packages: ['jq curl']", `local.conf.yaml: apt_packages has "jq curl", which is empty or holds whitespace`, ""},
		"a package with a tab":     {Path, "apt_packages: [\"jq\\t\"]", `image.conf.yaml: apt_packages has "jq\t", which is empty`, ""},
		"an empty tool":            {Path, "go_tools: ['']", `image.conf.yaml: go_tools has "", which is empty or holds whitespace`, ""},
		"a tool with a space":      {Path, "go_tools: ['x.io/a @v1']", `image.conf.yaml: go_tools has "x.io/a @v1", which is empty or holds whitespace`, ""},
		"a tool with no version":   {LocalPath, "go_tools: [x.io/a@v1, x.io/b]", `local.conf.yaml: go_tools has "x.io/b", which is not module@version`, ""},
		"a tool with an empty @":   {Path, "go_tools: ['x.io/a@']", `image.conf.yaml: go_tools has "x.io/a@", which is not module@version`, ""},
		"a tool with no module":    {Path, "go_tools: ['@v1']", `image.conf.yaml: go_tools has "@v1", which is not module@version`, ""},
		"a tool with two versions": {Path, "go_tools: ['x.io/a@v1@v2']", `image.conf.yaml: go_tools has "x.io/a@v1@v2", which is not module@version`, ""},
	} {
		t.Log(name)
		_, err := Parse(tc.file, []byte(tc.yaml))
		is.Err(t, err, tc.want, tc.also)
	}
}

func TestSettings(t *testing.T) {
	l, err := Settings(" jq  curl=8.0\n", "x.io/a@v1\tx.io/b@latest")
	is.NoErr(t, err)
	is.Equal(t, Lists{AptPackages: []string{"jq", "curl=8.0"}, GoTools: []string{"x.io/a@v1", "x.io/b@latest"}}, l, "split on spaces")

	l, err = Settings("", "")
	is.NoErr(t, err)
	is.Len(t, 0, l.AptPackages, "empty lines name nothing")
	is.Len(t, 0, l.GoTools)

	_, err = Settings("", "x.io/a@v1 x.io/b")
	is.Err(t, err, `IMAGE_GO_TOOLS has "x.io/b", which is not module@version`)
	_, err = Settings("", "x.io/b@")
	is.Err(t, err, `IMAGE_GO_TOOLS has "x.io/b@", which is not module@version`)
}

func TestMerge(t *testing.T) {
	is.Equal(t, []string{"a", "b", "c", "d", "e"}, merge(aptName, []string{"a", "b", "c"}, []string{"c", "d", "e"}), "two layers make a union in order")
	is.Equal(t, []string{"a@v1", "b@v1", "c@v2", "d@v1"}, merge(goModule, []string{"a@v1", "b@v1"}, []string{"b@v1", "c@v1"}, []string{"c@v2", "d@v1"}), "three layers, the settings line last")
	is.Equal(t, []string{"x.io/a@v1.0.0", "x.io/b@v1"}, merge(goModule, []string{"x.io/a@v2.0.0", "x.io/b@v1"}, []string{"x.io/a@v1.0.0"}), "the later layer's version wins in place, even when it is lower")
	is.Equal(t, []string{"x.io/a@v3", "x.io/b@v1"}, merge(goModule, []string{"x.io/a@v2", "x.io/b@v1"}, []string{"x.io/a@v3"}), "and when it is higher")
	is.Equal(t, []string{"jq", "curl=8.0", "git"}, merge(aptName, []string{"jq", "curl"}, []string{"curl=8.0", "git"}), "an apt package is matched by its name before =")
	is.Equal(t, []string{"jq", "curl"}, merge(aptName, []string{"jq", "curl=8.0"}, nil, []string{"curl"}), "a bare name replaces a pinned one")
	is.Len(t, 0, merge(aptName, nil, nil, nil), "no layer names nothing")

	got := Merge(
		Lists{AptPackages: []string{"a", "b"}, GoTools: []string{"x.io/a@v1"}},
		Lists{GoTools: []string{"x.io/a@v0"}},
		Lists{AptPackages: []string{"b=2"}},
	)
	is.Equal(t, Lists{AptPackages: []string{"a", "b=2"}, GoTools: []string{"x.io/a@v0"}}, got, "each list on its own")
}

// checkout makes a checkout holding image.conf.yaml with image and
// local.conf.yaml with local, each unless it is "-".
func checkout(t *testing.T, image, local string) string {
	t.Helper()
	dir := t.TempDir()
	if image != "-" {
		is.NoErr(t, os.WriteFile(filepath.Join(dir, Path), []byte(image), 0o644))
	}
	if local != "-" {
		is.NoErr(t, os.WriteFile(filepath.Join(dir, LocalPath), []byte(local), 0o644))
	}
	return dir
}

func TestLoad(t *testing.T) {
	dir := checkout(t, `
apt_packages: [a, b, c]
go_tools: [x.io/a@v1, x.io/b@v1]
`, `
apt_packages: [c, d, e]
go_tools: [x.io/b@v1, x.io/c@v1]
`)
	got, err := Load(dir, "", "x.io/c@v2  x.io/d@v1\n")
	is.NoErr(t, err)
	is.Equal(t, []string{"a", "b", "c", "d", "e"}, got.AptPackages, "the two files' union")
	is.Equal(t, []string{"x.io/a@v1", "x.io/b@v1", "x.io/c@v2", "x.io/d@v1"}, got.GoTools, "the three layers in order, the settings line winning")

	got, err = Load(dir, "e=1.0 f", "")
	is.NoErr(t, err)
	is.Equal(t, []string{"a", "b", "c", "d", "e=1.0", "f"}, got.AptPackages, "the settings line's package replaces the local file's")

	got, err = Load(checkout(t, "go_tools: [x.io/a@v9]", "go_tools: [x.io/a@v1]"), "", "")
	is.NoErr(t, err)
	is.Equal(t, Lists{GoTools: []string{"x.io/a@v1"}}, got, "the local file wins over the image file, whatever the versions")

	got, err = Load(checkout(t, "apt_packages: [jq]\ngo_tools: [x.io/a@v1]", "-"), "", "")
	is.NoErr(t, err)
	is.Equal(t, Lists{AptPackages: []string{"jq"}, GoTools: []string{"x.io/a@v1"}}, got, "no local file and empty lines add nothing")

	got, err = Load(checkout(t, "-", "apt_packages: [jq]"), "", "x.io/a@v1")
	is.NoErr(t, err)
	is.Equal(t, Lists{AptPackages: []string{"jq"}, GoTools: []string{"x.io/a@v1"}}, got, "no image file adds nothing")

	got, err = Load(checkout(t, "apt_packages: [jq]", "go_tools: [x.io/a@v1]"), "", "")
	is.NoErr(t, err)
	is.Equal(t, Lists{AptPackages: []string{"jq"}, GoTools: []string{"x.io/a@v1"}}, got, "a key missing from a file adds nothing to it")

	got, err = Load(checkout(t, "-", "-"), "", "")
	is.NoErr(t, err)
	is.Equal(t, Lists{}, got, "no layer names nothing")
}

func TestLoadRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ image, local, apt, goTools, want, also string }{
		"an image tool with no version":   {"go_tools: [x.io/a]", "-", "", "", `image.conf.yaml: go_tools has "x.io/a", which is not module@version`, ""},
		"a local tool with no version":    {"-", "go_tools: [x.io/a]", "", "", `local.conf.yaml: go_tools has "x.io/a", which is not module@version`, ""},
		"a settings tool with no version": {"-", "-", "", "x.io/a@v1 x.io/b", `IMAGE_GO_TOOLS has "x.io/b", which is not module@version`, ""},
		"an unknown key in the image":     {"npm: [x]", "-", "", "", "parse image.conf.yaml", "field npm not found"},
		"an unknown key locally":          {"-", "image: { apt_packages: [x] }", "", "", "parse local.conf.yaml", "field image not found"},
		"a local file that isn't YAML":    {"-", "go_tools: [", "", "", "parse local.conf.yaml", ""},
	} {
		t.Log(name)
		_, err := Load(checkout(t, tc.image, tc.local), tc.apt, tc.goTools)
		is.Err(t, err, tc.want, tc.also)
	}
}
