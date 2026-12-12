package main

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

// From linux/capability.h and linux/prctl.h. golang.org/x/sys isn't a
// dependency, so they're defined here.
const (
	capVersion3          = 0x20080522 // _LINUX_CAPABILITY_VERSION_3
	capSetgid            = 6
	capSetuid            = 7
	capNetAdmin          = 12
	prCapAmbient         = 47
	prCapAmbientRaise    = 2
	prCapAmbientClearAll = 4
)

// handedCaps are the capabilities the image's binary passes on to the
// updated binary: the uid switch for stage runs and the agent firewall.
var handedCaps = []uintptr{capSetuid, capSetgid, capNetAdmin}

type capHeader struct {
	version uint32
	pid     int32
}

type capData struct {
	effective, permitted, inheritable uint32
}

// capGet reads the calling thread's capability sets.
func capGet() (capHeader, [2]capData, error) {
	hdr := capHeader{version: capVersion3}
	var data [2]capData
	if _, _, errno := syscall.RawSyscall(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); errno != 0 {
		return hdr, data, fmt.Errorf("capget: %w", errno)
	}
	return hdr, data, nil
}

// clearInheritedCaps empties the inheritable and ambient sets on every
// thread, and keeps the permitted and effective ones, which the firewall and
// the uid switch need. The updated binary starts with handedCaps in both,
// from the hand-over, and every thread the runtime starts copies them. A
// child inherits the ambient set even across the switch to agent, so agent
// would get the capabilities; with them cleared, os/exec's AmbientCaps still
// raises CAP_NET_ADMIN in iptables-restore's child alone. Emptying the
// inheritable set empties the ambient one too, as no capability can be
// ambient without being inheritable; the explicit clear says so to the
// kernel as well. With nothing inherited, as for the image's binary, it does
// nothing.
func clearInheritedCaps() error {
	hdr, data, err := capGet()
	if err != nil {
		return err
	}
	if data[0].inheritable == 0 && data[1].inheritable == 0 {
		return nil
	}
	data[0].inheritable, data[1].inheritable = 0, 0
	if _, _, errno := syscall.AllThreadsSyscall(syscall.SYS_PRCTL, prCapAmbient, prCapAmbientClearAll, 0); errno != 0 {
		if errno == syscall.ENOTSUP {
			return fmt.Errorf("clearing the inherited capabilities on every thread: %w (a binary built with cgo can't; build it with CGO_ENABLED=0)", errno)
		}
		return fmt.Errorf("clearing the ambient capabilities: %w", errno)
	}
	// AllThreadsSyscall is marked uintptrescapes, so hdr and data stay put.
	if _, _, errno := syscall.AllThreadsSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); errno != 0 {
		return fmt.Errorf("clearing the inheritable capabilities: %w", errno)
	}
	return nil
}

// execWithCaps execs path with argv and env, with handedCaps added to the
// inheritable and raised in the ambient set, so a file with no capabilities
// of its own gets them in its permitted and effective sets. Both sets are
// per thread, so the goroutine stays on the thread that raises them and
// execs. It returns only when that fails.
func execWithCaps(path string, argv, env []string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hdr, data, err := capGet()
	if err != nil {
		return err
	}
	for _, c := range handedCaps {
		data[c/32].inheritable |= 1 << (c % 32)
	}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); errno != 0 {
		return fmt.Errorf("adding the capabilities to the inheritable set: %w", errno)
	}
	for _, c := range handedCaps {
		if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prCapAmbient, prCapAmbientRaise, c, 0, 0, 0); errno != 0 {
			return fmt.Errorf("raising capability %d in the ambient set: %w", c, errno)
		}
	}
	return syscall.Exec(path, argv, env)
}
