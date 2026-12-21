package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

const (
	prCapbsetDrop   = 24
	prSetNoNewPrivs = 38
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

// dropAllCapabilities removes every capability from the bounding set and
// clears the effective, permitted and inheritable sets, then sets
// no_new_privs so a setuid binary cannot hand them back.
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
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0); errno != 0 {
		return "", fmt.Errorf("no_new_privs: %w", errno)
	}
	return fmt.Sprintf("%d bounding bits dropped, effective/permitted/inheritable cleared", dropped), nil
}
