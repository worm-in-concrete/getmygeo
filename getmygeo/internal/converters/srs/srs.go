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
//	0x02  domain          (LOUDS succinctSet: exact + suffix rules)
//	0x03  domain_keyword  (varbin []string)
//	0x04  domain_regex    (varbin []string)
//	0x06  ip_cidr         (IPSet v1: u8(1), u64be(count), [varbin(from), varbin(to)]...)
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
	"path/filepath"
	"sort"

	"getmygeo/internal/canonical"
	"getmygeo/internal/sandbox"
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
		fullDomains []string
		suffixes    []string
		keywords    []string
		regexps     []string
		cidrs       []netip.Prefix
		stats       canonical.Stats
	)

	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("srs line %d: %w", lineNum, err)
		}
		if !ok {
			return nil
		}
		switch cr.Kind {
		case canonical.KindFull:
			fullDomains = append(fullDomains, cr.Value)
			stats.Domains++
		case canonical.KindDomain:
			suffixes = append(suffixes, cr.Value)
			stats.Domains++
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

	var matcher *succinctSet
	if len(fullDomains) > 0 || len(suffixes) > 0 {
		matcher, err = buildDomainMatcher(fullDomains, suffixes, version == 1)
		if err != nil {
			return stats, err
		}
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
	bw := bufio.NewWriterSize(zw, 32*1024)

	if stats.Total == 0 {
		if err := writeBufUvarint(bw, 0); err != nil {
			_ = zw.Close()
			return stats, err
		}
	} else {
		if err := writeBufUvarint(bw, 1); err != nil {
			_ = zw.Close()
			return stats, err
		}
		if err := bw.WriteByte(ruleTypeDefault); err != nil {
			_ = zw.Close()
			return stats, err
		}
		if matcher != nil {
			if err := bw.WriteByte(ruleItemDomain); err != nil {
				_ = zw.Close()
				return stats, err
			}
			if err := matcher.writeTo(bw); err != nil {
				_ = zw.Close()
				return stats, err
			}
		}

		var tail bytes.Buffer
		if len(keywords) > 0 {
			tail.WriteByte(ruleItemDomainKeyword)
			writeStringSlice(&tail, keywords)
		}
		if len(regexps) > 0 {
			tail.WriteByte(ruleItemDomainRegex)
			writeStringSlice(&tail, regexps)
		}
		if len(ranges) > 0 {
			tail.WriteByte(ruleItemIPCIDR)
			writeIPSet(&tail, ranges)
		}
		tail.WriteByte(ruleItemFinal)
		tail.WriteByte(0) // invert = false
		if _, err := bw.Write(tail.Bytes()); err != nil {
			_ = zw.Close()
			return stats, fmt.Errorf("srs: zlib write: %w", err)
		}
	}

	if err := bw.Flush(); err != nil {
		_ = zw.Close()
		return stats, fmt.Errorf("srs: buffer flush: %w", err)
	}
	if err := zw.Close(); err != nil {
		return stats, fmt.Errorf("srs: zlib close: %w", err)
	}
	return stats, nil
}

type bucketWriter struct {
	path   string
	pw     *io.PipeWriter
	pr     *io.PipeReader
	bw     *bufio.Writer
	done   chan error
	count  uint64
	closed bool
}

// EncodeStream converts canonical plain-text rules from r into a sing-box
// .srs binary stream written to w using bounded RAM.
//
// Intermediate buckets (keywords, regexps, raw CIDRs, and coalesced IP
// ranges) live strictly inside wsDir under sandbox.Tmp and are removed
// before returning. CIDR sorting and aggregation reuse
// canonical.ProcessChunked with the caller's shared MemoryBudget.
func EncodeStream(
	sb *sandbox.Sandbox,
	wsDir string,
	r io.Reader,
	w io.Writer,
	version int,
	budget *canonical.MemoryBudget,
	chunkMemBytes int64,
	maxTmpBytes int64,
) (canonical.Stats, error) {
	if sb == nil || wsDir == "" {
		return canonical.Stats{}, fmt.Errorf("srs: stream encode requires sandbox and workspace dir")
	}
	if version == 0 {
		version = DefaultVersion
	}
	if version < 1 || version > 3 {
		return canonical.Stats{}, fmt.Errorf("srs: unsupported version %d (want 1..3)", version)
	}

	order := []string{"full", "domain", "keyword", "regexp", "cidr"}
	writers := make(map[string]*bucketWriter, len(order))
	closeAll := func(pipeErr error) {
		for _, key := range order {
			b, ok := writers[key]
			if !ok || b.closed {
				continue
			}
			b.closed = true
			_ = b.pw.CloseWithError(pipeErr)
			<-b.done
			_ = b.pr.Close()
		}
	}
	defer func() {
		closeAll(io.EOF)
		for _, key := range order {
			if b, ok := writers[key]; ok {
				_ = sb.Remove(sandbox.Tmp, b.path)
			}
		}
	}()

	getBucket := func(key string) *bucketWriter {
		if b, ok := writers[key]; ok {
			return b
		}
		path := filepath.Join(wsDir, "srs-"+key+".bucket")
		pr, pw := io.Pipe()
		done := make(chan error, 1)
		go func() {
			err := sb.WriteStream(sandbox.Tmp, path, pr)
			_ = pr.CloseWithError(err)
			done <- err
		}()
		b := &bucketWriter{
			path: path,
			pw:   pw,
			pr:   pr,
			bw:   bufio.NewWriterSize(pw, 16*1024),
			done: done,
		}
		writers[key] = b
		return b
	}

	var stats canonical.Stats
	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("srs line %d: %w", lineNum, err)
		}
		if !ok {
			return nil
		}
		var (
			key string
			val string
		)
		switch cr.Kind {
		case canonical.KindFull:
			key, val = "full", cr.Value
			stats.Domains++
		case canonical.KindDomain:
			key, val = "domain", cr.Value
			stats.Domains++
		case canonical.KindKeyword:
			key, val = "keyword", cr.Value
			stats.Domains++
		case canonical.KindRegexp:
			key, val = "regexp", cr.Value
			stats.Domains++
		case canonical.KindCIDR:
			key, val = "cidr", cr.Prefix.Masked().String()
		default:
			return nil
		}
		b := getBucket(key)
		if _, err := b.bw.WriteString(val); err != nil {
			return err
		}
		if err := b.bw.WriteByte('\n'); err != nil {
			return err
		}
		b.count++
		return nil
	})
	if err != nil {
		closeAll(err)
		return stats, err
	}

	for _, key := range order {
		b, ok := writers[key]
		if !ok {
			continue
		}
		b.closed = true
		ferr := b.bw.Flush()
		_ = b.pw.CloseWithError(ferr)
		werr := <-b.done
		_ = b.pr.Close()
		if ferr != nil {
			return stats, ferr
		}
		if werr != nil {
			return stats, werr
		}
	}

	var (
		rangesPath string
		rangeCount uint64
	)
	if cb, ok := writers["cidr"]; ok && cb.count > 0 {
		rangesPath = filepath.Join(wsDir, "srs-ranges.bucket")
		defer func() { _ = sb.Remove(sandbox.Tmp, rangesPath) }()

		var aggCount int
		var err error
		rangeCount, aggCount, err = buildCoalescedRangeBucket(sb, wsDir, cb.path, rangesPath, budget, chunkMemBytes, maxTmpBytes)
		if err != nil {
			return stats, err
		}
		stats.CIDRs = aggCount
	}
	stats.Total = stats.Domains + stats.CIDRs

	if _, err := w.Write([]byte{magicBytes[0], magicBytes[1], magicBytes[2], byte(version)}); err != nil {
		return stats, fmt.Errorf("srs: write header: %w", err)
	}

	zw, err := zlib.NewWriterLevel(w, zlib.BestCompression)
	if err != nil {
		return stats, fmt.Errorf("srs: zlib init: %w", err)
	}
	bw := bufio.NewWriterSize(zw, 32*1024)

	if stats.Total == 0 {
		if err := writeBufUvarint(bw, 0); err != nil {
			_ = zw.Close()
			return stats, err
		}
	} else {
		if err := writeBufUvarint(bw, 1); err != nil {
			_ = zw.Close()
			return stats, err
		}
		if err := bw.WriteByte(ruleTypeDefault); err != nil {
			_ = zw.Close()
			return stats, err
		}
		fullBucket, hasFull := writers["full"]
		domBucket, hasDom := writers["domain"]
		if (hasFull && fullBucket.count > 0) || (hasDom && domBucket.count > 0) {
			var fullList, domList []string
			if hasFull && fullBucket.count > 0 {
				var lerr error
				fullList, lerr = readBucketLines(sb, fullBucket.path)
				if lerr != nil {
					_ = zw.Close()
					return stats, lerr
				}
			}
			if hasDom && domBucket.count > 0 {
				var lerr error
				domList, lerr = readBucketLines(sb, domBucket.path)
				if lerr != nil {
					_ = zw.Close()
					return stats, lerr
				}
			}
			matcher, merr := buildDomainMatcher(fullList, domList, version == 1)
			fullList = nil
			domList = nil
			if merr != nil {
				_ = zw.Close()
				return stats, merr
			}
			if err := bw.WriteByte(ruleItemDomain); err != nil {
				_ = zw.Close()
				return stats, err
			}
			if err := matcher.writeTo(bw); err != nil {
				_ = zw.Close()
				return stats, err
			}
		}
		if b, ok := writers["keyword"]; ok && b.count > 0 {
			if err := bw.WriteByte(ruleItemDomainKeyword); err != nil {
				_ = zw.Close()
				return stats, err
			}
			if err := streamStringBucket(sb, b.path, b.count, bw); err != nil {
				_ = zw.Close()
				return stats, err
			}
		}
		if b, ok := writers["regexp"]; ok && b.count > 0 {
			if err := bw.WriteByte(ruleItemDomainRegex); err != nil {
				_ = zw.Close()
				return stats, err
			}
			if err := streamStringBucket(sb, b.path, b.count, bw); err != nil {
				_ = zw.Close()
				return stats, err
			}
		}
		if rangeCount > 0 {
			if err := bw.WriteByte(ruleItemIPCIDR); err != nil {
				_ = zw.Close()
				return stats, err
			}
			if err := bw.WriteByte(ipSetVersion); err != nil {
				_ = zw.Close()
				return stats, err
			}
			var cnt [8]byte
			binary.BigEndian.PutUint64(cnt[:], rangeCount)
			if _, err := bw.Write(cnt[:]); err != nil {
				_ = zw.Close()
				return stats, err
			}
			rrc, err := sb.Open(sandbox.Tmp, rangesPath)
			if err != nil {
				_ = zw.Close()
				return stats, err
			}
			_, copyErr := io.Copy(bw, rrc)
			_ = rrc.Close()
			if copyErr != nil {
				_ = zw.Close()
				return stats, copyErr
			}
		}
		if err := bw.WriteByte(ruleItemFinal); err != nil {
			_ = zw.Close()
			return stats, err
		}
		if err := bw.WriteByte(0); err != nil {
			_ = zw.Close()
			return stats, err
		}
	}

	if err := bw.Flush(); err != nil {
		_ = zw.Close()
		return stats, fmt.Errorf("srs: buffer flush: %w", err)
	}
	if err := zw.Close(); err != nil {
		return stats, fmt.Errorf("srs: zlib close: %w", err)
	}
	return stats, nil
}

