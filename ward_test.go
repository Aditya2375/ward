package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Aditya2375/ward/internal/trace"
)

func TestTraceRoundTrip(t *testing.T) {
	rec := trace.New(version, "test", "amd64", 1000, 42, "/tmp/rootfs", []string{"/bin/warddemo"})
	if err := rec.Do("container", "mount /tmp", "tmpfs", func() error {
		time.Sleep(2 * time.Millisecond)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rec.Note("host", "cgroup v2", "no limits requested", "note")
	got := rec.Trace()
	if len(got.Steps) != 2 {
		t.Fatalf("want 2 steps, got %d", len(got.Steps))
	}
	if got.Steps[0].Index != 0 || got.Steps[1].Index != 1 {
		t.Fatalf("steps not ordered: %+v", got.Steps)
	}
	if got.TotalMicros <= 0 || got.Steps[0].Micros <= 0 {
		t.Fatalf("timings were not recorded: %+v", got)
	}
	if got.SumMicros != got.Steps[0].Micros+got.Steps[1].Micros {
		t.Fatalf("sum of steps does not add up: %+v", got)
	}
	path := filepath.Join(t.TempDir(), "trace.json")
	if err := trace.Write(path, got); err != nil {
		t.Fatal(err)
	}
	back, err := trace.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if back.Rootfs != got.Rootfs || len(back.Steps) != len(got.Steps) {
		t.Fatalf("round trip lost data: %+v", back)
	}
}

func TestMergeRenumbersEveryStep(t *testing.T) {
	host := trace.New(version, "test", "amd64", 1000, 42, "/r", nil)
	host.Do("host", "clone namespaces", "user,pid", func() error { return nil })
	host.Do("host", "wait for container", "pid 7", func() error { return nil })
	child := trace.New(version, "test", "amd64", 0, 1, "/r", nil)
	child.Note("container", "pid namespace", "pid 1", "")
	child.Note("container", "drop capabilities", "capset", "")

	got := merge(host.Trace(), child.Trace(), nil)
	if len(got.Steps) != 4 {
		t.Fatalf("want 4 steps, got %d: %+v", len(got.Steps), got.Steps)
	}
	seen := map[int]bool{}
	for i, s := range got.Steps {
		if s.Index != i {
			t.Fatalf("step %d has index %d", i, s.Index)
		}
		if seen[s.Index] {
			t.Fatalf("duplicate index %d", s.Index)
		}
		seen[s.Index] = true
	}
	if got.Steps[3].Name != "wait for container" {
		t.Fatalf("the host wait should stay last, got %q", got.Steps[3].Name)
	}
}

func TestMergeRecordsAMissingChildTrace(t *testing.T) {
	host := trace.New(version, "test", "amd64", 1000, 42, "/r", nil)
	host.Do("host", "wait for container", "pid 7", func() error { return nil })
	got := merge(host.Trace(), trace.Trace{}, errNoTrace{})
	last := got.Steps[len(got.Steps)-1]
	if last.OK || last.Name != "child trace" {
		t.Fatalf("a lost child trace must be visible, got %+v", last)
	}
}

type errNoTrace struct{}

func (errNoTrace) Error() string { return "no trace written" }

func TestCopyTreeSkipsKernelFilesystems(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "proc"), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "bin", "hello"), []byte("hi"), 0o755); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if _, err := copyTree(src, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "bin", "hello")); err != nil {
		t.Fatalf("regular file not copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "proc")); err == nil {
		t.Fatal("proc should not be copied: ward mounts it")
	}
}

// A real rootfs is mostly symlinks; dropping them silently would leave a
// container whose /bin/sh does not exist.
func TestCopyTreeKeepsSymlinksAndModes(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "bin", "busybox"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("busybox", filepath.Join(src, "bin", "sh")); err != nil {
		t.Fatal(err)
	}
	// A read-only directory must not stop its own contents being copied.
	ro := filepath.Join(src, "etc")
	if err := os.MkdirAll(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ro, "conf"), []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })
	dst := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dst, "etc"), 0o755) })
	if _, err := copyTree(src, dst); err != nil {
		t.Fatal(err)
	}
	link, err := os.Readlink(filepath.Join(dst, "bin", "sh"))
	if err != nil || link != "busybox" {
		t.Fatalf("symlink not preserved: %q %v", link, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "etc", "conf")); err != nil {
		t.Fatalf("file in a read-only directory was not copied: %v", err)
	}
	info, err := os.Stat(filepath.Join(dst, "etc"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o555 {
		t.Fatalf("directory mode not restored: %o", info.Mode().Perm())
	}
}

func TestLimitValidation(t *testing.T) {
	ok := []limitSpec{
		{},
		{memory: "64M"},
		{memory: "1G"},
		{memory: "67108864"},
		{pids: "32"},
		{pids: "max"},
		{cpu: "50000/100000"},
		{cpu: "max"},
	}
	for _, l := range ok {
		if err := l.validate(); err != nil {
			t.Errorf("%+v should be valid: %v", l, err)
		}
	}
	bad := []limitSpec{
		{memory: "abc"},
		{memory: "0"},
		{memory: "64MB"},
		{pids: "0"},
		{pids: "lots"},
		{cpu: "50000"},
		{cpu: "50000/100000/2"},
		{cpu: "1/100000"},
	}
	for _, l := range bad {
		if err := l.validate(); err == nil {
			t.Errorf("%+v should be rejected", l)
		}
	}
}

func TestCgroupWritesEveryLimitAndAttaches(t *testing.T) {
	root := t.TempDir()
	rec := trace.New(version, "test", "amd64", 1000, 42, "/r", nil)
	limits := limitSpec{memory: "64M", pids: "32", cpu: "50000/100000"}
	if !applyCgroupIn(rec, root, 4242, limits) {
		t.Fatalf("writes should succeed in a writable root: %+v", rec.Trace().Steps)
	}
	dir := filepath.Join(root, "ward-4242")
	for name, want := range map[string]string{
		"memory.max":   "67108864\n",
		"pids.max":     "32\n",
		"cpu.max":      "50000/100000\n",
		"cgroup.procs": "4242\n",
	} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if string(b) != want {
			t.Errorf("%s = %q, want %q", name, b, want)
		}
	}
}

