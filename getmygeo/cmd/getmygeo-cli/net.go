package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"getmygeo/internal/converters/pipeline"
	"getmygeo/internal/uci"
)

const (
	defaultPingProbeURL  = "https://cp.cloudflare.com/generate_204"
	pingProxyTCPTimeout  = 5 * time.Second
	pingProxyExitTimeout = 8 * time.Second
	pingProxyMaxBody     = 4096
)

type pingProxyResult struct {
	Addr       string  `json:"addr"`
	Scheme     string  `json:"scheme"`
	TCPOK      bool    `json:"tcp_ok"`
	TCPMS      float64 `json:"tcp_ms"`
	ExitOK     bool    `json:"exit_ok"`
	ExitMS     float64 `json:"exit_ms,omitempty"`
	StatusCode int     `json:"status_code,omitempty"`
	ProbeURL   string  `json:"probe_url"`
	ExitError  string  `json:"exit_error,omitempty"`
	TCPError   string  `json:"tcp_error,omitempty"`
}

func runFetch(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var headers stringListFlag
	urlFlag := fs.String("url", "", "HTTP(S) URL to download (can also be positional)")
	outFlag := fs.String("out", "-", "output file path, or '-' for stdout")
	proxyFlag := fs.String("proxy", "", "HTTP/HTTPS/SOCKS5 proxy URL")
	userAgent := fs.String("user-agent", "", "custom User-Agent header")
	fs.Var(&headers, "header", "custom HTTP header 'Name: Value' (repeatable)")
	timeoutSec := fs.Int("timeout", uci.DefaultTimeoutSec, "HTTP request timeout in seconds")
	maxMB := fs.Int("max-mb", uci.DefaultMaxDownloadMB, "maximum download size in MiB")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	rawURL := strings.TrimSpace(*urlFlag)
	if rawURL == "" && fs.NArg() > 0 {
		rawURL = strings.TrimSpace(fs.Arg(0))
	}
	if rawURL == "" {
		fmt.Fprintln(stderr, "fetch: URL is required (--url or positional arg)")
		fs.Usage()
		return 2
	}
	parsedURL, err := url.Parse(rawURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
		fmt.Fprintf(stderr, "fetch: invalid HTTP(S) URL %q\n", rawURL)
		return 2
	}
	if *maxMB <= 0 {
		fmt.Fprintln(stderr, "fetch: --max-mb must be > 0")
		return 2
	}
	if *timeoutSec <= 0 {
		*timeoutSec = uci.DefaultTimeoutSec
	}

	timeout := time.Duration(*timeoutSec) * time.Second
	client, err := pipeline.NewProxyHTTPClient(strings.TrimSpace(*proxyFlag), timeout)
	if err != nil {
		fmt.Fprintf(stderr, "fetch: invalid proxy: %v\n", err)
		return 2
	}
	client.CheckRedirect = nil

	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(rctx, http.MethodGet, rawURL, nil)
	if err != nil {
		fmt.Fprintf(stderr, "fetch: build request: %v\n", err)
		return 1
	}
	if ua := strings.TrimSpace(*userAgent); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	for _, h := range headers {
		k, v, ok := strings.Cut(h, ":")
		if !ok || strings.TrimSpace(k) == "" {
			fmt.Fprintf(stderr, "fetch: invalid header %q (want 'Name: Value')\n", h)
			return 2
		}
		req.Header.Add(strings.TrimSpace(k), strings.TrimSpace(v))
	}

	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "fetch: request failed: %v\n", err)
		return 1
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fmt.Fprintf(stderr, "fetch: HTTP %s\n", resp.Status)
		return 1
	}

	maxBytes := int64(*maxMB) * 1024 * 1024
	limited := io.LimitReader(resp.Body, maxBytes+1)

	outPath := strings.TrimSpace(*outFlag)
	if outPath == "" || outPath == "-" {
		n, cerr := io.Copy(stdout, limited)
		if cerr != nil {
			fmt.Fprintf(stderr, "fetch: write stdout: %v\n", cerr)
			return 1
		}
		if n > maxBytes {
			fmt.Fprintf(stderr, "fetch: response exceeds max size (%d MiB)\n", *maxMB)
			return 1
		}
		return 0
	}

	absOut, err := filepath.Abs(outPath)
	if err != nil {
		fmt.Fprintf(stderr, "fetch: resolve output path: %v\n", err)
		return 1
	}
	outDir := filepath.Dir(absOut)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		fmt.Fprintf(stderr, "fetch: create output dir: %v\n", err)
		return 1
	}

	tmp, err := os.CreateTemp(outDir, ".getmygeo-fetch-*")
	if err != nil {
		fmt.Fprintf(stderr, "fetch: create temp file: %v\n", err)
		return 1
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}

	n, err := io.Copy(tmp, limited)
	if err != nil {
		cleanup()
		fmt.Fprintf(stderr, "fetch: write file: %v\n", err)
		return 1
	}
	if n > maxBytes {
		cleanup()
		fmt.Fprintf(stderr, "fetch: response exceeds max size (%d MiB)\n", *maxMB)
		return 1
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		fmt.Fprintf(stderr, "fetch: close temp file: %v\n", err)
		return 1
	}
	if err := os.Rename(tmpName, absOut); err != nil {
		_ = os.Remove(tmpName)
		fmt.Fprintf(stderr, "fetch: rename output: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "saved %d bytes to %s\n", n, absOut)
	return 0
}

func runPingProxy(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ping-proxy", flag.ContinueOnError)
	fs.SetOutput(stderr)

	proxyFlag := fs.String("proxy", "", "proxy URL (http://, https://, socks5://, socks5h://)")
	probeFlag := fs.String("probe-url", defaultPingProbeURL, "HTTPS URL for outbound egress check")
	tcpTimeout := fs.Duration("tcp-timeout", pingProxyTCPTimeout, "TCP dial timeout")
	exitTimeout := fs.Duration("exit-timeout", pingProxyExitTimeout, "outbound HTTP probe timeout")
	jsonFlag := fs.Bool("json", false, "print output as JSON")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	rawProxy := *proxyFlag
	if strings.TrimSpace(rawProxy) == "" && fs.NArg() > 0 {
		rawProxy = fs.Arg(0)
	}
	scheme, addr, err := parseProxyTarget(rawProxy)
	if err != nil {
		fmt.Fprintf(stderr, "ping-proxy: %v\n", err)
		return 2
	}
	probeURL := strings.TrimSpace(*probeFlag)
	if probeURL == "" {
		probeURL = defaultPingProbeURL
	}
	pu, perr := url.Parse(probeURL)
	if perr != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
		fmt.Fprintf(stderr, "ping-proxy: invalid --probe-url %q\n", probeURL)
		return 2
	}

	res := checkProxy(ctx, strings.TrimSpace(rawProxy), scheme, addr, probeURL, *tcpTimeout, *exitTimeout)
	if *jsonFlag {
		if err := writeJSON(stdout, res); err != nil {
			fmt.Fprintf(stderr, "ping-proxy: encode json: %v\n", err)
			return 1
		}
	} else {
		switch {
		case !res.TCPOK:
			fmt.Fprintf(stdout, "FAIL  tcp=%s  err=%s\n", res.Addr, res.TCPError)
		case !res.ExitOK:
			fmt.Fprintf(stdout, "WARN  tcp=%.1fms (%s)  exit=FAILED (%.1fms)  err=%s\n",
				res.TCPMS, res.Addr, res.ExitMS, res.ExitError)
		default:
			fmt.Fprintf(stdout, "OK    tcp=%.1fms (%s)  exit=%.1fms  status=%d  probe=%s\n",
				res.TCPMS, res.Addr, res.ExitMS, res.StatusCode, res.ProbeURL)
		}
	}

	if res.TCPOK && res.ExitOK {
		return 0
	}
	return 1
}

