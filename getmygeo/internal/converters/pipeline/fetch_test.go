package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"getmygeo/internal/sandbox"
	"getmygeo/internal/state"
	"getmygeo/internal/uci"
)

func setupPipelineTest(t *testing.T) (*sandbox.Sandbox, Scratch, *uci.Config) {
	t.Helper()
	base := t.TempDir()
	tmpDir := filepath.Join(base, "tmp")
	outDir := filepath.Join(base, "out")
	cfgDir := filepath.Join(base, "cfg")
	stateDir := filepath.Join(base, "state")

	sb, err := sandbox.New(sandbox.Roots{
		Tmp:     []string{tmpDir},
		Output:  []string{outDir},
		Configs: []string{cfgDir},
		State:   []string{stateDir},
	})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	t.Cleanup(func() { _ = sb.Close() })

	sc, err := NewFirstRootScratch(tmpDir)
	if err != nil {
		t.Fatalf("NewFirstRootScratch: %v", err)
	}

	cfg := &uci.Config{
		TmpDirs:       []string{tmpDir},
		OutputDirs:    []string{outDir},
		ConfigDirs:    []string{cfgDir},
		StateDirs:     []string{stateDir},
		TimeoutSec:    10,
		Retries:       2,
		MaxDownloadMB: 16,
	}
	return sb, sc, cfg
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestProcess_ETag304AndForce(t *testing.T) {
	const body = "example.com\nexample.org\n"
	const etag = `"v1"`
	const lastMod = "Mon, 01 Jan 2024 00:00:00 GMT"

	var sawINM, sawIMS atomic.Value
	sawINM.Store("")
	sawIMS.Store("")
	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		sawINM.Store(r.Header.Get("If-None-Match"))
		sawIMS.Store(r.Header.Get("If-Modified-Since"))

		if r.Header.Get("If-None-Match") == etag {
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Last-Modified", lastMod)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	sb, sc, cfg := setupPipelineTest(t)
	list := &uci.List{
		Name:    "domains",
		Enabled: true,
		URL:     srv.URL + "/list.txt",
		Type:    "domain",
		OutType: "plain",
	}

	// First run: no target yet, must download even if Meta is populated.
	res1, err := Process(context.Background(), Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
		Meta:    &state.Entry{ETag: etag, LastModified: lastMod},
	})
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if res1.Skipped || res1.NotModified {
		t.Fatalf("first run must not skip when target is missing: %+v", res1)
	}
	if sawINM.Load().(string) != "" {
		t.Fatalf("must not send If-None-Match when target is missing")
	}
	if res1.ETag != etag || res1.LastModified != lastMod {
		t.Fatalf("unexpected metadata: %+v", res1)
	}
	if res1.SHA256 != sha256Hex(body) {
		t.Fatalf("sha256 = %q, want %q", res1.SHA256, sha256Hex(body))
	}

	// Second run: target exists, should send conditional headers and skip on 304.
	res2, err := Process(context.Background(), Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
		Meta:    &state.Entry{ETag: res1.ETag, LastModified: res1.LastModified},
	})
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if !res2.Skipped || !res2.NotModified {
		t.Fatalf("expected 304 skip, got %+v", res2)
	}
	if sawINM.Load().(string) != etag || sawIMS.Load().(string) != lastMod {
		t.Fatalf("expected conditional headers, got INM=%q IMS=%q", sawINM.Load(), sawIMS.Load())
	}

	// Third run with Force: must NOT send conditional headers and must re-download.
	res3, err := Process(context.Background(), Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
		Force:   true,
		Meta:    &state.Entry{ETag: res1.ETag, LastModified: res1.LastModified},
	})
	if err != nil {
		t.Fatalf("force run: %v", err)
	}
	if res3.Skipped || res3.NotModified {
		t.Fatalf("force run must not skip: %+v", res3)
	}
	if sawINM.Load().(string) != "" || sawIMS.Load().(string) != "" {
		t.Fatalf("force run must omit conditional headers")
	}
	if hits.Load() != 3 {
		t.Fatalf("hits = %d, want 3", hits.Load())
	}
}

