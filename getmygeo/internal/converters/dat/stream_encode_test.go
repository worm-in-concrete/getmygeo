package dat

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"getmygeo/internal/sandbox"
)

func TestEncodeGeoIPStreamRoundTrip(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	input := strings.Join([]string{
		"# comment line",
		"1.0.1.0/24",
		"cidr:5.45.205.0/24",
		"2a02:6b8::/32",
		"192.0.2.1",
	}, "\n") + "\n"

	outPath := filepath.Join(dir, "geoip-stream.dat")
	count, err := EncodeGeoIPStream(sb, dir, strings.NewReader(input), outPath, "ru", 0)
	if err != nil {
		t.Fatalf("EncodeGeoIPStream: %v", err)
	}
	if count != 4 {
		t.Fatalf("count = %d, want 4", count)
	}

	info, err := sb.Stat(sandbox.Tmp, outPath)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	rs, err := sb.OpenReadSeek(sandbox.Tmp, outPath)
	if err != nil {
		t.Fatalf("OpenReadSeek: %v", err)
	}
	defer rs.Close()

	idx, err := BuildIndex(rs, "geoip", info.Size(), info.ModTime().UnixNano(), "")
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}

	var got bytes.Buffer
	n, err := ExtractGeoIPPlainStream(rs, idx, "RU", &got)
	if err != nil {
		t.Fatalf("ExtractGeoIPPlainStream: %v", err)
	}
	if n != 4 {
		t.Fatalf("extracted = %d, want 4", n)
	}
	want := "1.0.1.0/24\n5.45.205.0/24\n2a02:6b8::/32\n192.0.2.1/32\n"
	if got.String() != want {
		t.Fatalf("round-trip mismatch:\ngot:\n%s\nwant:\n%s", got.String(), want)
	}

	if _, err := EncodeGeoIPStream(sb, dir, strings.NewReader("# only comment\n"), outPath, "ru", 0); err == nil {
		t.Fatal("expected error for empty geoip input")
	}
	if _, err := EncodeGeoIPStream(sb, dir, strings.NewReader(input), outPath, "ru", 8); err == nil {
		t.Fatal("expected max_tmp_mb error for tiny limit")
	}
}

func TestEncodeGeositeStreamRoundTripAndDirectives(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	plainPath := filepath.Join(dir, "plain.txt")
	plainInput := strings.Join([]string{
		"# geosite sample",
		"domain:example.com @cn @ads",
		"full:api.example.org",
		"keyword:tracker",
		`regexp:^ad\..*\.net$`,
		"bare.example.io @tech",
	}, "\n") + "\n"
	if err := sb.WriteFile(sandbox.Tmp, plainPath, []byte(plainInput)); err != nil {
		t.Fatalf("WriteFile plain: %v", err)
	}

	hasDir, err := HasGeositeDirectives(sb, sandbox.Tmp, plainPath)
	if err != nil {
		t.Fatalf("HasGeositeDirectives plain: %v", err)
	}
	if hasDir {
		t.Fatal("expected HasGeositeDirectives=false for plain input")
	}

	incPath := filepath.Join(dir, "inc.txt")
	if err := sb.WriteFile(sandbox.Tmp, incPath, []byte("include:common\n")); err != nil {
		t.Fatalf("WriteFile inc: %v", err)
	}
	hasDir, err = HasGeositeDirectives(sb, sandbox.Tmp, incPath)
	if err != nil {
		t.Fatalf("HasGeositeDirectives inc: %v", err)
	}
	if !hasDir {
		t.Fatal("expected HasGeositeDirectives=true for include: directive")
	}

	outPath := filepath.Join(dir, "geosite-stream.dat")
	count, err := EncodeGeositeStream(sb, dir, strings.NewReader(plainInput), outPath, "custom", 0)
	if err != nil {
		t.Fatalf("EncodeGeositeStream: %v", err)
	}
	if count != 5 {
		t.Fatalf("count = %d, want 5", count)
	}

	info, err := sb.Stat(sandbox.Tmp, outPath)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	rs, err := sb.OpenReadSeek(sandbox.Tmp, outPath)
	if err != nil {
		t.Fatalf("OpenReadSeek: %v", err)
	}
	defer rs.Close()

	idx, err := BuildIndex(rs, "geosite", info.Size(), info.ModTime().UnixNano(), "")
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}

	var got bytes.Buffer
	n, err := ExtractGeositeStream(rs, idx, "CUSTOM", &got, true)
	if err != nil {
		t.Fatalf("ExtractGeositeStream: %v", err)
	}
	if n != 5 {
		t.Fatalf("extracted = %d, want 5", n)
	}
	want := strings.Join([]string{
		"domain:example.com @ads @cn",
		"full:api.example.org",
		"keyword:tracker",
		`regexp:^ad\..*\.net$`,
		"domain:bare.example.io @tech",
	}, "\n") + "\n"
	if got.String() != want {
		t.Fatalf("round-trip mismatch:\ngot:\n%s\nwant:\n%s", got.String(), want)
	}
}
