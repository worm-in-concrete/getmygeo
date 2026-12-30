//go:build linux

package broker

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenRegularNoFollow_RejectsSymlinkAndDir(t *testing.T) {
	base := t.TempDir()
	reg := filepath.Join(base, "getmygeo")
	if err := os.WriteFile(reg, []byte("config global 'main'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, info, err := openRegularNoFollow(reg)
	if err != nil {
		t.Fatalf("openRegularNoFollow(regular): %v", err)
	}
	_ = f.Close()
	if !info.Mode().IsRegular() {
		t.Fatalf("expected regular file info")
	}

	link := filepath.Join(base, "link")
	if err := os.Symlink(reg, link); err != nil {
		t.Fatal(err)
	}
	if lf, _, err := openRegularNoFollow(link); err == nil {
		_ = lf.Close()
		t.Fatal("expected symlink to be rejected by O_NOFOLLOW")
	}

	if df, _, err := openRegularNoFollow(base); err == nil {
		_ = df.Close()
		t.Fatal("expected directory to be rejected")
	}
}

func TestBroker_EnsureConfigAccessIPC(t *testing.T) {
	base := t.TempDir()
	cfgPath := filepath.Join(base, "getmygeo")
	if err := os.WriteFile(cfgPath, []byte("config global 'main'\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sEnd, cEnd := net.Pipe()
	b := New(Options{ConfigPath: cfgPath, User: "getmygeo"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- b.ServeIPC(ctx, sEnd)
	}()

	client := NewChildClient(cEnd)
	if err := client.EnsureConfigAccess(ctx); err != nil {
		_ = client.Close()
		cancel()
		t.Fatalf("EnsureConfigAccess: %v", err)
	}

	cancel()
	_ = client.Close()
	_ = sEnd.Close()
	if err := <-done; err != nil {
		t.Fatalf("ServeIPC err = %v", err)
	}
}
