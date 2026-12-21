package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/Aditya2375/ward/internal/trace"
)

// runInit is the first process inside the new namespaces. It is PID 1 of the
// container's PID namespace, so everything it sets up is what the payload sees.
func runInit(args []string) error {
	fs := flag.NewFlagSet("ward __init", flag.ContinueOnError)
	rootfs := fs.String("rootfs", "", "root filesystem")
	hostname := fs.String("hostname", "ward", "hostname")
	tracePath := fs.String("trace", "", "trace path")
	traceFD := fs.Int("trace-fd", -1, "file descriptor to write the trace to")
	copyRootfs := fs.Bool("copy-rootfs", false, "copy the rootfs into a tmpfs")
	keepCaps := fs.Bool("keep-caps", false, "keep capabilities")
	if err := fs.Parse(args); err != nil {
		return err
	}
	command := fs.Args()
	if len(command) == 0 {
		command = []string{"/bin/warddemo"}
	}
	if *rootfs == "" {
		return errors.New("--rootfs is required")
	}

	rec := trace.New(version, kernelRelease(), runtime.GOARCH, os.Getuid(), os.Getpid(), *rootfs, command)
	rec.Note("container", "pid namespace", "pid "+itoa(os.Getpid()), "ward init is PID 1 in the new PID namespace")

	if err := rec.Do("container", "mount propagation", "private", func() error {
		return syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, "")
	}); err != nil {
		return finish(rec, *traceFD, *tracePath, err)
	}

	// A user namespace may only mount over filesystems it owns: the kernel
	// locks mounts created outside it. So when ward is not root on the host it
	// builds a tmpfs it does own, copies the rootfs into it, and pivots there.
	root := *rootfs
	if *copyRootfs {
		staging := "/tmp/.ward-root-" + itoa(os.Getpid())
		if err := rec.Do("container", "tmpfs staging", staging, func() error {
			if err := os.MkdirAll(staging, 0o755); err != nil {
				return err
			}
			if err := syscall.Mount("tmpfs", staging, "tmpfs", 0, "size=128m,mode=755"); err != nil {
				return err
			}
			return copyTree(*rootfs, staging)
		}); err != nil {
			return finish(rec, *traceFD, *tracePath, err)
		}
		rec.Note("container", "rootfs copy", staging, "unprivileged mode: the rootfs is copied into a tmpfs ward owns, because the kernel refuses to mount procfs inside a bind mount it did not create")
		root = staging
	}

	if err := rec.Do("container", "bind rootfs", root, func() error {
		return syscall.Mount(root, root, "", syscall.MS_BIND|syscall.MS_REC, "")
	}); err != nil {
		return finish(rec, *traceFD, *tracePath, err)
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
		return finish(rec, *traceFD, *tracePath, err)
	}

	if err := rec.Do("container", "detach old root", "/.ward-oldroot", func() error {
		if err := syscall.Unmount("/.ward-oldroot", syscall.MNT_DETACH); err != nil {
			return err
		}
		return os.Remove("/.ward-oldroot")
	}); err != nil {
		return finish(rec, *traceFD, *tracePath, err)
	}

	// A private /tmp proves the mount namespace: the host's /tmp is a different
	// filesystem, and nothing the payload writes there is visible outside.
	if err := rec.Do("container", "mount /tmp", "tmpfs, private", func() error {
		if err := os.MkdirAll("/tmp", 0o1777); err != nil {
			return err
		}
		return syscall.Mount("tmpfs", "/tmp", "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "size=32m,mode=1777")
	}); err != nil {
		return finish(rec, *traceFD, *tracePath, err)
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
		return finish(rec, *traceFD, *tracePath, err)
	}

	if *keepCaps {
		rec.Note("container", "capabilities", "kept", "--keep-caps was passed, so the payload keeps its namespace capabilities")
	} else {
		if err := rec.Do("container", "drop capabilities", "bounding set + capset", func() error {
			_, err := dropAllCapabilities()
			return err
		}); err != nil {
			return finish(rec, *traceFD, *tracePath, err)
		}
	}

	if err := writeTrace(*traceFD, *tracePath, rec.Trace()); err != nil {
		return err
	}

	env := []string{"PATH=/bin:/usr/bin:/sbin", "HOME=/", "WARD_CONTAINER=1", "HOSTNAME=" + *hostname}
	return syscall.Exec(command[0], command, env)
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

func finish(rec *trace.Recorder, fd int, path string, err error) error {
	t := rec.Trace()
	if n := len(t.Steps); n > 0 {
		if last := t.Steps[n-1]; last.Name != "pid namespace" {
			err = fmt.Errorf("%s: %w", last.Name, err)
		}
	}
	_ = writeTrace(fd, path, t)
	return err
}

// copyTree copies a rootfs into a directory the container's user namespace
// owns, skipping the kernel filesystems that ward mounts itself.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		switch rel {
		case "proc", "sys", "dev":
			if d.IsDir() {
				return filepath.SkipDir
			}
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, info.Mode().Perm())
	})
}
