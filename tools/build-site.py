#!/usr/bin/env python3
"""Build site/data.js from real ward runs, quoting the code that actually ran.

Every number in the page comes from a run this script performed on this
machine, and every code snippet is sliced out of the source file at the line
the run reached. If a snippet's anchor is missing or ambiguous the build fails
rather than shipping a quote that is not in the file.

    python3 tools/build-site.py
"""

import json
import os
import platform
import re
import shutil
import socket
import statistics
import subprocess
import sys
import tempfile
import time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
BIN = os.path.join(ROOT, "bin", "ward")
SITE = os.path.join(ROOT, "site", "data.js")
RUNS = 25

# step name -> (what the step means, file, anchor line, lines before, lines after)
STEPS = {
    "resolve rootfs": (
        "the host checks the rootfs is a real directory, and refuses / before it can pivot into the machine it is running on",
        "main.go", 'if p == "/" {', 5, 12),
    "clone namespaces": (
        "one clone(2): the child is born inside five new namespaces and a uid map that turns the host user into root",
        "main.go", "cmd.SysProcAttr = &syscall.SysProcAttr{", 3, 9),
    "cgroup v2": (
        "no limits were requested, so there is no cgroup to create",
        "cgroup.go", 'rec.Note("host", "cgroup v2", "no limits requested"', 4, 2),
    "cgroup create": (
        "a cgroup v2 directory per container, named after the host PID",
        "cgroup.go", 'if err := rec.Do("host", "cgroup create", dir', 3, 3),
    "memory.max": (
        "the memory limit, in bytes, written before the container is released",
        "cgroup.go", "for _, name := range []string{\"memory.max\", \"pids.max\", \"cpu.max\"} {", 2, 10),
    "pids.max": (
        "the process limit, written into the same directory",
        "cgroup.go", "for _, name := range []string{\"memory.max\", \"pids.max\", \"cpu.max\"} {", 2, 10),
    "cpu.max": (
        "bandwidth control, as quota/period in microseconds",
        "cgroup.go", "for _, name := range []string{\"memory.max\", \"pids.max\", \"cpu.max\"} {", 2, 10),
    "cgroup attach": (
        "the container's PID moves into the cgroup, so the limits cover it and everything it starts",
        "cgroup.go", 'if err := rec.Do("host", "cgroup attach"', 2, 3),
    "pid namespace": (
        "ward init is PID 1 in the new PID namespace, and the payload inherits that position",
        "init.go", 'rec.Note("container", "pid namespace"', 1, 1),
    "release": (
        "the host holds the container at a pipe until the cgroup is in place, so no payload code runs before its limits do",
        "init.go", "if err == nil && n == 1 {", 7, 5),
    "mount propagation": (
        "mount events stop at the boundary, so the container cannot change the host's mounts",
        "init.go", 'return syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, "")', 2, 2),
    "tmpfs staging": (
        "unprivileged mode: a tmpfs ward owns, sized from the tree it is about to copy",
        "init.go", "size := tmpfsSize(*rootfs)", 6, 8),
    "rootfs copy": (
        "the rootfs is copied in with its symlinks and modes; the kernel filesystems are left for ward to mount",
        "init.go", '"unprivileged mode: the rootfs is copied into a tmpfs ward owns', 1, 1),
    "special files": (
        "anything that is not a file, directory or symlink is named in the trace rather than dropped in silence",
        "init.go", 'rec.Note("container", "special files"', 2, 2),
    "bind rootfs": (
        "the chosen directory becomes the only filesystem the container can reach",
        "init.go", 'return syscall.Mount(root, root, "", syscall.MS_BIND|syscall.MS_REC, "")', 2, 3),
    "pivot_root": (
        "the old root is swapped out, not chrooted over: there is no path back up",
        "init.go", "return syscall.PivotRoot(root, oldRoot)", 4, 3),
    "detach old root": (
        "the previous root is unmounted and its mountpoint removed",
        "init.go", 'if err := syscall.Unmount("/.ward-oldroot", syscall.MNT_DETACH); err != nil {', 2, 3),
    "mount /tmp": (
        "a private tmpfs at /tmp: writes there vanish with the container",
        "init.go", 'return syscall.Mount("tmpfs", "/tmp", "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "size=32m,mode=1777")', 3, 2),
    "mount /proc": (
        "procfs, so tools inside can see their own process tree",
        "init.go", 'err := syscall.Mount("proc", "/proc", "proc", 0, "")', 3, 5),
    "procfs unavailable": (
        "when the host refuses procfs, ward records the refusal instead of hiding it",
        "init.go", 'rec.Note("container", "procfs unavailable"', 3, 1),
    "set hostname": (
        "the UTS namespace gives the container its own hostname",
        "init.go", "return syscall.Sethostname([]byte(*hostname))", 2, 2),
    "drop capabilities": (
        "the bounding set is emptied and capset is zeroed, then both are read back before ward trusts them",
        "caps.go", "if _, _, errno := syscall.RawSyscall(syscall.SYS_CAPSET", 4, 12),
    "capabilities": (
        "--keep-caps leaves the namespace capability set in place",
        "init.go", 'rec.Note("container", "capabilities", "kept"', 1, 1),
    "resolve payload": (
        "the payload is looked up inside the container's own /bin and /usr/bin, not the host's",
        "init.go", 'for _, dir := range []string{"/bin", "/usr/bin", "/sbin", "/usr/sbin"} {', 6, 8),
    "exec payload": (
        "execve(2): the payload replaces ward init and takes over PID 1",
        "init.go", "err := syscall.Exec(path, command, env)", 4, 5),
    "wait for container": (
        "the host waits on the container and passes its status through, 128+N when a signal killed it",
        "main.go", "func waitContainer(rec *trace.Recorder, cmd *exec.Cmd, timeout time.Duration) (error, outcome) {", 4, 11),
    "timeout": (
        "with --timeout, ward kills the container's PID 1 and exits 137 instead of hanging",
        "main.go", 'rec.Note("host", "timeout"', 2, 2),
    "interrupted": (
        "on Ctrl-C ward kills the container rather than leave it running",
        "main.go", 'rec.Note("host", "interrupted"', 2, 2),
    "child trace": (
        "if the container never wrote a trace, the run says so instead of looking complete",
        "main.go", "if childErr != nil {", 3, 8),
}

