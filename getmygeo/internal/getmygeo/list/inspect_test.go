package list

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"getmygeo/internal/converters/textfmt"

	"getmygeo/internal/converters/dat"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/uci"
)

func TestInspectAndInspectTag_ReturnsSectionsAndBoundedPreview(t *testing.T) {
	initial := []uci.List{
		{
			Name:    "site",
			Type:    "domain",
			OutType: "dat",
			URL:     "https://example.com/site.dat",
		},
	}
	h, cfg, _, outDir, _ := setupListTest(t, initial)
	target := filepath.Join(outDir, "site.dat")
	cfg.Lists[0].Path = outDir

	writeSB, err := sandbox.New(sandbox.Roots{Tmp: []string{outDir}})
	if err != nil {
		t.Fatalf("write sandbox.New: %v", err)
	}
	defer func() { _ = writeSB.Close() }()

	sections := dat.GeositeSections{
		"ALPHA": {
			{Type: dat.TypeDomain, Value: "a.example"},
			{Type: dat.TypeFull, Value: "b.example"},
			{Type: dat.TypeDomain, Value: "c.example", Attrs: map[string]bool{"ads": true}},
		},
		"BETA": {
			{Type: dat.TypePlain, Value: "track"},
		},
	}
	if err := dat.EncodeGeositeFile(sections, target, writeSB); err != nil {
		t.Fatalf("EncodeGeositeFile: %v", err)
	}

	resp := h.inspect(context.Background(), wireframe.Caller{}, InspectPayload{Name: "site"})
	if !resp.OK {
		t.Fatalf("list.inspect failed: %s", resp.Error)
	}
	var got InspectResponse
	if err := resp.DecodeData(&got); err != nil {
		t.Fatalf("DecodeData: %v", err)
	}
	if got.Format != "geosite" || got.SourceSize <= 0 {
		t.Fatalf("unexpected header: %+v", got)
	}
	if len(got.Sections) != 2 || got.Sections[0].Tag != "ALPHA" || got.Sections[0].Count != 3 || got.Sections[1].Tag != "BETA" || got.Sections[1].Count != 1 {
		t.Fatalf("unexpected sections: %+v", got.Sections)
	}
	if len(got.Tags) != 2 || got.Tags[0] != "ALPHA" || got.Tags[1] != "BETA" {
		t.Fatalf("unexpected tags: %+v", got.Tags)
	}

	presp := h.inspectTag(context.Background(), wireframe.Caller{}, InspectTagPayload{
		Name:  "site",
		Tag:   "alpha",
		Limit: 2,
	})
	if !presp.OK {
		t.Fatalf("list.inspect_tag failed: %s", presp.Error)
	}
	var pgot InspectTagResponse
	if err := presp.DecodeData(&pgot); err != nil {
		t.Fatalf("DecodeData inspect_tag: %v", err)
	}
	if pgot.Tag != "ALPHA" || pgot.Total != 3 || !pgot.Truncated || len(pgot.Lines) != 2 {
		t.Fatalf("unexpected preview: %+v", pgot)
	}
}

func TestSearchRules_MultiFormatAndModes(t *testing.T) {
	initial := []uci.List{
		{
			Name:    "site",
			Type:    "domain",
			OutType: "dat",
			URL:     "https://example.com/site.dat",
		},
		{
			Name:    "dns",
			Type:    "domain",
			OutType: "dnsmasq",
			URL:     "https://example.com/dns.txt",
		},
		{
			Name:    "ips",
			Type:    "ip",
			OutType: "plain",
			URL:     "https://example.com/ip.txt",
		},
	}
	h, cfg, _, outDir, _ := setupListTest(t, initial)
	for i := range cfg.Lists {
		cfg.Lists[i].Path = outDir
	}

	writeSB, err := sandbox.New(sandbox.Roots{Tmp: []string{outDir}})
	if err != nil {
		t.Fatalf("write sandbox.New: %v", err)
	}
	defer func() { _ = writeSB.Close() }()

	if err := dat.EncodeGeositeFile(dat.GeositeSections{
		"YOUTUBE": {{Type: dat.TypeDomain, Value: "youtube.com"}},
		"OPENAI":  {{Type: dat.TypeFull, Value: "chatgpt.com"}},
	}, filepath.Join(outDir, "site.dat"), writeSB); err != nil {
		t.Fatal(err)
	}

	var dnsOut strings.Builder
	if _, err := textfmt.EncodeDnsmasq(strings.NewReader("domain:youtube.com\n"), &dnsOut, textfmt.DnsmasqTarget{
		Kind:  textfmt.DnsmasqServer,
		Value: "127.0.0.1#5353",
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeSB.WriteFile(sandbox.Tmp, filepath.Join(outDir, "dns.conf"), []byte(dnsOut.String())); err != nil {
		t.Fatal(err)
	}
	if err := writeSB.WriteFile(sandbox.Tmp, filepath.Join(outDir, "ips.txt"), []byte("8.8.8.0/24\n1.1.1.0/24\n")); err != nil {
		t.Fatal(err)
	}

	// Subdomain query across all lists finds both .dat tag YOUTUBE and dnsmasq rule.
	resp := h.searchRules(context.Background(), wireframe.Caller{}, SearchPayload{
		Query: "music.youtube.com",
		Mode:  "auto",
	})
	if !resp.OK {
		t.Fatalf("list.search failed: %s", resp.Error)
	}
	var got SearchResponse
	if err := resp.DecodeData(&got); err != nil {
		t.Fatal(err)
	}
	if got.Searched != 3 || len(got.Matches) != 2 {
		t.Fatalf("unexpected search result: searched=%d matches=%+v", got.Searched, got.Matches)
	}
	if got.Matches[0].List != "site" || got.Matches[0].Tag != "YOUTUBE" {
		t.Fatalf("expected YOUTUBE tag match first, got %+v", got.Matches[0])
	}

	// CIDR containment query across all lists.
	ipResp := h.searchRules(context.Background(), wireframe.Caller{}, SearchPayload{
		Query: "8.8.8.8",
		Mode:  "auto",
	})
	if !ipResp.OK {
		t.Fatalf("list.search ip failed: %s", ipResp.Error)
	}
	var ipGot SearchResponse
	if err := ipResp.DecodeData(&ipGot); err != nil {
		t.Fatal(err)
	}
	if len(ipGot.Matches) != 1 || ipGot.Matches[0].List != "ips" || ipGot.Matches[0].Rule != "8.8.8.0/24" {
		t.Fatalf("unexpected IP search result: %+v", ipGot)
	}

	// Invalid regex returns an error cleanly.
	bad := h.searchRules(context.Background(), wireframe.Caller{}, SearchPayload{
		Query: "[bad",
		Mode:  "regex",
	})
	if bad.OK {
		t.Fatal("expected error for invalid regex")
	}
}
