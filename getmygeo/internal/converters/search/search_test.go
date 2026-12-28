package search

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"getmygeo/internal/converters/dat"
	"getmygeo/internal/converters/mrs"
	"getmygeo/internal/converters/textfmt"
	"getmygeo/internal/sandbox"
)

func TestMatcherValidationAndModes(t *testing.T) {
	for _, bad := range []struct {
		query string
		mode  string
	}{
		{"", "auto"},
		{"   ", "auto"},
		{"bad\x00query", "auto"},
		{strings.Repeat("a", MaxQueryLen+1), "auto"},
		{"youtube.com", "bogus"},
		{"[unclosed", "regex"},
	} {
		if _, err := NewMatcher(bad.query, bad.mode); err == nil {
			t.Fatalf("expected error for query=%q mode=%q", bad.query, bad.mode)
		}
	}

	// Auto mode: CIDR containment + parent domain match.
	ipMatcher, err := NewMatcher("8.8.8.8", "auto")
	if err != nil {
		t.Fatal(err)
	}
	if !ipMatcher.Matches("8.8.8.0/24") {
		t.Fatal("expected 8.8.8.8 to match 8.8.8.0/24")
	}
	if ipMatcher.Matches("1.1.1.0/24") {
		t.Fatal("unexpected match for 1.1.1.0/24")
	}

	domMatcher, err := NewMatcher("music.youtube.com", "auto")
	if err != nil {
		t.Fatal(err)
	}
	if !domMatcher.Matches("domain:youtube.com") {
		t.Fatal("expected subdomain query to match parent domain rule")
	}
	if domMatcher.Matches("full:youtube.com") {
		t.Fatal("full:youtube.com must not match music.youtube.com")
	}

	exactMatcher, err := NewMatcher("youtube.com", "exact")
	if err != nil {
		t.Fatal(err)
	}
	if !exactMatcher.Matches("domain:youtube.com @cn") {
		t.Fatal("exact matcher should match stripped domain value")
	}
	if exactMatcher.Matches("domain:sub.youtube.com") {
		t.Fatal("exact matcher must not match subdomain")
	}

	reMatcher, err := NewMatcher(`^domain:.*\.ru$`, "regex")
	if err != nil {
		t.Fatal(err)
	}
	if !reMatcher.Matches("domain:ya.ru") || reMatcher.Matches("domain:ya.com") {
		t.Fatal("unexpected regex match behavior")
	}
}

func TestSearchDatAndFormats(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sb.Close() }()

	datPath := filepath.Join(dir, "geosite.dat")
	if err := dat.EncodeGeositeFile(dat.GeositeSections{
		"YOUTUBE": {{Type: dat.TypeDomain, Value: "youtube.com"}},
		"OPENAI":  {{Type: dat.TypeFull, Value: "api.openai.com"}},
	}, datPath, sb); err != nil {
		t.Fatal(err)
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

	idx, err := BuildDatIndexAuto(rs, datPath, info.Size(), info.ModTime().UnixNano(), "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewMatcher("music.youtube.com", "auto")
	if err != nil {
		t.Fatal(err)
	}
	matches, truncated, err := SearchDat(context.Background(), rs, idx, "site", "", m, 10)
	if err != nil {
		t.Fatal(err)
	}
	if truncated || len(matches) != 1 || matches[0].Tag != "YOUTUBE" || matches[0].Rule != "domain:youtube.com" {
		t.Fatalf("unexpected dat search result: %+v trunc=%v", matches, truncated)
	}

	// Encoded dnsmasq search.
	var dnsBuf bytes.Buffer
	if _, err := textfmt.EncodeDnsmasq(strings.NewReader("domain:youtube.com\nfull:chat.openai.com\n"), &dnsBuf, textfmt.DnsmasqOptions{
		Directive: "server",
		Target:    "127.0.0.1#5353",
	}); err != nil {
		t.Fatal(err)
	}
	dnsMatches, _, err := SearchStream(context.Background(), bytes.NewReader(dnsBuf.Bytes()), "dnsmasq", "dns", "", m, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(dnsMatches) != 1 || dnsMatches[0].OutType != "dnsmasq" {
		t.Fatalf("unexpected dnsmasq search result: %+v", dnsMatches)
	}

	// Encoded mrs IP search with CIDR containment + truncation.
	var mrsBuf bytes.Buffer
	if _, err := mrs.Encode(strings.NewReader("8.8.8.0/24\n1.1.1.0/24\n8.8.10.0/24\n"), &mrsBuf, "ipcidr"); err != nil {
		t.Fatal(err)
	}
	ipm, err := NewMatcher("8.8.8.8", "auto")
	if err != nil {
		t.Fatal(err)
	}
	mrsIPMatches, ipTrunc, err := SearchStream(context.Background(), bytes.NewReader(mrsBuf.Bytes()), "mrs", "ipmrs", "", ipm, 10)
	if err != nil {
		t.Fatal(err)
	}
	if ipTrunc || len(mrsIPMatches) != 1 {
		t.Fatalf("expected 1 CIDR match in mrs, got trunc=%v matches=%+v", ipTrunc, mrsIPMatches)
	}

	subm, err := NewMatcher("8.8.", "substring")
	if err != nil {
		t.Fatal(err)
	}
	mrsMatches, trunc, err := SearchStream(context.Background(), bytes.NewReader(mrsBuf.Bytes()), "mrs", "ipmrs", "", subm, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !trunc || len(mrsMatches) != 1 {
		t.Fatalf("expected truncated=true len=1, got trunc=%v matches=%+v", trunc, mrsMatches)
	}
}
