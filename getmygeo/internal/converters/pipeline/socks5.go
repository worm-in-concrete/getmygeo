package pipeline

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
)

const (
	socks5Version       = 0x05
	socks5AuthNone      = 0x00
	socks5AuthUserPass  = 0x02
	socks5AuthNoAccept  = 0xff
	socks5UserPassVer   = 0x01
	socks5CmdConnect    = 0x01
	socks5AtypIPv4      = 0x01
	socks5AtypDomain    = 0x03
	socks5AtypIPv6      = 0x04
	socks5ReplySuccess  = 0x00
	socks5MaxAuthField  = 255
	socks5MaxDomainName = 255
)

// newSOCKS5DialContext returns a DialContext function that tunnels TCP
// connections through the SOCKS5 proxy at proxyURL (RFC 1928 / RFC 1929).
// Both socks5:// and socks5h:// send hostnames to the proxy for remote DNS
// resolution when a domain target is given.
func newSOCKS5DialContext(proxyURL *url.URL, base *net.Dialer) (func(context.Context, string, string) (net.Conn, error), error) {
	proxyAddr := proxyURL.Host
	if _, _, err := net.SplitHostPort(proxyAddr); err != nil {
		proxyAddr = net.JoinHostPort(proxyAddr, "1080")
	}

	var user, pass string
	hasAuth := false
	if proxyURL.User != nil {
		hasAuth = true
		user = proxyURL.User.Username()
		pass, _ = proxyURL.User.Password()
		if len(user) > socks5MaxAuthField || len(pass) > socks5MaxAuthField {
			return nil, errors.New("socks5: username or password exceeds 255 bytes")
		}
	}

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch network {
		case "tcp", "tcp4", "tcp6":
		default:
			return nil, fmt.Errorf("socks5: unsupported network %q", network)
		}

		host, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("socks5: parse target %q: %w", addr, err)
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("socks5: invalid target port %q", portStr)
		}

		conn, err := base.DialContext(ctx, "tcp", proxyAddr)
		if err != nil {
			return nil, fmt.Errorf("socks5: dial proxy %s: %w", proxyAddr, err)
		}

		if dl, ok := ctx.Deadline(); ok {
			_ = conn.SetDeadline(dl)
		}
		// Ensure cancellation unblocks the handshake promptly.
		done := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				_ = conn.Close()
			case <-done:
			}
		}()
		defer func() {
			close(done)
			// Clear handshake deadline so net/http manages request timeouts.
			_ = conn.SetDeadline(netZeroTime)
		}()

		if err := socks5Handshake(conn, hasAuth, user, pass); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if err := socks5Connect(conn, host, uint16(port)); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	}, nil
}

func socks5Handshake(conn net.Conn, hasAuth bool, user, pass string) error {
	var greeting []byte
	if hasAuth {
		greeting = []byte{socks5Version, 2, socks5AuthNone, socks5AuthUserPass}
	} else {
		greeting = []byte{socks5Version, 1, socks5AuthNone}
	}
	if _, err := conn.Write(greeting); err != nil {
		return fmt.Errorf("socks5: write greeting: %w", err)
	}

	var resp [2]byte
	if _, err := io.ReadFull(conn, resp[:]); err != nil {
		return fmt.Errorf("socks5: read method reply: %w", err)
	}
	if resp[0] != socks5Version {
		return fmt.Errorf("socks5: unexpected version %d", resp[0])
	}

	switch resp[1] {
	case socks5AuthNone:
		return nil
	case socks5AuthUserPass:
		if !hasAuth {
			return errors.New("socks5: proxy requires username/password auth")
		}
		buf := make([]byte, 0, 3+len(user)+len(pass))
		buf = append(buf, socks5UserPassVer, byte(len(user)))
		buf = append(buf, user...)
		buf = append(buf, byte(len(pass)))
		buf = append(buf, pass...)
		if _, err := conn.Write(buf); err != nil {
			return fmt.Errorf("socks5: write auth: %w", err)
		}
		var authResp [2]byte
		if _, err := io.ReadFull(conn, authResp[:]); err != nil {
			return fmt.Errorf("socks5: read auth reply: %w", err)
		}
		if authResp[1] != 0x00 {
			return errors.New("socks5: authentication failed")
		}
		return nil
	case socks5AuthNoAccept:
		return errors.New("socks5: no acceptable authentication method")
	default:
		return fmt.Errorf("socks5: unsupported auth method %d", resp[1])
	}
}

func socks5Connect(conn net.Conn, host string, port uint16) error {
	req := make([]byte, 0, 7+len(host))
	req = append(req, socks5Version, socks5CmdConnect, 0x00)

	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			req = append(req, socks5AtypIPv4)
			req = append(req, ip4...)
		} else {
			req = append(req, socks5AtypIPv6)
			req = append(req, ip.To16()...)
		}
	} else {
		if len(host) > socks5MaxDomainName {
			return fmt.Errorf("socks5: domain name too long (%d bytes)", len(host))
		}
		req = append(req, socks5AtypDomain, byte(len(host)))
		req = append(req, host...)
	}

	var portBuf [2]byte
	binary.BigEndian.PutUint16(portBuf[:], port)
	req = append(req, portBuf[:]...)

	if _, err := conn.Write(req); err != nil {
		return fmt.Errorf("socks5: write connect: %w", err)
	}

	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return fmt.Errorf("socks5: read connect reply: %w", err)
	}
	if hdr[0] != socks5Version {
		return fmt.Errorf("socks5: unexpected reply version %d", hdr[0])
	}
	if hdr[1] != socks5ReplySuccess {
		return fmt.Errorf("socks5: connect rejected with code %d", hdr[1])
	}

	// Drain bound address and port.
	var discardLen int
	switch hdr[3] {
	case socks5AtypIPv4:
		discardLen = net.IPv4len + 2
	case socks5AtypIPv6:
		discardLen = net.IPv6len + 2
	case socks5AtypDomain:
		var l [1]byte
		if _, err := io.ReadFull(conn, l[:]); err != nil {
			return fmt.Errorf("socks5: read bound domain len: %w", err)
		}
		discardLen = int(l[0]) + 2
	default:
		return fmt.Errorf("socks5: unknown address type %d", hdr[3])
	}
	if _, err := io.CopyN(io.Discard, conn, int64(discardLen)); err != nil {
		return fmt.Errorf("socks5: drain bound addr: %w", err)
	}
	return nil
}
