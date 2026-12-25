package pipeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/state"
	"getmygeo/internal/uci"
)

const (
	// sniffBytes is how many leading bytes are examined to decide
	// the source format. 512 is enough to see an HTML doctype, a
	// protobuf header, or a plain-text first line.
	sniffBytes = 512

	// defaultMaxDownloadBytes bounds a single downloaded source.
	// Generous enough for ~100 MB geosite.dat files while still
	// preventing runaway streams from filling tmpfs.
	defaultMaxDownloadBytes int64 = 256 << 20 // 256 MiB

	// defaultHTTPTimeout bounds a single download attempt when
	// Config.TimeoutSec is unset.
	defaultHTTPTimeout = 5 * time.Minute

	// defaultUserAgent is sent when neither the list nor global config
	// specifies a custom User-Agent.
	defaultUserAgent = "getmygeo"

	// downloadName is the file name used inside the workspace. The
	// workspace is already unique per run, so no further
	// uniqueness is needed in the name.
	downloadName = "download.src"

	// maxRetryAfter caps server-supplied Retry-After sleeps.
	maxRetryAfter = 30 * time.Second

	// maxRetryBackoff caps exponential backoff between retries.
	maxRetryBackoff = 10 * time.Second
)

// retryBaseBackoff is the base delay for exponential backoff.
// Tests may override it to keep retry tests fast.
var retryBaseBackoff = 500 * time.Millisecond

// fetchResult carries the downloaded file path, sniffed format, and
// response metadata back to pipeline.Process.
type fetchResult struct {
	path         string
	format       string
	size         int64
	sha256       string
	etag         string
	lastModified string
	notModified  bool
}

