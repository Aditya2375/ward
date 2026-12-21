package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"

	"github.com/Aditya2375/ward/internal/trace"
)

// runInit is the first process inside the new namespaces. It is PID 1 of the
// container's PID namespace, so everything it sets up is what the payload sees.
// It returns the exit status ward should report when it cannot get the payload
// running; a successful exec never returns.
func runInit(args []string) int {
	fs := flag.NewFlagSet("ward __init", flag.ContinueOnError)
	rootfs := fs.String("rootfs", "", "root filesystem")
	hostname := fs.String("hostname", "ward", "hostname")
	tracePath := fs.String("trace", "", "trace path")
	traceFD := fs.Int("trace-fd", -1, "file descriptor to write the trace to")
	syncFD := fs.Int("sync-fd", -1, "file descriptor the host releases the container on")
	copyRootfs := fs.Bool("copy-rootfs", false, "copy the rootfs into a tmpfs")
	staging := fs.String("staging", "", "tmpfs directory the host created for the copy")
	keepCaps := fs.Bool("keep-caps", false, "keep capabilities")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintln(os.Stderr, "ward: init:", err)
		return 1
	}
	command := fs.Args()
	if len(command) == 0 {
		command = []string{"/bin/warddemo"}
	}
	if *rootfs == "" {
		fmt.Fprintln(os.Stderr, "ward: init: --rootfs is required")
		return 1
	}
	if *copyRootfs && *staging == "" {
		fmt.Fprintln(os.Stderr, "ward: init: --copy-rootfs needs --staging")
		return 1
	}

	rec := trace.New(version, kernelRelease(), runtime.GOARCH, os.Getuid(), os.Getpid(), *rootfs, command)
	rec.Note("container", "pid namespace", "pid "+itoa(os.Getpid()), "ward init is PID 1 in the new PID namespace")

	// The host holds the container here until the cgroup is in place. If the
	// host died instead, the pipe reads as closed: ward says so and goes on
	// rather than hanging forever.
	if *syncFD >= 0 {
		f := os.NewFile(uintptr(*syncFD), "ward-sync")
		var b [1]byte
		n, err := f.Read(b[:])
		f.Close()
		if err == nil && n == 1 {
			rec.Note("container", "release", "from the host", "the host applied the cgroup limits before the container ran")
		} else {
			rec.Note("container", "release", "pipe closed", "the host never released the container, so any requested limits may not be in force")
		}
	}

	if err := rec.Do("container", "mount propagation", "private", func() error {
		return syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, "")
	}); err != nil {
		return initFail(rec, *traceFD, *tracePath, err)
	}

	// A user namespace may only mount over filesystems it owns: the kernel
	// locks mounts created outside it. So when ward is not root on the host it
	// builds a tmpfs it does own, copies the rootfs into it, and pivots there.
	root := *rootfs
	if *copyRootfs {
		if err := rec.Do("container", "tmpfs staging", *staging, func() error {
			if err := os.MkdirAll(*staging, 0o755); err != nil {
				return err
			}
			size := tmpfsSize(*rootfs)
			if err := syscall.Mount("tmpfs", *staging, "tmpfs", 0, fmt.Sprintf("size=%dm,mode=755", size)); err != nil {
				return err
			}
			skipped, err := copyTree(*rootfs, *staging)
			if len(skipped) > 0 {
				rec.Note("container", "special files", *staging, fmt.Sprintf("%d special file(s) not copied: %s", len(skipped), strings.Join(skipped, ", ")))
			}
			return err
		}); err != nil {
			return initFail(rec, *traceFD, *tracePath, err)
		}
		rec.Note("container", "rootfs copy", *staging, "unprivileged mode: the rootfs is copied into a tmpfs ward owns, because the kernel refuses to mount procfs inside a bind mount it did not create")
		root = *staging
	}

	if err := rec.Do("container", "bind rootfs", root, func() error {
		return syscall.Mount(root, root, "", syscall.MS_BIND|syscall.MS_REC, "")
	}); err != nil {
		return initFail(rec, *traceFD, *tracePath, err)
	}

	oldRoot := filepath.Join(root, ".ward-oldroot")
	if err := rec.Do("container", "pivot_root", root+" -> /", func() error {
		if err := os.MkdirAll(oldRoot, 0o755); err != nil {
			return err
		}
		if err := os.Chdir(root); err != nil {
			return err
		}
		return syscall.PivotRoot(root, oldRoot)
	}); err != nil {
		return initFail(rec, *traceFD, *tracePath, err)
	}

	if err := rec.Do("container", "detach old root", "/.ward-oldroot", func() error {
		if err := syscall.Unmount("/.ward-oldroot", syscall.MNT_DETACH); err != nil {
			return err
		}
		return os.Remove("/.ward-oldroot")
	}); err != nil {
		return initFail(rec, *traceFD, *tracePath, err)
	}

	// A private /tmp proves the mount namespace: the host's /tmp is a different
	// filesystem, and nothing the payload writes there is visible outside.
	if err := rec.Do("container", "mount /tmp", "tmpfs, private", func() error {
		if err := os.MkdirAll("/tmp", 0o1777); err != nil {
			return err
		}
		return syscall.Mount("tmpfs", "/tmp", "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "size=32m,mode=1777")
	}); err != nil {
		return initFail(rec, *traceFD, *tracePath, err)
	}

	// procfs is optional: some hosts (containers, hardened kernels, sandboxes
	// with an LSM or seccomp policy) refuse mount(2) on procfs even inside a
	// user namespace. Ward records the refusal instead of pretending.
	procErr := rec.Do("container", "mount /proc", "proc", func() error {
		if err := os.MkdirAll("/proc", 0o555); err != nil {
			return err
		}
		err := syscall.Mount("proc", "/proc", "proc", 0, "")
		if err == nil {
			return nil
		}
		if err2 := syscall.Mount("proc", "/proc", "proc", syscall.MS_NOSUID|syscall.MS_NOEXEC|syscall.MS_NODEV, ""); err2 == nil {
			return nil
		}
		return err
	})
	if procErr != nil {
		rec.Note("container", "procfs unavailable", "/proc", "the host refused mount(2) on procfs; the container runs without it and ward says so")
	}

	if err := rec.Do("container", "set hostname", *hostname, func() error {
		return syscall.Sethostname([]byte(*hostname))
	}); err != nil {
		return initFail(rec, *traceFD, *tracePath, err)
	}

	if *keepCaps {
		rec.Note("container", "capabilities", "kept", "--keep-caps was passed, so the payload keeps its namespace capabilities")
	} else {
		if err := rec.Do("container", "drop capabilities", "bounding set + capset", func() error {
			_, err := dropAllCapabilities()
			return err
		}); err != nil {
			return initFail(rec, *traceFD, *tracePath, err)
		}
	}

	// The payload is looked up inside the container, so `-- sh` means the
	// container's /bin/sh, not the host's.
	path, resolveErr := resolvePayload(command[0])
	if err := rec.Do("container", "resolve payload", command[0], func() error { return resolveErr }); err != nil {
		initFail(rec, *traceFD, *tracePath, err)
		return 127
	}

	rec.Note("container", "exec payload", strings.Join(command, " "), "execve(2) hands the process to the payload; nothing in ward runs after this")
	if err := writeTrace(*traceFD, *tracePath, rec.Trace()); err != nil {
		fmt.Fprintln(os.Stderr, "ward: init: trace:", err)
		return 1
	}

	env := []string{"PATH=/bin:/usr/bin:/sbin", "HOME=/", "WARD_CONTAINER=1", "HOSTNAME=" + *hostname}
	err := syscall.Exec(path, command, env)
	// exec only returns when the payload could not be started.
	fmt.Fprintf(os.Stderr, "ward: exec %s: %v\n", path, err)
	if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.ENOEXEC) {
		return 126
	}
	return 127
}

