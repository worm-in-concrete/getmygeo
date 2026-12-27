//go:build linux

package broker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilterChildEnv(t *testing.T) {
	in := []string{
		"PATH=/usr/bin:/bin",
		"TZ=UTC",
		"GOMEMLIMIT=64MiB",
		"LD_PRELOAD=/tmp/evil.so",
		"GODEBUG=inittrace=1",
		"GITHUB_TOKEN=secret",
		"GETMYGEO_EXE_FD=99",
		"GETMYGEO_BROKER_FD=42",
	}
	out := filterChildEnv(in, []string{"GETMYGEO_BROKER_FD=3", "GETMYGEO_EXE_FD=6"})
	joined := "\n" + strings.Join(out, "\n") + "\n"

	for _, want := range []string{"PATH=/usr/bin:/bin", "TZ=UTC", "GOMEMLIMIT=64MiB", "GETMYGEO_BROKER_FD=3", "GETMYGEO_EXE_FD=6"} {
		if !strings.Contains(joined, "\n"+want+"\n") {
			t.Fatalf("missing %q in %v", want, out)
		}
	}
	for _, forbid := range []string{"LD_PRELOAD=", "GODEBUG=", "GITHUB_TOKEN=", "GETMYGEO_EXE_FD=99", "GETMYGEO_BROKER_FD=42"} {
		if strings.Contains(joined, forbid) {
			t.Fatalf("unexpected %q in %v", forbid, out)
		}
	}
}

func TestOpenExecutableROAndExecViaProcFD(t *testing.T) {
	if !shouldUseExeFD() {
		t.Skip("/proc/self/fd unavailable")
	}
	exe, err := exec.LookPath("true")
	if err != nil {
		t.Skip("true binary not found")
	}
	f, err := openExecutableRO(exe)
	if err != nil {
		t.Fatalf("openExecutableRO: %v", err)
	}
	defer f.Close()

	// Ensure write fails because the descriptor is opened strictly O_RDONLY.
	if _, err := f.Write([]byte("x")); err == nil {
		t.Fatal("expected write on O_RDONLY exe fd to fail")
	}

	// Execute via ExtraFiles + /proc/self/fd/3 with original argv[0].
	cmd := exec.Command("/proc/self/fd/3")
	cmd.Args[0] = exe
	cmd.ExtraFiles = []*os.File{f}
	if err := cmd.Run(); err != nil {
		t.Fatalf("exec via /proc/self/fd/3 failed: %v", err)
	}

	// Non-executable regular file must be rejected.
	nonExec := filepath.Join(t.TempDir(), "plain.txt")
	if err := os.WriteFile(nonExec, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if nf, err := openExecutableRO(nonExec); err == nil {
		_ = nf.Close()
		t.Fatalf("expected non-executable file %s to be rejected", nonExec)
	}
}
