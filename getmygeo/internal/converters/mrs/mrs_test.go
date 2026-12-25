package mrs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestEncodeDecodeDomainRoundTrip(t *testing.T) {
	input := strings.Join([]string{
		"# comment",
		"domain:example.com",
		"full:api.example.org",
		"domain:sub.example.net",
		"full:example.com",
		"domain:xn--e1afmkfd.xn--p1ai",
		"keyword:ignored",
		"regexp:^foo",
		"",
	}, "\n")

	var encoded bytes.Buffer
	st, err := Encode(strings.NewReader(input), &encoded, "domain")
	if err != nil {
		t.Fatalf("Encode domain: %v", err)
	}
	if st.Domains != 5 || st.Total != 5 {
		t.Fatalf("unexpected stats: %+v", st)
	}

	// Verify exact MRSv1 wire header inside zstd stream.
	zr, err := zstd.NewReader(bytes.NewReader(encoded.Bytes()))
	if err != nil {
		t.Fatalf("zstd reader: %v", err)
	}
	raw, err := io.ReadAll(zr)
	zr.Close()
	if err != nil {
		t.Fatalf("read zstd payload: %v", err)
	}
	if string(raw[:4]) != "MRS\x01" {
		t.Fatalf("magic = %q, want MRS\\x01", raw[:4])
	}
	if raw[4] != behaviorDomain {
		t.Fatalf("behavior = %d, want %d", raw[4], behaviorDomain)
	}
	if got := int64(binary.BigEndian.Uint64(raw[5:13])); got != 5 {
		t.Fatalf("count = %d, want 5", got)
	}
	if got := int64(binary.BigEndian.Uint64(raw[13:21])); got != 0 {
		t.Fatalf("extraLen = %d, want 0", got)
	}
	if raw[21] != domainSetVersion {
		t.Fatalf("domainSet version = %d, want %d", raw[21], domainSetVersion)
	}

	var decoded bytes.Buffer
	dst, err := Decode(bytes.NewReader(encoded.Bytes()), &decoded)
	if err != nil {
		t.Fatalf("Decode domain: %v", err)
	}
	want := strings.Join([]string{
		"full:api.example.org",
		"domain:example.com",
		"domain:sub.example.net",
		"domain:xn--e1afmkfd.xn--p1ai",
		"",
	}, "\n")
	if decoded.String() != want {
		t.Fatalf("decoded =\n%s\nwant:\n%s", decoded.String(), want)
	}
	if dst.Domains != 4 || dst.Total != 4 {
		t.Fatalf("unexpected decode stats: %+v", dst)
	}
}

func TestEncodeDecodeIPCIDRRoundTrip(t *testing.T) {
	input := strings.Join([]string{
		"cidr:10.0.0.0/24",
		"cidr:10.0.1.0/24",
		"cidr:192.0.2.1/32",
		"cidr:192.0.2.2/32",
		"cidr:2001:db8::/33",
		"cidr:2001:db8:8000::/33",
		"domain:ignored.example",
		"",
	}, "\n")

	var encoded bytes.Buffer
	st, err := Encode(strings.NewReader(input), &encoded, "ipcidr")
	if err != nil {
		t.Fatalf("Encode ipcidr: %v", err)
	}
	if st.CIDRs != 3 || st.Total != 3 {
		t.Fatalf("unexpected stats: %+v (want 3 merged ranges)", st)
	}

	var decoded bytes.Buffer
	dst, err := Decode(bytes.NewReader(encoded.Bytes()), &decoded)
	if err != nil {
		t.Fatalf("Decode ipcidr: %v", err)
	}
	want := strings.Join([]string{
		"cidr:10.0.0.0/23",
		"cidr:192.0.2.1/32",
		"cidr:192.0.2.2/32",
		"cidr:2001:db8::/32",
		"",
	}, "\n")
	if decoded.String() != want {
		t.Fatalf("decoded =\n%s\nwant:\n%s", decoded.String(), want)
	}
	if dst.CIDRs != 4 || dst.Total != 4 {
		t.Fatalf("unexpected decode stats: %+v", dst)
	}
}

func TestEncodeErrors(t *testing.T) {
	var buf bytes.Buffer
	if _, err := Encode(strings.NewReader("domain:example.com\n"), &buf, "classical"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported for classical, got %v", err)
	}
	if _, err := Encode(strings.NewReader("# only comments\n"), &buf, "domain"); !errors.Is(err, ErrEmptyRules) {
		t.Fatalf("expected ErrEmptyRules for domain, got %v", err)
	}
	if _, err := Encode(strings.NewReader("domain:example.com\n"), &buf, "ipcidr"); !errors.Is(err, ErrEmptyRules) {
		t.Fatalf("expected ErrEmptyRules for ipcidr, got %v", err)
	}
}

func TestDecodeMalformed(t *testing.T) {
	compress := func(b []byte) []byte {
		var out bytes.Buffer
		zw, err := zstd.NewWriter(&out)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = zw.Write(b)
		_ = zw.Close()
		return out.Bytes()
	}

	cases := []struct {
		name string
		data []byte
	}{
		{"not zstd", []byte("plain text")},
		{"bad magic", compress([]byte("XXXX\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"))},
		{"bad behavior", compress([]byte("MRS\x01\x09\x00\x00\x00\x00\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00"))},
		{"negative extra", compress([]byte("MRS\x01\x00\x00\x00\x00\x00\x00\x00\x00\x01\xff\xff\xff\xff\xff\xff\xff\xff"))},
		{"huge domain len", compress(func() []byte {
			var b bytes.Buffer
			b.Write([]byte("MRS\x01\x00"))
			_ = binary.Write(&b, binary.BigEndian, int64(1))
			_ = binary.Write(&b, binary.BigEndian, int64(0))
			b.WriteByte(domainSetVersion)
			_ = binary.Write(&b, binary.BigEndian, int64(1<<30))
			return b.Bytes()
		}())},
		{"inverted ip range", compress(func() []byte {
			var b bytes.Buffer
			b.Write([]byte("MRS\x01\x01"))
			_ = binary.Write(&b, binary.BigEndian, int64(1))
			_ = binary.Write(&b, binary.BigEndian, int64(0))
			b.WriteByte(ipCIDRSetVersion)
			_ = binary.Write(&b, binary.BigEndian, int64(1))
			var hi, lo [16]byte
			hi[15] = 2
			lo[15] = 1
			b.Write(hi[:])
			b.Write(lo[:])
			return b.Bytes()
		}())},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if _, err := Decode(bytes.NewReader(tc.data), &out); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
