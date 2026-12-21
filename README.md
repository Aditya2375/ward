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

<!-- steps:start -->
| # | step | phase |
|---|------|-------|
| 1 | resolve rootfs | host |
| 2 | clone namespaces | host |
| 3 | cgroup v2 | host |
| 4 | pid namespace | container |
| 5 | release | container |
| 6 | mount propagation | container |
| 7 | bind rootfs | container |
| 8 | pivot_root | container |
| 9 | detach old root | container |
| 10 | mount /tmp | container |
| 11 | mount /proc | container |
| 12 | procfs unavailable | container |
| 13 | set hostname | container |
| 14 | drop capabilities | container |
| 15 | resolve payload | container |
| 16 | exec payload | container |
| 17 | wait for container | host |
<!-- steps:end -->

With `--memory`, `--pids` or `--cpu`, the single cgroup row becomes five: the directory, one write per
limit, and the attach that moves the container's PID into it.

Every step above is recorded with its own duration and its own outcome. `--trace out.json` writes the
whole run as JSON. `execve(2)` is recorded as a handoff rather than a timed step, because nothing in
ward runs after it: if it fails, ward says which path failed and exits 127.

## Measured

<!-- measured:start -->
On kernel 7.3.4, amd64, 25 consecutive runs of `ward run` against a rootfs holding one static Go binary:

| metric | value |
|--------|-------|
| wall clock, median | **2.44 ms** |
| wall clock, min / max | 2.25 ms / 3.35 ms |
| sum of recorded steps, median | 0.56 ms |
| steps recorded | 17 |
<!-- measured:end -->

The payload reports back what it can see for itself: `pid: 1`, its own hostname, `uid: 0` (mapped from
the host user), `cap_effective: 0000000000000000`, a `/tmp` whose `statfs(2)` magic is tmpfs, and the
host's network interfaces. That is the whole claim, and it is measured rather than asserted. The live
page is regenerated from these runs by `make site`, and it fails the build if a code snippet it quotes
no longer matches the source at the line it names.

## Try it

```sh
git clone https://github.com/Aditya2375/ward && cd ward
make rootfs
./bin/ward run --rootfs /tmp/ward-rootfs --hostname ward-demo \
  --memory 64M --pids 32 --cpu 50000/100000 --trace /tmp/trace.json

go test ./...     # unit tests plus the ones that run real containers
make site         # re-record the live page from this machine
```

`make rootfs` builds `ward` and a static demo payload into a rootfs directory. No distro is needed:
the payload is a Go binary that reads its own facts with `capget(2)`, `statfs(2)` and `net.Interfaces()`.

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
--timeout DUR    kill the container after DUR, e.g. 30s (default: wait forever)
```

Limit values are checked before the container starts: `--memory 64MB` is an argument error, not a
write the kernel silently rejects.

## Exit status

| code | meaning |
|------|---------|
| 0 | the payload exited 0 and every requested limit was applied |
| N | the payload's own exit status |
| 2 | bad arguments |
| 125 | the payload ran, but a requested cgroup limit was not applied |
| 126 | the payload exists but could not be executed |
| 127 | the payload was not found inside the container |
| 128+N | the payload died from signal N |
| 130 | ward was interrupted and killed the container |
| 137 | the container hit `--timeout` |

A limit that did not apply is the one case worth spelling out: the container still runs, because a
runtime that refuses to start on a host without delegated cgroups is useless on that host, but the run
exits 125 so a script cannot mistake it for a limited run.

## What ward is not

- **Not a Docker replacement.** No images, no registry, no layers, no overlayfs. You hand it a directory.
- **The host's network, unless you ask.** Without `--net` there is no network namespace, so the payload
  joins the host's stack and can reach anything the host can, loopback services included. `--net` gives
  an empty namespace with loopback down and no DNS. There is no CNI, no veth pair, no port mapping.
- **No syscall filter.** Capabilities are not seccomp. There is no seccomp profile and no LSM policy.
- **One uid, not a range.** The container's root maps to the single host uid that started it, so
  subuid-based rootless multi-user containers are out of scope.
- **The payload is PID 1, with the rules that follow.** A signal sent from inside the container to an
  unhandled PID 1 does not kill it, and nothing reaps orphans: a payload that forks must wait on its own
  children. `--timeout` and Ctrl-C kill the container from the host, where PID 1 is killable.
- **Limits need delegation.** cgroup v2 writes require a delegated subtree. Where the host refuses,
  ward records the refusal, marks the step failed and exits 125 rather than reporting a limit it did
  not set.
- **No security claim.** This is a study of the mechanism, built to be read. Use a hardened runtime
  for anything that matters.

Two honest notes from the capture machine: its cgroup subtree is not delegated, so the limit writes are
recorded as failed there, and its host policy refuses `mount(2)` on procfs even inside a user namespace,
so the `/proc` step is recorded as failed too. On an ordinary Linux host with `CONFIG_USER_NS` both
succeed.

## Layout

```
main.go              CLI, namespace clone, cgroup setup, exit status, trace printing
init.go              PID 1 inside the container: mounts, pivot_root, hostname, exec
caps.go              capability bounding-set drop, capset, no_new_privs, all verified by read-back
cgroup.go            limit validation, cgroup v2 directory and limit writes
internal/trace       the step recorder and the JSON trace format
cmd/warddemo         the payload: reports what the kernel lets it see
site/                the live page, generated from a recorded run
tools/build-site.py  records the runs, quotes the code, writes site/data.js
tools/make-og.py     draws site/og.png from the same numbers
```

## Tests

`ward_test.go` covers the trace format, the merge that orders host and container steps, the rootfs
copier (including symlinks and read-only directories), limit validation, the cgroup write path against
a temporary directory, the refusal path, exit status passthrough, a missing payload, a refused
`--rootfs /`, `--timeout`, `--keep-caps`, and the real container run. The container tests skip
themselves, with a message, on a host that forbids user namespaces.

## License

MIT © 2026 Aditya Kulkarni
