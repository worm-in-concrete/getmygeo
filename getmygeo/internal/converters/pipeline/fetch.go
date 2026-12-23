package pipeline

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
)

const (
	// sniffBytes is how many leading bytes are examined to decide
	// the source format. 512 is enough to see an HTML doctype, a
	// protobuf header, or a plain-text first line.
	sniffBytes = 512

	// httpTimeout bounds a single download. Large lists on a slow
	// link can take a while; five minutes is a generous ceiling
	// that still prevents a hung connection from occupying a slot
	// forever.
	httpTimeout = 5 * time.Minute

	// downloadName is the file name used inside the workspace. The
	// workspace is already unique per run, so no further
	// uniqueness is needed in the name.
	downloadName = "download.src"
)

// fetch downloads the source into the workspace and returns the
// absolute path and the sniffed source format.
//
// The sniff result is one of: "plain", "dat", "srs", "json". It is
// derived first from the URL extension, then from the leading
// bytes; a binary-looking stream with no recognized extension
// counts as "dat".
func fetch(ctx context.Context, req Request, wsDir string) (string, string, error) {
	list := req.List

	if list.URL == "" {
		return "", "", fmt.Errorf("fetch: list %q has no URL", list.Name)
	}

	logging.L.DebugContext(ctx, "fetch: starting",
		"list", list.Name,
		"url", list.URL,
	)

	src, err := openSource(ctx, list.URL)
	if err != nil {
		logging.L.ErrorContext(ctx, "fetch: open failed",
			"list", list.Name, "url", list.URL, "err", err)
		return "", "", fmt.Errorf("fetch: %w", err)
	}
	defer src.Close()

	// Read the leading bytes first: they decide the format and are
	// also checked for HTML.
	head := make([]byte, sniffBytes)
	n, err := io.ReadFull(src, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", "", fmt.Errorf("fetch: read head: %w", err)
	}
	head = head[:n]

	if n == 0 {
		return "", "", fmt.Errorf("fetch: source is empty")
	}
	if looksHTML(head) {
		return "", "", fmt.Errorf("fetch: source looks like HTML, not raw data (check URL)")
	}

	// Collect the rest in memory. Lists are small — tens of bytes
	// to a few megabytes — so buffering is simpler than streaming
	// and avoids partial files on mid-download failure.
	var buf bytes.Buffer
	buf.Grow(len(head) + 64*1024)
	buf.Write(head)
	if _, err := io.Copy(&buf, src); err != nil {
		return "", "", fmt.Errorf("fetch: read body: %w", err)
	}

	data := buf.Bytes()
	srcFmt := sniff(head, list.URL)

	// Write to the workspace. The file name is fixed; the workspace
	// directory is what provides uniqueness.
	tmpPath := filepath.Join(wsDir, downloadName)
	if err := req.Sandbox.WriteFile(sandbox.Tmp, tmpPath, data); err != nil {
		return "", "", fmt.Errorf("fetch: write: %w", err)
	}

	logging.L.InfoContext(ctx, "fetch: done",
		"list", list.Name,
		"format", srcFmt,
		"size", len(data),
	)
	return tmpPath, srcFmt, nil
}

// openSource returns a reader for the source URL.
//
// Recognized schemes: http, https, file, or a bare filesystem path.
// The bare-path form exists for local testing and for sources that
// have been pre-staged on the router.
func openSource(ctx context.Context, url string) (io.ReadCloser, error) {
	switch {
	case strings.HasPrefix(url, "http://"), strings.HasPrefix(url, "https://"):
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		client := &http.Client{Timeout: httpTimeout}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("http status %s", resp.Status)
		}
		return resp.Body, nil

	case strings.HasPrefix(url, "file://"):
		return os.Open(strings.TrimPrefix(url, "file://"))

	default:
		return os.Open(url)
	}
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
func sniff(head []byte, url string) string {
	lower := strings.ToLower(url)
	switch {
	case strings.HasSuffix(lower, ".srs"):
		return "srs"
	case strings.HasSuffix(lower, ".dat"):
		return "dat"
	case strings.HasSuffix(lower, ".json"):
		return "json"
	}

	// Binary detection: any byte in the C0 control range other
	// than the standard text ones (\t \n \r) means this is not
	// printable text. Protobuf files fall into this bucket.
	for _, c := range head {
		if c < 0x09 || (c > 0x0d && c < 0x20) {
			return "dat"
		}
	}
	return "plain"
}