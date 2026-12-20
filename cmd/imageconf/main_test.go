package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mertenvg/issuedog/internal/imageconf"
	"github.com/mertenvg/issuedog/internal/is"
)

func TestRun(t *testing.T) {
	dir := t.TempDir()
	is.NoErr(t, os.WriteFile(filepath.Join(dir, imageconf.Path), []byte("apt_packages: [jq, curl]\ngo_tools: [x.io/a@v1]\n"), 0o644))
	out := filepath.Join(t.TempDir(), "image")
	is.NoErr(t, run([]string{"-dir", dir, "-out", out, "-apt", "git", "-go", ""}))
	apt, err := os.ReadFile(filepath.Join(out, "apt-packages"))
	is.NoErr(t, err)
	is.Equal(t, "jq\ncurl\ngit\n", string(apt), "one entry per line")
	goTools, err := os.ReadFile(filepath.Join(out, "go-tools"))
	is.NoErr(t, err)
	is.Equal(t, "x.io/a@v1\n", string(goTools))

	dir = t.TempDir()
	is.NoErr(t, run([]string{"-dir", dir, "-out", out}))
	apt, err = os.ReadFile(filepath.Join(out, "apt-packages"))
	is.NoErr(t, err)
	is.Equal(t, "", string(apt), "no tools write an empty list")
	goTools, err = os.ReadFile(filepath.Join(out, "go-tools"))
	is.NoErr(t, err)
	is.Equal(t, "", string(goTools))
}

func TestRunRefuses(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(t.TempDir(), "image")
	is.Err(t, run([]string{"-dir", dir}), "want -out")
	is.Err(t, run([]string{"-dir", dir, "-out", out, "-go", "x.io/a"}), `IMAGE_GO_TOOLS has "x.io/a", which is not module@version`)
	is.NoErr(t, os.WriteFile(filepath.Join(dir, imageconf.LocalPath), []byte("npm: [x]\n"), 0o644))
	is.Err(t, run([]string{"-dir", dir, "-out", out}), "parse local.conf.yaml", "field npm not found")
	_, err := os.Stat(out)
	is.True(t, os.IsNotExist(err), "a malformed layer writes no list")
}