func TestFetch_RetryAndNonRetryable(t *testing.T) {
	oldBackoff := retryBaseBackoff
	retryBaseBackoff = 1 * time.Millisecond
	t.Cleanup(func() { retryBaseBackoff = oldBackoff })

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "1.1.1.1/32\n")
	}))
	defer srv.Close()

	sb, sc, cfg := setupPipelineTest(t)
	ws, err := sc.Allocate("retry-ok")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupWorkspace(context.Background(), sb, ws)

	fr, err := fetch(context.Background(), Request{
		List:    &uci.List{Name: "retry-ok", URL: srv.URL + "/ips.txt", Type: "ip", OutType: "plain"},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	}, ws)
	if err != nil {
		t.Fatalf("fetch with retry failed: %v", err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("attempts = %d, want 3", attempts.Load())
	}
	if fr.format != "plain" {
		t.Fatalf("format = %q, want plain", fr.format)
	}

	// Non-retryable 404 must stop on attempt 1.
	var nfAttempts atomic.Int32
	nfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nfAttempts.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer nfSrv.Close()

	ws2, err := sc.Allocate("nf")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupWorkspace(context.Background(), sb, ws2)

	_, err = fetch(context.Background(), Request{
		List:    &uci.List{Name: "nf", URL: nfSrv.URL + "/missing.txt", Type: "ip", OutType: "plain"},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	}, ws2)
	if err == nil {
		t.Fatal("expected 404 error")
	}
	if nfAttempts.Load() != 1 {
		t.Fatalf("404 attempts = %d, want 1", nfAttempts.Load())
	}
}

func TestFetch_CustomHeadersAndUserAgent(t *testing.T) {
	var gotUA, gotAuth, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotAuth = r.Header.Get("Authorization")
		gotAccept = r.Header.Get("Accept")
		_, _ = io.WriteString(w, "example.com\n")
	}))
	defer srv.Close()

	sb, sc, cfg := setupPipelineTest(t)
	cfg.UserAgent = "global-ua"
	ws, err := sc.Allocate("hdrs")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupWorkspace(context.Background(), sb, ws)

	_, err = fetch(context.Background(), Request{
		List: &uci.List{
			Name:      "hdrs",
			URL:       srv.URL + "/list.txt?token=1",
			Type:      "domain",
			OutType:   "plain",
			UserAgent: "list-ua/2.0",
			Headers: []string{
				"Authorization: Bearer secret",
				"Accept: text/plain, */*",
			},
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	}, ws)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if gotUA != "list-ua/2.0" {
		t.Errorf("User-Agent = %q, want list-ua/2.0", gotUA)
	}
	if gotAuth != "Bearer secret" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotAccept != "text/plain, */*" {
		t.Errorf("Accept = %q", gotAccept)
	}

	// Reject CRLF header injection.
	_, err = fetch(context.Background(), Request{
		List: &uci.List{
			Name:    "hdrs",
			URL:     srv.URL,
			Headers: []string{"X-Test: a\r\nX-Evil: b"},
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	}, ws)
	if err == nil {
		t.Fatal("expected CRLF header error")
	}
}

func TestFetch_RejectsHTMLAndRespectsMaxSize(t *testing.T) {
	htmlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "<!DOCTYPE html><html><body>oops</body></html>")
	}))
	defer htmlSrv.Close()

	sb, sc, cfg := setupPipelineTest(t)
	ws, err := sc.Allocate("html")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupWorkspace(context.Background(), sb, ws)

	_, err = fetch(context.Background(), Request{
		List:    &uci.List{Name: "html", URL: htmlSrv.URL},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	}, ws)
	if err == nil || !strings.Contains(err.Error(), "HTML") {
		t.Fatalf("expected HTML rejection error, got %v", err)
	}

	// Size limit via countingReader.
	cr := &countingReader{
		r:     strings.NewReader("0123456789abcdef"),
		limit: 8,
	}
	if _, err := io.ReadAll(cr); err == nil {
		t.Fatal("expected max size error")
	}
}

