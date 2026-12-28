package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"getmygeo/internal/converters/dat"
	"getmygeo/internal/sandbox"
)

func TestConvertAndInspectGeositeAndGeoIP(t *testing.T) {
	dir := t.TempDir()
	tmpDir := filepath.Join(dir, "tmp")

	// Domain plain -> .dat -> inspect (auto JSON, search, sort, tag limit, canonical)
	srcDomains := filepath.Join(dir, "domains.txt")
	if err := os.WriteFile(srcDomains, []byte(strings.Join([]string{
		"domain:example.org",
		"full:api.example.com",
		"keyword:track",
	}, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	datOut := filepath.Join(dir, "site.dat")
	var out, errBuf bytes.Buffer
	code := runConvert(context.Background(), []string{
		"--in", srcDomains,
		"--out", datOut,
		"--to", "dat",
		"--type", "domain",
		"--tag", "RU",
		"--tmp-dir", tmpDir,
		"--json",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("convert dat failed (code=%d): %s", code, errBuf.String())
	}
	var convRes convertOutput
	if err := json.Unmarshal(out.Bytes(), &convRes); err != nil {
		t.Fatalf("unmarshal convert json: %v (%s)", err, out.String())
	}
	if convRes.TargetPath != datOut || convRes.OutType != "dat" || convRes.Size == 0 {
		t.Fatalf("unexpected convert result: %+v", convRes)
	}

	// Inspect JSON tag listing
	out.Reset()
	errBuf.Reset()
	code = runInspect([]string{"--json", "--sort", "count", datOut}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("inspect failed (code=%d): %s", code, errBuf.String())
	}
	var insp inspectOutput
	if err := json.Unmarshal(out.Bytes(), &insp); err != nil {
		t.Fatalf("unmarshal inspect json: %v (%s)", err, out.String())
	}
	if insp.Format != "geosite" || insp.TotalTags != 1 || insp.Sections[0].Tag != "RU" || insp.Sections[0].Count != 3 {
		t.Fatalf("unexpected inspect output: %+v", insp)
	}

	// Inspect single tag with limit in JSON mode
	out.Reset()
	errBuf.Reset()
	code = runInspect([]string{"--tag", "RU", "--canonical", "--limit", "2", "--json", datOut}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("inspect --tag failed (code=%d): %s", code, errBuf.String())
	}
	var tagOut struct {
		Tag       string   `json:"tag"`
		Count     int      `json:"count"`
		Truncated bool     `json:"truncated"`
		Lines     []string `json:"lines"`
	}
	if err := json.Unmarshal(out.Bytes(), &tagOut); err != nil {
		t.Fatalf("unmarshal tag json: %v (%s)", err, out.String())
	}
	if tagOut.Tag != "RU" || tagOut.Count != 2 || !tagOut.Truncated || len(tagOut.Lines) != 2 {
		t.Fatalf("unexpected tag output: %+v", tagOut)
	}

	// Convert extensionless --out preserves exact filename and uses outBase as default .dat tag
	exactOut := filepath.Join(dir, "exactgeoip")
	srcIPs := filepath.Join(dir, "ips.txt")
	if err := os.WriteFile(srcIPs, []byte("10.0.0.0/24\n10.0.1.0/24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = runConvert(context.Background(), []string{
		"--in", srcIPs,
		"--out", exactOut,
		"--to", "dat",
		"--type", "ip",
		"--aggregate",
		"--tmp-dir", tmpDir,
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("convert exact geoip failed (code=%d): %s", code, errBuf.String())
	}
	if _, err := os.Stat(exactOut); err != nil {
		t.Fatalf("expected exact output %s to exist: %v", exactOut, err)
	}
	out.Reset()
	errBuf.Reset()
	code = runInspect([]string{"--format", "geoip", "--tag", "exactgeoip", exactOut}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("inspect geoip failed (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "10.0.0.0/23") {
		t.Fatalf("expected aggregated CIDR 10.0.0.0/23, got %q", out.String())
	}
}

func TestFetchCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test") != "ok" {
			http.Error(w, "missing header", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte("hello geo\n"))
	}))
	defer srv.Close()

	var out, errBuf bytes.Buffer
	code := runFetch(context.Background(), []string{
		"--header", "X-Test: ok",
		"--out", "-",
		srv.URL,
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("fetch stdout failed (code=%d): %s", code, errBuf.String())
	}
	if out.String() != "hello geo\n" {
		t.Fatalf("fetch body = %q, want %q", out.String(), "hello geo\n")
	}

	dest := filepath.Join(t.TempDir(), "sub", "data.txt")
	out.Reset()
	errBuf.Reset()
	code = runFetch(context.Background(), []string{
		"--header", "X-Test: ok",
		"--out", dest,
		srv.URL,
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("fetch file failed (code=%d): %s", code, errBuf.String())
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello geo\n" {
		t.Fatalf("saved file = %q, want %q", string(got), "hello geo\n")
	}
}

func TestParseProxyTargetValidation(t *testing.T) {
	scheme, addr, err := parseProxyTarget("socks5h://127.0.0.1:1080")
	if err != nil || scheme != "socks5h" || addr != "127.0.0.1:1080" {
		t.Fatalf("unexpected result: %q %q %v", scheme, addr, err)
	}
	for _, bad := range []string{"", "ftp://1.2.3.4", "http://127.0.0.1:99999", "http://bad\nproxy:80"} {
		if _, _, err := parseProxyTarget(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestRunPingProxyWithMockHTTPProxy(t *testing.T) {
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer proxySrv.Close()

	var out, errBuf bytes.Buffer
	code := runPingProxy(context.Background(), []string{
		"--proxy", proxySrv.URL,
		"--probe-url", "http://example.invalid/generate_204",
		"--json",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("ping-proxy failed (code=%d): out=%s err=%s", code, out.String(), errBuf.String())
	}
	var res pingProxyResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal ping-proxy json: %v (%s)", err, out.String())
	}
	if !res.TCPOK || !res.ExitOK || res.StatusCode != http.StatusNoContent {
		t.Fatalf("unexpected ping-proxy result: %+v", res)
	}
}

func TestRunInspectMultiTagAndFind(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sb.Close() }()

	datPath := filepath.Join(dir, "site.dat")
	if err := dat.EncodeGeositeFile(dat.GeositeSections{
		"YOUTUBE": {{Type: dat.TypeDomain, Value: "youtube.com"}},
		"OPENAI":  {{Type: dat.TypeFull, Value: "chatgpt.com"}},
	}, datPath, sb); err != nil {
		t.Fatal(err)
	}
	plainPath := filepath.Join(dir, "ips.txt")
	if err := os.WriteFile(plainPath, []byte("8.8.8.0/24\nyoutube.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := runInspect([]string{"--tag", "youtube,openai", datPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("inspect multi-tag failed (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "youtube.com") || !strings.Contains(out.String(), "full:chatgpt.com") {
		t.Fatalf("unexpected multi-tag output: %q", out.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runInspect([]string{"--find", "music.youtube.com", "--json", datPath, plainPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("inspect --find failed (code=%d): %s", code, errBuf.String())
	}
	var findRes inspectFindOutput
	if err := json.Unmarshal(out.Bytes(), &findRes); err != nil {
		t.Fatalf("unmarshal find json: %v (%s)", err, out.String())
	}
	if findRes.Files != 2 || len(findRes.Matches) != 2 || findRes.Matches[0].Tag != "YOUTUBE" {
		t.Fatalf("unexpected --find result: %+v", findRes)
	}
}
