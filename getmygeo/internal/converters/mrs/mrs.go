// Package mrs implements Mihomo binary rule-set (.mrs v1) encoding and
// decoding using pure-Go Zstandard compression (github.com/klauspost/compress/zstd).
//
// Wire format (inside zstd stream):
//
//	[4 bytes]  magic "MRSv1" = {'M', 'R', 'S', 1}
//	[1 byte]   behavior: 0 = domain, 1 = ipcidr
//	[8 bytes]  count (int64 big-endian)
//	[8 bytes]  extra length (int64 big-endian) + extra bytes
//	[payload]  versioned DomainSet (v1) or IpCidrSet (v1)
//
// Mihomo's official .mrs format supports only "domain" and "ipcidr" behaviors;
// "classical" rule-sets must use output_type "mihomo" (YAML payload).
package mrs

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/klauspost/compress/zstd"

	"getmygeo/internal/canonical"
)

const (
	behaviorDomain byte = 0
	behaviorIPCIDR byte = 1

	maxMrsExtra int64 = 1 << 20 // 1 MiB safety cap on reserved extra field
)

var magicBytes = [4]byte{'M', 'R', 'S', 1}

// ErrUnsupported indicates a behavior not defined by Mihomo's .mrs format
// (such as "classical").
var ErrUnsupported = errors.New("mrs: only \"domain\" and \"ipcidr\" behaviors are supported by .mrs; use output_type \"mihomo\" for YAML rule-providers")

// ErrEmptyRules is returned when an .mrs encode input contains no matching rules.
var ErrEmptyRules = errors.New("mrs: empty rule set")

// Encode converts canonical plain-text rules from r into a Mihomo .mrs v1
// binary stream written to w. behavior may be "domain", "ipcidr", or ""
// (defaults to "domain").
func Encode(r io.Reader, w io.Writer, behavior string) (canonical.Stats, error) {
	b := strings.ToLower(strings.TrimSpace(behavior))
	switch b {
	case "", "domain":
		return encodeDomain(r, w)
	case "ipcidr":
		return encodeIPCIDR(r, w)
	case "classical":
		return canonical.Stats{}, ErrUnsupported
	default:
		return canonical.Stats{}, fmt.Errorf("mrs: invalid behavior %q (want domain or ipcidr)", behavior)
	}
}

func encodeDomain(r io.Reader, w io.Writer) (canonical.Stats, error) {
	var (
		exact  []string
		suffix []string
		stats  canonical.Stats
	)
	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("mrs line %d: %w", lineNum, err)
		}
		if !ok {
			return nil
		}
		switch cr.Kind {
		case canonical.KindFull:
			exact = append(exact, cr.Value)
			stats.Domains++
		case canonical.KindDomain:
			suffix = append(suffix, cr.Value)
			stats.Domains++
		}
		return nil
	})
	if err != nil {
		return stats, err
	}
	if stats.Domains == 0 {
		return stats, ErrEmptyRules
	}
	stats.Total = stats.Domains

	ds, err := buildDomainSet(exact, suffix)
	if err != nil {
		return stats, err
	}

	zw, err := zstd.NewWriter(w, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return stats, fmt.Errorf("mrs: zstd writer: %w", err)
	}
	if err := writeHeader(zw, behaviorDomain, int64(stats.Total)); err != nil {
		_ = zw.Close()
		return stats, err
	}
	if err := ds.writeBin(zw); err != nil {
		_ = zw.Close()
		return stats, fmt.Errorf("mrs: write domain_set: %w", err)
	}
	if err := zw.Close(); err != nil {
		return stats, fmt.Errorf("mrs: zstd close: %w", err)
	}
	return stats, nil
}

