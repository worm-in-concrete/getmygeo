package state

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"getmygeo/internal/sandbox"
)

func newTestSandbox(t *testing.T) (*sandbox.Sandbox, string) {
	t.Helper()
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{
		State: []string{dir},
	})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	t.Cleanup(func() { _ = sb.Close() })
	return sb, dir
}

func TestStore_LoadMissingStartsEmpty(t *testing.T) {
	sb, dir := newTestSandbox(t)
	st := New(filepath.Join(dir, FileName))

	if err := st.Load(sb); err != nil {
		t.Fatalf("Load missing: %v", err)
	}
	if got := st.Snapshot(); len(got) != 0 {
		t.Fatalf("expected empty snapshot, got %d entries", len(got))
	}
}

func TestStore_LoadCorruptRecovers(t *testing.T) {
	sb, dir := newTestSandbox(t)
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte("{not valid json"), 0644); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}

	st := New(path)
	if err := st.Load(sb); err != nil {
		t.Fatalf("Load corrupt should recover, got err: %v", err)
	}
	if got := st.Snapshot(); len(got) != 0 {
		t.Fatalf("expected empty snapshot after corrupt recovery, got %d", len(got))
	}
}

func TestStore_RoundTripAndOps(t *testing.T) {
	sb, dir := newTestSandbox(t)
	path := filepath.Join(dir, FileName)

	st := New(path)
	st.Update("geosite", func(e *Entry) {
		e.ETag = `"abc123"`
		e.LastModified = "Wed, 01 Jan 2025 00:00:00 GMT"
		e.SHA256 = "deadbeef"
		e.Size = 95400000
		e.SourceFormat = "dat"
		e.LastChecked = 100
		e.LastUpdated = 100
		e.RecordCount = 50000
		e.BaselineCount = 50000
	})

	if err := st.Save(sb); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Verify no leftover temp file.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != FileName {
		t.Fatalf("unexpected files in state dir: %+v", entries)
	}

	st2 := New(path)
	if err := st2.Load(sb); err != nil {
		t.Fatalf("Load: %v", err)
	}

	got, ok := st2.Get("geosite")
	if !ok {
		t.Fatal("geosite missing after reload")
	}
	if got.ETag != `"abc123"` || got.SHA256 != "deadbeef" || got.Size != 95400000 || got.RecordCount != 50000 {
		t.Fatalf("unexpected entry after reload: %+v", got)
	}

	st2.Rename("geosite", "geosite-main")
	if _, ok := st2.Get("geosite"); ok {
		t.Fatal("old key still present after rename")
	}
	if _, ok := st2.Get("geosite-main"); !ok {
		t.Fatal("new key missing after rename")
	}

	st2.Delete("geosite-main")
	if _, ok := st2.Get("geosite-main"); ok {
		t.Fatal("key still present after delete")
	}
}

func TestStore_ConcurrentUpdateAndSave(t *testing.T) {
	sb, dir := newTestSandbox(t)
	st := New(filepath.Join(dir, FileName))

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			name := fmt.Sprintf("list-%d", id)
			for j := 0; j < 20; j++ {
				st.Update(name, func(e *Entry) {
					e.LastChecked = int64(j)
					e.ETag = fmt.Sprintf(`"e-%d-%d"`, id, j)
				})
				if err := st.Save(sb); err != nil {
					t.Errorf("Save failed: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()

	snap := st.Snapshot()
	if len(snap) != 8 {
		t.Fatalf("expected 8 entries, got %d", len(snap))
	}
}