// countingReader tracks how many bytes were read and fails if the
// stream exceeds limit bytes.
type countingReader struct {
	r     io.Reader
	n     int64
	limit int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.limit > 0 && c.n >= c.limit {
		// Probe one byte to distinguish exact limit from overflow.
		var probe [1]byte
		pn, err := c.r.Read(probe[:])
		if pn > 0 {
			return 0, fmt.Errorf("source exceeds maximum allowed size (%d bytes)", c.limit)
		}
		if err == nil {
			return 0, nil
		}
		return 0, err
	}
	if c.limit > 0 {
		remaining := c.limit - c.n
		if int64(len(p)) > remaining {
			p = p[:remaining]
		}
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// fetch downloads the source into the workspace and returns its path,
// sniffed format, SHA-256 digest, and HTTP caching metadata.
//
// When req.Force is false and the deployed target already exists,
// conditional headers (If-None-Match / If-Modified-Since) are sent from
// req.Meta. On HTTP 304 Not Modified, fetch returns notModified=true so
// the pipeline skips convert and deploy cleanly.
//
// Local sources (file:// or bare absolute paths) are always confined to
// sandbox roots even when req.Force is true.
func fetch(ctx context.Context, req Request, wsDir string) (fetchResult, error) {
	return fetchURL(ctx, req, req.List.URL, wsDir, downloadName, true)
}

func fetchURL(
	ctx context.Context,
	req Request,
	rawURL string,
	wsDir string,
	fileName string,
	allowConditional bool,
) (fetchResult, error) {
	return fetchURLWithValidator(ctx, req, rawURL, wsDir, fileName, allowConditional, nil)
}

func fetchURLWithValidator(
	ctx context.Context,
	req Request,
	rawURL string,
	wsDir string,
	fileName string,
	allowConditional bool,
	validator *state.SourceValidator,
) (fetchResult, error) {
	list := req.List

	if rawURL == "" {
		return fetchResult{}, fmt.Errorf("fetch: list %q has no URL", list.Name)
	}

	logging.L.DebugContext(ctx, "fetch: starting",
		"list", list.Name,
		"url", rawURL,
		"force", req.Force,
		"utls", utlsEnabled,
	)

	opened, err := openSourceURL(ctx, req, rawURL, allowConditional, validator)
	if err != nil {
		logging.L.ErrorContext(ctx, "fetch: open failed",
			"list", list.Name, "url", rawURL, "err", err)
		return fetchResult{}, fmt.Errorf("fetch: %w", err)
	}
	if opened.cleanup != nil {
		defer opened.cleanup()
	}

	if opened.notModified {
		logging.L.InfoContext(ctx, "fetch: not modified (304)",
			"list", list.Name,
			"etag", opened.etag,
			"last_modified", opened.lastModified,
		)
		return fetchResult{
			notModified:  true,
			etag:         opened.etag,
			lastModified: opened.lastModified,
		}, nil
	}

	src := opened.body
	defer src.Close()

	// Read the leading bytes first: they decide the format and are
	// also checked for HTML.
	head := make([]byte, sniffBytes)
	n, err := io.ReadFull(src, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return fetchResult{}, fmt.Errorf("fetch: read head: %w", err)
	}
	head = head[:n]

	if n == 0 {
		return fetchResult{}, fmt.Errorf("fetch: source is empty")
	}
	if looksHTML(head) {
		return fetchResult{}, fmt.Errorf("fetch: source looks like HTML, not raw data (check URL)")
	}

	srcFmt := sniff(head, rawURL)
	tmpPath := filepath.Join(wsDir, fileName)
	maxBytes := effectiveMaxDownloadBytes(req.Config)

	// Stream directly into the workspace file while computing SHA-256
	// without buffering the entire response in RAM (~90+ MB geosite.dat).
	hasher := sha256.New()
	cr := &countingReader{
		r:     io.MultiReader(bytes.NewReader(head), src),
		limit: maxBytes,
	}
	tr := io.TeeReader(cr, hasher)
	if err := req.Sandbox.WriteStream(sandbox.Tmp, tmpPath, tr); err != nil {
		_ = req.Sandbox.Remove(sandbox.Tmp, tmpPath)
		return fetchResult{}, fmt.Errorf("fetch: write: %w", err)
	}

	sum := hex.EncodeToString(hasher.Sum(nil))
	logging.L.InfoContext(ctx, "fetch: done",
		"list", list.Name,
		"format", srcFmt,
		"size", cr.n,
		"sha256", sum,
	)
	return fetchResult{
		path:         tmpPath,
		format:       srcFmt,
		size:         cr.n,
		sha256:       sum,
		etag:         opened.etag,
		lastModified: opened.lastModified,
	}, nil
}

type openedSource struct {
	body         io.ReadCloser
	cleanup      func()
	etag         string
	lastModified string
	notModified  bool
}

// openSourceURL opens either an HTTP(S) source (with proxy, headers,
// conditional caching, and retries) or a sandboxed local file.
func openSourceURL(ctx context.Context, req Request, rawURL string, allowConditional bool, validator *state.SourceValidator) (openedSource, error) {
	switch {
	case strings.HasPrefix(rawURL, "http://"), strings.HasPrefix(rawURL, "https://"):
		return openHTTPURL(ctx, req, rawURL, allowConditional, validator)

	case strings.HasPrefix(rawURL, "file://"):
		f, err := openSandboxedLocal(req.Sandbox, strings.TrimPrefix(rawURL, "file://"))
		if err != nil {
			return openedSource{}, err
		}
		return openedSource{body: f}, nil

	default:
		f, err := openSandboxedLocal(req.Sandbox, rawURL)
		if err != nil {
			return openedSource{}, err
		}
		return openedSource{body: f}, nil
	}
}

func openHTTPURL(ctx context.Context, req Request, rawURL string, allowConditional bool, validator *state.SourceValidator) (openedSource, error) {
	cfg := req.Config
	list := req.List

	proxyURL := strings.TrimSpace(list.Proxy)
	if proxyURL == "" {
		proxyURL = strings.TrimSpace(cfg.Proxy)
	}
	if err := uci.ValidateProxy(proxyURL); err != nil {
		return openedSource{}, err
	}

	ua := strings.TrimSpace(list.UserAgent)
	if ua == "" {
		ua = strings.TrimSpace(cfg.UserAgent)
	}
	if ua == "" {
		ua = defaultUserAgent
	}
	if err := uci.ValidateUserAgent(ua); err != nil {
		return openedSource{}, err
	}

	parsedHeaders := make([][2]string, 0, len(list.Headers))
	for _, line := range list.Headers {
		k, v, err := uci.ParseHeaderLine(line)
		if err != nil {
			return openedSource{}, err
		}
		parsedHeaders = append(parsedHeaders, [2]string{k, v})
	}

	timeout := defaultHTTPTimeout
	if cfg.TimeoutSec > 0 {
		timeout = time.Duration(cfg.TimeoutSec) * time.Second
	}

	retries := cfg.Retries
	if retries < 0 {
		retries = 0
	}

	var condETag, condLastMod string
	if validator != nil {
		condETag = validator.ETag
		condLastMod = validator.LastModified
	} else if req.Meta != nil {
		condETag = req.Meta.ETag
		condLastMod = req.Meta.LastModified
	}

	useConditional := allowConditional && !req.Force &&
		(condETag != "" || condLastMod != "") &&
		targetExists(req.Sandbox, list, cfg)

	client, err := newHTTPClient(transportConfig{
		proxy:   proxyURL,
		timeout: timeout,
	})
	if err != nil {
		return openedSource{}, err
	}

	maxAttempts := retries + 1
	var lastErr error

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			delay := retryDelay(attempt-1, lastErr)
			logging.L.DebugContext(ctx, "fetch: retrying",
				"list", list.Name,
				"attempt", attempt+1,
				"max_attempts", maxAttempts,
				"delay", delay,
				"err", lastErr,
			)
			if err := sleepWithContext(ctx, delay); err != nil {
				client.CloseIdleConnections()
				return openedSource{}, err
			}
		}

		httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			client.CloseIdleConnections()
			return openedSource{}, err
		}

		httpReq.Header.Set("User-Agent", ua)
		for _, kv := range parsedHeaders {
			httpReq.Header.Set(kv[0], kv[1])
		}
		if useConditional {
			if condETag != "" {
				httpReq.Header.Set("If-None-Match", condETag)
			}
			if condLastMod != "" {
				httpReq.Header.Set("If-Modified-Since", condLastMod)
			}
		}

		resp, err := client.Do(httpReq)
		if err != nil {
			if ctx.Err() != nil {
				client.CloseIdleConnections()
				return openedSource{}, ctx.Err()
			}
			lastErr = err
			continue
		}

		if resp.StatusCode == http.StatusNotModified && useConditional {
			etag := resp.Header.Get("ETag")
			if etag == "" {
				etag = condETag
			}
			lastMod := resp.Header.Get("Last-Modified")
			if lastMod == "" {
				lastMod = condLastMod
			}
			resp.Body.Close()
			client.CloseIdleConnections()
			return openedSource{
				etag:         etag,
				lastModified: lastMod,
				notModified:  true,
			}, nil
		}

		if resp.StatusCode == http.StatusOK {
			return openedSource{
				body:         resp.Body,
				cleanup:      client.CloseIdleConnections,
				etag:         resp.Header.Get("ETag"),
				lastModified: resp.Header.Get("Last-Modified"),
			}, nil
		}

		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
		_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
		resp.Body.Close()

		statusErr := &httpStatusError{
			code:       resp.StatusCode,
			status:     resp.Status,
			retryAfter: retryAfter,
		}
		if !isRetryableStatus(resp.StatusCode) {
			client.CloseIdleConnections()
			return openedSource{}, statusErr
		}
		lastErr = statusErr
	}

	client.CloseIdleConnections()
	return openedSource{}, lastErr
}