// buildCoalescedRangeBucket sorts and aggregates cidrsPath via
// canonical.ProcessChunked and streams coalesced [from, to] pairs directly
// into rangesPath while holding at most one previous range in memory.
func buildCoalescedRangeBucket(
	sb *sandbox.Sandbox,
	wsDir string,
	cidrsPath string,
	rangesPath string,
	budget *canonical.MemoryBudget,
	chunkMemBytes int64,
	maxTmpBytes int64,
) (rangeCount uint64, aggCIDRs int, err error) {
	srcRC, err := sb.Open(sandbox.Tmp, cidrsPath)
	if err != nil {
		return 0, 0, err
	}
	defer srcRC.Close()

	sortPR, sortPW := io.Pipe()
	rangePR, rangePW := io.Pipe()

	type sortRes struct {
		stats canonical.Stats
		err   error
	}
	sortCh := make(chan sortRes, 1)
	go func() {
		st, serr := canonical.ProcessChunked([]io.Reader{srcRC}, sortPW, canonical.ChunkOptions{
			Sandbox:       sb,
			WorkDir:       wsDir,
			Budget:        budget,
			ChunkMemBytes: chunkMemBytes,
			MaxTmpBytes:   maxTmpBytes,
			Mode:          canonical.ModeIP,
			Aggregate:     true,
		})
		_ = sortPW.CloseWithError(serr)
		sortCh <- sortRes{stats: st, err: serr}
	}()

	type coalRes struct {
		count uint64
		err   error
	}
	coalCh := make(chan coalRes, 1)
	go func() {
		bw := bufio.NewWriterSize(rangePW, 32*1024)
		var (
			hasPrev bool
			prev    ipRange
			count   uint64
		)
		flushPrev := func() error {
			if !hasPrev {
				return nil
			}
			if err := writeBufBytes(bw, prev.from); err != nil {
				return err
			}
			if err := writeBufBytes(bw, prev.to); err != nil {
				return err
			}
			count++
			hasPrev = false
			return nil
		}
		cerr := canonical.ScanLines(sortPR, func(lineNum int, line string) error {
			cr, ok, perr := canonical.ParseLine(line)
			if perr != nil {
				return fmt.Errorf("srs sorted cidr line %d: %w", lineNum, perr)
			}
			if !ok || cr.Kind != canonical.KindCIDR {
				return nil
			}
			m := cr.Prefix.Masked()
			cur := ipRange{
				from: append([]byte(nil), m.Addr().AsSlice()...),
				to:   lastAddrBytes(m),
			}
			if hasPrev && len(prev.to) == len(cur.from) && bytes.Compare(cur.from, nextBytes(prev.to)) <= 0 {
				if bytes.Compare(cur.to, prev.to) > 0 {
					prev.to = cur.to
				}
				return nil
			}
			if hasPrev {
				if err := flushPrev(); err != nil {
					return err
				}
			}
			prev = cur
			hasPrev = true
			return nil
		})
		if cerr == nil {
			cerr = flushPrev()
		}
		if cerr == nil {
			cerr = bw.Flush()
		}
		_ = rangePW.CloseWithError(cerr)
		coalCh <- coalRes{count: count, err: cerr}
	}()

	writeErr := sb.WriteStream(sandbox.Tmp, rangesPath, rangePR)
	_ = rangePR.Close()
	cr := <-coalCh
	_ = sortPR.Close()
	sr := <-sortCh

	if writeErr != nil {
		return cr.count, sr.stats.CIDRs, writeErr
	}
	if cr.err != nil {
		return cr.count, sr.stats.CIDRs, cr.err
	}
	if sr.err != nil {
		return cr.count, sr.stats.CIDRs, sr.err
	}
	return cr.count, sr.stats.CIDRs, nil
}

