package dat

import (
	"bufio"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
)

// HasGeositeDirectives reports whether a plain text source file uses
// v2fly domain-list-community include: directives or &affiliation markers
// that require the recursive parser rather than single-section streaming.
func HasGeositeDirectives(sb *sandbox.Sandbox, cat sandbox.Category, path string) (bool, error) {
	rc, err := sb.Open(cat, path)
	if err != nil {
		return false, err
	}
	defer rc.Close()

	br := bufio.NewReaderSize(rc, streamBufSize)
	for {
		raw, err := br.ReadString('\n')
		if len(raw) > 0 {
			line := stripGeositeComment(strings.TrimSpace(strings.TrimRight(raw, "\r\n")))
			line = strings.TrimSpace(line)
			if line != "" {
				fields := strings.Fields(line)
				if strings.HasPrefix(fields[0], "include:") {
					return true, nil
				}
				for _, tok := range fields[1:] {
					if strings.HasPrefix(tok, "&") {
						return true, nil
					}
				}
			}
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}

// EncodeGeoIPStream encodes plain/canonical CIDR lines from r into a
// single-section GeoIPList .dat file at outPath with O(1) memory.
//
// CIDR sub-messages are streamed first to a temporary payload file inside
// wsDir (sandbox.Tmp), allowing the enclosing GeoIP message length varint
// to be written before copying the payload straight into outPath.
func EncodeGeoIPStream(
	sb *sandbox.Sandbox,
	wsDir string,
	r io.Reader,
	outPath string,
	tag string,
	maxTmpBytes int64,
) (int, error) {
	if sb == nil {
		return 0, fmt.Errorf("dat stream: nil sandbox")
	}
	code := strings.ToUpper(strings.TrimSpace(tag))
	if code == "" {
		return 0, fmt.Errorf("dat stream: empty geoip tag")
	}

	secPath := filepath.Join(wsDir, "geoip-section.sec")
	defer func() { _ = sb.Remove(sandbox.Tmp, secPath) }()

	pr, pw := io.Pipe()
	type encRes struct {
		count int
		bytes int64
		err   error
	}
	resCh := make(chan encRes, 1)

	go func() {
		bw := bufio.NewWriterSize(pw, streamBufSize)
		br := bufio.NewReaderSize(r, streamBufSize)
		var (
			cidrBuf buf
			entry   buf
			count   int
			total   int64
			lineNum int
		)
		for {
			raw, rerr := br.ReadString('\n')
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
						err := fmt.Errorf("line %d: %w", lineNum, perr)
						_ = pw.CloseWithError(err)
						resCh <- encRes{count: count, bytes: total, err: err}
						return
					}
					ipBytes := c.IP
					if v4 := c.IP.To4(); v4 != nil {
						ipBytes = v4
					}
					cidrBuf.Reset()
					cidrBuf.bytesField(1, ipBytes)
					cidrBuf.uint32(2, c.Prefix)
					entry.Reset()
					entry.message(2, cidrBuf)
					n, werr := bw.Write(entry)
					total += int64(n)
					if maxTmpBytes > 0 && total > maxTmpBytes {
						err := fmt.Errorf("dat stream: section temp file exceeds max_tmp_mb (%d bytes)", maxTmpBytes)
						_ = pw.CloseWithError(err)
						resCh <- encRes{count: count, bytes: total, err: err}
						return
					}
					if werr != nil {
						_ = pw.CloseWithError(werr)
						resCh <- encRes{count: count, bytes: total, err: werr}
						return
					}
					count++
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				_ = pw.CloseWithError(rerr)
				resCh <- encRes{count: count, bytes: total, err: rerr}
				return
			}
		}
		err := bw.Flush()
		_ = pw.CloseWithError(err)
		resCh <- encRes{count: count, bytes: total, err: err}
	}()

	writeErr := sb.WriteStream(sandbox.Tmp, secPath, pr)
	_ = pr.Close()
	er := <-resCh
	if writeErr != nil {
		return er.count, writeErr
	}
	if er.err != nil {
		return er.count, er.err
	}
	if er.count == 0 {
		return 0, fmt.Errorf("no geoip entries for tag %q", code)
	}

	if err := writeWrappedSection(sb, secPath, outPath, code, er.bytes); err != nil {
		return er.count, err
	}
	logging.L.Info("dat: geoip streamed",
		"path", outPath,
		"tag", code,
		"cidrs", er.count,
		"payload_bytes", er.bytes)
	return er.count, nil
}

