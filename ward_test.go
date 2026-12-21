package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Aditya2375/ward/internal/trace"
)

func TestTraceRoundTrip(t *testing.T) {
	rec := trace.New(version, "test", "amd64", 1000, 42, "/tmp/rootfs", []string{"/bin/warddemo"})
	if err := rec.Do("container", "mount /tmp", "tmpfs", func() error { return nil }); err != nil {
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
	if err := copyTree(src, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "bin", "hello")); err != nil {
		t.Fatalf("regular file not copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "proc")); err == nil {
		t.Fatal("proc should not be copied: ward mounts it")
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
	if runtime.GOOS != "linux" {
		t.Skip("ward needs Linux namespaces")
	}
	ward := wardBinary(t)
	dir := t.TempDir()
	rootfs := filepath.Join(dir, "rootfs")
	if err := os.MkdirAll(filepath.Join(rootfs, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	demo := filepath.Join(dir, "warddemo")
	build := exec.Command("go", "build", "-o", demo, "./cmd/warddemo")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build payload: %v\n%s", err, out)
	}
	b, err := os.ReadFile(demo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootfs, "bin", "warddemo"), b, 0o755); err != nil {
		t.Fatal(err)
	}

	tracePath := filepath.Join(dir, "trace.json")
	cmd := exec.Command(ward, "run", "--rootfs", rootfs, "--hostname", "ward-test", "--trace", tracePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "operation not permitted") || strings.Contains(string(out), "permission denied") {
			t.Skipf("this host does not allow unprivileged user namespaces: %s", out)
		}
		t.Fatalf("ward run: %v\n%s", err, out)
	}
	text := string(out)
	for _, want := range []string{
		"pid: 1",
		"hostname: ward-test",
		"cap_effective: 0000000000000000",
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
	var pivoted, dropped bool
	for _, s := range tr.Steps {
		switch s.Name {
		case "pivot_root":
			pivoted = s.OK
		case "drop capabilities":
			dropped = s.OK
		}
	}
	if !pivoted || !dropped {
		t.Fatalf("trace is missing required steps: %+v", tr.Steps)
	}
}

// wardBinary builds the CLI once per test run.
func wardBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ward")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build ward: %v\n%s", err, out)
	}
	return bin
}
