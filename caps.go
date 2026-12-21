package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

const (
	prCapbsetDrop   = 24
	prSetNoNewPrivs = 38
	prGetNoNewPrivs = 39
	capVersion3     = 0x20080522
)

type capHeader struct {
	version uint32
	pid     int32
}

type capData struct {
	effective   uint32
	permitted   uint32
	inheritable uint32
}

type capSet struct {
	header capHeader
	data   [2]capData
}

// dropAllCapabilities removes every capability from the bounding set, clears
// the effective, permitted and inheritable sets, sets no_new_privs so a setuid
// binary cannot hand them back, and then reads both back to prove it happened
// rather than assuming the calls worked.
func dropAllCapabilities() (string, error) {
	dropped := 0
	for cap := 0; cap < 64; cap++ {
		_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prCapbsetDrop, uintptr(cap), 0)
		if errno == 0 {
			dropped++
		}
	}

	cs := capSet{header: capHeader{version: capVersion3, pid: 0}}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&cs.header)), uintptr(unsafe.Pointer(&cs.data)), 0); errno != 0 {
		return "", fmt.Errorf("capset: %w", errno)
	}
	eff, perm, inh, err := currentCapabilities()
	if err != nil {
		return "", fmt.Errorf("capget after capset: %w", err)
	}
	if eff|perm|inh != 0 {
		return "", fmt.Errorf("capabilities still set after capset: effective %#x permitted %#x inheritable %#x", eff, perm, inh)
	}

	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0); errno != 0 {
		return "", fmt.Errorf("no_new_privs: %w", errno)
	}
	if got, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prGetNoNewPrivs, 0, 0); errno != 0 || got != 1 {
		return "", fmt.Errorf("no_new_privs did not stick: %d %v", got, errno)
	}

	return fmt.Sprintf("%d bounding bits dropped, effective/permitted/inheritable cleared, no_new_privs set", dropped), nil
}

// currentCapabilities reads the process's own sets with capget(2).
func currentCapabilities() (eff, perm, inh uint64, err error) {
	cs := capSet{header: capHeader{version: capVersion3, pid: 0}}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&cs.header)), uintptr(unsafe.Pointer(&cs.data)), 0); errno != 0 {
		return 0, 0, 0, errno
	}
	eff = uint64(cs.data[0].effective) | uint64(cs.data[1].effective)<<32
	perm = uint64(cs.data[0].permitted) | uint64(cs.data[1].permitted)<<32
	inh = uint64(cs.data[0].inheritable) | uint64(cs.data[1].inheritable)<<32
	return eff, perm, inh, nil
}