// EncodeGeositeStream encodes domain-list-community / canonical domain
// lines (without include:/&affiliation) from r into a single-section
// GeoSiteList .dat file at outPath with O(1) memory.
func EncodeGeositeStream(
	sb *sandbox.Sandbox,
	wsDir string,
	r io.Reader,
	outPath string,
	tag string,
	maxTmpBytes int64,
) (int, error) {
	if sb == nil {
		return 0, fmt.Errorf("dat stream: nil sandbox")
	}
	code := strings.ToUpper(strings.TrimSpace(tag))
	if code == "" {
		return 0, fmt.Errorf("dat stream: empty geosite tag")
	}

	secPath := filepath.Join(wsDir, "geosite-section.sec")
	defer func() { _ = sb.Remove(sandbox.Tmp, secPath) }()

	pr, pw := io.Pipe()
	type encRes struct {
		count int
		bytes int64
		err   error
	}
	resCh := make(chan encRes, 1)

	go func() {
		bw := bufio.NewWriterSize(pw, streamBufSize)
		br := bufio.NewReaderSize(r, streamBufSize)
		var (
			dom      buf
			attr     buf
			entry    buf
			attrKeys []string
			count    int
			total    int64
			lineNum  int
		)
		for {
			raw, rerr := br.ReadString('\n')
			if len(raw) > 0 {
				lineNum++
				line := stripGeositeComment(strings.TrimSpace(strings.TrimRight(raw, "\r\n")))
				line = strings.TrimSpace(line)
				if line != "" {
					fields := strings.Fields(line)
					rule, perr := parseDomainRule(fields[0], fields[1:])
					if perr != nil {
						err := fmt.Errorf("line %d: %w", lineNum, perr)
						_ = pw.CloseWithError(err)
						resCh <- encRes{count: count, bytes: total, err: err}
						return
					}
					dom.Reset()
					dom.enum(1, rule.Type)
					dom.stringField(2, rule.Value)
					if len(rule.Attrs) > 0 {
						attrKeys = attrKeys[:0]
						for key := range rule.Attrs {
							attrKeys = append(attrKeys, key)
						}
						sort.Strings(attrKeys)
						for _, key := range attrKeys {
							attr.Reset()
							attr.stringField(1, key)
							if rule.Attrs[key] {
								attr.varintField(2, 1)
							} else {
								attr.varintField(2, 0)
							}
							dom.message(3, attr)
						}
					}
					entry.Reset()
					entry.message(2, dom)
					n, werr := bw.Write(entry)
					total += int64(n)
					if maxTmpBytes > 0 && total > maxTmpBytes {
						err := fmt.Errorf("dat stream: section temp file exceeds max_tmp_mb (%d bytes)", maxTmpBytes)
						_ = pw.CloseWithError(err)
						resCh <- encRes{count: count, bytes: total, err: err}
						return
					}
					if werr != nil {
						_ = pw.CloseWithError(werr)
						resCh <- encRes{count: count, bytes: total, err: werr}
						return
					}
					count++
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				_ = pw.CloseWithError(rerr)
				resCh <- encRes{count: count, bytes: total, err: rerr}
				return
			}
		}
		err := bw.Flush()
		_ = pw.CloseWithError(err)
		resCh <- encRes{count: count, bytes: total, err: err}
	}()

	writeErr := sb.WriteStream(sandbox.Tmp, secPath, pr)
	_ = pr.Close()
	er := <-resCh
	if writeErr != nil {
		return er.count, writeErr
	}
	if er.err != nil {
		return er.count, er.err
	}

	if err := writeWrappedSection(sb, secPath, outPath, code, er.bytes); err != nil {
		return er.count, err
	}
	logging.L.Info("dat: geosite streamed",
		"path", outPath,
		"tag", code,
		"rules", er.count,
		"payload_bytes", er.bytes)
	return er.count, nil
}

// writeWrappedSection writes the protobuf envelope:
//
//	field 1 (len-delimited) -> [field 1: country_code] [pre-encoded entries from secPath]
func writeWrappedSection(
	sb *sandbox.Sandbox,
	secPath string,
	outPath string,
	code string,
	payloadBytes int64,
) error {
	var codeField buf
	codeField.stringField(1, code)

	var outerHeader buf
	outerHeader.key(1, 2)
	outerHeader.varint(uint64(len(codeField)) + uint64(payloadBytes))
	outerHeader = append(outerHeader, codeField...)

	secRC, err := sb.Open(sandbox.Tmp, secPath)
	if err != nil {
		return err
	}
	defer secRC.Close()

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		var cerr error
		if _, cerr = pw.Write(outerHeader); cerr == nil {
			_, cerr = io.Copy(pw, secRC)
		}
		_ = pw.CloseWithError(cerr)
		errCh <- cerr
	}()

	writeErr := sb.WriteStream(sandbox.Tmp, outPath, pr)
	_ = pr.Close()
	copyErr := <-errCh
	if writeErr != nil {
		return writeErr
	}
	return copyErr
}
