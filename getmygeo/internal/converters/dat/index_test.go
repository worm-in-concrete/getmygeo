package dat

import (
	"bytes"
	"net"
	"path/filepath"
	"reflect"
	"testing"

	"getmygeo/internal/sandbox"
)

func TestBuildIndexAndExtractGeoIPStream(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	sections := GeoIPSections{
		"CN": {
			{IP: net.ParseIP("1.0.1.0").To4(), Prefix: 24},
			{IP: net.ParseIP("2400:3200::").To16(), Prefix: 32},
		},
		"RU": {
			{IP: net.ParseIP("5.45.205.0").To4(), Prefix: 24},
			{IP: net.ParseIP("2a02:6b8::").To16(), Prefix: 32},
		},
	}

	datPath := filepath.Join(dir, "geoip.dat")
	if err := EncodeGeoIPFile(sections, datPath, sb); err != nil {
		t.Fatalf("EncodeGeoIPFile: %v", err)
	}
	refPath := filepath.Join(dir, "ru.txt")
	if err := WriteGeoIPPlain(sections, refPath, "ru", sb); err != nil {
		t.Fatalf("WriteGeoIPPlain: %v", err)
	}
	want, err := sb.ReadFile(sandbox.Tmp, refPath)
	if err != nil {
		t.Fatalf("ReadFile ref: %v", err)
	}

	info, err := sb.Stat(sandbox.Tmp, datPath)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	rs, err := sb.OpenReadSeek(sandbox.Tmp, datPath)
	if err != nil {
		t.Fatalf("OpenReadSeek: %v", err)
	}
	defer rs.Close()

	idx, err := BuildIndex(rs, "geoip", info.Size(), info.ModTime().UnixNano(), "")
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}
	if gotTags := idx.Tags(); !reflect.DeepEqual(gotTags, []string{"CN", "RU"}) {
		t.Fatalf("Tags = %v, want [CN RU]", gotTags)
	}

	var buf bytes.Buffer
	n, err := ExtractGeoIPPlainStream(rs, idx, "ru", &buf)
	if err != nil {
		t.Fatalf("ExtractGeoIPPlainStream: %v", err)
	}
	if n != 2 {
		t.Fatalf("count = %d, want 2", n)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("stream mismatch:\ngot:\n%s\nwant:\n%s", buf.String(), string(want))
	}

	if _, err := ExtractGeoIPPlainStream(rs, idx, "missing", &buf); err == nil {
		t.Fatal("expected error for missing tag")
	}
}

