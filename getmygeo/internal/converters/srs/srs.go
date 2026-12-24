// Package srs implements a pure-stdlib sing-box binary rule-set (.srs)
// codec following sing-box's binary wire format:
//
//	[3 bytes]  magic "SRS" (0x53, 0x52, 0x53)
//	[1 byte]   version (1..3)
//	[zlib]     uvarint(rule_count), followed by encoded headless rules
//
// Default rule (type 0x00) serializes items until ruleItemFinal (0xFF)
// followed by a 1-byte invert flag. Supported items:
//
//	0x03  domain_keyword  (varbin []string)
//	0x04  domain_regex    (varbin []string)
//	0x06  ip_cidr         (IPSet v1: u8(1), u64be(count), [varbin(from), varbin(to)]...)
//
// Exact/suffix domain rules (ruleItemDomain 0x02) use sagernet/sing's
// LOUDS succinctSet bitmap format and are not encoded here without an
// external reference matcher; Encode returns a clear error instructing
// callers to emit sing-box source JSON (output_type "json") for domain
// lists instead of producing incompatible binary output.
package srs

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"sort"
	"strings"

	"getmygeo/internal/canonical"
)

const (
	// DefaultVersion is emitted when callers pass version 0.
	DefaultVersion = 2

	magicBytes = "SRS"

	ruleTypeDefault byte = 0

	ruleItemDomain        byte = 2
	ruleItemDomainKeyword byte = 3
	ruleItemDomainRegex   byte = 4
	ruleItemIPCIDR        byte = 6
	ruleItemFinal         byte = 0xFF

	ipSetVersion byte = 1
)

// ErrSuccinctDomainUnsupported indicates that full/suffix domain rules
// require sagernet/sing's succinctSet bitmap encoding.
var ErrSuccinctDomainUnsupported = errors.New("srs: domain/full rules require succinct matcher encoding; use output_type \"json\" for sing-box domain lists")

type ipRange struct {
	from []byte // 4 bytes (IPv4) or 16 bytes (IPv6)
	to   []byte // same length as from
}

// Encode converts canonical plain-text rules from r into a sing-box .srs
// binary stream written to w.
func Encode(r io.Reader, w io.Writer, version int) (canonical.Stats, error) {
	if version == 0 {
		version = DefaultVersion
	}
	if version < 1 || version > 3 {
		return canonical.Stats{}, fmt.Errorf("srs: unsupported version %d (want 1..3)", version)
	}

	var (
		keywords []string
		regexps  []string
		cidrs    []netip.Prefix
		stats    canonical.Stats
	)

	err := scanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("srs line %d: %w", lineNum, err)
		}
		if !ok {
			return nil
		}
		switch cr.Kind {
		case canonical.KindDomain, canonical.KindFull:
			return ErrSuccinctDomainUnsupported
		case canonical.KindKeyword:
			keywords = append(keywords, cr.Value)
			stats.Domains++
		case canonical.KindRegexp:
			regexps = append(regexps, cr.Value)
			stats.Domains++
		case canonical.KindCIDR:
			cidrs = append(cidrs, cr.Prefix.Masked())
		}
		return nil
	})
	if err != nil {
		return stats, err
	}

	agg := canonical.AggregateCIDRs(cidrs)
	stats.CIDRs = len(agg)
	stats.Total = stats.Domains + stats.CIDRs
	ranges := prefixesToRanges(agg)

	if _, err := w.Write([]byte{magicBytes[0], magicBytes[1], magicBytes[2], byte(version)}); err != nil {
		return stats, fmt.Errorf("srs: write header: %w", err)
	}

	zw, err := zlib.NewWriterLevel(w, zlib.BestCompression)
	if err != nil {
		return stats, fmt.Errorf("srs: zlib init: %w", err)
	}

	var payload bytes.Buffer
	if stats.Total == 0 {
		writeUvarint(&payload, 0)
	} else {
		writeUvarint(&payload, 1)
		payload.WriteByte(ruleTypeDefault)

		if len(keywords) > 0 {
			payload.WriteByte(ruleItemDomainKeyword)
			writeStringSlice(&payload, keywords)
		}
		if len(regexps) > 0 {
			payload.WriteByte(ruleItemDomainRegex)
			writeStringSlice(&payload, regexps)
		}
		if len(ranges) > 0 {
			payload.WriteByte(ruleItemIPCIDR)
			writeIPSet(&payload, ranges)
		}

		payload.WriteByte(ruleItemFinal)
		payload.WriteByte(0) // invert = false
	}

	if _, err := zw.Write(payload.Bytes()); err != nil {
		_ = zw.Close()
		return stats, fmt.Errorf("srs: zlib write: %w", err)
	}
	if err := zw.Close(); err != nil {
		return stats, fmt.Errorf("srs: zlib close: %w", err)
	}
	return stats, nil
}

