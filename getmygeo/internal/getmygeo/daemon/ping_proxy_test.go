package daemon

import (
	"context"
	"net"
	"testing"

	"getmygeo/internal/protocol/wireframe"
)

func TestParseProxyTarget(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		wantScheme string
		wantAddr   string
		wantErr    bool
	}{
		{name: "socks5h explicit port", raw: "socks5h://127.0.0.1:1080", wantScheme: "socks5h", wantAddr: "127.0.0.1:1080"},
		{name: "socks5 default port", raw: "socks5://127.0.0.1", wantScheme: "socks5", wantAddr: "127.0.0.1:1080"},
		{name: "http default port", raw: "http://proxy.local", wantScheme: "http", wantAddr: "proxy.local:80"},
		{name: "https default port", raw: "HTTPS://proxy.local", wantScheme: "https", wantAddr: "proxy.local:443"},
		{name: "ipv6 explicit port", raw: "http://[::1]:8080", wantScheme: "http", wantAddr: "[::1]:8080"},
		{name: "empty", raw: "   ", wantErr: true},
		{name: "control char", raw: "http://127.0.0.1:8080\n", wantErr: true},
		{name: "unsupported scheme", raw: "ftp://127.0.0.1:21", wantErr: true},
		{name: "missing host", raw: "socks5h://:1080", wantErr: true},
		{name: "port zero", raw: "http://127.0.0.1:0", wantErr: true},
		{name: "port too large", raw: "http://127.0.0.1:70000", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scheme, addr, err := parseProxyTarget(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseProxyTarget(%q) expected error, got %s %s", tc.raw, scheme, addr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseProxyTarget(%q) unexpected error: %v", tc.raw, err)
			}
			if scheme != tc.wantScheme || addr != tc.wantAddr {
				t.Fatalf("got (%q, %q), want (%q, %q)", scheme, addr, tc.wantScheme, tc.wantAddr)
			}
		})
	}
}

func TestPingProxy_ReachableAndUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, cerr := ln.Accept()
		if cerr == nil {
			_ = conn.Close()
		}
	}()

	h := &Handlers{}
	resp := h.pingProxy(context.Background(), wireframe.Caller{}, PingProxyPayload{
		Proxy: "socks5h://" + addr,
	})
	if !resp.OK {
		_ = ln.Close()
		t.Fatalf("expected OK, got error: %s", resp.Error)
	}
	var got PingProxyResponse
	if err := resp.DecodeData(&got); err != nil {
		_ = ln.Close()
		t.Fatalf("decode: %v", err)
	}
	if got.Addr != addr || got.Scheme != "socks5h" || got.LatencyMS < 0 {
		_ = ln.Close()
		t.Fatalf("unexpected response: %+v", got)
	}

	_ = ln.Close()
	<-done

	resp = h.pingProxy(context.Background(), wireframe.Caller{}, PingProxyPayload{
		Proxy: "socks5h://" + addr,
	})
	if resp.OK {
		t.Fatalf("expected unreachable error after closing listener")
	}
}
