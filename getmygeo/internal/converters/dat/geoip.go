package dat

import (
	"fmt"
	"net"
	"strings"
)

// CIDR is one IP block. The IP slice is normalized: 4 bytes for
// IPv4, 16 bytes for IPv6. This matters for both deduplication and
// wire-format correctness — v2ray expects a 4-byte slice for IPv4,
// and a 16-byte slice for IPv6, with no ambiguity.
type CIDR struct {
	IP     net.IP
	Prefix uint32
}

// parseCIDR normalizes an address or address/prefix string (with an
// optional canonical "cidr:" prefix). IPv4 is always stored as 4 bytes,
// IPv6 as 16.
func parseCIDR(s string) (CIDR, error) {
	s = strings.TrimPrefix(s, "cidr:")
	s = strings.TrimSpace(s)
	if strings.Contains(s, "/") {
		_, network, err := net.ParseCIDR(s)
		if err != nil {
			return CIDR{}, err
		}
		ones, _ := network.Mask.Size()
		if v4 := network.IP.To4(); v4 != nil {
			return CIDR{IP: v4, Prefix: uint32(ones)}, nil
		}
		return CIDR{IP: network.IP.To16(), Prefix: uint32(ones)}, nil
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return CIDR{}, fmt.Errorf("invalid IP %q", s)
	}
	if v4 := ip.To4(); v4 != nil {
		return CIDR{IP: v4, Prefix: 32}, nil
	}
	return CIDR{IP: ip.To16(), Prefix: 128}, nil
}

func varintLen(v uint64) int {
	n := 1
	for v >= 0x80 {
		v >>= 7
		n++
	}
	return n
}

// decodeCIDR reads one CIDR message body.
func decodeCIDR(data []byte) (CIDR, error) {
	rc := &reader{data: data}
	var ip []byte
	var prefix uint32
	for rc.hasMore() {
		f, wt, err := rc.key()
		if err != nil {
			return CIDR{}, err
		}
		switch {
		case f == 1 && wt == 2:
			ip, err = rc.bytes()
			if err != nil {
				return CIDR{}, err
			}
		case f == 2 && wt == 0:
			v, err := rc.varint()
			if err != nil {
				return CIDR{}, err
			}
			prefix = uint32(v)
		default:
			if err := rc.skip(wt); err != nil {
				return CIDR{}, err
			}
		}
	}
	return CIDR{IP: ip, Prefix: prefix}, nil
}