DEFAULT_WHAT = "recorded by ward"


def die(msg):
    print("build-site: " + msg, file=sys.stderr)
    sys.exit(1)


def run(cmd, **kw):
    return subprocess.run(cmd, cwd=ROOT, capture_output=True, text=True, **kw)


def build():
    env = dict(os.environ, CGO_ENABLED="0")
    r = run(["go", "build", "-trimpath", "-ldflags=-s -w", "-o", BIN, "."], env=env)
    if r.returncode != 0:
        die("go build failed:\n" + r.stderr)
    return env


def make_rootfs(env):
    root = tempfile.mkdtemp(prefix="ward-rootfs-")
    os.makedirs(os.path.join(root, "bin"), exist_ok=True)
    os.makedirs(os.path.join(root, "tmp"), exist_ok=True)
    os.chmod(os.path.join(root, "tmp"), 0o1777)
    demo = os.path.join(root, "bin", "warddemo")
    r = run(["go", "build", "-trimpath", "-ldflags=-s -w", "-o", demo, "./cmd/warddemo"], env=env)
    if r.returncode != 0:
        die("building the payload failed:\n" + r.stderr)
    return root


def ward(rootfs, extra, trace_path):
    cmd = [BIN, "run", "--rootfs", rootfs, "--hostname", "ward-demo", "--trace", trace_path] + extra
    began = time.monotonic()
    r = run(cmd)
    wall = (time.monotonic() - began) * 1000.0
    try:
        with open(trace_path) as f:
            trace = json.load(f)
    except (OSError, ValueError) as exc:
        die("no usable trace from %s: %s\n%s" % (" ".join(cmd), exc, r.stderr))
    return r, trace, wall


