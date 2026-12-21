// Command warddemo is the payload used to show what ward actually built.
// Every line is a fact the running process read from the kernel itself.
package main

import (
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const tmpfsMagic = 0x01021994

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

func main() {
	host, _ := os.Hostname()
	eff, perm := capabilities()

	var st syscall.Statfs_t
	tmpIsTmpfs := "unknown"
	if err := syscall.Statfs("/tmp", &st); err == nil {
		tmpIsTmpfs = strconv.FormatBool(uint32(st.Type) == tmpfsMagic)
	}

	procMounted := "false"
	if _, err := os.Stat("/proc/self/status"); err == nil {
		procMounted = "true"
	}

	fmt.Println("ward-demo")
	fmt.Println("pid: " + strconv.Itoa(os.Getpid()))
	fmt.Println("ppid: " + strconv.Itoa(os.Getppid()))
	fmt.Println("hostname: " + host)
	fmt.Println("uid: " + strconv.Itoa(os.Getuid()))
	fmt.Println("cap_effective: " + fmt.Sprintf("%016x", eff))
	fmt.Println("cap_permitted: " + fmt.Sprintf("%016x", perm))
	fmt.Println("tmp_private: " + tmpIsTmpfs)
	fmt.Println("proc_mounted: " + procMounted)
	// The interfaces the payload can see. Without --net these are the host's,
	// which is the point: ward does not isolate the network unless asked.
	fmt.Println("interfaces: " + interfaceNames())
	fmt.Println("argv: " + strings.Join(os.Args, " "))
}

func interfaceNames() string {
	ifs, err := net.Interfaces()
	if err != nil {
		return "unknown"
	}
	names := make([]string, 0, len(ifs))
	for _, i := range ifs {
		names = append(names, i.Name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// capabilities reads the process's own capability sets with capget(2).
func capabilities() (uint64, uint64) {
	cs := capSet{header: capHeader{version: 0x20080522, pid: 0}}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&cs)), uintptr(unsafe.Pointer(&cs.data)), 0); errno != 0 {
		return 0, 0
	}
	eff := uint64(cs.data[0].effective) | uint64(cs.data[1].effective)<<32
	perm := uint64(cs.data[0].permitted) | uint64(cs.data[1].permitted)<<32
	return eff, perm
}
