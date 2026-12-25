package textfmt

import (
	"bytes"
	"strings"
	"testing"

	"getmygeo/internal/sandbox"
)

func TestSingBoxJSONRoundTrip(t *testing.T) {
	input := strings.Join([]string{
		"full:api.example.com",
		"domain:example.org",
		"keyword:tracker",
		`regexp:^ad\..*\.net$`,
		"cidr:10.0.0.0/24",
		"cidr:2001:db8::/32",
	}, "\n") + "\n"

	var encoded bytes.Buffer
	st, err := EncodeSingBoxJSON(strings.NewReader(input), &encoded, 3)
	if err != nil {
		t.Fatalf("EncodeSingBoxJSON: %v", err)
	}
	if st.Total != 6 || st.Domains != 4 || st.CIDRs != 2 {
		t.Fatalf("unexpected encode stats: %+v", st)
	}
	if !strings.Contains(encoded.String(), `"version": 3`) {
		t.Fatalf("missing version 3 in %s", encoded.String())
	}

	var decoded bytes.Buffer
	dst, err := DecodeSingBoxJSON(&encoded, &decoded)
	if err != nil {
		t.Fatalf("DecodeSingBoxJSON: %v", err)
	}
	if dst.Total != 6 {
		t.Fatalf("unexpected decode stats: %+v", dst)
	}
	if decoded.String() != input {
		t.Fatalf("round-trip mismatch:\ngot:\n%s\nwant:\n%s", decoded.String(), input)
	}

	if _, err := EncodeSingBoxJSON(strings.NewReader(input), &bytes.Buffer{}, 9); err == nil {
		t.Fatal("expected error for unsupported version 9")
	}
}

func TestDnsmasqRoundTripAndValidation(t *testing.T) {
	input := "domain:example.com\nfull:api.example.org\ncidr:1.1.1.1/32\n"
	var out bytes.Buffer
	st, err := EncodeDnsmasq(strings.NewReader(input), &out, ParseDnsmasqTarget("nftset:4#inet#fw#vpn"))
	if err != nil {
		t.Fatalf("EncodeDnsmasq: %v", err)
	}
	if st.Total != 2 || st.Domains != 2 {
		t.Fatalf("unexpected stats: %+v", st)
	}
	want := "nftset=/example.com/4#inet#fw#vpn\nnftset=/api.example.org/4#inet#fw#vpn\n"
	if out.String() != want {
		t.Fatalf("dnsmasq out = %q, want %q", out.String(), want)
	}

	var decoded bytes.Buffer
	if _, err := DecodeDnsmasq(&out, &decoded); err != nil {
		t.Fatalf("DecodeDnsmasq: %v", err)
	}
	if decoded.String() != "domain:example.com\ndomain:api.example.org\n" {
		t.Fatalf("decoded = %q", decoded.String())
	}

	if _, err := EncodeDnsmasq(strings.NewReader(input), &bytes.Buffer{}, DnsmasqOptions{Directive: "server", Target: "1.1.1.1/bad"}); err == nil {
		t.Fatal("expected target injection error")
	}

	var multi bytes.Buffer
	if _, err := DecodeDnsmasq(strings.NewReader("server=/a.example/b.example/1.1.1.1\n"), &multi); err != nil {
		t.Fatalf("DecodeDnsmasq multi-domain: %v", err)
	}
	if multi.String() != "domain:a.example\ndomain:b.example\n" {
		t.Fatalf("multi-domain decoded = %q", multi.String())
	}

	if _, err := DecodeDnsmasq(strings.NewReader("server=/onlydomain\n"), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error for malformed dnsmasq directive")
	}
}