func checkProxy(ctx context.Context, rawProxy, scheme, addr, probeURL string, tcpTimeout, exitTimeout time.Duration) pingProxyResult {
	res := pingProxyResult{
		Addr:     addr,
		Scheme:   scheme,
		ProbeURL: probeURL,
	}

	dctx, cancel := context.WithTimeout(ctx, tcpTimeout)
	defer cancel()
	tcpStart := time.Now()
	var d net.Dialer
	conn, err := d.DialContext(dctx, "tcp", addr)
	if err != nil {
		res.TCPError = err.Error()
		return res
	}
	_ = conn.Close()
	res.TCPOK = true
	res.TCPMS = roundMS(time.Since(tcpStart))

	client, err := pipeline.NewProxyHTTPClient(rawProxy, exitTimeout)
	if err != nil {
		res.ExitError = err.Error()
		return res
	}
	ectx, ecancel := context.WithTimeout(ctx, exitTimeout)
	defer ecancel()
	req, err := http.NewRequestWithContext(ectx, http.MethodGet, probeURL, nil)
	if err != nil {
		res.ExitError = err.Error()
		return res
	}
	req.Header.Set("User-Agent", "getmygeo-proxy-check")
	req.Close = true

	exitStart := time.Now()
	resp, err := client.Do(req)
	res.ExitMS = roundMS(time.Since(exitStart))
	if err != nil {
		res.ExitError = err.Error()
		return res
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, pingProxyMaxBody))

	res.StatusCode = resp.StatusCode
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		res.ExitOK = true
	} else {
		res.ExitError = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return res
}

func roundMS(d time.Duration) float64 {
	ms := float64(d.Microseconds()) / 1000.0
	return math.Round(ms*10) / 10
}

func parseProxyTarget(raw string) (scheme, addr string, err error) {
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", "", fmt.Errorf("proxy URL contains control characters")
		}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", fmt.Errorf("proxy URL is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("invalid proxy URL: %w", err)
	}
	scheme = strings.ToLower(u.Scheme)
	var defaultPort string
	switch scheme {
	case "http":
		defaultPort = "80"
	case "https":
		defaultPort = "443"
	case "socks5", "socks5h":
		defaultPort = "1080"
	default:
		return "", "", fmt.Errorf("unsupported proxy scheme %q", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return "", "", fmt.Errorf("proxy URL is missing host")
	}
	port := u.Port()
	if port == "" {
		port = defaultPort
	} else {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return "", "", fmt.Errorf("invalid proxy port %q", port)
		}
	}
	return scheme, net.JoinHostPort(host, port), nil
}