func TestFetch_LocalSandboxNotBypassedByForce(t *testing.T) {
	sb, sc, cfg := setupPipelineTest(t)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("example.com\n"), 0644); err != nil {
		t.Fatal(err)
	}

	ws, err := sc.Allocate("local")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupWorkspace(context.Background(), sb, ws)

	_, err = fetch(context.Background(), Request{
		List:    &uci.List{Name: "local", URL: "file://" + outside},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
		Force:   true,
	}, ws)
	if err == nil {
		t.Fatal("expected sandbox rejection even with Force=true")
	}
}

func TestFetch_HTTPProxy(t *testing.T) {
	var proxied atomic.Bool
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Store(true)
		_, _ = io.WriteString(w, "example.com\n")
	}))
	defer proxySrv.Close()

	sb, sc, cfg := setupPipelineTest(t)
	ws, err := sc.Allocate("proxy")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupWorkspace(context.Background(), sb, ws)

	_, err = fetch(context.Background(), Request{
		List: &uci.List{
			Name:  "proxy",
			URL:   "http://example.invalid/list.txt",
			Proxy: proxySrv.URL,
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	}, ws)
	if err != nil {
		t.Fatalf("proxied fetch failed: %v", err)
	}
	if !proxied.Load() {
		t.Fatal("expected request to go through HTTP proxy")
	}
}

func TestFetch_SOCKS5ProxyWithAuth(t *testing.T) {
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "example.net\n")
	}))
	defer targetSrv.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var authOK atomic.Bool
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		// Greeting: VER, NMETHODS, METHODS...
		var hdr [2]byte
		if _, err := io.ReadFull(conn, hdr[:]); err != nil {
			return
		}
		methods := make([]byte, hdr[1])
		if _, err := io.ReadFull(conn, methods); err != nil {
			return
		}
		// Require user/pass auth.
		_, _ = conn.Write([]byte{0x05, 0x02})

		var authHdr [2]byte
		if _, err := io.ReadFull(conn, authHdr[:]); err != nil {
			return
		}
		user := make([]byte, authHdr[1])
		if _, err := io.ReadFull(conn, user); err != nil {
			return
		}
		var passLen [1]byte
		if _, err := io.ReadFull(conn, passLen[:]); err != nil {
			return
		}
		pass := make([]byte, passLen[0])
		if _, err := io.ReadFull(conn, pass); err != nil {
			return
		}
		if string(user) != "alice" || string(pass) != "secret" {
			_, _ = conn.Write([]byte{0x01, 0x01})
			return
		}
		authOK.Store(true)
		_, _ = conn.Write([]byte{0x01, 0x00})

		// CONNECT request: VER, CMD, RSV, ATYP, IPv4, PORT
		var req [4]byte
		if _, err := io.ReadFull(conn, req[:]); err != nil {
			return
		}
		var dstIP [4]byte
		if req[3] != socks5AtypIPv4 {
			return
		}
		if _, err := io.ReadFull(conn, dstIP[:]); err != nil {
			return
		}
		var portBuf [2]byte
		if _, err := io.ReadFull(conn, portBuf[:]); err != nil {
			return
		}
		port := int(portBuf[0])<<8 | int(portBuf[1])
		dstAddr := net.JoinHostPort(net.IP(dstIP[:]).String(), netPortString(port))
		upstream, err := net.DialTimeout("tcp", dstAddr, 5*time.Second)
		if err != nil {
			_, _ = conn.Write([]byte{0x05, 0x01, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
			return
		}
		defer upstream.Close()
		_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})

		go func() {
			_, _ = io.Copy(upstream, conn)
		}()
		_, _ = io.Copy(conn, upstream)
	}()

	sb, sc, cfg := setupPipelineTest(t)
	ws, err := sc.Allocate("socks5")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupWorkspace(context.Background(), sb, ws)

	fr, err := fetch(context.Background(), Request{
		List: &uci.List{
			Name:  "socks5",
			URL:   targetSrv.URL + "/list.txt",
			Proxy: "socks5://alice:secret@" + ln.Addr().String(),
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	}, ws)
	if err != nil {
		t.Fatalf("socks5 fetch failed: %v", err)
	}
	if !authOK.Load() {
		t.Fatal("expected SOCKS5 auth handshake to succeed")
	}
	if fr.sha256 != sha256Hex("example.net\n") {
		t.Fatalf("unexpected sha256: %q", fr.sha256)
	}
}

