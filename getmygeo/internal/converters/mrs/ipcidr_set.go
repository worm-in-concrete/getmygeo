package mrs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math/bits"
	"net/netip"
	"sort"
)

const (
	ipCIDRSetVersion byte  = 1
	maxMrsRanges     int64 = 1 << 22 // ~128 MiB uncompressed limit
)

var (
	allFF16 = [16]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
	v4Min16 = [16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0, 0, 0}
	v4Max16 = [16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
)

// ipRange stores a closed [from, to] IP range in 16-byte As16() form
// (IPv4 addresses are stored as IPv4-mapped IPv6 ::ffff:a.b.c.d),
// matching Mihomo's component/cidr/ipcidr_set_bin.go wire format.
type ipRange struct {
	from [16]byte
	to   [16]byte
}

func prefixToRange(p netip.Prefix) ipRange {
	p = p.Masked()
	addr := p.Addr()
	if addr.Is4In6() {
		addr = addr.Unmap()
		p = netip.PrefixFrom(addr, p.Bits()-96).Masked()
	}
	from := addr.As16()
	b := p.Bits()
	if addr.Is4() {
		b += 96
	}
	to := setHostBits16(from, b)
	return ipRange{from: from, to: to}
}

func mergeRanges(ranges []ipRange) []ipRange {
	if len(ranges) <= 1 {
		return ranges
	}
	sort.Slice(ranges, func(i, j int) bool {
		if c := bytes.Compare(ranges[i].from[:], ranges[j].from[:]); c != 0 {
			return c < 0
		}
		return bytes.Compare(ranges[i].to[:], ranges[j].to[:]) < 0
	})
	out := ranges[:1]
	for _, r := range ranges[1:] {
		last := &out[len(out)-1]
		next := addOne16(last.to)
		if last.to == allFF16 || bytes.Compare(r.from[:], next[:]) <= 0 {
			if bytes.Compare(r.to[:], last.to[:]) > 0 {
				last.to = r.to
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

func writeIPCIDRSetBin(w io.Writer, ranges []ipRange) error {
	if _, err := w.Write([]byte{ipCIDRSetVersion}); err != nil {
		return err
	}
	if err := binary.Write(w, binary.BigEndian, int64(len(ranges))); err != nil {
		return err
	}
	for _, r := range ranges {
		if _, err := w.Write(r.from[:]); err != nil {
			return err
		}
		if _, err := w.Write(r.to[:]); err != nil {
			return err
		}
	}
	return nil
}

func readIPCIDRSetBin(r io.Reader) ([]ipRange, error) {
	var ver [1]byte
	if _, err := io.ReadFull(r, ver[:]); err != nil {
		return nil, fmt.Errorf("mrs: read ipcidr_set version: %w", err)
	}
	if ver[0] != ipCIDRSetVersion {
		return nil, fmt.Errorf("mrs: unsupported ipcidr_set version %d", ver[0])
	}
	var length int64
	if err := binary.Read(r, binary.BigEndian, &length); err != nil {
		return nil, fmt.Errorf("mrs: read ipcidr_set length: %w", err)
	}
	if length < 1 || length > maxMrsRanges {
		return nil, fmt.Errorf("mrs: invalid ipcidr_set length %d", length)
	}
	out := make([]ipRange, length)
	for i := range out {
		if _, err := io.ReadFull(r, out[i].from[:]); err != nil {
			return nil, fmt.Errorf("mrs: read ipcidr_set range[%d].from: %w", i, err)
		}
		if _, err := io.ReadFull(r, out[i].to[:]); err != nil {
			return nil, fmt.Errorf("mrs: read ipcidr_set range[%d].to: %w", i, err)
		}
		if bytes.Compare(out[i].from[:], out[i].to[:]) > 0 {
			return nil, fmt.Errorf("mrs: inverted ipcidr_set range[%d]", i)
		}
	}
	return out, nil
}

func rangeToPrefixes(r ipRange) []netip.Prefix {
	// Split cleanly around the IPv4-mapped IPv6 block so IPv4 CIDRs emit
	// as standard IPv4 prefixes and IPv6 CIDRs stay IPv6.
	var parts []ipRange
	cur := r
	if bytes.Compare(cur.from[:], v4Min16[:]) < 0 && bytes.Compare(cur.to[:], v4Min16[:]) >= 0 {
		parts = append(parts, ipRange{from: cur.from, to: subOne16(v4Min16)})
		cur.from = v4Min16
	}
	if bytes.Compare(cur.from[:], v4Max16[:]) <= 0 && bytes.Compare(cur.to[:], v4Max16[:]) > 0 {
		parts = append(parts, ipRange{from: cur.from, to: v4Max16})
		cur.from = addOne16(v4Max16)
	}
	parts = append(parts, cur)

	var out []netip.Prefix
	for _, p := range parts {
		if isV4Mapped16(p.from) && isV4Mapped16(p.to) {
			fromV4 := binary.BigEndian.Uint32(p.from[12:16])
			toV4 := binary.BigEndian.Uint32(p.to[12:16])
			out = append(out, rangeToPrefixesV4(fromV4, toV4)...)
		} else {
			out = append(out, rangeToPrefixesV6(p.from, p.to)...)
		}
	}
	return out
}

func rangeToPrefixesV4(from, to uint32) []netip.Prefix {
	var out []netip.Prefix
	cur := from
	for {
		tz := bits.TrailingZeros32(cur)
		if cur == 0 {
			tz = 32
		}
		prefixLen := 32 - tz
		for prefixLen < 32 {
			end := cur | (^uint32(0) >> uint(prefixLen))
			if end <= to {
				break
			}
			prefixLen++
		}
		var b4 [4]byte
		binary.BigEndian.PutUint32(b4[:], cur)
		out = append(out, netip.PrefixFrom(netip.AddrFrom4(b4), prefixLen))
		end := cur | (^uint32(0) >> uint(prefixLen))
		if prefixLen == 0 {
			end = ^uint32(0)
		}
		if end == to {
			break
		}
		cur = end + 1
	}
	return out
}

func rangeToPrefixesV6(from, to [16]byte) []netip.Prefix {
	var out []netip.Prefix
	cur := from
	for {
		tz := trailingZeros16(cur)
		prefixLen := 128 - tz
		for prefixLen < 128 {
			end := setHostBits16(cur, prefixLen)
			if bytes.Compare(end[:], to[:]) <= 0 {
				break
			}
			prefixLen++
		}
		out = append(out, netip.PrefixFrom(netip.AddrFrom16(cur), prefixLen))
		end := setHostBits16(cur, prefixLen)
		if end == to {
			break
		}
		cur = addOne16(end)
	}
	return out
}

func isV4Mapped16(a [16]byte) bool {
	return bytes.Equal(a[:10], v4Min16[:10]) && a[10] == 0xff && a[11] == 0xff
}

func setHostBits16(a [16]byte, prefixLen int) [16]byte {
	out := a
	if prefixLen >= 128 {
		return out
	}
	if prefixLen <= 0 {
		return allFF16
	}
	byteIdx := prefixLen >> 3
	bitIdx := uint(prefixLen & 7)
	if bitIdx != 0 {
		out[byteIdx] |= byte(0xff >> bitIdx)
		byteIdx++
	}
	for i := byteIdx; i < 16; i++ {
		out[i] = 0xff
	}
	return out
}

func trailingZeros16(a [16]byte) int {
	tz := 0
	for i := 15; i >= 0; i-- {
		if a[i] == 0 {
			tz += 8
			continue
		}
		tz += bits.TrailingZeros8(a[i])
		break
	}
	return tz
}

func addOne16(a [16]byte) [16]byte {
	out := a
	for i := 15; i >= 0; i-- {
		out[i]++
		if out[i] != 0 {
			break
		}
	}
	return out
}

func subOne16(a [16]byte) [16]byte {
	out := a
	for i := 15; i >= 0; i-- {
		out[i]--
		if out[i] != 0xff {
			break
		}
	}
	return out
}