def snippet(file, anchor, before, after):
    path = os.path.join(ROOT, file)
    with open(path, encoding="utf-8") as f:
        lines = f.read().split("\n")
    hits = [i for i, line in enumerate(lines) if anchor in line]
    if len(hits) != 1:
        die("%s: anchor %r matched %d lines, need exactly 1" % (file, anchor, len(hits)))
    at = hits[0]
    start = max(0, at - before)
    end = min(len(lines), at + after + 1)
    return {
        "file": file,
        "line": at + 1,
        "first": start + 1,
        "code": "\n".join(lines[start:end]),
    }


def shape(trace):
    steps = []
    rootfs = trace.get("rootfs", "")
    for s in trace["steps"]:
        spec = STEPS.get(s["name"])
        step = {
            "i": s["i"],
            "phase": s["phase"],
            "name": s["name"],
            "detail": re.sub(r"/tmp/ward-root-\d+", "/tmp/ward-staging", s["detail"].replace(rootfs, "/tmp/ward-rootfs")),
            "us": s["us"],
            "ok": s["ok"],
            "what": spec[0] if spec else DEFAULT_WHAT,
        }
        if s.get("note"):
            step["note"] = s["note"]
        if spec:
            step["snippet"] = snippet(spec[1], spec[2], spec[3], spec[4])
        steps.append(step)
    return steps


def trace_excerpt(trace, limits):
    """The trace, trimmed to the fields worth reading, one line per step."""
    lines = [
        "{",
        '  "ward_version": %s,' % json.dumps(trace["ward_version"]),
        '  "kernel": %s,' % json.dumps(trace["kernel"]),
        '  "arch": %s,' % json.dumps(trace["arch"]),
        '  "rootfs": "/tmp/ward-rootfs",',
        '  "command": %s,' % json.dumps(trace["command"]),
        '  "steps": [',
    ]
    steps = ['    {"i": %d, "name": %s, "us": %d, "ok": %s}' % (
        s["i"], json.dumps(s["name"]), s["us"], "true" if s["ok"] else "false") for s in trace["steps"]]
    lines.append(",\n".join(steps))
    lines.append("  ],")
    lines.append('  "limits": {')
    lines.append('    "requested": %s,' % json.dumps(limits["requested"], sort_keys=True))
    lines.append('    "applied": %s,' % ("true" if limits["applied"] else "false"))
    lines.append('    "detail": %s' % json.dumps(re.sub(r"ward-\d+", "ward-<pid>", limits.get("detail", ""))))
    lines.append("  },")
    lines.append('  "wall_us": %d,' % trace["wall_us"])
    lines.append('  "sum_us": %d' % trace["sum_us"])
    lines.append("}")
    return "\n".join(lines)


def facts(stdout):
    out = {}
    lines = [line for line in stdout.strip().split("\n") if line]
    for line in lines[1:]:
        if ": " in line:
            k, v = line.split(": ", 1)
            out[k] = v
    return lines, out


def replace_block(text, name, body):
    start = "<!-- %s:start -->" % name
    end = "<!-- %s:end -->" % name
    if start not in text or end not in text:
        die("README.md is missing the %s block" % name)
    head, rest = text.split(start, 1)
    _, tail = rest.split(end, 1)
    return head + start + "\n" + body + end + tail


def write_readme(data):
    path = os.path.join(ROOT, "README.md")
    with open(path, encoding="utf-8") as f:
        text = f.read()

    rows = ["| # | step | phase |", "|---|------|-------|"]
    for i, s in enumerate(data["runs"]["basic"], 1):
        rows.append("| %d | %s | %s |" % (i, s["name"], s["phase"]))
    steps = "\n".join(rows) + "\n"

    t = data["timing"]
    measured = (
        "On kernel %s, %s, %d consecutive runs of `ward run` against a rootfs holding one static Go binary:\n\n"
        "| metric | value |\n"
        "|--------|-------|\n"
        "| wall clock, median | **%.2f ms** |\n"
        "| wall clock, min / max | %.2f ms / %.2f ms |\n"
        "| sum of recorded steps, median | %.2f ms |\n"
        "| steps recorded | %d |\n"
    ) % (data["kernel"], data["arch"], t["runs"], t["wall_ms"]["median"], t["wall_ms"]["min"],
         t["wall_ms"]["max"], t["steps_ms"]["median"], data["counts"]["steps"])

    text = replace_block(text, "steps", steps)
    text = replace_block(text, "measured", measured)
    with open(path, "w", encoding="utf-8") as f:
        f.write(text)


