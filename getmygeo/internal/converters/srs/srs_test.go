package srs

import (
	"bufio"
	"bytes"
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

	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	var bin bytes.Buffer
	st, err := EncodeStream(sb, dir, strings.NewReader(input), &bin, 2, nil, 0, 0)
	if err != nil {
		t.Fatalf("EncodeStream: %v", err)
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

func TestEncodeDecodeSuccinctDomainsV1AndV2(t *testing.T) {
	input := strings.Join([]string{
		"full:api.example.com",
		"domain:example.org",
		"domain:sub.example.net",
		"keyword:track",
		`regexp:^cdn[0-9]+\.example\.io$`,
		"10.0.0.0/24",
	}, "\n") + "\n"

	want := strings.Join([]string{
		"full:api.example.com",
		"domain:example.org",
		"domain:sub.example.net",
		"keyword:track",
		`regexp:^cdn[0-9]+\.example\.io$`,
		"cidr:10.0.0.0/24",
	}, "\n") + "\n"

	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	for _, ver := range []int{1, 2} {
		var bin bytes.Buffer
		st, err := EncodeStream(sb, dir, strings.NewReader(input), &bin, ver, nil, 0, 0)
		if err != nil {
			t.Fatalf("EncodeStream v%d: %v", ver, err)
		}
		if st.Domains != 5 || st.CIDRs != 1 || st.Total != 6 {
			t.Fatalf("v%d encode stats = %+v", ver, st)
		}

		var out bytes.Buffer
		gotVer, dst, err := Decode(&bin, &out)
		if err != nil {
			t.Fatalf("Decode v%d: %v", ver, err)
		}
		if gotVer != ver {
			t.Fatalf("version = %d, want %d", gotVer, ver)
		}
		if out.String() != want {
			t.Fatalf("v%d decoded:\n%s\nwant:\n%s", ver, out.String(), want)
		}
		if dst.Domains != 5 || dst.CIDRs != 1 || dst.Total != 6 {
			t.Fatalf("v%d decode stats = %+v", ver, dst)
		}
	}
}

func TestReadSuccinctSetMalformed(t *testing.T) {
	// version=0, leaves=[], labelBitmap=[0b11], labels=[1] (invalid counts)
	bad := []byte{0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 3, 1, 'a'}
	if _, err := readSuccinctSet(bufio.NewReader(bytes.NewReader(bad))); err == nil {
		t.Fatal("expected error for malformed succinctSet")
	}
}

func TestDecodeRejectsBadMagic(t *testing.T) {
	_, _, err := Decode(bytes.NewReader([]byte("BAD\x02data")), &bytes.Buffer{})
	if err == nil {
		t.Fatal("expected bad magic error")
	}
}

func TestEncodeStreamRoundTripFullFormat(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	input := strings.Join([]string{
		"full:api.example.com",
		"domain:example.org",
		"keyword:tracker",
		`regexp:^ad\..*\.com$`,
		"10.0.1.0/24",
		"10.0.0.0/24",
		"10.0.2.0/25",
		"2001:db8:8000::/33",
		"2001:db8::/33",
	}, "\n") + "\n"

	var bin bytes.Buffer
	st, err := EncodeStream(sb, dir, strings.NewReader(input), &bin, 2, nil, 256, 0)
	if err != nil {
		t.Fatalf("EncodeStream: %v", err)
	}
	if st.Domains != 4 || st.CIDRs != 3 || st.Total != 7 {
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
		"full:api.example.com",
		"domain:example.org",
		"keyword:tracker",
		`regexp:^ad\..*\.com$`,
		"cidr:10.0.0.0/23",
		"cidr:10.0.2.0/25",
		"cidr:2001:db8::/32",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("decoded:\n%s\nwant:\n%s", out.String(), want)
	}
	if dst.Domains != 4 || dst.CIDRs != 3 || dst.Total != 7 {
		t.Fatalf("unexpected decode stats: %+v", dst)
	}
}