// Decode reads a sing-box .srs binary stream and writes canonical plain
// text rules to w. Returns format version and extracted record statistics.
func Decode(r io.Reader, w io.Writer) (int, canonical.Stats, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, canonical.Stats{}, fmt.Errorf("srs: read header: %w", err)
	}
	if string(hdr[:3]) != magicBytes {
		return 0, canonical.Stats{}, fmt.Errorf("srs: invalid magic %q", string(hdr[:3]))
	}
	version := int(hdr[3])
	if version < 1 || version > 4 {
		return version, canonical.Stats{}, fmt.Errorf("srs: unsupported version %d", version)
	}

	zr, err := zlib.NewReader(r)
	if err != nil {
		return version, canonical.Stats{}, fmt.Errorf("srs: zlib open: %w", err)
	}
	defer zr.Close()

	br := bufio.NewReaderSize(zr, 32*1024)
	bw := bufio.NewWriterSize(w, 32*1024)
	var stats canonical.Stats

	ruleCount, err := binary.ReadUvarint(br)
	if err != nil {
		return version, stats, fmt.Errorf("srs: read rule count: %w", err)
	}

	for i := uint64(0); i < ruleCount; i++ {
		ruleType, err := br.ReadByte()
		if err != nil {
			return version, stats, fmt.Errorf("srs: read rule type: %w", err)
		}
		if ruleType != ruleTypeDefault {
			return version, stats, fmt.Errorf("srs: unsupported rule type %d", ruleType)
		}

		for {
			item, err := br.ReadByte()
			if err != nil {
				return version, stats, fmt.Errorf("srs: read rule item: %w", err)
			}
			if item == ruleItemFinal {
				if _, err := br.ReadByte(); err != nil {
					return version, stats, fmt.Errorf("srs: read invert flag: %w", err)
				}
				break
			}
			switch item {
			case ruleItemDomain:
				return version, stats, ErrSuccinctDomainUnsupported
			case ruleItemDomainKeyword:
				vals, err := readStringSlice(br)
				if err != nil {
					return version, stats, err
				}
				for _, v := range vals {
					if _, err := bw.WriteString("keyword:" + v + "\n"); err != nil {
						return version, stats, err
					}
					stats.Domains++
					stats.Total++
				}
			case ruleItemDomainRegex:
				vals, err := readStringSlice(br)
				if err != nil {
					return version, stats, err
				}
				for _, v := range vals {
					if _, err := bw.WriteString("regexp:" + v + "\n"); err != nil {
						return version, stats, err
					}
					stats.Domains++
					stats.Total++
				}
			case ruleItemIPCIDR:
				ranges, err := readIPSet(br)
				if err != nil {
					return version, stats, err
				}
				for _, rg := range ranges {
					prefixes, err := rangeToPrefixes(rg.from, rg.to)
					if err != nil {
						return version, stats, err
					}
					for _, p := range prefixes {
						if _, err := bw.WriteString("cidr:" + p.String() + "\n"); err != nil {
							return version, stats, err
						}
						stats.CIDRs++
						stats.Total++
					}
				}
			default:
				return version, stats, fmt.Errorf("srs: unsupported rule item 0x%02x", item)
			}
		}
	}

	if err := bw.Flush(); err != nil {
		return version, stats, err
	}
	return version, stats, nil
}

func writeIPSet(buf *bytes.Buffer, ranges []ipRange) {
	buf.WriteByte(ipSetVersion)
	var cnt [8]byte
	binary.BigEndian.PutUint64(cnt[:], uint64(len(ranges)))
	buf.Write(cnt[:])
	for _, rg := range ranges {
		writeBytes(buf, rg.from)
		writeBytes(buf, rg.to)
	}
}

func readIPSet(br *bufio.Reader) ([]ipRange, error) {
	ver, err := br.ReadByte()
	if err != nil {
		return nil, fmt.Errorf("srs: read ipset version: %w", err)
	}
	if ver != ipSetVersion {
		return nil, fmt.Errorf("srs: unsupported ipset version %d", ver)
	}
	var cnt [8]byte
	if _, err := io.ReadFull(br, cnt[:]); err != nil {
		return nil, fmt.Errorf("srs: read ipset count: %w", err)
	}
	count := binary.BigEndian.Uint64(cnt[:])
	ranges := make([]ipRange, 0, min(count, 1<<20))
	for i := uint64(0); i < count; i++ {
		from, err := readBytes(br)
		if err != nil {
			return nil, fmt.Errorf("srs: read ipset from: %w", err)
		}
		to, err := readBytes(br)
		if err != nil {
			return nil, fmt.Errorf("srs: read ipset to: %w", err)
		}
		ranges = append(ranges, ipRange{from: from, to: to})
	}
	return ranges, nil
}

func writeUvarint(buf *bytes.Buffer, v uint64) {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], v)
	buf.Write(tmp[:n])
}

