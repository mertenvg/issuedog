package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/mertenvg/logr/v2"
)

// updateBinVar names the updated binary the image's binary hands over to.
// The Dockerfile sets it to /work/go/bin/issuedog, where `go install` run as
// issuedog in the container puts it.
const updateBinVar = "ISSUEDOG_UPDATE_BIN"

// What the hand-over finds out about the running binary, and how it starts
// the updated one. Tests replace them.
var (
	executable = os.Executable
	execUpdate = execWithCaps
)

// lookupEnv returns name's value in environ, the last when it is repeated, as
// os/exec takes it, or "" when it is unset.
func lookupEnv(environ []string, name string) string {
	value := ""
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			value = v
		}
	}
	return value
}

// handOver execs the updated binary that ISSUEDOG_UPDATE_BIN names, with args
// and environ unchanged and the daemon's capabilities passed on, when there is
// a file there and it isn't the running binary. It returns nil, and the
// running binary runs on, when the variable is unset or empty or the file
// isn't there. A file that fails checkUpdateBin, or an exec that fails, is an
// error. A successful exec doesn't return.
func handOver(args, environ []string) error {
	path := lookupEnv(environ, updateBinVar)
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
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: no owner in its file info", path)
	}
	if err := checkUpdateBin(path, fi.Mode(), st.Uid, uint32(os.Getuid())); err != nil {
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
