# Ward

**A container runtime from scratch.** Ward clones a process into its own user, PID, UTS, mount and IPC
namespaces, pivots it into a root filesystem, mounts a private `/tmp`, applies cgroup v2 limits, drops
every capability it holds, and executes the payload as PID 1. Every step is timed and recorded, and the
trace is the point: you can see exactly what the kernel did and how long it took.

Live page: **https://aditya2375.github.io/ward/**

![ci](https://github.com/Aditya2375/ward/actions/workflows/ci.yml/badge.svg)

## Why this exists

`docker run` is a client talking to a daemon that calls a handful of Linux syscalls. This repo is that
handful, written out: `clone(2)` with namespace flags, `mount(2)` and `pivot_root(2)` to build the
filesystem view, `sethostname(2)` for the UTS namespace, `capset(2)` and `prctl(2)` to drop privileges,
and `execve(2)` to become the payload. It is inspired by Liz Rice's *containers from scratch* talk and
uses none of its code.

## What a run does

| # | step | syscall |
|---|------|---------|
| 1 | resolve the rootfs | `stat(2)` |
| 2 | clone into user, PID, UTS, mount and IPC namespaces | `clone(2)` with `CLONE_NEWUSER\|NEWPID\|NEWUTS\|NEWNS\|NEWIPC` |
| 3 | create a cgroup v2 directory and write the limits | `mkdir(2)`, `write(2)` on `memory.max`, `pids.max`, `cpu.max` |
| 4 | make mount propagation private | `mount(2)`, `MS_REC\|MS_PRIVATE` |
| 5 | bind the rootfs onto itself | `mount(2)`, `MS_BIND\|MS_REC` |
| 6 | swap the root | `pivot_root(2)` |
| 7 | detach and remove the old root | `umount2(2)`, `MNT_DETACH` |
| 8 | mount a private `/tmp` | `mount(2)`, tmpfs |
| 9 | mount `/proc` | `mount(2)`, procfs |
| 10 | set the hostname | `sethostname(2)` |
| 11 | drop every capability, then `no_new_privs` | `prctl(2)`, `capset(2)` |
| 12 | execute the payload as PID 1 | `execve(2)` |

Each of those is a recorded step with its own duration. `--trace out.json` writes the whole run as JSON.

## Measured

On kernel 7.3.4, amd64, 25 consecutive runs of `ward run` against a rootfs holding one static Go binary:

| metric | value |
|--------|-------|
| wall clock, median | **2.70 ms** |
| wall clock, min / max | 2.60 ms / 3.48 ms |
| sum of recorded steps, median | 1.84 ms |
| steps recorded | 14 |

The payload reports back what it can see for itself: `pid: 1`, its own hostname, `uid: 0` (mapped from
the host user), `cap_effective: 0000000000000000`, and a `/tmp` whose `statfs(2)` magic is tmpfs. That
is the whole claim, and it is measured rather than asserted.

## Try it

```sh
git clone https://github.com/Aditya2375/ward && cd ward
make rootfs
./bin/ward run --rootfs /tmp/ward-rootfs --hostname ward-demo \
  --memory 64M --pids 32 --cpu 50000/100000 --trace /tmp/trace.json

go test ./...     # unit tests plus one that runs a real container
```

`make rootfs` builds `ward` and a static demo payload into a rootfs directory. No distro is needed:
the payload is a Go binary that reads its own `/proc`-free facts with `capget(2)` and `statfs(2)`.

## Flags

```
--rootfs DIR     root filesystem to pivot into (required)
--hostname NAME  hostname inside the container (default "ward")
--memory SIZE    cgroup v2 memory.max, e.g. 64M
--pids N         cgroup v2 pids.max
--cpu Q/P        cgroup v2 cpu.max, e.g. 50000/100000
--net            also create a network namespace (loopback stays down)
--copy-rootfs    copy the rootfs into a tmpfs ward owns instead of bind mounting it
--keep-caps      do not drop capabilities before exec
--trace PATH     write the run trace as JSON to PATH
```

## What ward is not

- **Not a Docker replacement.** No images, no registry, no layers, no overlayfs. You hand it a directory.
- **No network by default.** `--net` gives an empty network namespace with loopback down and no DNS.
  There is no CNI, no veth pair, no port mapping.
- **No syscall filter.** Capabilities are not seccomp. There is no seccomp profile and no LSM policy.
- **One uid, not a range.** The container's root maps to the single host uid that started it, so
  subuid-based rootless multi-user containers are out of scope.
- **Limits need delegation.** cgroup v2 writes require a delegated subtree. Where the host refuses,
  ward records the refusal and marks the step failed rather than reporting a limit it did not set.
- **No security claim.** This is a study of the mechanism, built to be read. Use a hardened runtime
  for anything that matters.

Two honest notes from the run above. The cgroup directory was not writable on the capture machine, so
the limits step is recorded as failed in the trace shown on the site. And that machine's host policy
refuses `mount(2)` on procfs even inside a user namespace, so the `/proc` step is recorded as failed
too; on an ordinary Linux host with `CONFIG_USER_NS` it succeeds.

## Layout

```
main.go              CLI, namespace clone, cgroup setup, trace printing
init.go              PID 1 inside the container: mounts, pivot_root, hostname, exec
caps.go              capability bounding-set drop, capset, no_new_privs
cgroup.go            cgroup v2 directory and limit writes
internal/trace       the step recorder and the JSON trace format
cmd/warddemo         the payload: reports what the kernel lets it see
site/                the live page, built from a recorded run by tools/build-site.py
```

## Tests

`ward_test.go` covers the trace format, the rootfs copier, argument validation, and one integration test
that builds the payload, assembles a rootfs in a temp directory, runs ward, and asserts on what the
payload reported. That test skips itself, with a message, on a host that forbids user namespaces.

## License

MIT © 2026 Aditya Kulkarni
