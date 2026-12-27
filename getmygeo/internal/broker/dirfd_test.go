//go:build linux

package broker

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenDirForUserIgnoresUntraversableParent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("skipping permission test running as root")
	}
	base, err := os.MkdirTemp("", "gmg-dirfd-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(base, "secret")
	child := filepath.Join(parent, "geo")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

	uid := uint32(os.Getuid()) + 1000
	gid := uint32(os.Getgid()) + 1000

	f, err := OpenDirForUser(child, uid, gid, nil, AccessRead|AccessExec)
	if err != nil {
		t.Fatalf("expected OpenDirForUser to succeed with 0700 parent, got: %v", err)
	}
	_ = f.Close()

	if f, err := OpenDirForUser(child, uid, gid, nil, AccessWrite|AccessExec); err == nil {
		_ = f.Close()
		t.Fatal("expected OpenDirForUser to reject missing write bit on target node")
	} else if !strings.Contains(err.Error(), "missing write") {
		t.Fatalf("expected missing write error, got: %v", err)
	}
}

func TestOpenDirForUserRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	linkDir := filepath.Join(dir, "link")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}

	f, err := OpenDirForUser(linkDir, uint32(os.Getuid()), uint32(os.Getgid()), nil, AccessRead|AccessExec)
	if err == nil {
		_ = f.Close()
		t.Fatal("expected OpenDirForUser to reject symlink target")
	}
}

func TestBrokerOpenRootPassesConfinedFD(t *testing.T) {
	curUser, err := user.Current()
	if err != nil {
		t.Fatalf("user.Current: %v", err)
	}

	base := t.TempDir()
	outDir := filepath.Join(base, "out")
	inDir := filepath.Join(base, "in")
	extraDir := filepath.Join(base, "extra")
	for _, d := range []string{outDir, inDir, extraDir} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(inDir, "src.txt"), []byte("1.1.1.1/32\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "outside.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(base, "getmygeo")
	cfgText := strings.Join([]string{
		"config global 'main'",
		"\toption auto_update '0'",
		"",
		"config sandbox 'limits'",
		"\toption path_output_dir '" + outDir + "'",
		"\toption path_input_dir '" + inDir + "'",
		"",
	}, "\n")
	if err := os.WriteFile(cfgPath, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}

	parentSock, childSock, err := SocketPair()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = parentSock.Close()
		_ = childSock.Close()
	})

	b := New(Options{
		ConfigPath: cfgPath,
		User:       curUser.Username,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ipcDone := make(chan error, 1)
	go func() {
		ipcDone <- b.ServeIPC(ctx, parentSock)
	}()

	client := NewChildClient(childSock)
	rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
	defer rcancel()

	// Configured output dir returns a usable, confined *os.Root.
	outFD, err := client.OpenRoot(rctx, "output", outDir)
	if err != nil {
		t.Fatalf("OpenRoot(output): %v", err)
	}
	outRoot, err := OpenRootFromFD(outFD)
	_ = outFD.Close()
	if err != nil {
		t.Fatalf("OpenRootFromFD(output): %v", err)
	}
	defer outRoot.Close()

	if err := outRoot.WriteFile("test.dat", []byte("ok"), 0o644); err != nil {
		t.Fatalf("outRoot.WriteFile: %v", err)
	}
	got, err := outRoot.ReadFile("test.dat")
	if err != nil {
		t.Fatalf("outRoot.ReadFile: %v", err)
	}
	if string(got) != "ok" {
		t.Fatalf("got %q, want %q", string(got), "ok")
	}
	if _, err := outRoot.ReadFile("../outside.txt"); err == nil {
		t.Fatal("expected os.Root to block ../outside.txt traversal")
	}

	// Configured input dir returns a readable *os.Root.
	inFD, err := client.OpenRoot(rctx, "input", inDir)
	if err != nil {
		t.Fatalf("OpenRoot(input): %v", err)
	}
	inRoot, err := OpenRootFromFD(inFD)
	_ = inFD.Close()
	if err != nil {
		t.Fatalf("OpenRootFromFD(input): %v", err)
	}
	defer inRoot.Close()
	if data, err := inRoot.ReadFile("src.txt"); err != nil || string(data) != "1.1.1.1/32\n" {
		t.Fatalf("inRoot.ReadFile = %q, %v", string(data), err)
	}

	// Unconfigured path and wrong category must be rejected.
	if f, err := client.OpenRoot(rctx, "output", extraDir); err == nil {
		_ = f.Close()
		t.Fatal("expected unconfigured path to be rejected")
	}
	if f, err := client.OpenRoot(rctx, "configs", outDir); err == nil {
		_ = f.Close()
		t.Fatal("expected mismatched category to be rejected")
	}

	// Normal JSON RPC must still work cleanly on the same socket.
	resp, err := client.Ping(rctx)
	if err != nil || !resp.OK {
		t.Fatalf("Ping after OpenRoot failed: %+v, %v", resp, err)
	}

	cancel()
	_ = childSock.Close()
	if err := <-ipcDone; err != nil {
		t.Fatalf("ServeIPC: %v", err)
	}
}