func TestNftablesRoundTrip(t *testing.T) {
	input := "10.0.0.0/24\n10.0.1.0/24\n2001:db8::/32\nexample.com\n"
	var out bytes.Buffer
	st, err := EncodeNftables(strings.NewReader(input), &out, "vpn_ips")
	if err != nil {
		t.Fatalf("EncodeNftables: %v", err)
	}
	if st.CIDRs != 2 || st.Total != 2 {
		t.Fatalf("unexpected stats: %+v", st)
	}
	if !strings.Contains(out.String(), "set vpn_ips_v4") || !strings.Contains(out.String(), "10.0.0.0/23") {
		t.Fatalf("unexpected nftables output:\n%s", out.String())
	}

	var decoded bytes.Buffer
	dst, err := DecodeNftables(&out, &decoded)
	if err != nil {
		t.Fatalf("DecodeNftables: %v", err)
	}
	if dst.CIDRs != 2 {
		t.Fatalf("decoded stats = %+v", dst)
	}
	if decoded.String() != "cidr:10.0.0.0/23\ncidr:2001:db8::/32\n" {
		t.Fatalf("decoded = %q", decoded.String())
	}

	if _, err := EncodeNftables(strings.NewReader(input), &bytes.Buffer{}, "bad;name"); err == nil {
		t.Fatal("expected invalid set name error")
	}
}

func TestAdBlockRoundTrip(t *testing.T) {
	raw := strings.Join([]string{
		"[Adblock Plus 2.0]",
		"! comment",
		"||ads.example.com^$third-party",
		"@@||allow.example.com^",
		"example.org##.banner",
		"||tracker.example.net/path/*",
		"||clean.example.io^",
	}, "\n") + "\n"

	var decoded bytes.Buffer
	st, err := DecodeAdBlock(strings.NewReader(raw), &decoded)
	if err != nil {
		t.Fatalf("DecodeAdBlock: %v", err)
	}
	if st.Total != 2 || st.SkippedInvalid != 1 {
		t.Fatalf("unexpected stats: %+v, want Total=2 SkippedInvalid=1", st)
	}
	wantCanon := "domain:ads.example.com\ndomain:clean.example.io\n"
	if decoded.String() != wantCanon {
		t.Fatalf("decoded = %q, want %q", decoded.String(), wantCanon)
	}

	var enc bytes.Buffer
	if _, err := EncodeAdBlock(strings.NewReader(wantCanon), &enc); err != nil {
		t.Fatalf("EncodeAdBlock: %v", err)
	}
	if enc.String() != "||ads.example.com^\n||clean.example.io^\n" {
		t.Fatalf("encoded = %q", enc.String())
	}
}

func TestMihomoYAMLRoundTrip(t *testing.T) {
	input := "domain:example.com\nfull:api.example.org\nkeyword:track\ncidr:10.0.0.0/24\ncidr:2001:db8::/32\n"
	var out bytes.Buffer
	st, err := EncodeMihomoYAML(strings.NewReader(input), &out, "classical")
	if err != nil {
		t.Fatalf("EncodeMihomoYAML: %v", err)
	}
	if st.Total != 5 || st.Domains != 3 || st.CIDRs != 2 {
		t.Fatalf("unexpected stats: %+v", st)
	}
	var decoded bytes.Buffer
	if _, err := DecodeMihomoYAML(&out, &decoded); err != nil {
		t.Fatalf("DecodeMihomoYAML: %v", err)
	}
	if decoded.String() != input {
		t.Fatalf("mihomo classical mismatch:\ngot:\n%s\nwant:\n%s", decoded.String(), input)
	}

	var domOut bytes.Buffer
	if _, err := EncodeMihomoYAML(strings.NewReader(input), &domOut, "domain"); err != nil {
		t.Fatalf("EncodeMihomoYAML domain: %v", err)
	}
	if !strings.Contains(domOut.String(), "'+.example.com'") || !strings.Contains(domOut.String(), "'api.example.org'") {
		t.Fatalf("unexpected domain yaml:\n%s", domOut.String())
	}

	// Test escaped double quotes and trailing comments after quotes.
	yamlEsc := strings.Join([]string{
		"payload:",
		`  - "DOMAIN-SUFFIX,a.example" # trailing comment`,
		`  - "DOMAIN-REGEX,^foo\\.bar$"`,
		`  - 'DOMAIN,b.example' # single quoted`,
	}, "\n") + "\n"
	var escOut bytes.Buffer
	if _, err := DecodeMihomoYAML(strings.NewReader(yamlEsc), &escOut); err != nil {
		t.Fatalf("DecodeMihomoYAML escaped: %v", err)
	}
	wantEsc := "domain:a.example\nregexp:^foo\\.bar$\nfull:b.example\n"
	if escOut.String() != wantEsc {
		t.Fatalf("mihomo escaped mismatch:\ngot:\n%s\nwant:\n%s", escOut.String(), wantEsc)
	}
}

