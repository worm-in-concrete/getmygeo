package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCleanOrphans_TmpAtomicAndSidecars(t *testing.T) {
	base := t.TempDir()
	dedicatedTmp := filepath.Join(base, "getmygeo-tmp")
	dedicatedNestedTmp := filepath.Join(base, "getmygeo", "tmp")
	sharedTmp := filepath.Join(base, "shared-tmp")
	outDir := filepath.Join(base, "output")
	cfgDir := filepath.Join(base, "configs")
	stateDir := filepath.Join(base, "state")

	sb, err := New(Roots{
		Tmp:     []string{dedicatedTmp, dedicatedNestedTmp, sharedTmp},
		Output:  []string{outDir},
		Configs: []string{cfgDir},
		State:   []string{stateDir},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer sb.Close()

	// Dedicated tmp (including .../getmygeo/tmp) clears all orphaned entries;
	// shared tmp clears only gmg-ws-* and *.gmg.tmp.
	if err := os.MkdirAll(filepath.Join(dedicatedTmp, "legacy-dir"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dedicatedNestedTmp, "nested-legacy"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dedicatedTmp, "legacy-dir", "part"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sharedTmp, "gmg-ws-dead"), 0755); err != nil {
		t.Fatal(err)
	}
	userFile := filepath.Join(sharedTmp, "user-keep.txt")
	if err := os.WriteFile(userFile, []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}

	// Atomic leftover temps in Output/Configs/State vs real compiled output.
	realOut := filepath.Join(outDir, "alpha.dat")
	if err := os.WriteFile(realOut, []byte("real"), 0644); err != nil {
		t.Fatal(err)
	}
	staleAtomicOut := filepath.Join(outDir, "alpha.dat"+AtomicTempSuffix)
	staleAtomicCfg := filepath.Join(cfgDir, "beta.srs"+AtomicTempSuffix)
	if err := os.WriteFile(staleAtomicOut, []byte("half"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleAtomicCfg, []byte("half"), 0644); err != nil {
		t.Fatal(err)
	}

	// Inspect sidecars: valid vs orphaned.
	inspectDir := filepath.Join(stateDir, "inspect")
	if err := os.MkdirAll(inspectDir, 0755); err != nil {
		t.Fatal(err)
	}
	keepIdx := filepath.Join(inspectDir, "1111222233334444.idx")
	orphanIdx := filepath.Join(inspectDir, "deadbeefdeadbeef.idx")
	if err := os.WriteFile(keepIdx, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphanIdx, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}

	rep := sb.CleanOrphans(map[string]bool{
		"1111222233334444.idx": true,
	})
	if rep.TmpRemoved != 3 {
		t.Fatalf("TmpRemoved = %d, want 3", rep.TmpRemoved)
	}
	if rep.AtomicRemoved != 2 {
		t.Fatalf("AtomicRemoved = %d, want 2", rep.AtomicRemoved)
	}
	if rep.SidecarRemoved != 1 {
		t.Fatalf("SidecarRemoved = %d, want 1", rep.SidecarRemoved)
	}
	if _, err := os.Stat(userFile); err != nil {
		t.Fatalf("unrelated file in shared tmp should survive: %v", err)
	}
	if _, err := os.Stat(realOut); err != nil {
		t.Fatalf("real output file should survive: %v", err)
	}
	if _, err := os.Stat(keepIdx); err != nil {
		t.Fatalf("valid inspect sidecar should survive: %v", err)
	}
	if _, err := os.Stat(orphanIdx); !os.IsNotExist(err) {
		t.Fatalf("orphan inspect sidecar should be removed, err=%v", err)
	}
}

func TestCheckInUse_LinuxOpenFD(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("procfd check is linux-only")
	}
	base := t.TempDir()
	outDir := filepath.Join(base, "out")
	sb, err := New(Roots{Output: []string{outDir}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer sb.Close()

	target := filepath.Join(outDir, "active.dat")
	if err := os.WriteFile(target, []byte("payload"), 0644); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := sb.CheckInUse(Output, target)
	if err != nil {
		_ = f.Close()
		t.Fatalf("CheckInUse: %v", err)
	}
	if holder == nil || holder.PID != os.Getpid() {
		_ = f.Close()
		t.Fatalf("expected holder pid %d, got %+v", os.Getpid(), holder)
	}
	_ = f.Close()

	holder, err = sb.CheckInUse(Output, target)
	if err != nil {
		t.Fatalf("CheckInUse after close: %v", err)
	}
	if holder != nil {
		t.Fatalf("expected no holder after close, got %+v", holder)
	}
}
