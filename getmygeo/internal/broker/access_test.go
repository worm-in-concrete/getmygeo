//go:build linux

package broker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMissingPermBits(t *testing.T) {
	const (
		uid = uint32(999)
		gid = uint32(999)
	)

	cases := []struct {
		name    string
		checkID uint32
		mode    uint32
		fuid    uint32
		fgid    uint32
		groups  []uint32
		need    uint32
		wantErr uint32
	}{
		{"owner rwx", uid, 0o700, 999, 999, nil, AccessRead | AccessWrite | AccessExec, 0},
		{"root 0700 blocks other exec", uid, 0o700, 0, 0, nil, AccessExec, AccessExec},
		{"root 0755 allows other exec", uid, 0o755, 0, 0, nil, AccessExec, 0},
		{"root 0755 blocks other write", uid, 0o755, 0, 0, nil, AccessWrite | AccessExec, AccessWrite},
		{"group rx allows read+exec", uid, 0o750, 0, 999, nil, AccessRead | AccessExec, 0},
		{"supp group rwx allows write", uid, 0o770, 0, 500, []uint32{500}, AccessWrite | AccessExec, 0},
		{"owner takes precedence over group", uid, 0o470, 999, 999, nil, AccessWrite, AccessWrite},
		{"root uid bypasses read/write", 0, 0o000, 999, 999, nil, AccessRead | AccessWrite, 0},
		{"root uid needs one x bit for exec", 0, 0o644, 999, 999, nil, AccessExec, AccessExec},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := missingPermBits(tc.mode, tc.fuid, tc.fgid, tc.checkID, gid, tc.groups, tc.need)
			if got != tc.wantErr {
				t.Fatalf("got %03o, want %03o", got, tc.wantErr)
			}
		})
	}
}

func TestCheckPathAccessDetectsUntraversableParent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("skipping permission test running as root")
	}
	// Use os.MkdirTemp directly because t.TempDir creates a 0700 wrapper dir above base.
	base, err := os.MkdirTemp("", "gmg-access-*")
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
	err = CheckPathAccess(child, uid, gid, nil, AccessWrite|AccessExec)
	if err == nil {
		t.Fatal("expected error for untraversable parent")
	}
	if !strings.Contains(err.Error(), "parent "+parent) {
		t.Fatalf("expected parent path in error, got: %v", err)
	}
}
