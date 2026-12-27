package pipeline

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// netZeroTime clears a net.Conn deadline after a SOCKS5 handshake.
var netZeroTime = time.Time{}

type transportConfig struct {
	proxy   string
	timeout time.Duration
}

// buildBaseTransport constructs a hardened stdlib *http.Transport with
// optional HTTP/HTTPS/SOCKS5 proxy support.
func buildBaseTransport(cfg transportConfig) (*http.Transport, error) {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}

	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}

	if cfg.proxy == "" {
		return tr, nil
	}

	u, err := url.Parse(cfg.proxy)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy URL %q: %w", cfg.proxy, err)
	}

	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		tr.Proxy = http.ProxyURL(u)
	case "socks5", "socks5h":
		tr.Proxy = nil
		dc, err := newSOCKS5DialContext(u, dialer)
		if err != nil {
			return nil, err
		}
		tr.DialContext = dc
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q", u.Scheme)
	}
	return tr, nil
}

// NewProxyHTTPClient builds an *http.Client configured to reach targets
// through proxyURL (http, https, socks5, or socks5h) without keep-alives or
// automatic redirects. Callers use it for bounded diagnostics such as
// daemon.ping_proxy without duplicating the SOCKS5/HTTP proxy transport.
func NewProxyHTTPClient(proxyURL string, timeout time.Duration) (*http.Client, error) {
	tr, err := buildBaseTransport(transportConfig{
		proxy:   proxyURL,
		timeout: timeout,
	})
	if err != nil {
		return nil, err
	}
	tr.DisableKeepAlives = true
	if timeout > 0 && timeout < tr.TLSHandshakeTimeout {
		tr.TLSHandshakeTimeout = timeout
	}
	if timeout > 0 && timeout < tr.ResponseHeaderTimeout {
		tr.ResponseHeaderTimeout = timeout
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}
