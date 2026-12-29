// Package appkey imports and loads the GitHub App private key (SPEC §3.1),
// and the hub's worker token, which a hub-connected daemon takes in its
// place.
package appkey

import (
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/mertenvg/logr/v2"
)

// Load reads the key file at path. It refuses anything but a regular file
// owned by the current uid with no group or other bits, such as mode 0600.
func Load(path string) ([]byte, error) {
	return load(path, os.Getuid())
}

func load(path string, uid int) ([]byte, error) {
	return readPrivate("app key", path, uid)
}

// readPrivate reads the file at path, which its errors call label. It
// refuses anything but a regular file owned by uid with no group or other
// bits, such as mode 0600.
func readPrivate(label, path string, uid int) ([]byte, error) {
	// O_NONBLOCK keeps a FIFO from blocking the open; regular files ignore it.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			logr.Warnf("%s %s: closing it after reading: %v", label, path, err)
		}
	}()

	// Check the opened file, not the path, so it can't be swapped before the read.
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s %s: not a regular file", label, path)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("%s %s: can't read the file owner", label, path)
	}
	if int(st.Uid) != uid {
		return nil, fmt.Errorf("%s %s: owned by uid %d, want uid %d", label, path, st.Uid, uid)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("%s %s: mode %04o gives access to group or others, want 0600", label, path, perm)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", label, path, err)
	}
	return data, nil
}
