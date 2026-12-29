package sandbox

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCategoryStringAndRootAccessors(t *testing.T) {
	cases := []struct {
		cat  Category
		want string
	}{
		{Tmp, "tmp"},
		{Output, "output"},
		{Configs, "configs"},
		{State, "state"},
		{Input, "input"},
		{Category(99), "category(99)"},
	}
	for _, tc := range cases {
		if got := tc.cat.String(); got != tc.want {
			t.Errorf("Category(%d).String() = %q, want %q", tc.cat, got, tc.want)
		}
	}

	base := t.TempDir()
	out1 := filepath.Join(base, "out1")
	out2 := filepath.Join(base, "out2")
	sb, err := New(Roots{Output: []string{out1, out2}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer sb.Close()

	if got := sb.Root(Output); got != out1 {
		t.Fatalf("Root(Output) = %q, want %q", got, out1)
	}
	if got := sb.Root(Tmp); got != "" {
		t.Fatalf("Root(Tmp) = %q, want empty", got)
	}
	if got := sb.Root(Category(-1)); got != "" {
		t.Fatalf("Root(-1) = %q, want empty", got)
	}
	if got := sb.Roots(Category(99)); got != nil {
		t.Fatalf("Roots(99) = %v, want nil", got)
	}

	roots := sb.Roots(Output)
	if len(roots) != 2 || roots[0] != out1 || roots[1] != out2 {
		t.Fatalf("Roots(Output) = %v, want [%s %s]", roots, out1, out2)
	}
	// Mutating the copy must not affect sandbox internals.
	roots[0] = "/evil"
	if got := sb.Root(Output); got != out1 {
		t.Fatalf("mutating Roots() slice leaked into Sandbox: got %q", got)
	}
}

func TestWriteReadOpenStatMkdirRemove(t *testing.T) {
	base := t.TempDir()
	outDir := filepath.Join(base, "out")
	cfgDir := filepath.Join(base, "cfg")
	stateDir := filepath.Join(base, "state")

	sb, err := New(Roots{
		Output:  []string{outDir},
		Configs: []string{cfgDir},
		State:   []string{stateDir},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer sb.Close()

	nested := filepath.Join(outDir, "sub", "dir", "a.txt")
	if err := sb.WriteFile(Output, nested, []byte("hello")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	got, err := sb.ReadFile(Output, nested)
	if err != nil || string(got) != "hello" {
		t.Fatalf("ReadFile = %q, err=%v; want hello", got, err)
	}

	atomicPath := filepath.Join(outDir, "atomic", "b.dat")
	if err := sb.WriteFileAtomic(Output, atomicPath, []byte("v1")); err != nil {
		t.Fatalf("WriteFileAtomic v1: %v", err)
	}
	if err := sb.WriteFileAtomic(Output, atomicPath, []byte("v2-updated")); err != nil {
		t.Fatalf("WriteFileAtomic v2: %v", err)
	}
	got, err = sb.ReadFile(Output, atomicPath)
	if err != nil || string(got) != "v2-updated" {
		t.Fatalf("ReadFile atomic = %q, err=%v", got, err)
	}
	if _, err := os.Stat(atomicPath + AtomicTempSuffix); !os.IsNotExist(err) {
		t.Fatalf("expected no leftover atomic temp file, err=%v", err)
	}

	streamPath := filepath.Join(cfgDir, "s.txt")
	if err := sb.WriteStream(Configs, streamPath, strings.NewReader("stream-body")); err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	rc, err := sb.Open(Configs, streamPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	buf, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(buf) != "stream-body" {
		t.Fatalf("Open read = %q, err=%v", buf, err)
	}

	streamAtomicPath := filepath.Join(stateDir, "sa.bin")
	n, err := sb.WriteStreamAtomic(State, streamAtomicPath, bytes.NewReader([]byte("0123456789")))
	if err != nil || n != 10 {
		t.Fatalf("WriteStreamAtomic n=%d err=%v; want 10, nil", n, err)
	}
	if _, err := os.Stat(streamAtomicPath + AtomicTempSuffix); !os.IsNotExist(err) {
		t.Fatalf("expected no leftover stream atomic temp file, err=%v", err)
	}

	rs, err := sb.OpenReadSeek(State, streamAtomicPath)
	if err != nil {
		t.Fatalf("OpenReadSeek: %v", err)
	}
	if _, err := rs.Seek(5, io.SeekStart); err != nil {
		_ = rs.Close()
		t.Fatalf("Seek: %v", err)
	}
	tail, err := io.ReadAll(rs)
	_ = rs.Close()
	if err != nil || string(tail) != "56789" {
		t.Fatalf("OpenReadSeek tail = %q, err=%v; want 56789", tail, err)
	}

	fi, err := sb.Stat(State, streamAtomicPath)
	if err != nil || fi.Size() != 10 {
		t.Fatalf("Stat size=%v err=%v", fi, err)
	}

	subDir := filepath.Join(outDir, "empty-dir", "leaf")
	if err := sb.MkdirAll(Output, subDir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := sb.Remove(Output, subDir); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if err := sb.RemoveAll(Output, filepath.Join(outDir, "sub")); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	if _, err := sb.Stat(Output, nested); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected nested file removed, err=%v", err)
	}
}

func TestSandbox_ConfinementAndReadOnlyInput(t *testing.T) {
	base := t.TempDir()
	outDir := filepath.Join(base, "out")
	siblingDir := filepath.Join(base, "out-evil")
	inDir := filepath.Join(base, "input")
	if err := os.MkdirAll(siblingDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(inDir, 0755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(siblingDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0644); err != nil {
		t.Fatal(err)
	}
	inFile := filepath.Join(inDir, "local.txt")
	if err := os.WriteFile(inFile, []byte("local-data"), 0644); err != nil {
		t.Fatal(err)
	}

	sb, err := New(Roots{
		Output: []string{outDir},
		Input:  []string{inDir},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer sb.Close()

	// Invalid category, empty path, unconfigured category.
	if _, err := sb.ReadFile(Category(99), filepath.Join(outDir, "x")); err == nil {
		t.Error("expected error for invalid category")
	}
	if _, err := sb.ReadFile(Output, ""); err == nil {
		t.Error("expected error for empty path")
	}
	if _, err := sb.ReadFile(Configs, filepath.Join(base, "cfg", "x")); err == nil {
		t.Error("expected error for unconfigured category")
	}

	// Prefix confusion and parent traversal must be rejected.
	if _, err := sb.ReadFile(Output, outsideFile); err == nil {
		t.Error("expected sibling prefix escape to be rejected")
	}
	if err := sb.WriteFile(Output, filepath.Join(outDir, "..", "out-evil", "pwn.txt"), []byte("x")); err == nil {
		t.Error("expected parent traversal write to be rejected")
	}

	// RemoveAll must never remove the category root itself.
	if err := sb.RemoveAll(Output, outDir); err == nil {
		t.Error("expected RemoveAll on category root to be refused")
	}

	// Input category is readable but strictly read-only.
	got, err := sb.ReadFile(Input, inFile)
	if err != nil || string(got) != "local-data" {
		t.Fatalf("ReadFile(Input) = %q, err=%v", got, err)
	}
	if err := sb.WriteFile(Input, inFile, []byte("bad")); err == nil {
		t.Error("expected WriteFile(Input) rejected")
	}
	if err := sb.WriteFileAtomic(Input, inFile, []byte("bad")); err == nil {
		t.Error("expected WriteFileAtomic(Input) rejected")
	}
	if err := sb.WriteStream(Input, inFile, strings.NewReader("bad")); err == nil {
		t.Error("expected WriteStream(Input) rejected")
	}
	if _, err := sb.WriteStreamAtomic(Input, inFile, strings.NewReader("bad")); err == nil {
		t.Error("expected WriteStreamAtomic(Input) rejected")
	}
	if err := sb.MkdirAll(Input, filepath.Join(inDir, "sub"), 0755); err == nil {
		t.Error("expected MkdirAll(Input) rejected")
	}
	if err := sb.Remove(Input, inFile); err == nil {
		t.Error("expected Remove(Input) rejected")
	}
	if err := sb.RemoveAll(Input, filepath.Join(inDir, "sub")); err == nil {
		t.Error("expected RemoveAll(Input) rejected")
	}

	// Symlink escape inside root must be blocked at kernel level by os.Root.
	if runtime.GOOS != "windows" {
		linkPath := filepath.Join(outDir, "escape.txt")
		if err := os.Symlink(outsideFile, linkPath); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		if _, err := sb.ReadFile(Output, linkPath); err == nil {
			t.Error("expected symlink escape ReadFile to be blocked")
		}
		if err := sb.WriteFile(Output, linkPath, []byte("x")); err == nil {
			t.Error("expected symlink escape WriteFile to be blocked")
		}
	}
}

func TestNewWithOpener_ErrorClosesOpenedRoots(t *testing.T) {
	base := t.TempDir()
	r1 := filepath.Join(base, "r1")
	r2 := filepath.Join(base, "r2")
	r3 := filepath.Join(base, "r3")
	for _, dir := range []string{r1, r2, r3} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}

	sentinel := errors.New("boom")
	var opened []*os.Root
	sb, err := NewWithOpener(Roots{Tmp: []string{r1, r2}, Output: []string{r3}}, func(cat Category, path string) (*os.Root, error) {
		if len(opened) == 2 {
			return nil, sentinel
		}
		root, openErr := os.OpenRoot(path)
		if openErr != nil {
			return nil, openErr
		}
		opened = append(opened, root)
		return root, nil
	})
	if sb != nil {
		t.Fatal("expected nil Sandbox on opener error")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}
	if len(opened) != 2 {
		t.Fatalf("expected 2 opened roots before failure, got %d", len(opened))
	}
	for i, root := range opened {
		if _, statErr := root.Stat("."); !errors.Is(statErr, os.ErrClosed) {
			_ = root.Close()
			t.Fatalf("opened[%d] was not closed on rollback: Stat err=%v", i, statErr)
		}
	}
}

func TestIsDedicatedTmpRoot(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/tmp/getmygeo", true},
		{"/etc/getmygeo/tmp", true},
		{"/var/tmp/getmygeo-tmp", true},
		{"/tmp", false},
		{"/var/tmp", false},
		{"/home/user/shared", false},
	}
	for _, tc := range cases {
		if got := isDedicatedTmpRoot(tc.path); got != tc.want {
			t.Errorf("isDedicatedTmpRoot(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
