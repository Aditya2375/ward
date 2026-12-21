// Command ward is a container runtime written from scratch: it builds a
// process with its own namespaces, pivots into a root filesystem, applies
// cgroup v2 limits, drops every capability, and executes the payload as PID 1.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/Aditya2375/ward/internal/trace"
)

const version = "1.0.0"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "__init":
			if err := runInit(os.Args[2:]); err != nil {
				fmt.Fprintln(os.Stderr, "ward: init:", err)
				os.Exit(1)
			}
			return
		case "version":
			fmt.Println("ward", version)
			return
		case "help", "-h", "--help":
			usage()
			return
		}
	}
	os.Exit(run(os.Args[1:]))
}

func usage() {
	fmt.Fprint(os.Stderr, `ward `+version+` - a container runtime from scratch

  ward run --rootfs DIR [flags] -- CMD [ARGS...]

flags
  --rootfs DIR     root filesystem to pivot into (required)
  --hostname NAME  hostname inside the container (default "ward")
  --memory SIZE    cgroup v2 memory.max, e.g. 64M
  --pids N         cgroup v2 pids.max
  --cpu Q/P        cgroup v2 cpu.max, e.g. 50000/100000
  --net            create a network namespace (loopback stays down)
  --keep-caps      do not drop capabilities before exec
  --trace PATH     write the run trace as JSON to PATH

Every step is timed and recorded; the trace is the point.
`)
}

func run(args []string) int {
	fs := flag.NewFlagSet("ward run", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	rootfs := fs.String("rootfs", "", "root filesystem to pivot into")
	hostname := fs.String("hostname", "ward", "hostname inside the container")
	memory := fs.String("memory", "", "cgroup v2 memory.max")
	pids := fs.String("pids", "", "cgroup v2 pids.max")
	cpu := fs.String("cpu", "", "cgroup v2 cpu.max quota/period")
	netns := fs.Bool("net", false, "create a network namespace")
	copyRootfs := fs.Bool("copy-rootfs", false, "copy the rootfs into a tmpfs ward owns instead of bind mounting it")
	keepCaps := fs.Bool("keep-caps", false, "keep capabilities")
	tracePath := fs.String("trace", "", "write the run trace as JSON here")
	if len(args) > 0 && args[0] == "run" {
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *rootfs == "" {
		fmt.Fprintln(os.Stderr, "ward: --rootfs is required")
		return 2
	}
	command := fs.Args()
	if len(command) == 0 {
		command = []string{"/bin/warddemo"}
	}

	rec := trace.New(version, kernelRelease(), runtime.GOARCH, os.Getuid(), os.Getpid(), *rootfs, command)

	var abs string
	err := rec.Do("host", "resolve rootfs", *rootfs, func() error {
		p, err := filepath.Abs(*rootfs)
		if err != nil {
			return err
		}
		st, err := os.Stat(p)
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return errors.New("not a directory")
		}
		abs = p
		return nil
	})
	if err != nil {
		return fail(rec, *tracePath, "rootfs: "+err.Error())
	}

	// The child cannot write to /tmp: ward mounts a private tmpfs there. Its
	// trace comes back over an inherited pipe instead.
	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		return fail(rec, *tracePath, "pipe: "+err.Error())
	}
	defer pipeR.Close()

	self, err := os.Executable()
	if err != nil {
		return fail(rec, *tracePath, "executable: "+err.Error())
	}
	initArgs := []string{"__init", "--rootfs", abs, "--hostname", *hostname, "--trace-fd", "3"}
	if *copyRootfs {
		initArgs = append(initArgs, "--copy-rootfs")
	}
	if *keepCaps {
		initArgs = append(initArgs, "--keep-caps")
	}
	initArgs = append(initArgs, "--")
	initArgs = append(initArgs, command...)

	cmd := exec.Command(self, initArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = os.Environ()
	cmd.ExtraFiles = []*os.File{pipeW}

	cloneFlags := uintptr(syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID | syscall.CLONE_NEWUTS |
		syscall.CLONE_NEWNS | syscall.CLONE_NEWIPC)
	if *netns {
		cloneFlags |= syscall.CLONE_NEWNET
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: cloneFlags,
		UidMappings: []syscall.SysProcIDMap{
			{ContainerID: 0, HostID: os.Getuid(), Size: 1},
		},
		GidMappings: []syscall.SysProcIDMap{
			{ContainerID: 0, HostID: os.Getgid(), Size: 1},
		},
		GidMappingsEnableSetgroups: false,
	}

	var childPID int
	err = rec.Do("host", "clone namespaces", namespaceList(*netns), func() error {
		if err := cmd.Start(); err != nil {
			return err
		}
		childPID = cmd.Process.Pid
		return nil
	})
	if err != nil {
		return fail(rec, *tracePath, "clone: "+err.Error())
	}

	applyCgroup(rec, childPID, *memory, *pids, *cpu)

	waitErr := rec.Do("host", "wait for container", "pid "+itoa(childPID), func() error { return cmd.Wait() })
	pipeW.Close()

	combined := rec.Trace()
	if t, err := trace.ReadStream(pipeR); err == nil {
		if os.Getenv("WARD_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "ward: child steps=%d\n", len(t.Steps))
		}
		merged := make([]trace.Step, 0, len(t.Steps)+len(combined.Steps))
		for i, s := range combined.Steps {
			if s.Name == "wait for container" {
				for j, c := range t.Steps {
					c.Index = i*1000 + j
					merged = append(merged, c)
				}
			}
			s.Index = i * 1000
			merged = append(merged, s)
		}
		combined.Steps = merged
	} else if os.Getenv("WARD_DEBUG") != "" {
		fmt.Fprintln(os.Stderr, "ward: child trace:", err)
	}
	combined.TotalMicros = 0
	for _, s := range combined.Steps {
		combined.TotalMicros += s.Micros
	}

	printTrace(combined)
	if *tracePath != "" {
		if err := trace.Write(*tracePath, combined); err != nil {
			fmt.Fprintln(os.Stderr, "ward: trace:", err)
		}
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintln(os.Stderr, "ward:", waitErr)
		return 1
	}
	return 0
}

func fail(rec *trace.Recorder, path, msg string) int {
	t := rec.Trace()
	printTrace(t)
	if path != "" {
		_ = trace.Write(path, t)
	}
	fmt.Fprintln(os.Stderr, "ward:", msg)
	return 1
}

func namespaceList(netns bool) string {
	names := []string{"user", "pid", "uts", "mount", "ipc"}
	if netns {
		names = append(names, "net")
	}
	return strings.Join(names, ",")
}

func printTrace(t trace.Trace) {
	fmt.Fprintf(os.Stderr, "\n  ward %s  %s/%s  kernel %s\n", t.WardVersion, t.Arch, "linux", t.Kernel)
	fmt.Fprintf(os.Stderr, "  %-9s %-26s %9s  %s\n", "phase", "step", "time", "detail")
	for _, s := range t.Steps {
		mark := "ok"
		if !s.OK {
			mark = "FAIL"
		}
		detail := s.Detail
		if s.Note != "" {
			detail += " (" + s.Note + ")"
		}
		fmt.Fprintf(os.Stderr, "  %-9s %-26s %7dus  %s %s\n", s.Phase, s.Name, s.Micros, mark, detail)
	}
	fmt.Fprintf(os.Stderr, "  total %dus\n\n", t.TotalMicros)
}

func kernelRelease() string {
	b, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(b))
}

func itoa(i int) string { return fmt.Sprintf("%d", i) }