type httpStatusError struct {
	code       int
	status     string
	retryAfter time.Duration
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("http status %s", e.status)
}

func isRetryableStatus(code int) bool {
	return code == http.StatusTooManyRequests || code >= 500
}

func parseRetryAfter(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
		d := time.Duration(secs) * time.Second
		if d > maxRetryAfter {
			return maxRetryAfter
		}
		return d
	}
	if t, err := http.ParseTime(raw); err == nil {
		d := time.Until(t)
		if d <= 0 {
			return 0
		}
		if d > maxRetryAfter {
			return maxRetryAfter
		}
		return d
	}
	return 0
}

func retryDelay(retryIndex int, err error) time.Duration {
	var statusErr *httpStatusError
	if errors.As(err, &statusErr) && statusErr.retryAfter > 0 {
		return statusErr.retryAfter
	}
	base := retryBaseBackoff
	if base <= 0 {
		return 0
	}
	delay := base << retryIndex
	if delay > maxRetryBackoff || delay <= 0 {
		delay = maxRetryBackoff
	}
	// Add up to 25% jitter to spread out concurrent retries.
	jitter := delay / 4
	if jitter > 0 {
		delay += rand.N(jitter)
	}
	return delay
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func effectiveMaxDownloadBytes(cfg *uci.Config) int64 {
	if cfg != nil && cfg.MaxDownloadMB > 0 {
		return int64(cfg.MaxDownloadMB) << 20
	}
	return defaultMaxDownloadBytes
}

func targetExists(sb *sandbox.Sandbox, list *uci.List, cfg *uci.Config) bool {
	if sb == nil || list == nil || cfg == nil {
		return false
	}
	target := list.TargetPath(cfg)
	cat := targetCategory(list.OutType)
	info, err := sb.Stat(cat, target)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// openSandboxedLocal opens a local source strictly through the sandbox
// roots (Input, Tmp, Output, Configs).
func openSandboxedLocal(sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("local source path must be absolute: %q", path)
	}
	var lastErr error
	for _, cat := range []sandbox.Category{sandbox.Input, sandbox.Tmp, sandbox.Output, sandbox.Configs} {
		f, err := sb.Open(cat, path)
		if err == nil {
			return f, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("local source %q not accessible in sandbox: %w", path, lastErr)
}

// looksHTML reports whether the leading bytes look like an HTML
// document. This catches the most common mistake — pasting a
// GitHub page URL instead of the raw file URL.
func looksHTML(b []byte) bool {
	s := strings.ToLower(string(b))
	return strings.Contains(s, "<!doctype") || strings.Contains(s, "<html")
}

// sniff decides the source format from the URL extension and the
// leading bytes. The URL wins when it has a recognizable extension;
// otherwise the content decides.
func sniff(head []byte, rawURL string) string {
	pathPart := rawURL
	if u, err := url.Parse(rawURL); err == nil && u.Path != "" {
		pathPart = u.Path
	}
	lower := strings.ToLower(pathPart)
	switch {
	case strings.HasSuffix(lower, ".srs"):
		return "srs"
	case strings.HasSuffix(lower, ".mrs"):
		return "mrs"
	case strings.HasSuffix(lower, ".dat"):
		return "dat"
	case strings.HasSuffix(lower, ".json"):
		return "json"
	case strings.HasSuffix(lower, ".yaml"), strings.HasSuffix(lower, ".yml"):
		return "mihomo"
	case strings.HasSuffix(lower, ".nft"):
		return "nftables"
	case strings.HasSuffix(lower, ".conf"):
		s := string(head)
		if strings.Contains(s, "server=/") ||
			strings.Contains(s, "address=/") ||
			strings.Contains(s, "nftset=/") ||
			strings.Contains(s, "ipset=/") {
			return "dnsmasq"
		}
	}

	if len(head) >= 4 && head[0] == 'S' && head[1] == 'R' && head[2] == 'S' && head[3] >= 1 && head[3] <= 4 {
		return "srs"
	}
	if len(head) >= 4 && head[0] == 0x28 && head[1] == 0xb5 && head[2] == 0x2f && head[3] == 0xfd {
		return "mrs"
	}

	if len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b {
		return "gzip"
	}

	// Known non-dat binary formats (archives, images, executables).
	if hasKnownBinaryMagic(head) {
		return "binary"
	}

	// Binary detection: any byte in the C0 control range other
	// than the standard text ones (\t \n \r) means this is not
	// printable text. V2Ray GeoIPList/GeoSiteList protobufs always
	// start with repeated entry = 1 (wire type 2 -> tag byte 0x0a).
	for _, c := range head {
		if c < 0x09 || (c > 0x0d && c < 0x20) {
			if len(head) >= 2 && head[0] == 0x0a {
				return "dat"
			}
			return "binary"
		}
	}

	s := strings.ToLower(string(head))
	if strings.Contains(s, "[adblock") || (strings.Contains(s, "||") && strings.Contains(s, "^")) {
		return "adblock"
	}
	if strings.Contains(s, "payload:") {
		return "mihomo"
	}
	return "plain"
}

func hasKnownBinaryMagic(head []byte) bool {
	switch {
	case len(head) >= 4 && head[0] == 0x50 && head[1] == 0x4b && head[2] == 0x03 && head[3] == 0x04: // ZIP
		return true
	case len(head) >= 4 && head[0] == 0x89 && head[1] == 'P' && head[2] == 'N' && head[3] == 'G': // PNG
		return true
	case len(head) >= 4 && head[0] == 0x7f && head[1] == 'E' && head[2] == 'L' && head[3] == 'F': // ELF
		return true
	case len(head) >= 3 && head[0] == 'B' && head[1] == 'Z' && head[2] == 'h': // bzip2
		return true
	case len(head) >= 6 && head[0] == 0xfd && head[1] == '7' && head[2] == 'z' && head[3] == 'X' && head[4] == 'Z' && head[5] == 0x00: // xz
		return true
	}
	return false
}