func encodeIPCIDR(r io.Reader, w io.Writer) (canonical.Stats, error) {
	var (
		ranges []ipRange
		stats  canonical.Stats
	)
	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("mrs line %d: %w", lineNum, err)
		}
		if !ok || cr.Kind != canonical.KindCIDR {
			return nil
		}
		ranges = append(ranges, prefixToRange(cr.Prefix))
		stats.CIDRs++
		return nil
	})
	if err != nil {
		return stats, err
	}
	if stats.CIDRs == 0 {
		return stats, ErrEmptyRules
	}
	ranges = mergeRanges(ranges)
	stats.CIDRs = len(ranges)
	stats.Total = len(ranges)

	zw, err := zstd.NewWriter(w, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return stats, fmt.Errorf("mrs: zstd writer: %w", err)
	}
	if err := writeHeader(zw, behaviorIPCIDR, int64(stats.Total)); err != nil {
		_ = zw.Close()
		return stats, err
	}
	if err := writeIPCIDRSetBin(zw, ranges); err != nil {
		_ = zw.Close()
		return stats, fmt.Errorf("mrs: write ipcidr_set: %w", err)
	}
	if err := zw.Close(); err != nil {
		return stats, fmt.Errorf("mrs: zstd close: %w", err)
	}
	return stats, nil
}

func writeHeader(w io.Writer, behavior byte, count int64) error {
	if _, err := w.Write(magicBytes[:]); err != nil {
		return err
	}
	if _, err := w.Write([]byte{behavior}); err != nil {
		return err
	}
	if err := binary.Write(w, binary.BigEndian, count); err != nil {
		return err
	}
	return binary.Write(w, binary.BigEndian, int64(0))
}

// Decode converts a Mihomo .mrs v1 binary stream from r into canonical
// plain-text lines written to w.
func Decode(r io.Reader, w io.Writer) (canonical.Stats, error) {
	zr, err := zstd.NewReader(r,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderLowmem(true),
	)
	if err != nil {
		return canonical.Stats{}, fmt.Errorf("mrs: zstd reader: %w", err)
	}
	defer zr.Close()

	var magic [4]byte
	if _, err := io.ReadFull(zr, magic[:]); err != nil {
		return canonical.Stats{}, fmt.Errorf("mrs: read magic: %w", err)
	}
	if magic != magicBytes {
		return canonical.Stats{}, errors.New("mrs: invalid magic bytes")
	}

	var behavior [1]byte
	if _, err := io.ReadFull(zr, behavior[:]); err != nil {
		return canonical.Stats{}, fmt.Errorf("mrs: read behavior: %w", err)
	}

	var count int64
	if err := binary.Read(zr, binary.BigEndian, &count); err != nil {
		return canonical.Stats{}, fmt.Errorf("mrs: read count: %w", err)
	}
	if count < 0 {
		return canonical.Stats{}, fmt.Errorf("mrs: invalid rule count %d", count)
	}

	var extraLen int64
	if err := binary.Read(zr, binary.BigEndian, &extraLen); err != nil {
		return canonical.Stats{}, fmt.Errorf("mrs: read extra length: %w", err)
	}
	if extraLen < 0 || extraLen > maxMrsExtra {
		return canonical.Stats{}, fmt.Errorf("mrs: invalid extra length %d", extraLen)
	}
	if extraLen > 0 {
		if _, err := io.CopyN(io.Discard, zr, extraLen); err != nil {
			return canonical.Stats{}, fmt.Errorf("mrs: skip extra: %w", err)
		}
	}

	bw := bufio.NewWriter(w)
	var stats canonical.Stats

	switch behavior[0] {
	case behaviorDomain:
		ds, err := readDomainSetBin(zr)
		if err != nil {
			return stats, err
		}
		fullList, suffixList, err := ds.dump()
		if err != nil {
			return stats, err
		}
		for _, d := range fullList {
			if _, err := fmt.Fprintf(bw, "full:%s\n", d); err != nil {
				return stats, err
			}
			stats.Domains++
		}
		for _, d := range suffixList {
			if _, err := fmt.Fprintf(bw, "domain:%s\n", d); err != nil {
				return stats, err
			}
			stats.Domains++
		}
		stats.Total = stats.Domains

	case behaviorIPCIDR:
		ranges, err := readIPCIDRSetBin(zr)
		if err != nil {
			return stats, err
		}
		for _, rg := range ranges {
			for _, p := range rangeToPrefixes(rg) {
				if _, err := fmt.Fprintf(bw, "cidr:%s\n", p.String()); err != nil {
					return stats, err
				}
				stats.CIDRs++
			}
		}
		stats.Total = stats.CIDRs

	default:
		return stats, fmt.Errorf("mrs: unsupported behavior byte %d", behavior[0])
	}

	if err := bw.Flush(); err != nil {
		return stats, err
	}
	return stats, nil
}
