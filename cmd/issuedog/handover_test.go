package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/logtest"
)

func TestCheckUpdateBin(t *testing.T) {
	t.Parallel()
	const path, uid = "/work/go/bin/issuedog", 10001
	for _, tc := range []struct {
		name  string
		mode  fs.FileMode
		owner uint32
		want  string // "" for no error
	}{
		{"the daemon's 0755", 0o755, uid, ""},
		{"the daemon's 0700", 0o700, uid, ""},
		{"root's 0755", 0o755, 0, ""},
		{"read-only", 0o555, uid, ""},
		{"agent's", 0o755, 10002, path + ": owned by uid 10002, not the daemon's uid 10001 or root"},
		{"group-writable", 0o775, uid, path + ": mode 0775 is group-writable"},
		{"world-writable", 0o757, uid, path + ": mode 0757 is world-writable"},
		{"group- and world-writable", 0o777, 0, path + ": mode 0777 is group- and world-writable"},
		{"a symlink", fs.ModeSymlink | 0o777, uid, path + ": a symlink, not a regular file"},
		{"a directory", fs.ModeDir | 0o755, uid, path + ": not a regular file"},
		{"a pipe", fs.ModeNamedPipe | 0o600, uid, path + ": not a regular file"},
		{"agent's and group-writable", 0o775, 10002, path + ": owned by uid 10002, not the daemon's uid 10001 or root"},
	} {
		err := checkUpdateBin(path, tc.mode, tc.owner, uid)
		if got := ""; err != nil {
			got = err.Error()
			if got != tc.want {
				t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
			}
		} else if tc.want != "" {
			t.Errorf("%s: got no error, want %q", tc.name, tc.want)
		}
	}
}

func TestCheckUpdateDir(t *testing.T) {
	t.Parallel()
	const dir, uid = "/work/go/bin", 10001
	for _, tc := range []struct {
		name  string
		mode  fs.FileMode
		owner uint32
		want  string // "" for no error
	}{
		{"the daemon's 0755", fs.ModeDir | 0o755, uid, ""},
		{"the daemon's 0700", fs.ModeDir | 0o700, uid, ""},
		{"root's 0755", fs.ModeDir | 0o755, 0, ""},
		{"root's sticky and world-writable", fs.ModeDir | fs.ModeSticky | 0o777, 0, ""},
		{"sticky and group-writable", fs.ModeDir | fs.ModeSticky | 0o775, uid, ""},
		{"agent's", fs.ModeDir | 0o755, 10002, dir + ": owned by uid 10002, not the daemon's uid 10001 or root"},
		{"agent's and sticky", fs.ModeDir | fs.ModeSticky | 0o777, 10002, dir + ": owned by uid 10002, not the daemon's uid 10001 or root"},
		{"group-writable", fs.ModeDir | 0o775, uid, dir + ": mode 0775 is group-writable"},
		{"world-writable", fs.ModeDir | 0o757, 0, dir + ": mode 0757 is world-writable"},
		{"group- and world-writable", fs.ModeDir | 0o777, uid, dir + ": mode 0777 is group- and world-writable"},
		{"a symlink", fs.ModeSymlink | 0o777, uid, dir + ": a symlink, not a directory"},
		{"a regular file", 0o755, uid, dir + ": not a directory"},
	} {
		err := checkUpdateDir(dir, tc.mode, tc.owner, uid)
		if got := ""; err != nil {
			got = err.Error()
			if got != tc.want {
				t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
			}
		} else if tc.want != "" {
			t.Errorf("%s: got no error, want %q", tc.name, tc.want)
		}
	}
}

func TestUpdateDirs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path, work string
		want       []string
	}{
		{"/work/go/bin/issuedog", "/work", []string{"/work", "/work/go", "/work/go/bin"}},
		{"/work/go/bin/issuedog", "/work/", []string{"/work", "/work/go", "/work/go/bin"}},
		{"/work/issuedog", "/work", []string{"/work"}},
		{"/srv/w/go/bin/issuedog", "/srv/w", []string{"/srv/w", "/srv/w/go", "/srv/w/go/bin"}},
		{"/opt/bin/issuedog", "/work", []string{"/", "/opt", "/opt/bin"}},
		{"/workspace/bin/issuedog", "/work", []string{"/", "/workspace", "/workspace/bin"}},
		{"/work", "/work", []string{"/"}},
		{"/issuedog", "/work", []string{"/"}},
		{"/work/../opt/issuedog", "/work", []string{"/", "/opt"}},
		{"/home/x/bin/issuedog", "/", []string{"/", "/home", "/home/x", "/home/x/bin"}},
	} {
		got, err := updateDirs(tc.path, tc.work)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("updateDirs(%q, %q) = %q, %v; want %q", tc.path, tc.work, got, err, tc.want)
		}
	}
}

// fakeHandOver makes the running binary the file at running, and records
// each exec, which fails with errExec, as a real one returns only when it
// fails.
func fakeHandOver(t *testing.T, running string) *[][]string {
	t.Helper()
	var execs [][]string
	oldExecutable, oldExec := executable, execUpdate
	t.Cleanup(func() { executable, execUpdate = oldExecutable, oldExec })
	executable = func() (string, error) { return running, nil }
	execUpdate = func(path string, argv, env []string) error {
		execs = append(execs, append(append([]string{path}, argv...), env...))
		return errExec
	}
	return &execs
}

var errExec = errors.New("exec refused by the test")

