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
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Aditya2375/ward/internal/trace"
)

const version = "1.1.0"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "__init":
			os.Exit(runInit(os.Args[2:]))
		case "version", "--version", "-v":
			fmt.Println("ward", version)
			return
		case "help", "-h", "--help":
			usage()
			return
		}
	}
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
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
  --copy-rootfs    copy the rootfs into a tmpfs ward owns instead of bind mounting it
  --keep-caps      do not drop capabilities before exec
  --trace PATH     write the run trace as JSON to PATH
  --timeout DUR    kill the container after DUR, e.g. 30s (default: wait forever)

Every step is timed and recorded; the trace is the point.

exit status
  0    the payload exited 0 and every requested limit was applied
  N    the payload's own exit status
  2    bad arguments
  125  the payload ran, but a requested cgroup limit was not applied
  126  the payload exists but could not be executed
  127  the payload was not found inside the container
  128+N the payload died from signal N
  130  ward was interrupted and killed the container
  137  the container hit --timeout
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
	timeout := fs.Duration("timeout", 0, "kill the container after this long; 0 waits forever")
	if len(args) > 0 && args[0] == "run" {
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *rootfs == "" {
		fmt.Fprintln(os.Stderr, "ward: --rootfs is required")
		usage()
		return 2
	}
	if *timeout < 0 {
		fmt.Fprintln(os.Stderr, "ward: --timeout cannot be negative")
		return 2
	}
	limits := limitSpec{memory: *memory, pids: *pids, cpu: *cpu}
	if err := limits.validate(); err != nil {
		fmt.Fprintln(os.Stderr, "ward:", err)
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
		if p == "/" {
			return errors.New("refusing to pivot into /: that is the host, not a container rootfs")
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

	// The child cannot write to /tmp: ward mounts a private tmpfs there, so its
	// trace comes back over an inherited pipe. A second pipe holds the child at
	// the door until the cgroup is in place, so no payload code runs before its
	// limits do.
	traceR, traceW, err := os.Pipe()
	if err != nil {
		return fail(rec, *tracePath, "pipe: "+err.Error())
	}
	defer traceR.Close()
	syncR, syncW, err := os.Pipe()
	if err != nil {
		return fail(rec, *tracePath, "pipe: "+err.Error())
	}
	defer syncR.Close()

	self, err := os.Executable()
	if err != nil {
		return fail(rec, *tracePath, "executable: "+err.Error())
	}
	initArgs := []string{"__init", "--rootfs", abs, "--hostname", *hostname, "--trace-fd", "3", "--sync-fd", "4"}
	staging := ""
	if *copyRootfs {
		dir, err := os.MkdirTemp("", "ward-root-")
		if err != nil {
			return fail(rec, *tracePath, "staging: "+err.Error())
		}
		staging = dir
		initArgs = append(initArgs, "--copy-rootfs", "--staging", dir)
	}
	if *keepCaps {
		initArgs = append(initArgs, "--keep-caps")
	}
	initArgs = append(initArgs, "--")
	initArgs = append(initArgs, command...)

	cmd := exec.Command(self, initArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = os.Environ()
	cmd.ExtraFiles = []*os.File{traceW, syncR}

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

	applied := applyCgroup(rec, childPID, limits)

	// Release the container. From here the payload runs with its limits in
	// force; if the parent died first the pipe is closed and the child says so
	// in its trace rather than hanging.
	_, _ = syncW.Write([]byte{1})
	syncW.Close()

	waitErr, how := waitContainer(rec, cmd, *timeout)
	traceW.Close()
	removeCgroup(childPID)
	if staging != "" {
		os.RemoveAll(staging)
	}

	child, childErr := trace.ReadStream(traceR)
	combined := merge(rec.Trace(), child, childErr)
	combined.Limits = limits.summary(applied, cgroupPath(childPID))

	printTrace(combined)
	if *tracePath != "" {
		if err := trace.Write(*tracePath, combined); err != nil {
			fmt.Fprintln(os.Stderr, "ward: trace:", err)
		}
	}

	code := 0
	switch {
	case how == outcomeTimedOut:
		code = 137
	case how == outcomeInterrupted:
		code = 130
	case waitErr != nil:
		code = exitStatus(waitErr)
	}
	if limits.requested() && !applied {
		fmt.Fprintln(os.Stderr, "ward: the requested limits were not applied; the trace records which write failed")
		if code == 0 {
			code = 125
		}
	}
	return code
}

type outcome int

const (
	outcomeExited outcome = iota
	outcomeTimedOut
	outcomeInterrupted
)

// waitContainer waits for the payload, and on --timeout or a signal it kills
// the container's PID 1 (which takes the whole PID namespace with it) instead
// of leaving an orphan behind.
func waitContainer(rec *trace.Recorder, cmd *exec.Cmd, timeout time.Duration) (error, outcome) {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var expiry <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		expiry = timer.C
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)

	record := func(err error) {
		rec.Do("host", "wait for container", "pid "+itoa(cmd.Process.Pid), func() error { return err })
	}
	for {
		select {
		case err := <-done:
			record(err)
			return err, outcomeExited
		case <-expiry:
			rec.Note("host", "timeout", timeout.String(), "the timeout expired; ward killed the container")
			_ = cmd.Process.Kill()
			err := <-done
			record(err)
			return err, outcomeTimedOut
		case sig := <-sigs:
			rec.Note("host", "interrupted", sig.String(), "ward killed the container rather than leave it running")
			_ = cmd.Process.Kill()
			err := <-done
			record(err)
			return err, outcomeInterrupted
		}
	}
}

// exitStatus maps a payload's death to a shell-visible status: its own code,
// or 128+N when a signal killed it.
func exitStatus(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		if code := exitErr.ExitCode(); code >= 0 {
			return code
		}
	}
	return 1
}

// merge puts the container's own steps inside the host's wait, then renumbers
// the whole run so every step has a distinct index and the trace reads in the
// order the kernel performed it.
func merge(host, child trace.Trace, childErr error) trace.Trace {
	steps := make([]trace.Step, 0, len(host.Steps)+len(child.Steps)+1)
	for _, s := range host.Steps {
		if s.Name == "wait for container" {
			steps = append(steps, child.Steps...)
		}
		steps = append(steps, s)
	}
	if childErr != nil {
		steps = append(steps, trace.Step{
			Phase:  "container",
			Name:   "child trace",
			Detail: "not received",
			OK:     false,
			Note:   childErr.Error(),
		})
	}
	out := host
	out.Steps = steps
	out.SumMicros = 0
	for i := range out.Steps {
		out.Steps[i].Index = i
		out.SumMicros += out.Steps[i].Micros
	}
	return out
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
	fmt.Fprintf(os.Stderr, "  wall %dus  sum of steps %dus\n\n", t.TotalMicros, t.SumMicros)
}

func kernelRelease() string {
	b, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(b))
}

func itoa(i int) string { return fmt.Sprintf("%d", i) }