func TestSingBoxJSONStreamParityAndDecodeEdges(t *testing.T) {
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
		`regexp:^ad\..*\.net$`,
		"cidr:10.0.0.0/24",
		"cidr:2001:db8::/32",
	}, "\n") + "\n"

	var ref, streamed bytes.Buffer
	refStats, err := EncodeSingBoxJSON(strings.NewReader(input), &ref, 3)
	if err != nil {
		t.Fatalf("EncodeSingBoxJSON: %v", err)
	}
	stStats, err := EncodeSingBoxJSONStream(sb, dir, strings.NewReader(input), &streamed, 3)
	if err != nil {
		t.Fatalf("EncodeSingBoxJSONStream: %v", err)
	}
	if stStats != refStats {
		t.Fatalf("stats mismatch: got %+v, want %+v", stStats, refStats)
	}
	if streamed.String() != ref.String() {
		t.Fatalf("streamed JSON mismatch:\ngot:\n%s\nwant:\n%s", streamed.String(), ref.String())
	}

	// Single-string rule fields and unknown nested objects/arrays.
	edgeJSON := `{
		"version": 2,
		"unknown_meta": {"nested": [1, 2, {"k": "v"}]},
		"rules": [
			{
				"domain": "one.example",
				"domain_suffix": ["sub.example"],
				"ignored_arr": ["a", "b"],
				"ip_cidr": "192.0.2.0/24"
			}
		]
	}`
	var dec bytes.Buffer
	if _, err := DecodeSingBoxJSON(strings.NewReader(edgeJSON), &dec); err != nil {
		t.Fatalf("DecodeSingBoxJSON edge: %v", err)
	}
	wantDec := "full:one.example\ndomain:sub.example\ncidr:192.0.2.0/24\n"
	if dec.String() != wantDec {
		t.Fatalf("edge decoded:\ngot:\n%s\nwant:\n%s", dec.String(), wantDec)
	}

	if _, err := DecodeSingBoxJSON(strings.NewReader(`{"version":2,"rules":[]} trailing`), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error for trailing JSON token")
	}
}

func TestEncodeNftablesFromSorted(t *testing.T) {
	sorted := "cidr:10.0.0.0/23\ncidr:192.0.2.1/32\ncidr:2001:db8::/32\n"
	var out bytes.Buffer
	st, err := EncodeNftablesFromSorted(strings.NewReader(sorted), &out, "vpn")
	if err != nil {
		t.Fatalf("EncodeNftablesFromSorted: %v", err)
	}
	if st.CIDRs != 3 || st.Total != 3 {
		t.Fatalf("unexpected stats: %+v", st)
	}
	if !strings.Contains(out.String(), "set vpn_v4") || !strings.Contains(out.String(), "set vpn_v6") {
		t.Fatalf("missing v4/v6 sets:\n%s", out.String())
	}

	var decoded bytes.Buffer
	if _, err := DecodeNftables(&out, &decoded); err != nil {
		t.Fatalf("DecodeNftables: %v", err)
	}
	if decoded.String() != sorted {
		t.Fatalf("round-trip mismatch:\ngot:\n%s\nwant:\n%s", decoded.String(), sorted)
	}
}