func TestCgroupRefusalIsRecordedAndReported(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	rec := trace.New(version, "test", "amd64", 1000, 42, "/r", nil)
	if applyCgroupIn(rec, root, 4243, limitSpec{memory: "64M"}) {
		t.Fatal("a refused cgroup must not be reported as applied")
	}
	var failed bool
	for _, s := range rec.Trace().Steps {
		if s.Name == "cgroup create" && !s.OK {
			failed = true
		}
	}
	if !failed {
		t.Fatalf("the refusal is not in the trace: %+v", rec.Trace().Steps)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"64M": 64 << 20, "1G": 1 << 30, "512k": 512 << 10, "1024": 1024} {
		got, err := parseSize(in)
		if err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
}

func TestExitStatusPassesThePayloadsCode(t *testing.T) {
	rootfs := rootfsWith(t, buildPayload(t, "exit3", `package main
import "os"
func main() { os.Exit(3) }
`))
	cmd := exec.Command(wardBinary(t), "run", "--rootfs", rootfs, "--", "/bin/exit3")
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("want exit 3, got %v\n%s", err, out)
	}
}

func TestMissingPayloadIsReportedWithItsPath(t *testing.T) {
	rootfs := rootfsWith(t, buildPayload(t, "noop", `package main
func main() {}
`))
	out, err := exec.Command(wardBinary(t), "run", "--rootfs", rootfs, "--", "/bin/absent").CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 127 {
		t.Fatalf("want exit 127, got %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "/bin/absent") {
		t.Fatalf("the error should name the payload: %s", out)
	}
}

func TestRefusesTheHostRoot(t *testing.T) {
	out, err := exec.Command(wardBinary(t), "run", "--rootfs", "/").CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
		t.Fatalf("want a non-zero exit for --rootfs /, got %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "refusing") {
		t.Fatalf("the refusal should say why: %s", out)
	}
}

func TestBadLimitIsAnArgumentError(t *testing.T) {
	out, err := exec.Command(wardBinary(t), "run", "--rootfs", t.TempDir(), "--memory", "abc").CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("want exit 2 for a bad limit, got %v\n%s", err, out)
	}
}

func TestMissingRootfsFails(t *testing.T) {
	cmd := exec.Command(wardBinary(t), "run", "--rootfs", filepath.Join(t.TempDir(), "nope"))
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected a non-zero exit for a missing rootfs")
	}
	if !strings.Contains(string(out), "rootfs") {
		t.Fatalf("error should name the rootfs: %s", out)
	}
}

// TestRunIsolatesThePayload is the real check: build the demo payload, assemble
// a rootfs, run it through ward, and read what the payload observed.
func TestRunIsolatesThePayload(t *testing.T) {
	skipWithoutNamespaces(t)
	ward := wardBinary(t)
	rootfs := rootfsWith(t, buildDemo(t))

	tracePath := filepath.Join(t.TempDir(), "trace.json")
	cmd := exec.Command(ward, "run", "--rootfs", rootfs, "--hostname", "ward-test", "--trace", tracePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ward run: %v\n%s", err, out)
	}
	text := string(out)
	for _, want := range []string{
		"pid: 1",
		"hostname: ward-test",
		"cap_effective: 0000000000000000",
		"cap_permitted: 0000000000000000",
		"tmp_private: true",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("payload did not report %q\n%s", want, text)
		}
	}

	tr, err := trace.Read(tracePath)
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	var pivoted, dropped, execd bool
	seen := map[int]bool{}
	for _, s := range tr.Steps {
		if seen[s.Index] {
			t.Fatalf("duplicate step index %d: %+v", s.Index, tr.Steps)
		}
		seen[s.Index] = true
		switch s.Name {
		case "pivot_root":
			pivoted = s.OK
		case "drop capabilities":
			dropped = s.OK
		case "exec payload":
			execd = true
		}
	}
	if !pivoted || !dropped || !execd {
		t.Fatalf("trace is missing required steps: %+v", tr.Steps)
	}
	if tr.SumMicros <= 0 || tr.TotalMicros <= 0 {
		t.Fatalf("timings were not recorded: %+v", tr)
	}
}