// writeBin writes a file at path with mode perm, whatever the umask.
func writeBin(t *testing.T, path string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

func TestRunHandsOver(t *testing.T) {
	// Not parallel: it reads the process-wide logr output, and run sets the
	// paths.
	keepPaths(t)
	dir := t.TempDir()
	running, update, loose, link := filepath.Join(dir, "image"), filepath.Join(dir, "update"), filepath.Join(dir, "loose"), filepath.Join(dir, "link")
	writeBin(t, running, 0o750)
	writeBin(t, update, 0o755)
	writeBin(t, loose, 0o775)
	if err := os.Symlink(update, link); err != nil {
		t.Fatal(err)
	}
	// An update in a group-writable directory, and one through a symlink to
	// a directory.
	looseDir, linkDir := filepath.Join(dir, "loose-dir"), filepath.Join(dir, "link-dir")
	if err := os.Mkdir(looseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(looseDir, 0o775); err != nil {
		t.Fatal(err)
	}
	writeBin(t, filepath.Join(looseDir, "update"), 0o755)
	if err := os.Symlink(dir, linkDir); err != nil {
		t.Fatal(err)
	}
	// The walk starts at the work directory, the test's own, so it doesn't
	// depend on the directories above it.
	version := func(env ...string) []string {
		return append([]string{"ISSUEDOG_IMAGE_VERSION=v1", "ISSUEDOG_WORK_DIR=" + dir}, env...)
	}
	for _, tc := range []struct {
		name     string
		environ  []string
		wantExec bool
		wantLog  string // the error run logs; "" when it runs on
	}{
		{"unset", version(), false, ""},
		{"empty", version(updateBinVar + "="), false, ""},
		{"no file there", version(updateBinVar + "=" + filepath.Join(dir, "missing")), false, ""},
		{"the running binary", version(updateBinVar + "=" + running), false, ""},
		{"an updated binary", version(updateBinVar + "=" + update), true,
			"handing over to the updated binary that ISSUEDOG_UPDATE_BIN names: starting " + update + ": " + errExec.Error()},
		{"the last of two", version(updateBinVar+"="+filepath.Join(dir, "missing"), updateBinVar+"="+update), true, update},
		{"a group-writable file", version(updateBinVar + "=" + loose), false,
			"handing over to the updated binary that ISSUEDOG_UPDATE_BIN names: " + loose + ": mode 0775 is group-writable"},
		{"a symlink", version(updateBinVar + "=" + link), false, link + ": a symlink, not a regular file"},
		{"a group-writable directory", version(updateBinVar + "=" + filepath.Join(looseDir, "update")), false,
			"handing over to the updated binary that ISSUEDOG_UPDATE_BIN names: " + looseDir + ": mode 0775 is group-writable"},
		{"a symlinked directory", version(updateBinVar + "=" + filepath.Join(linkDir, "update")), false,
			linkDir + ": a symlink, not a directory"},
	} {
		execs := fakeHandOver(t, running)
		var logs, stdout bytes.Buffer
		stop := logtest.CaptureTo(t, &logs, logr.All)
		code := run([]string{"--version"}, tc.environ, nil, &stdout)
		stop()
		if tc.wantLog == "" {
			if code != 0 || !strings.HasSuffix(stdout.String(), "image v1\n") || len(*execs) != 0 {
				t.Errorf("%s: exit code %d, stdout %q, execs %q; want the image's binary to run on", tc.name, code, stdout.String(), *execs)
			}
			continue
		}
		if code != 1 || stdout.Len() != 0 || !strings.Contains(logs.String(), tc.wantLog) {
			t.Errorf("%s: exit code %d, stdout %q, logs %q; want 1, nothing and %q", tc.name, code, stdout.String(), logs.String(), tc.wantLog)
		}
		want := slices.Concat([]string{update, update, "--version"}, tc.environ)
		switch {
		case tc.wantExec && (len(*execs) != 1 || !slices.Equal((*execs)[0], want)):
			t.Errorf("%s: execs %q, want one of %q", tc.name, *execs, want)
		case !tc.wantExec && len(*execs) != 0:
			t.Errorf("%s: execs %q, want none", tc.name, *execs)
		}
	}
}

// TestRunLogsStart checks the line every start logs first, and that the
// plain-output starts don't.
func TestRunLogsStart(t *testing.T) {
	// Not parallel: it reads the process-wide logr output, and sets version.
	oldVersion := version
	version = "v1.2.3"
	t.Cleanup(func() { version = oldVersion })
	fakeHandOver(t, "/work/go/bin/issuedog")
	fakeAgent(t, nil)
	environ := []string{"ISSUEDOG_IMAGE_VERSION=v1.0.0"}
	const want = "starting issuedog v1.2.3 from /work/go/bin/issuedog, image v1.0.0"
	for _, args := range [][]string{
		nil, // the daemon, which stops at the missing Claude credential
		{"key", "check", "-path", filepath.Join(t.TempDir(), "missing.pem")},
		{"handoff", "/no/clone", "abc", "/no/bare.git", "r1"},
	} {
		var logs bytes.Buffer
		stop := logtest.CaptureTo(t, &logs, logr.All)
		code := run(args, environ, nil, &bytes.Buffer{})
		stop()
		first, rest, _ := strings.Cut(logs.String(), "\n")
		if code != 1 || !strings.HasSuffix(first, want) || strings.Contains(rest, "starting issuedog") {
			t.Errorf("%q: exit code %d, logs %q; want 1 and %q first and once", args, code, logs.String(), want)
		}
	}
	for _, args := range [][]string{{"--version"}, {"-h"}, {"key", "import", "-h"}, {"as-agent", "--", "true"}} {
		code, logs := runLogged(t, args, environ)
		if code != 0 || strings.Contains(logs, "starting issuedog") {
			t.Errorf("%q: exit code %d, logs %q; want 0 and no start line", args, code, logs)
		}
	}
}
