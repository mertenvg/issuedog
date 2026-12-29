package appkey

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestImportHubTokenWritesAndReplaces imports a token with surrounding
// whitespace, then another over it, under a umask that would deny all
// access, and loads each back trimmed.
func TestImportHubTokenWritesAndReplaces(t *testing.T) {
	path := filepath.Join(t.TempDir(), HubTokenName)
	defer syscall.Umask(syscall.Umask(0o777))
	for _, tt := range []struct{ in, want string }{{"  idw_first\n", "idw_first"}, {"idw_second", "idw_second"}} {
		if err := ImportHubToken(path, strings.NewReader(tt.in)); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != tt.want {
			t.Errorf("file holds %q, %v; want %q", got, err, tt.want)
		}
		if got, err := LoadHubToken(path); err != nil || got != tt.want {
			t.Errorf("LoadHubToken = %q, %v; want %q", got, err, tt.want)
		}
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Errorf("mode %04o, want 0600", info.Mode().Perm())
		}
	}
}

// TestImportHubTokenRefusesBadInput leaves the old file, and no temp file,
// for an input that is empty, only whitespace or too long.
func TestImportHubTokenRefusesBadInput(t *testing.T) {
	for name, tt := range map[string]struct{ in, want string }{
		"empty":         {"", "input is empty"},
		"whitespace":    {" \n\t\n", "input is empty"},
		"over the size": {strings.Repeat("a", maxHubTokenSize+1), "input is over"},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, HubTokenName)
		if err := ImportHubToken(path, strings.NewReader("old")); err != nil {
			t.Fatal(err)
		}
		if err := ImportHubToken(path, strings.NewReader(tt.in)); err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want one naming the path and containing %q", name, err, tt.want)
		}
		if got, _ := os.ReadFile(path); string(got) != "old" {
			t.Errorf("%s: the old token became %q", name, got)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("%s: %d files in the directory, want only the token", name, len(entries))
		}
	}
}

// TestLoadHubTokenRefuses refuses what Load refuses of a key, with the
// same message shape, and an empty file. It passes another uid for the
// wrong owner: tests can't chown.
func TestLoadHubTokenRefuses(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	type refusal struct {
		path string
		uid  int
		want string
	}
	cases := map[string]refusal{
		"wrong owner": {write("owned", "idw_x", 0o600), os.Getuid() + 1, "owned by uid"},
		"missing":     {filepath.Join(dir, "missing"), os.Getuid(), "no such file"},
		"directory":   {dir, os.Getuid(), "not a regular file"},
		"empty":       {write("empty", " \n", 0o600), os.Getuid(), "the file is empty"},
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o644} {
		cases[fmt.Sprintf("mode %04o", mode)] = refusal{write(fmt.Sprintf("loose-%04o", mode), "idw_x", mode), os.Getuid(),
			fmt.Sprintf("mode %04o gives access to group or others, want 0600", mode)}
	}
	for name, tt := range cases {
		if _, err := loadHubToken(tt.path, tt.uid); err == nil || !strings.HasPrefix(err.Error(), "hub token") ||
			!strings.Contains(err.Error(), tt.path) || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want one naming the hub token's path and containing %q", name, err, tt.want)
		}
	}
}

func TestHubTokenPath(t *testing.T) {
	if got, want := HubTokenPath("/srv/issuedog/state"), "/srv/issuedog/state/hub-token"; got != want {
		t.Errorf("HubTokenPath = %q, want %q", got, want)
	}
}
