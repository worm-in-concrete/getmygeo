package dat

import (
	"bytes"
	"net"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"getmygeo/internal/sandbox"
)

func encodeGeoIPFixture(sections map[string][]CIDR) []byte {
	codes := make([]string, 0, len(sections))
	for c := range sections {
		codes = append(codes, c)
	}
	sort.Strings(codes)

	var list buf
	for _, code := range codes {
		var entry buf
		entry.stringField(1, strings.ToUpper(code))
		for _, c := range sections[code] {
			var cb buf
			cb.bytesField(1, c.IP)
			cb.varintField(2, uint64(c.Prefix))
			entry.message(2, cb)
		}
		list.message(1, entry)
	}
	return list
}

func TestBuildIndexAndExtractGeoIPStream(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	sections := map[string][]CIDR{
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
	if err := sb.WriteFile(sandbox.Tmp, datPath, encodeGeoIPFixture(sections)); err != nil {
		t.Fatalf("WriteFile geoip.dat: %v", err)
	}
	want := "5.45.205.0/24\n2a02:6b8::/32\n"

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

	var got bytes.Buffer
	n, err := ExtractGeoIPPlainStream(rs, idx, "ru", &got)
	if err != nil {
		t.Fatalf("ExtractGeoIPPlainStream: %v", err)
	}
	if n != 2 {
		t.Fatalf("count = %d, want 2", n)
	}
	if got.String() != want {
		t.Fatalf("stream mismatch:\ngot:\n%s\nwant:\n%s", got.String(), want)
	}

	if _, err := ExtractGeoIPPlainStream(rs, idx, "missing", &got); err == nil {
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
	wantPlain := strings.Join([]string{
		"keyword:yandex",
		`regexp:^api\..+\.ru$`,
		"example.ru",
		"full:www.example.ru",
	}, "\n") + "\n"
	wantCanon := strings.Join([]string{
		"keyword:yandex @ru",
		`regexp:^api\..+\.ru$ @alpha @beta`,
		"domain:example.ru",
		"full:www.example.ru @strict",
	}, "\n") + "\n"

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
	if n != 4 || plainOut.String() != wantPlain {
		t.Fatalf("plain mismatch (n=%d):\ngot:\n%s\nwant:\n%s", n, plainOut.String(), wantPlain)
	}

	var canonOut bytes.Buffer
	n, err = ExtractGeositeStream(rs, idx, "ru", &canonOut, true)
	if err != nil {
		t.Fatalf("ExtractGeositeStream(canonical): %v", err)
	}
	if n != 4 || canonOut.String() != wantCanon {
		t.Fatalf("canonical mismatch (n=%d):\ngot:\n%s\nwant:\n%s", n, canonOut.String(), wantCanon)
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

func TestMultiTagExtractAndStreamAllRules(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	sections := GeositeSections{
		"YOUTUBE": {
			{Type: TypeDomain, Value: "youtube.com"},
		},
		"OPENAI": {
			{Type: TypeFull, Value: "chatgpt.com", Attrs: map[string]bool{"ai": true}},
		},
		"OTHER": {
			{Type: TypeDomain, Value: "example.net"},
		},
	}
	datPath := filepath.Join(dir, "site.dat")
	if err := EncodeGeositeFile(sections, datPath, sb); err != nil {
		t.Fatalf("EncodeGeositeFile: %v", err)
	}

	info, err := sb.Stat(sandbox.Tmp, datPath)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := sb.OpenReadSeek(sandbox.Tmp, datPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	idx, err := BuildIndex(rs, "geosite", info.Size(), info.ModTime().UnixNano(), "")
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	n, err := ExtractGeositeStream(rs, idx, "youtube, openai, YOUTUBE", &buf, true)
	if err != nil {
		t.Fatalf("ExtractGeositeStream multi-tag: %v", err)
	}
	if n != 2 {
		t.Fatalf("count = %d, want 2", n)
	}
	want := "domain:youtube.com\nfull:chatgpt.com @ai\n"
	if buf.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", buf.String(), want)
	}

	buf.Reset()
	if _, err := ExtractGeositeStream(rs, idx, "youtube,missing", &buf, true); err == nil {
		t.Fatal("expected error when any requested tag in multi-tag list is missing")
	}

	var seen []string
	if err := StreamAllRules(rs, idx, true, func(tag, line string) (bool, error) {
		seen = append(seen, tag+"="+line)
		return len(seen) < 2, nil
	}); err != nil {
		t.Fatalf("StreamAllRules: %v", err)
	}
	if len(seen) != 2 {
		t.Fatalf("StreamAllRules stopped early got %d entries: %v", len(seen), seen)
	}
}
