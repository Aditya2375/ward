package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Aditya2375/ward/internal/trace"
)

// limitSpec is what the user asked for. It is validated before the container
// starts, so a typo is an argument error instead of a limit that quietly did
// not apply.
type limitSpec struct {
	memory string
	pids   string
	cpu    string
}

func (l limitSpec) requested() bool {
	return l.memory != "" || l.pids != "" || l.cpu != ""
}

func (l limitSpec) validate() error {
	if l.memory != "" {
		if _, err := parseSize(l.memory); err != nil {
			return fmt.Errorf("--memory %q: %w", l.memory, err)
		}
	}
	if l.pids != "" && l.pids != "max" {
		n, err := strconv.Atoi(l.pids)
		if err != nil || n < 1 {
			return fmt.Errorf("--pids %q: want a positive integer or \"max\"", l.pids)
		}
	}
	if l.cpu != "" && l.cpu != "max" {
		parts := strings.Split(l.cpu, "/")
		if len(parts) != 2 {
			return fmt.Errorf("--cpu %q: want quota/period, e.g. 50000/100000", l.cpu)
		}
		quota, err1 := strconv.Atoi(parts[0])
		period, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil || quota < 1000 || period < 1000 || period > 1000000 {
			return fmt.Errorf("--cpu %q: want quota/period with quota >= 1000us and 1000 <= period <= 1000000us", l.cpu)
		}
	}
	return nil
}

// values is what goes into each file, in the kernel's own units.
func (l limitSpec) values() map[string]string {
	v := map[string]string{}
	if l.memory != "" {
		if n, err := parseSize(l.memory); err == nil {
			v["memory.max"] = strconv.FormatInt(n, 10)
		}
	}
	if l.pids != "" {
		v["pids.max"] = l.pids
	}
	if l.cpu != "" {
		v["cpu.max"] = l.cpu
	}
	return v
}

func (l limitSpec) summary(applied bool, detail string) *trace.Limits {
	if !l.requested() {
		return &trace.Limits{Applied: true, Detail: "no limits requested"}
	}
	return &trace.Limits{Requested: l.values(), Applied: applied, Detail: detail}
}

// parseSize reads a byte count with an optional K, M or G suffix.
func parseSize(s string) (int64, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return 0, fmt.Errorf("empty size")
	}
	mult := int64(1)
	switch t[len(t)-1] {
	case 'k', 'K':
		mult, t = 1<<10, t[:len(t)-1]
	case 'm', 'M':
		mult, t = 1<<20, t[:len(t)-1]
	case 'g', 'G':
		mult, t = 1<<30, t[:len(t)-1]
	}
	n, err := strconv.ParseInt(t, 10, 64)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("want a positive number with an optional K, M or G suffix, e.g. 64M")
	}
	return n * mult, nil
}

// applyCgroup puts the container into its own cgroup v2 and writes the
// requested limits before the container is released to run. Every write is
// recorded, including the ones that fail, because a limit that silently did not
// apply is worse than no limit. It reports whether every requested limit is in
// force.
func applyCgroup(rec *trace.Recorder, pid int, l limitSpec) bool {
	if !l.requested() {
		rec.Note("host", "cgroup v2", "no limits requested", "pass --memory, --pids or --cpu to set them")
		return true
	}
	root := cgroup2Mount()
	if root == "" {
		rec.Note("host", "cgroup v2", "no cgroup2 mount found", "limits were not applied")
		return false
	}
	return applyCgroupIn(rec, root, pid, l)
}

// applyCgroupIn is the write path, with the cgroup root passed in so it can be
// tested against a temporary directory on a host that delegates nothing.
func applyCgroupIn(rec *trace.Recorder, root string, pid int, l limitSpec) bool {
	dir := filepath.Join(root, fmt.Sprintf("ward-%d", pid))
	if err := rec.Do("host", "cgroup create", dir, func() error { return os.Mkdir(dir, 0o755) }); err != nil {
		rec.Note("host", "cgroup v2", "not writable on this host", err.Error())
		return false
	}
	applied := true
	values := l.values()
	for _, name := range []string{"memory.max", "pids.max", "cpu.max"} {
		value, ok := values[name]
		if !ok {
			continue
		}
		if err := rec.Do("host", name, value, func() error {
			return os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o644)
		}); err != nil {
			applied = false
		}
	}
	if err := rec.Do("host", "cgroup attach", "pid "+itoa(pid), func() error {
		return os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(itoa(pid)+"\n"), 0o644)
	}); err != nil {
		applied = false
	}
	if !applied {
		rec.Note("host", "cgroup v2", "limits not fully applied", dir)
	}
	return applied
}

// cgroupPath is the directory ward created for this container, or "" when the
// host has no writable cgroup2 mount.
func cgroupPath(pid int) string {
	root := cgroup2Mount()
	if root == "" {
		return ""
	}
	return filepath.Join(root, fmt.Sprintf("ward-%d", pid))
}

// removeCgroup drops the directory ward created once the container is gone, so
// repeated runs do not litter the hierarchy.
func removeCgroup(pid int) {
	root := cgroup2Mount()
	if root == "" {
		return
	}
	_ = os.Remove(filepath.Join(root, fmt.Sprintf("ward-%d", pid)))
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
			return strings.ReplaceAll(fields[4], `\040`, " ")
		}
	}
	return ""
}
