package srs

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"getmygeo/internal/sandbox"
)

func TestEncodeDecodeIPAndKeywordRegex(t *testing.T) {
	input := strings.Join([]string{
		"keyword:tracker",
		`regexp:^ad\..*\.com$`,
		"10.0.0.0/24",
		"10.0.1.0/24",
		"2001:db8::/33",
		"2001:db8:8000::/33",
	}, "\n") + "\n"

	var bin bytes.Buffer
	st, err := Encode(strings.NewReader(input), &bin, 2)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if st.Domains != 2 || st.CIDRs != 2 || st.Total != 4 {
		t.Fatalf("unexpected encode stats: %+v", st)
	}
	raw := bin.Bytes()
	if len(raw) < 5 || string(raw[:3]) != "SRS" || raw[3] != 2 {
		t.Fatalf("bad SRS header: %x", raw[:min(len(raw), 8)])
	}

	var out bytes.Buffer
	ver, dst, err := Decode(&bin, &out)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if ver != 2 {
		t.Fatalf("version = %d, want 2", ver)
	}
	want := strings.Join([]string{
		"keyword:tracker",
		`regexp:^ad\..*\.com$`,
		"cidr:10.0.0.0/23",
		"cidr:2001:db8::/32",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("decoded:\n%s\nwant:\n%s", out.String(), want)
	}
	if dst.Total != 4 || dst.Domains != 2 || dst.CIDRs != 2 {
		t.Fatalf("unexpected decode stats: %+v", dst)
	}
}

func TestEncodeRejectsSuccinctDomains(t *testing.T) {
	_, err := Encode(strings.NewReader("domain:example.com\n"), &bytes.Buffer{}, 2)
	if !errors.Is(err, ErrSuccinctDomainUnsupported) {
		t.Fatalf("expected ErrSuccinctDomainUnsupported, got %v", err)
	}
}

func TestDecodeRejectsBadMagic(t *testing.T) {
	_, _, err := Decode(bytes.NewReader([]byte("BAD\x02data")), &bytes.Buffer{})
	if err == nil {
		t.Fatal("expected bad magic error")
	}
}

func TestEncodeStreamRoundTripAndRejectDomain(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	input := strings.Join([]string{
		"keyword:tracker",
		`regexp:^ad\..*\.com$`,
		"10.0.1.0/24",
		"10.0.0.0/24",
		"10.0.2.0/25", // adjacent to 10.0.0.0/23 -> coalesces to single range [10.0.0.0..10.0.2.127]
		"2001:db8:8000::/33",
		"2001:db8::/33",
	}, "\n") + "\n"

	var bin bytes.Buffer
	st, err := EncodeStream(sb, dir, strings.NewReader(input), &bin, 2, nil, 256, 0)
	if err != nil {
		t.Fatalf("EncodeStream: %v", err)
	}
	if st.Domains != 2 || st.CIDRs != 3 || st.Total != 5 {
		t.Fatalf("unexpected encode stats: %+v", st)
	}

	var out bytes.Buffer
	ver, dst, err := Decode(&bin, &out)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if ver != 2 {
		t.Fatalf("version = %d, want 2", ver)
	}
	want := strings.Join([]string{
		"keyword:tracker",
		`regexp:^ad\..*\.com$`,
		"cidr:10.0.0.0/23",
		"cidr:10.0.2.0/25",
		"cidr:2001:db8::/32",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("decoded:\n%s\nwant:\n%s", out.String(), want)
	}
	if dst.Domains != 2 || dst.CIDRs != 3 || dst.Total != 5 {
		t.Fatalf("unexpected decode stats: %+v", dst)
	}

	_, err = EncodeStream(sb, dir, strings.NewReader("domain:example.com\n"), &bytes.Buffer{}, 2, nil, 256, 0)
	if !errors.Is(err, ErrSuccinctDomainUnsupported) {
		t.Fatalf("expected ErrSuccinctDomainUnsupported, got %v", err)
	}
}