func writeBytes(buf *bytes.Buffer, b []byte) {
	writeUvarint(buf, uint64(len(b)))
	buf.Write(b)
}

func readBytes(br *bufio.Reader) ([]byte, error) {
	n, err := binary.ReadUvarint(br)
	if err != nil {
		return nil, err
	}
	if n > 64<<20 {
		return nil, fmt.Errorf("srs: varbin length %d exceeds limit", n)
	}
	out := make([]byte, n)
	if _, err := io.ReadFull(br, out); err != nil {
		return nil, err
	}
	return out, nil
}

func writeStringSlice(buf *bytes.Buffer, vals []string) {
	writeUvarint(buf, uint64(len(vals)))
	for _, s := range vals {
		writeUvarint(buf, uint64(len(s)))
		buf.WriteString(s)
	}
}

func readStringSlice(br *bufio.Reader) ([]string, error) {
	count, err := binary.ReadUvarint(br)
	if err != nil {
		return nil, err
	}
	if count > 1<<24 {
		return nil, fmt.Errorf("srs: string slice count %d exceeds limit", count)
	}
	out := make([]string, 0, min(count, 1024))
	for i := uint64(0); i < count; i++ {
		b, err := readBytes(br)
		if err != nil {
			return nil, err
		}
		out = append(out, string(b))
	}
	return out, nil
}

func prefixesToRanges(prefixes []netip.Prefix) []ipRange {
	if len(prefixes) == 0 {
		return nil
	}
	ranges := make([]ipRange, 0, len(prefixes))
	for _, p := range prefixes {
		m := p.Masked()
		from := append([]byte(nil), m.Addr().AsSlice()...)
		to := lastAddrBytes(m)
		ranges = append(ranges, ipRange{from: from, to: to})
	}
	sort.Slice(ranges, func(i, j int) bool {
		if len(ranges[i].from) != len(ranges[j].from) {
			return len(ranges[i].from) < len(ranges[j].from)
		}
		return bytes.Compare(ranges[i].from, ranges[j].from) < 0
	})

	// Coalesce adjacent or overlapping ranges of the same address family.
	out := make([]ipRange, 0, len(ranges))
	for _, cur := range ranges {
		if len(out) > 0 && len(out[len(out)-1].to) == len(cur.from) {
			prev := &out[len(out)-1]
			if bytes.Compare(cur.from, nextBytes(prev.to)) <= 0 {
				if bytes.Compare(cur.to, prev.to) > 0 {
					prev.to = cur.to
				}
				continue
			}
		}
		out = append(out, cur)
	}
	return out
}

func lastAddrBytes(p netip.Prefix) []byte {
	b := append([]byte(nil), p.Addr().AsSlice()...)
	bits := p.Bits()
	totalBits := len(b) * 8
	for i := bits; i < totalBits; i++ {
		b[i/8] |= 1 << uint(7-(i%8))
	}
	return b
}

func nextBytes(in []byte) []byte {
	out := append([]byte(nil), in...)
	for i := len(out) - 1; i >= 0; i-- {
		out[i]++
		if out[i] != 0 {
			return out
		}
	}
	// Overflow sentinel: return max value unchanged.
	return append([]byte(nil), in...)
}

func rangeToPrefixes(from, to []byte) ([]netip.Prefix, error) {
	if len(from) != len(to) || (len(from) != 4 && len(from) != 16) {
		return nil, fmt.Errorf("srs: invalid IP range length %d..%d", len(from), len(to))
	}
	cur := append([]byte(nil), from...)
	var out []netip.Prefix
	maxBits := len(cur) * 8

	for bytes.Compare(cur, to) <= 0 {
		addr, ok := netip.AddrFromSlice(cur)
		if !ok {
			return nil, fmt.Errorf("srs: invalid IP bytes")
		}
		// Pick the largest aligned prefix starting at cur that stays <= to.
		bits := maxBits
		for bits > 0 {
			cand := netip.PrefixFrom(addr, bits-1).Masked()
			if !bytes.Equal(cand.Addr().AsSlice(), cur) {
				break
			}
			end := lastAddrBytes(cand)
			if bytes.Compare(end, to) > 0 {
				break
			}
			bits--
		}
		p := netip.PrefixFrom(addr, bits).Masked()
		out = append(out, p)
		end := lastAddrBytes(p)
		if bytes.Equal(end, to) {
			break
		}
		next := nextBytes(end)
		if bytes.Compare(next, end) <= 0 {
			break
		}
		cur = next
	}
	return out, nil
}

func scanLines(r io.Reader, fn func(lineNum int, line string) error) error {
	br := bufio.NewReaderSize(r, 32*1024)
	lineNum := 0
	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			lineNum++
			line = strings.TrimRight(line, "\r\n")
			if cbErr := fn(lineNum, line); cbErr != nil {
				return cbErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
