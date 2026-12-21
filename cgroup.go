package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Aditya2375/ward/internal/trace"
)

// applyCgroup puts the container into its own cgroup v2 and writes the
// requested limits. Every write is recorded, including the ones that fail,
// because a limit that silently did not apply is worse than no limit.
func applyCgroup(rec *trace.Recorder, pid int, memory, pids, cpu string) {
	if memory == "" && pids == "" && cpu == "" {
		rec.Note("host", "cgroup v2", "no limits requested", "pass --memory, --pids or --cpu to set them")
		return
	}
	root := cgroup2Mount()
	if root == "" {
		rec.Note("host", "cgroup v2", "no cgroup2 mount found", "limits were not applied")
		return
	}
	dir := filepath.Join(root, fmt.Sprintf("ward-%d", pid))
	if err := rec.Do("host", "cgroup create", dir, func() error { return os.Mkdir(dir, 0o755) }); err != nil {
		rec.Note("host", "cgroup v2", "not writable on this host", err.Error())
		return
	}
	write := func(name, value string) {
		rec.Do("host", name, value, func() error {
			return os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o644)
		})
	}
	if memory != "" {
		write("memory.max", memory)
	}
	if pids != "" {
		write("pids.max", pids)
	}
	if cpu != "" {
		write("cpu.max", cpu)
	}
	rec.Do("host", "cgroup attach", "pid "+itoa(pid), func() error {
		return os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(itoa(pid)+"\n"), 0o644)
	})
}

// cgroup2Mount finds the cgroup v2 mount point from mountinfo.
func cgroup2Mount() string {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		if strings.Contains(line, " - cgroup2 ") {
			return fields[4]
		}
	}
	return ""
}