func netPortString(port int) string {
	var buf [6]byte
	i := len(buf)
	if port == 0 {
		return "0"
	}
	for port > 0 {
		i--
		buf[i] = byte('0' + port%10)
		port /= 10
	}
	return string(buf[i:])
}

func TestSniffEdgeCases(t *testing.T) {
	tests := []struct {
		name string
		head []byte
		url  string
		want string
	}{
		{"gzip magic", []byte{0x1f, 0x8b, 0x08, 0x00, 0x00}, "https://example.com/list", "gzip"},
		{"png magic", []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, "https://example.com/list", "binary"},
		{"zip magic", []byte{'P', 'K', 0x03, 0x04, 0x14, 0x00}, "https://example.com/list", "binary"},
		{"elf magic", []byte{0x7f, 'E', 'L', 'F', 0x02}, "https://example.com/list", "binary"},
		{"unknown binary", []byte{0x01, 0x02, 0x03, 0x04}, "https://example.com/list", "binary"},
		{"protobuf dat", []byte{0x0a, 0x04, 0x08, 0x01, 0x12, 0x00}, "https://example.com/list", "dat"},
		{"srs magic", []byte{'S', 'R', 'S', 0x02, 0x00}, "https://example.com/list", "srs"},
		{"mrs magic", []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00}, "https://example.com/list", "mrs"},
		{"adblock header", []byte("[Adblock Plus 2.0]\n||example.com^\n"), "https://example.com/filter.txt", "adblock"},
		{"mihomo payload", []byte("payload:\n  - '+.example.com'\n"), "https://example.com/rules.txt", "mihomo"},
		{"plain text", []byte("example.com\n1.1.1.1/32\n"), "https://example.com/list.txt", "plain"},
		{"explicit dat ext", []byte{0x01, 0x02, 0x03}, "https://example.com/custom.dat", "dat"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sniff(tc.head, tc.url); got != tc.want {
				t.Fatalf("sniff() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOpenSandboxedLocal_InputRoot(t *testing.T) {
	base := t.TempDir()
	inputDir := filepath.Join(base, "input")
	if err := os.MkdirAll(inputDir, 0755); err != nil {
		t.Fatalf("mkdir input: %v", err)
	}
	srcPath := filepath.Join(inputDir, "apex.txt")
	const body = "example.com\n"
	if err := os.WriteFile(srcPath, []byte(body), 0644); err != nil {
		t.Fatalf("write input: %v", err)
	}

	sb, err := sandbox.New(sandbox.Roots{
		Tmp:   []string{filepath.Join(base, "tmp")},
		Input: []string{inputDir},
	})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	rc, err := openSandboxedLocal(sb, srcPath)
	if err != nil {
		t.Fatalf("openSandboxedLocal: %v", err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != body {
		t.Fatalf("got %q, want %q", string(got), body)
	}

	if err := sb.WriteFile(sandbox.Input, srcPath, []byte("mutated")); err == nil {
		t.Fatalf("expected WriteFile on sandbox.Input to fail")
	}
	if err := sb.Remove(sandbox.Input, srcPath); err == nil {
		t.Fatalf("expected Remove on sandbox.Input to fail")
	}
}

