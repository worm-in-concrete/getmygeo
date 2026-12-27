package logging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOldLogPath(t *testing.T) {
	if got := OldLogPath("/var/log/getmygeo.log"); got != "/var/log/getmygeo.old" {
		t.Fatalf("got %q", got)
	}
	if got := OldLogPath("/var/log/getmygeo"); got != "/var/log/getmygeo.old" {
		t.Fatalf("got %q", got)
	}
}

func TestRotatingFileSinkSizeAndOldTrim(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "app.log")
	oldPath := filepath.Join(dir, "app.old")
	fixed := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)

	sink, err := OpenRotatingFileSink(RotatingOptions{
		Path:        logPath,
		MaxBytes:    40,
		OldMaxBytes: 120,
		Now:         func() time.Time { return fixed },
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sink.Close()

	for i := 0; i < 10; i++ {
		line := "line-" + string(rune('A'+i)) + "-0123456789\n"
		if _, err := sink.Write([]byte(line)); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}

	cur, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read .log: %v", err)
	}
	if int64(len(cur)) > 40 {
		t.Fatalf(".log exceeded max: %d > 40", len(cur))
	}
	if !strings.Contains(string(cur), "line-J-") {
		t.Fatalf("expected newest entry in .log, got %q", string(cur))
	}

	old, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatalf("read .old: %v", err)
	}
	if int64(len(old)) > 120 {
		t.Fatalf(".old exceeded max: %d > 120", len(old))
	}
	if !strings.Contains(string(old), "--- rotated ") {
		t.Fatalf("expected separator in .old, got %q", string(old))
	}
	if strings.Contains(string(old), "line-A-") {
		t.Fatalf("expected oldest entry trimmed from .old, got %q", string(old))
	}
}

func TestRotatingFileSinkClearRotatesOnRestart(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "app.log")
	oldPath := filepath.Join(dir, "app.old")
	if err := os.WriteFile(logPath, []byte("before-restart\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sink, err := OpenRotatingFileSink(RotatingOptions{
		Path:         logPath,
		MaxBytes:     1024,
		OldMaxBytes:  1024,
		RotateOnOpen: true,
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := sink.Write([]byte("after-restart\n")); err != nil {
		t.Fatal(err)
	}
	_ = sink.Close()

	cur, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(cur) != "after-restart\n" {
		t.Fatalf("unexpected .log: %q", string(cur))
	}
	old, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(old), "rotated on restart") || !strings.Contains(string(old), "before-restart") {
		t.Fatalf("unexpected .old: %q", string(old))
	}
}