def main():
    env = build()
    rootfs = make_rootfs(env)
    tmp = tempfile.mkdtemp(prefix="ward-site-")
    try:
        captures = {}
        outputs = {}
        for name, extra in (
            ("basic", []),
            ("copy", ["--copy-rootfs"]),
            ("limits", ["--memory", "64M", "--pids", "32", "--cpu", "50000/100000"]),
        ):
            r, trace, _ = ward(rootfs, extra, os.path.join(tmp, name + ".json"))
            allowed = (0, 125) if name == "limits" else (0,)
            if r.returncode not in allowed:
                die("%s run exited %d, want %s\n%s\n%s" % (name, r.returncode, allowed, r.stdout, r.stderr))
            captures[name] = trace
            outputs[name] = r.stdout

        # Timing: real runs, wall clock around the process, and the trace's own numbers.
        walls, sums = [], []
        for i in range(RUNS):
            r, trace, wall = ward(rootfs, [], os.path.join(tmp, "t%d.json" % i))
            if r.returncode != 0:
                die("timing run %d exited %d\n%s" % (i, r.returncode, r.stderr))
            walls.append(wall)
            sums.append(trace["sum_us"] / 1000.0)

        basic = captures["basic"]
        demo_lines, demo_facts = facts(outputs["basic"])
        host_ifaces = sorted(name for _, name in socket.if_nameindex())
        container_ifaces = [i.strip() for i in demo_facts.get("interfaces", "").split(",") if i.strip()]

        limits_trace = captures["limits"]["limits"]
        clone_detail = [s for s in basic["steps"] if s["name"] == "clone namespaces"][0]["detail"]
        excerpt = trace_excerpt(basic, limits_trace)

        data = {
            "version": basic["ward_version"],
            "kernel": basic["kernel"],
            "arch": basic["arch"],
            "captured": {
                "host": socket.gethostname(),
                "hostuid": str(basic["host_uid"]),
                "kernel": basic["kernel"],
                "date": time.strftime("%-d %B %Y"),
            },
            "timing": {
                "wall_ms": {
                    "median": round(statistics.median(walls), 2),
                    "min": round(min(walls), 2),
                    "max": round(max(walls), 2),
                },
                "steps_ms": {
                    "median": round(statistics.median(sums), 2),
                    "min": round(min(sums), 2),
                    "max": round(max(sums), 2),
                },
                "runs": RUNS,
            },
            "counts": {
                "steps": len(basic["steps"]),
                "namespaces": len(clone_detail.split(",")),
            },
            "runs": {
                "basic": shape(basic),
                "copy": shape(captures["copy"]),
                "limits": shape(captures["limits"]),
            },
            "demo": {"lines": demo_lines, "facts": demo_facts},
            "net": {"host": host_ifaces, "container": container_ifaces},
            "limits": limits_trace,
            "traceExcerpt": excerpt,
        }
    finally:
        shutil.rmtree(rootfs, ignore_errors=True)
        shutil.rmtree(tmp, ignore_errors=True)

    write_readme(data)
    body = json.dumps(data, indent=1, ensure_ascii=False)
    with open(SITE, "w", encoding="utf-8") as f:
        f.write("// generated by tools/build-site.py from real runs on this machine; do not edit\n")
        f.write("window.WARD = " + body + ";\n")
    subprocess.run([sys.executable, os.path.join(ROOT, "tools", "make-og.py")], cwd=ROOT, check=False)
    print("wrote %s (%d steps, %d runs, median %.2f ms)" % (
        os.path.relpath(SITE, ROOT), data["counts"]["steps"], RUNS, data["timing"]["wall_ms"]["median"]))


if __name__ == "__main__":
    main()