func TestBuildIndexAndExtractGeositeStream(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}, State: []string{filepath.Join(dir, "state")}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	sections := GeositeSections{
		"CATEGORY-ADS": {
			{Type: TypeDomain, Value: "ads.example.com", Attrs: map[string]bool{"ads": true}},
		},
		"RU": {
			{Type: TypePlain, Value: "yandex", Attrs: map[string]bool{"ru": true, "cn": false}},
			{Type: TypeRegex, Value: `^api\..+\.ru$`, Attrs: map[string]bool{"beta": true, "alpha": true}},
			{Type: TypeDomain, Value: "example.ru"},
			{Type: TypeFull, Value: "www.example.ru", Attrs: map[string]bool{"strict": true}},
		},
	}

	datPath := filepath.Join(dir, "geosite.dat")
	if err := EncodeGeositeFile(sections, datPath, sb); err != nil {
		t.Fatalf("EncodeGeositeFile: %v", err)
	}

	plainRefPath := filepath.Join(dir, "ru_plain.txt")
	if err := WriteGeositePlain(sections, plainRefPath, "RU", sb); err != nil {
		t.Fatalf("WriteGeositePlain: %v", err)
	}
	wantPlain, err := sb.ReadFile(sandbox.Tmp, plainRefPath)
	if err != nil {
		t.Fatalf("ReadFile plain ref: %v", err)
	}

	canonRefPath := filepath.Join(dir, "ru_canon.txt")
	if err := WriteGeositeCanonical(sections, canonRefPath, "RU", sb); err != nil {
		t.Fatalf("WriteGeositeCanonical: %v", err)
	}
	wantCanon, err := sb.ReadFile(sandbox.Tmp, canonRefPath)
	if err != nil {
		t.Fatalf("ReadFile canon ref: %v", err)
	}

	info, err := sb.Stat(sandbox.Tmp, datPath)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	rs, err := sb.OpenReadSeek(sandbox.Tmp, datPath)
	if err != nil {
		t.Fatalf("OpenReadSeek: %v", err)
	}
	defer rs.Close()

	idx, err := BuildIndex(rs, "geosite", info.Size(), info.ModTime().UnixNano(), "abc123")
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}
	if gotTags := idx.Tags(); !reflect.DeepEqual(gotTags, []string{"CATEGORY-ADS", "RU"}) {
		t.Fatalf("Tags = %v, want [CATEGORY-ADS RU]", gotTags)
	}

	var plainOut bytes.Buffer
	n, err := ExtractGeositeStream(rs, idx, "ru", &plainOut, false)
	if err != nil {
		t.Fatalf("ExtractGeositeStream(plain): %v", err)
	}
	if n != 4 || !bytes.Equal(plainOut.Bytes(), wantPlain) {
		t.Fatalf("plain mismatch (n=%d):\ngot:\n%s\nwant:\n%s", n, plainOut.String(), string(wantPlain))
	}

	var canonOut bytes.Buffer
	n, err = ExtractGeositeStream(rs, idx, "ru", &canonOut, true)
	if err != nil {
		t.Fatalf("ExtractGeositeStream(canonical): %v", err)
	}
	if n != 4 || !bytes.Equal(canonOut.Bytes(), wantCanon) {
		t.Fatalf("canonical mismatch (n=%d):\ngot:\n%s\nwant:\n%s", n, canonOut.String(), string(wantCanon))
	}

	// Sidecar round-trip and invalidation checks.
	sidecarPath := filepath.Join(dir, "state", "inspect", "geosite.idx")
	if err := SaveIndex(sb, sandbox.State, sidecarPath, idx); err != nil {
		t.Fatalf("SaveIndex: %v", err)
	}
	if loaded, ok := LoadIndex(sb, sandbox.State, sidecarPath, "geosite", info.Size(), info.ModTime().UnixNano(), "abc123"); !ok || !reflect.DeepEqual(loaded.Tags(), idx.Tags()) {
		t.Fatalf("LoadIndex valid failed: ok=%v", ok)
	}
	if _, ok := LoadIndex(sb, sandbox.State, sidecarPath, "geoip", info.Size(), info.ModTime().UnixNano(), "abc123"); ok {
		t.Fatal("LoadIndex accepted wrong format")
	}
	if _, ok := LoadIndex(sb, sandbox.State, sidecarPath, "geosite", info.Size()+1, info.ModTime().UnixNano(), "abc123"); ok {
		t.Fatal("LoadIndex accepted wrong size")
	}
	if _, ok := LoadIndex(sb, sandbox.State, sidecarPath, "geosite", info.Size(), info.ModTime().UnixNano(), "other"); ok {
		t.Fatal("LoadIndex accepted wrong sha256")
	}
}

func TestBuildIndex_CountryCodeAfterEntries(t *testing.T) {
	var dom buf
	dom.enum(1, TypeDomain)
	dom.stringField(2, "example.org")

	var site buf
	site.message(2, dom) // field 2 before field 1
	site.stringField(1, "LATE")

	var list buf
	list.message(1, site)

	idx, err := BuildIndex(bytes.NewReader(list), "geosite", int64(len(list)), 0, "")
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}
	if len(idx.Sections) != 1 || idx.Sections[0].Tag != "LATE" || idx.Sections[0].Count != 1 {
		t.Fatalf("unexpected sections: %+v", idx.Sections)
	}
}