func streamStringBucket(sb *sandbox.Sandbox, path string, count uint64, bw *bufio.Writer) error {
	if err := writeBufUvarint(bw, count); err != nil {
		return err
	}
	rc, err := sb.Open(sandbox.Tmp, path)
	if err != nil {
		return err
	}
	defer rc.Close()

	return canonical.ScanLines(rc, func(_ int, line string) error {
		if err := writeBufUvarint(bw, uint64(len(line))); err != nil {
			return err
		}
		_, err := bw.WriteString(line)
		return err
	})
}

func readBucketLines(sb *sandbox.Sandbox, path string) ([]string, error) {
	rc, err := sb.Open(sandbox.Tmp, path)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	var out []string
	err = canonical.ScanLines(rc, func(_ int, line string) error {
		if line != "" {
			out = append(out, line)
		}
		return nil
	})
	return out, err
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
				ss, err := readSuccinctSet(br)
				if err != nil {
					return version, stats, err
				}
				fullList, suffixList, err := ss.dump()
				if err != nil {
					return version, stats, err
				}
				for _, d := range fullList {
					if _, err := bw.WriteString("full:" + d + "\n"); err != nil {
						return version, stats, err
					}
					stats.Domains++
					stats.Total++
				}
				for _, d := range suffixList {
					if _, err := bw.WriteString("domain:" + d + "\n"); err != nil {
						return version, stats, err
					}
					stats.Domains++
					stats.Total++
				}
			case ruleItemDomainKeyword:
				if err := streamReadStringSlice(br, bw, "keyword:", &stats); err != nil {
					return version, stats, err
				}
			case ruleItemDomainRegex:
				if err := streamReadStringSlice(br, bw, "regexp:", &stats); err != nil {
					return version, stats, err
				}
			case ruleItemIPCIDR:
				if err := streamReadIPSet(br, bw, &stats); err != nil {
					return version, stats, err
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

func streamReadIPSet(br *bufio.Reader, bw *bufio.Writer, stats *canonical.Stats) error {
	ver, err := br.ReadByte()
	if err != nil {
		return fmt.Errorf("srs: read ipset version: %w", err)
	}
	if ver != ipSetVersion {
		return fmt.Errorf("srs: unsupported ipset version %d", ver)
	}
	var cnt [8]byte
	if _, err := io.ReadFull(br, cnt[:]); err != nil {
		return fmt.Errorf("srs: read ipset count: %w", err)
	}
	count := binary.BigEndian.Uint64(cnt[:])
	for i := uint64(0); i < count; i++ {
		from, err := readBytes(br)
		if err != nil {
			return fmt.Errorf("srs: read ipset from: %w", err)
		}
		to, err := readBytes(br)
		if err != nil {
			return fmt.Errorf("srs: read ipset to: %w", err)
		}
		prefixes, err := rangeToPrefixes(from, to)
		if err != nil {
			return err
		}
		for _, p := range prefixes {
			if _, err := bw.WriteString("cidr:" + p.String() + "\n"); err != nil {
				return err
			}
			stats.CIDRs++
			stats.Total++
		}
	}
	return nil
}

func writeUvarint(buf *bytes.Buffer, v uint64) {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], v)
	buf.Write(tmp[:n])
}

func writeBufUvarint(bw *bufio.Writer, v uint64) error {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], v)
	_, err := bw.Write(tmp[:n])
	return err
}

func writeBytes(buf *bytes.Buffer, b []byte) {
	writeUvarint(buf, uint64(len(b)))
	buf.Write(b)
}

func writeBufBytes(bw *bufio.Writer, b []byte) error {
	if err := writeBufUvarint(bw, uint64(len(b))); err != nil {
		return err
	}
	_, err := bw.Write(b)
	return err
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

func streamReadStringSlice(br *bufio.Reader, bw *bufio.Writer, prefix string, stats *canonical.Stats) error {
	count, err := binary.ReadUvarint(br)
	if err != nil {
		return err
	}
	if count > 1<<24 {
		return fmt.Errorf("srs: string slice count %d exceeds limit", count)
	}
	for i := uint64(0); i < count; i++ {
		b, err := readBytes(br)
		if err != nil {
			return err
		}
		if _, err := bw.WriteString(prefix); err != nil {
			return err
		}
		if _, err := bw.Write(b); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
		stats.Domains++
		stats.Total++
	}
	return nil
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
