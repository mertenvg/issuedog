package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"

	"github.com/mertenvg/logr/v2"
)

// updateBinVar names the updated binary the image's binary hands over to.
// The Dockerfile sets it to /work/go/bin/issuedog, where `go install` run as
// issuedog in the container puts it.
const updateBinVar = "ISSUEDOG_UPDATE_BIN"

// defaultWorkDir is the work directory when ISSUEDOG_WORK_DIR is unset or
// empty, as for workDir. handOver runs before readPaths sets workDir, so it
// reads the variable itself.
const defaultWorkDir = "/work"

// What the hand-over finds out about the running binary, and how it starts
// the updated one. Tests replace them.
var (
	executable = os.Executable
	execUpdate = execWithCaps
)

// handOver execs the updated binary that ISSUEDOG_UPDATE_BIN names, with args
// and environ unchanged and the daemon's capabilities passed on, when there is
// a file there and it isn't the running binary. It returns nil, and the
// running binary runs on, when the variable is unset or empty or the file
// isn't there. A directory on the file's path that fails checkUpdatePath, a
// file that fails checkUpdateBin, or an exec that fails, is an error. A
// successful exec doesn't return.
func handOver(args, environ []string) error {
	env := envMap(environ)
	path := env[updateBinVar]
	if path == "" {
		return nil
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	exe, err := executable()
	if err != nil {
		return fmt.Errorf("finding the running binary: %w", err)
	}
	running, err := os.Stat(exe)
	if err != nil {
		return fmt.Errorf("finding the running binary: %w", err)
	}
	if os.SameFile(fi, running) {
		return nil
	}
	uid := uint32(os.Getuid())
	work := env["ISSUEDOG_WORK_DIR"]
	if work == "" {
		work = defaultWorkDir
	}
	if err := checkUpdatePath(path, work, uid); err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: no owner in its file info", path)
	}
	if err := checkUpdateBin(path, fi.Mode(), st.Uid, uid); err != nil {
		return err
	}
	if err := execUpdate(path, append([]string{path}, args...), environ); err != nil {
		return fmt.Errorf("starting %s: %w", path, err)
	}
	return fmt.Errorf("starting %s: the exec returned", path)
}

// checkUpdateBin checks the updated binary at path from its Lstat mode and
// owner, before it gets the daemon's capabilities: it must be a regular file,
// not a symlink, owned by uid, the daemon's, or by root, and writable by
// nobody else. Otherwise someone other than the daemon could put code there
// that runs with them.
func checkUpdateBin(path string, mode fs.FileMode, owner, uid uint32) error {
	switch {
	case mode&fs.ModeSymlink != 0:
		return fmt.Errorf("%s: a symlink, not a regular file", path)
	case !mode.IsRegular():
		return fmt.Errorf("%s: not a regular file", path)
	case owner != uid && owner != 0:
		return fmt.Errorf("%s: owned by uid %d, not the daemon's uid %d or root", path, owner, uid)
	case mode&0o022 == 0o022:
		return fmt.Errorf("%s: mode %04o is group- and world-writable", path, mode.Perm())
	case mode&0o020 != 0:
		return fmt.Errorf("%s: mode %04o is group-writable", path, mode.Perm())
	case mode&0o002 != 0:
		return fmt.Errorf("%s: mode %04o is world-writable", path, mode.Perm())
	}
	return nil
}

// checkUpdatePath checks, with checkUpdateDir, each directory on the path
// to the updated binary at path, from the work directory work when path is
// under it, or else from the filesystem root, down to path's parent.
// Whoever can replace one of them can replace the file the daemon execs,
// whatever the file's own owner and mode.
func checkUpdatePath(path, work string, uid uint32) error {
	dirs, err := updateDirs(path, work)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		fi, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s: no owner in its file info", dir)
		}
		if err := checkUpdateDir(dir, fi.Mode(), st.Uid, uid); err != nil {
			return err
		}
	}
	return nil
}

// updateDirs lists the directories checkUpdatePath checks, top down: work,
// when path's parent is work or under it, or else the filesystem root, and
// each directory below it down to path's parent.
func updateDirs(path, work string) ([]string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if work, err = filepath.Abs(work); err != nil {
		return nil, err
	}
	root := string(filepath.Separator)
	parent, start := filepath.Dir(path), root
	if parent == work || strings.HasPrefix(parent, strings.TrimSuffix(work, root)+root) {
		start = work
	}
	var dirs []string
	for dir := parent; ; dir = filepath.Dir(dir) {
		dirs = append(dirs, dir)
		if dir == start {
			break
		}
	}
	slices.Reverse(dirs)
	return dirs, nil
}

// checkUpdateDir checks a directory on the updated binary's path from its
// Lstat mode and owner: it must be a directory, not a symlink, owned by
// uid, the daemon's, or by root, and writable by nobody else unless its
// sticky bit is set, so that only an entry's owner can rename or remove it.
func checkUpdateDir(dir string, mode fs.FileMode, owner, uid uint32) error {
	switch {
	case mode&fs.ModeSymlink != 0:
		return fmt.Errorf("%s: a symlink, not a directory", dir)
	case !mode.IsDir():
		return fmt.Errorf("%s: not a directory", dir)
	case owner != uid && owner != 0:
		return fmt.Errorf("%s: owned by uid %d, not the daemon's uid %d or root", dir, owner, uid)
	case mode&fs.ModeSticky != 0:
		return nil
	case mode&0o022 == 0o022:
		return fmt.Errorf("%s: mode %04o is group- and world-writable", dir, mode.Perm())
	case mode&0o020 != 0:
		return fmt.Errorf("%s: mode %04o is group-writable", dir, mode.Perm())
	case mode&0o002 != 0:
		return fmt.Errorf("%s: mode %04o is world-writable", dir, mode.Perm())
	}
	return nil
}

// logStart logs the line every start but the plain-output ones begins with:
// the binary's own version, the path it runs from, and the image's version.
func logStart(environ []string) {
	exe, err := executable()
	if err != nil {
		exe = fmt.Sprintf("an unknown path (%v)", err)
	}
	info, ok := debug.ReadBuildInfo()
	logr.Infof("starting issuedog %s from %s, image %s", binaryVersion(version, info, ok), exe, imageVersion(environ))
}