func TestCopyRootfsRunsAndLeavesNothingBehind(t *testing.T) {
	skipWithoutNamespaces(t)
	ward := wardBinary(t)
	rootfs := rootfsWith(t, buildDemo(t))

	before, _ := filepath.Glob(filepath.Join(os.TempDir(), "ward-root-*"))
	out, err := exec.Command(ward, "run", "--rootfs", rootfs, "--copy-rootfs", "--hostname", "ward-copy").CombinedOutput()
	if err != nil {
		t.Fatalf("copy-rootfs run: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "hostname: ward-copy") {
		t.Fatalf("payload did not run in the copied rootfs: %s", out)
	}
	after, _ := filepath.Glob(filepath.Join(os.TempDir(), "ward-root-*"))
	if len(after) > len(before) {
		t.Fatalf("staging directory leaked: %v", after)
	}
}

func TestTimeoutKillsTheContainer(t *testing.T) {
	skipWithoutNamespaces(t)
	ward := wardBinary(t)
	rootfs := rootfsWith(t, buildPayload(t, "sleep", `package main
import "time"
func main() { time.Sleep(30 * time.Second) }
`))
	began := time.Now()
	out, err := exec.Command(ward, "run", "--rootfs", rootfs, "--timeout", "1s", "--", "/bin/sleep").CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 137 {
		t.Fatalf("want exit 137 from --timeout, got %v\n%s", err, out)
	}
	if elapsed := time.Since(began); elapsed > 15*time.Second {
		t.Fatalf("--timeout did not return promptly: %s", elapsed)
	}
}

func TestRefusedLimitsExit125(t *testing.T) {
	skipWithoutNamespaces(t)
	if cgroup2Mount() == "" || os.Mkdir(filepath.Join(cgroup2Mount(), "ward-probe"), 0o755) != nil {
		// This host delegates nothing, so a requested limit cannot be applied.
		ward := wardBinary(t)
		rootfs := rootfsWith(t, buildDemo(t))
		out, err := exec.Command(ward, "run", "--rootfs", rootfs, "--memory", "64M").CombinedOutput()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 125 {
			t.Fatalf("want exit 125 when a limit was refused, got %v\n%s", err, out)
		}
		return
	}
	_ = os.Remove(filepath.Join(cgroup2Mount(), "ward-probe"))
	t.Skip("this host delegates cgroups, so the refusal path is covered by TestCgroupRefusalIsRecordedAndReported")
}

func TestKeepCapsLeavesCapabilities(t *testing.T) {
	skipWithoutNamespaces(t)
	ward := wardBinary(t)
	rootfs := rootfsWith(t, buildDemo(t))
	out, err := exec.Command(ward, "run", "--rootfs", rootfs, "--keep-caps").CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "cap_effective: 0000000000000000") {
		t.Fatalf("--keep-caps dropped everything anyway: %s", out)
	}
}

var (
	binOnce  sync.Once
	binPath  string
	binErr   error
	demoOnce sync.Once
	demoPath string
	demoErr  error
)

func wardBinary(t *testing.T) string {
	t.Helper()
	binOnce.Do(func() {
		dir, err := os.MkdirTemp("", "ward-bin-")
		if err != nil {
			binErr = err
			return
		}
		binPath = filepath.Join(dir, "ward")
		cmd := exec.Command("go", "build", "-o", binPath, ".")
		if out, err := cmd.CombinedOutput(); err != nil {
			binErr = err
			t.Logf("build ward: %v\n%s", err, out)
		}
	})
	if binErr != nil {
		t.Fatalf("build ward: %v", binErr)
	}
	return binPath
}

func buildDemo(t *testing.T) string {
	t.Helper()
	demoOnce.Do(func() {
		dir, err := os.MkdirTemp("", "ward-demo-")
		if err != nil {
			demoErr = err
			return
		}
		demoPath = filepath.Join(dir, "warddemo")
		cmd := exec.Command("go", "build", "-o", demoPath, "./cmd/warddemo")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			demoErr = err
			t.Logf("build payload: %v\n%s", err, out)
		}
	})
	if demoErr != nil {
		t.Fatalf("build payload: %v", demoErr)
	}
	return demoPath
}

// buildPayload compiles a tiny static program and returns its path.
func buildPayload(t *testing.T, name, src string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module payload\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, name)
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, out)
	}
	return bin
}

// rootfsWith assembles a rootfs holding the given payloads in /bin.
func rootfsWith(t *testing.T, payloads ...string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "rootfs")
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o1777); err != nil {
		t.Fatal(err)
	}
	for _, p := range payloads {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "bin", filepath.Base(p)), b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func skipWithoutNamespaces(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("ward needs Linux namespaces")
	}
}
