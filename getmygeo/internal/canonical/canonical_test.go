package canonical

import (
	"bytes"
	"io"
	"net/netip"
	"reflect"
	"strings"
	"testing"
)

func TestParseLine(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		wantOK  bool
		wantErr bool
		wantFmt string
	}{
		{name: "blank", in: "   \r\n", wantOK: false},
		{name: "comment", in: "  # full line comment", wantOK: false},
		{name: "bare domain", in: "Example.COM. # inline", wantOK: true, wantFmt: "domain:example.com"},
		{name: "explicit domain", in: "domain:sub.example.com @cn @ads @cn", wantOK: true, wantFmt: "domain:sub.example.com @ads @cn"},
		{name: "full", in: "full:api.example.com &google @cn", wantOK: true, wantFmt: "full:api.example.com @cn"},
		{name: "keyword", in: "keyword:Tracker", wantOK: true, wantFmt: "keyword:tracker"},
		{name: "regexp with hash", in: `regexp:^ad#1\.example\.com$ # trailing`, wantOK: true, wantFmt: `regexp:^ad#1\.example\.com$`},
		{name: "bare ipv4", in: "1.2.3.4", wantOK: true, wantFmt: "cidr:1.2.3.4/32"},
		{name: "bare cidr masked", in: "10.0.0.7/24", wantOK: true, wantFmt: "cidr:10.0.0.0/24"},
		{name: "explicit ipv6 cidr", in: "cidr:2001:DB8::1/32", wantOK: true, wantFmt: "cidr:2001:db8::/32"},
		{name: "control byte rejected", in: "example.com\x00evil", wantErr: true},
		{name: "bad regexp rejected", in: "regexp:[unclosed", wantErr: true},
		{name: "bad cidr rejected", in: "cidr:999.999.999.999/32", wantErr: true},
		{name: "unexpected token", in: "example.com extra", wantErr: true},
		{name: "bad attr rejected", in: "example.com @bad/attr", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, ok, err := ParseLine(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseLine(%q) expected error, got %+v", tc.in, r)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseLine(%q) unexpected error: %v", tc.in, err)
			}
			if ok != tc.wantOK {
				t.Fatalf("ParseLine(%q) ok = %v, want %v", tc.in, ok, tc.wantOK)
			}
			if ok && r.Format() != tc.wantFmt {
				t.Fatalf("ParseLine(%q) = %q, want %q", tc.in, r.Format(), tc.wantFmt)
			}
		})
	}
}

func TestAttrFilter(t *testing.T) {
	f, err := ParseAttrFilter([]string{"@cn", "@-ads"})
	if err != nil {
		t.Fatalf("ParseAttrFilter: %v", err)
	}
	if !f.Match([]string{"cn"}) {
		t.Error("expected [cn] to match")
	}
	if f.Match([]string{"ads", "cn"}) {
		t.Error("expected [ads cn] to be rejected")
	}
	if f.Match(nil) {
		t.Error("expected empty attrs to be rejected when @cn required")
	}
	negOnly, err := ParseAttrFilter([]string{"-ads"})
	if err != nil {
		t.Fatalf("ParseAttrFilter negOnly: %v", err)
	}
	if !negOnly.Match(nil) {
		t.Error("expected empty attrs to match @-ads")
	}
	if negOnly.Match([]string{"ads"}) {
		t.Error("expected [ads] to fail @-ads")
	}
}

func TestAggregateCIDRs(t *testing.T) {
	in := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/24"),
		netip.MustParsePrefix("10.0.1.0/24"),
		netip.MustParsePrefix("10.0.0.128/25"),
		netip.MustParsePrefix("10.0.2.0/24"),
		netip.MustParsePrefix("10.0.3.0/24"),
		netip.MustParsePrefix("::ffff:192.0.2.1/120"),
		netip.MustParsePrefix("2001:db8::/33"),
		netip.MustParsePrefix("2001:db8:8000::/33"),
		netip.MustParsePrefix("2001:db8:1234::/48"),
	}
	got := AggregateCIDRs(in)
	want := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/22"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("2001:db8::/32"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("AggregateCIDRs = %v, want %v", got, want)
	}

	// Merging 0.0.0.0/1 and 128.0.0.0/1 yields 0.0.0.0/0.
	full := AggregateCIDRs([]netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/1"),
		netip.MustParsePrefix("128.0.0.0/1"),
	})
	if len(full) != 1 || full[0] != netip.MustParsePrefix("0.0.0.0/0") {
		t.Fatalf("full range = %v, want [0.0.0.0/0]", full)
	}
}