// initFail records why the container could not be built, then reports it.
func initFail(rec *trace.Recorder, fd int, path string, err error) int {
	t := rec.Trace()
	if n := len(t.Steps); n > 0 {
		if last := t.Steps[n-1]; last.Name != "pid namespace" {
			err = fmt.Errorf("%s: %w", last.Name, err)
		}
	}
	_ = writeTrace(fd, path, t)
	fmt.Fprintln(os.Stderr, "ward: init:", err)
	return 1
}

// writeTrace sends the record to the inherited pipe, or to a path.
func writeTrace(fd int, path string, t trace.Trace) error {
	if fd >= 0 {
		f := os.NewFile(uintptr(fd), "ward-trace")
		defer f.Close()
		b, err := json.MarshalIndent(t, "", "  ")
		if err != nil {
			return err
		}
		_, err = f.Write(append(b, '\n'))
		return err
	}
	if path == "" {
		return nil
	}
	return trace.Write(path, t)
}

// resolvePayload finds the payload the way a shell would: an explicit path is
// used as given, a bare name is searched in the container's PATH.
func resolvePayload(name string) (string, error) {
	if strings.Contains(name, "/") {
		st, err := os.Stat(name)
		if err != nil {
			return "", err
		}
		if st.IsDir() {
			return "", fmt.Errorf("%s: is a directory", name)
		}
		return name, nil
	}
	for _, dir := range []string{"/bin", "/usr/bin", "/sbin", "/usr/sbin"} {
		p := filepath.Join(dir, name)
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			continue
		}
		return p, nil
	}
	return "", fmt.Errorf("%s: not found in /bin:/usr/bin:/sbin", name)
}

// tmpfsSize sizes the staging tmpfs from the tree being copied, with headroom,
// instead of a number that fits one demo and nothing else.
func tmpfsSize(root string) int64 {
	var bytes int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			bytes += info.Size()
		}
		return nil
	})
	mb := bytes/(1<<20) + 1
	mb += mb / 4
	if mb < 64 {
		mb = 64
	}
	if mb > 2048 {
		mb = 2048
	}
	return mb
}

// copyTree copies a rootfs into a directory the container's user namespace
// owns: regular files, directories and symlinks, with the kernel filesystems
// ward mounts itself left out. Anything it cannot copy is returned so the trace
// can say so.
func copyTree(src, dst string) ([]string, error) {
	type dirMode struct {
		path string
		mode os.FileMode
	}
	var dirs []dirMode
	var skipped []string
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		switch rel {
		case "proc", "sys", "dev":
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			// Writable while the copy runs; the real mode is restored at the end
			// so a 0555 directory does not stop its own contents being written.
			if err := os.MkdirAll(target, info.Mode().Perm()|0o700); err != nil {
				return err
			}
			dirs = append(dirs, dirMode{target, info.Mode().Perm()})
			return nil
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case info.Mode().IsRegular():
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := os.WriteFile(target, b, info.Mode().Perm()); err != nil {
				return err
			}
			return os.Chmod(target, info.Mode().Perm())
		default:
			skipped = append(skipped, rel)
			return nil
		}
	})
	if err != nil {
		return skipped, err
	}
	// Deepest first, so restoring a read-only parent never blocks a child.
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i].path) > len(dirs[j].path) })
	for _, d := range dirs {
		if err := os.Chmod(d.path, d.mode); err != nil {
			return skipped, err
		}
	}
	return skipped, nil
}
