package dat

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"

	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
)

// CIDR is one IP block. The IP slice is normalized: 4 bytes for
// IPv4, 16 bytes for IPv6. This matters for both deduplication and
// wire-format correctness — v2ray expects a 4-byte slice for IPv4,
// and a 16-byte slice for IPv6, with no ambiguity.
type CIDR struct {
	IP     net.IP
	Prefix uint32
}

// GeoIPSections maps a tag (uppercase) to the list of CIDRs that
// belong to it.
type GeoIPSections map[string][]CIDR

// ParseGeoIPText reads a plain-text source of IPs and CIDRs through
// the sandbox and returns a single section keyed by the uppercased
// tag.
//
// Reading goes through the sandbox: a file outside the allowed
// roots is rejected before it can be opened. The caller chooses the
// category — pipeline passes Tmp because the source was staged
// there; other callers pass whatever category their file lives in.
//
// The parser is line-oriented and streaming: the file is scanned
// line by line, never loaded whole. Blank lines and comments
// (anything after '#') are ignored. Any parse failure aborts with
// a line number so the operator can find the offending entry.
//
// Adjacent and nested CIDRs are not merged. The reference
// implementation in v2fly does not merge them either, and merging
// would change the resulting file's bytes in ways that tests
// against upstream would notice.
func ParseGeoIPText(
	sb *sandbox.Sandbox,
	cat sandbox.Category,
	path, tag string,
) (GeoIPSections, error) {
	logging.L.Debug("dat: parsing geoip text",
		"path", path, "tag", tag, "category", cat.String())

	f, err := sb.Open(cat, path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var cidrs []CIDR
	br := bufio.NewReaderSize(f, 32*1024)
	lineNum := 0

	for {
		raw, err := br.ReadString('\n')
		if len(raw) > 0 {
			lineNum++
			line := strings.TrimRight(raw, "\r\n")
			if idx := strings.IndexByte(line, '#'); idx >= 0 {
				line = line[:idx]
			}
			line = strings.TrimSpace(line)
			if line != "" {
				c, perr := parseCIDR(line)
				if perr != nil {
					return nil, fmt.Errorf("line %d: %w", lineNum, perr)
				}
				cidrs = append(cidrs, c)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read error: %w", err)
		}
	}

	sort.Slice(cidrs, func(i, j int) bool {
		if c := bytes.Compare(cidrs[i].IP, cidrs[j].IP); c != 0 {
			return c < 0
		}
		return cidrs[i].Prefix < cidrs[j].Prefix
	})
	cidrs = dedupCIDR(cidrs)

	logging.L.Info("dat: geoip text parsed",
		"path", path, "tag", tag,
		"cidrs", len(cidrs), "lines", lineNum)

	return GeoIPSections{strings.ToUpper(tag): cidrs}, nil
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

// dedupCIDR removes exact duplicates (same IP and same prefix).
// The input must be sorted; the caller is responsible.
func dedupCIDR(in []CIDR) []CIDR {
	if len(in) < 2 {
		return in
	}
	out := make([]CIDR, 0, len(in))
	out = append(out, in[0])
	for i := 1; i < len(in); i++ {
		prev := out[len(out)-1]
		if prev.Prefix == in[i].Prefix && bytes.Equal(prev.IP, in[i].IP) {
			continue
		}
		out = append(out, in[i])
	}
	return out
}

// EncodeGeoIPFile writes sections in the GeoIPList wire format.
//
// Sections are emitted in sorted order so that two runs of the same
// input produce byte-identical output. Within a section, CIDRs
// preserve the order given by the caller: ParseGeoIPText already
// sorts, and re-sorting here would hide a caller's deliberate
// order.
//
// The write goes through the sandbox, so the caller can only
// produce files inside the Tmp category. This is intentional:
// encoding is a pipeline-internal step, and the final file reaches
// its deployment location through a separate, audited step.
func EncodeGeoIPFile(sections GeoIPSections, outPath string, sb *sandbox.Sandbox) error {
	codes := make([]string, 0, len(sections))
	total := 0
	for c, list := range sections {
		codes = append(codes, c)
		total += len(list)
	}
	sort.Strings(codes)

	pr, pw := io.Pipe()
	type encRes struct {
		bytes int64
		err   error
	}
	resCh := make(chan encRes, 1)

	go func() {
		bw := bufio.NewWriterSize(pw, streamBufSize)
		var (
			header  buf
			cidrBuf buf
			entry   buf
			written int64
		)
		writeChunk := func(p []byte) error {
			n, werr := bw.Write(p)
			written += int64(n)
			return werr
		}

		for _, code := range codes {
			cidrs := sections[code]

			// Pass 1: compute exact encoded GeoIP section length.
			header.Reset()
			header.stringField(1, code)
			secLen := uint64(len(header))
			for _, c := range cidrs {
				ipBytes := c.IP
				if v4 := c.IP.To4(); v4 != nil {
					ipBytes = v4
				}
				cidrBuf.Reset()
				cidrBuf.bytesField(1, ipBytes)
				cidrBuf.uint32(2, c.Prefix)
				secLen += uint64(1 + varintLen(uint64(len(cidrBuf))) + len(cidrBuf))
			}

			// Write outer field 1 key + length + country_code.
			entry.Reset()
			entry.key(1, 2)
			entry.varint(secLen)
			entry = append(entry, header...)
			if werr := writeChunk(entry); werr != nil {
				_ = pw.CloseWithError(werr)
				resCh <- encRes{bytes: written, err: werr}
				return
			}

			// Pass 2: stream each CIDR sub-message.
			for _, c := range cidrs {
				ipBytes := c.IP
				if v4 := c.IP.To4(); v4 != nil {
					ipBytes = v4
				}
				cidrBuf.Reset()
				cidrBuf.bytesField(1, ipBytes)
				cidrBuf.uint32(2, c.Prefix)
				entry.Reset()
				entry.message(2, cidrBuf)
				if werr := writeChunk(entry); werr != nil {
					_ = pw.CloseWithError(werr)
					resCh <- encRes{bytes: written, err: werr}
					return
				}
			}
		}

		err := bw.Flush()
		_ = pw.CloseWithError(err)
		resCh <- encRes{bytes: written, err: err}
	}()

	writeErr := sb.WriteStream(sandbox.Tmp, outPath, pr)
	_ = pr.Close()
	er := <-resCh
	if writeErr != nil {
		return writeErr
	}
	if er.err != nil {
		return er.err
	}

	logging.L.Info("dat: geoip encoded",
		"path", outPath,
		"sections", len(sections),
		"cidrs", total,
		"bytes", er.bytes)
	return nil
}

func varintLen(v uint64) int {
	n := 1
	for v >= 0x80 {
		v >>= 7
		n++
	}
	return n
}

// DecodeGeoIPFile parses a GeoIPList wire file from a byte slice.
//
// The function knows nothing about files, sandboxes, or paths: it
// turns bytes into a structured map, nothing more. Where the bytes
// came from — a sandboxed read, an HTTP body, a test fixture — is
// the caller's concern.
//
// This split keeps the decoder testable without any infrastructure
// and keeps sandbox policy in exactly one place: wherever the read
// happens.
func DecodeGeoIPFile(data []byte) (GeoIPSections, error) {
	sections := GeoIPSections{}
	r := &reader{data: data}

	for r.hasMore() {
		field, wireType, err := r.key()
		if err != nil {
			return nil, fmt.Errorf("key: %w", err)
		}
		if field != 1 || wireType != 2 {
			if err := r.skip(wireType); err != nil {
				return nil, err
			}
			continue
		}

		geoBytes, err := r.bytes()
		if err != nil {
			return nil, err
		}

		var code string
		var cidrs []CIDR
		gr := &reader{data: geoBytes}

		for gr.hasMore() {
			f, wt, err := gr.key()
			if err != nil {
				return nil, err
			}
			switch {
			case f == 1 && wt == 2:
				code, err = gr.string()
				if err != nil {
					return nil, err
				}
			case f == 2 && wt == 2:
				cidrBytes, err := gr.bytes()
				if err != nil {
					return nil, err
				}
				c, err := decodeCIDR(cidrBytes)
				if err != nil {
					return nil, err
				}
				cidrs = append(cidrs, c)
			default:
				if err := gr.skip(wt); err != nil {
					return nil, err
				}
			}
		}

		if code == "" {
			return nil, fmt.Errorf("GeoIP without country_code")
		}
		sections[code] = cidrs
	}

	logging.L.Debug("dat: geoip decoded",
		"bytes", len(data),
		"sections", len(sections))
	return sections, nil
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

// WriteGeoIPPlain writes one decoded section as plain text: one
// CIDR per line, no trailing comments, no header.
//
// The section is looked up by tag (case-insensitive). A missing
// tag is an error: the caller asked for a specific section, and
// silently producing an empty file would be worse than failing.
//
// The write goes through the sandbox, so the output stays inside
// the Tmp category. Moving the file to its final location is a
// separate step performed by the pipeline.
func WriteGeoIPPlain(sections GeoIPSections, outPath, tag string, sb *sandbox.Sandbox) error {
	cidrs, ok := sections[strings.ToUpper(tag)]
	if !ok {
		return fmt.Errorf("tag %q not found in .dat", tag)
	}

	var b bytes.Buffer
	b.Grow(len(cidrs) * 24) // rough estimate: "xxx.xxx.xxx.xxx/NN\n"
	for _, c := range cidrs {
		fmt.Fprintf(&b, "%s/%d\n", c.IP, c.Prefix)
	}

	if err := sb.WriteFile(sandbox.Tmp, outPath, b.Bytes()); err != nil {
		return err
	}

	logging.L.Info("dat: geoip plain written",
		"path", outPath,
		"tag", tag,
		"cidrs", len(cidrs),
		"bytes", b.Len())
	return nil
}