func TestDedupAndSortDomains(t *testing.T) {
	in := []Rule{
		{Kind: KindDomain, Value: "b.example", Attrs: []string{"cn"}},
		{Kind: KindFull, Value: "a.example"},
		{Kind: KindDomain, Value: "b.example", Attrs: []string{"ads", "cn"}},
	}
	got := DedupAndSortDomains(in)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].Format() != "domain:b.example @ads @cn" {
		t.Errorf("got[0] = %q", got[0].Format())
	}
	if got[1].Format() != "full:a.example" {
		t.Errorf("got[1] = %q", got[1].Format())
	}
}

func TestMergeStreamsAndSplit(t *testing.T) {
	s1 := "example.com @cn\nads.example.com @cn @ads\n10.0.0.0/24\n"
	s2 := "example.com @keep\n10.0.1.0/24\n"

	af, err := ParseAttrFilter([]string{"@-ads"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	st, err := MergeStreams(
		[]io.Reader{strings.NewReader(s1), strings.NewReader(s2)},
		&out,
		Options{
			AttrFilter: af,
			Include:    []string{"full:extra.example"},
			Exclude:    []string{"domain:nope.example"},
			Aggregate:  true,
		},
	)
	if err != nil {
		t.Fatalf("MergeStreams: %v", err)
	}
	want := strings.Join([]string{
		"domain:example.com @cn @keep",
		"full:extra.example",
		"cidr:10.0.0.0/23",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("merged output:\n%s\nwant:\n%s", out.String(), want)
	}
	if st.Total != 3 || st.Domains != 2 || st.CIDRs != 1 || st.DroppedByAttr != 1 {
		t.Fatalf("unexpected stats: %+v", st)
	}

	var domOut, ipOut bytes.Buffer
	splitSt, err := SplitStream(strings.NewReader(out.String()), &domOut, &ipOut, Options{})
	if err != nil {
		t.Fatalf("SplitStream: %v", err)
	}
	if splitSt.Domains != 2 || splitSt.CIDRs != 1 {
		t.Fatalf("unexpected split stats: %+v", splitSt)
	}
	if !strings.Contains(domOut.String(), "full:extra.example") || strings.Contains(domOut.String(), "cidr:") {
		t.Errorf("bad domain split: %q", domOut.String())
	}
	if strings.TrimSpace(ipOut.String()) != "cidr:10.0.0.0/23" {
		t.Errorf("bad ip split: %q", ipOut.String())
	}
}

func TestCheckSanity(t *testing.T) {
	if err := CheckSanity(Stats{Total: 0}, 0, SanityOptions{}); err == nil {
		t.Error("expected empty list rejection")
	}
	if err := CheckSanity(Stats{Total: 0}, 0, SanityOptions{Force: true}); err != nil {
		t.Errorf("force should bypass empty check: %v", err)
	}
	if err := CheckSanity(Stats{Total: 10}, 100, SanityOptions{MaxDropPct: 80}); err == nil {
		t.Error("expected 90%% drop rejection")
	}
	if err := CheckSanity(Stats{Total: 20}, 100, SanityOptions{MaxDropPct: 80}); err != nil {
		t.Errorf("20 of 100 should pass 80%% max drop: %v", err)
	}
	if err := CheckSanity(Stats{Total: 10}, 100, SanityOptions{MaxDropPct: 80, Force: true}); err != nil {
		t.Errorf("force should bypass drop check: %v", err)
	}
}
