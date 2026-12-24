package dat

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"

	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
)

// IndexVersion is bumped when the JSON layout of .idx files changes.
const IndexVersion = 1

// streamBufSize bounds the memory used by streaming protobuf reads.
const streamBufSize = 32 * 1024

// SectionIndex records the byte range and record count of one GeoIP or
// GeoSite message payload inside a .dat file.
type SectionIndex struct {
	Tag    string `json:"tag"`
	Offset int64  `json:"offset"` // byte offset of the entry message payload
	Length int64  `json:"length"` // byte length of the entry message payload
	Count  int    `json:"count"`  // number of CIDR or Domain entries
}

// Index is a compact metadata map of sections in a .dat file. It is
// stored in sandbox.Tmp during intermediate pipeline steps and as a
// persistent sidecar in sandbox.State only for user-initiated list.inspect
// queries.
type Index struct {
	Version      int            `json:"version"`
	Format       string         `json:"format"` // "geoip" | "geosite"
	SourceSize   int64          `json:"source_size"`
	SourceMtime  int64          `json:"source_mtime"`
	SourceSHA256 string         `json:"source_sha256,omitempty"`
	Sections     []SectionIndex `json:"sections"`
}

// Tags returns sorted unique uppercase section tags recorded in idx.
func (idx *Index) Tags() []string {
	if idx == nil || len(idx.Sections) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(idx.Sections))
	out := make([]string, 0, len(idx.Sections))
	for _, s := range idx.Sections {
		tag := strings.ToUpper(s.Tag)
		if tag == "" {
			continue
		}
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}

// FindSections returns all section entries matching tag (case-insensitive).
func (idx *Index) FindSections(tag string) []SectionIndex {
	if idx == nil {
		return nil
	}
	want := strings.ToUpper(tag)
	var out []SectionIndex
	for _, s := range idx.Sections {
		if strings.ToUpper(s.Tag) == want {
			out = append(out, s)
		}
	}
	return out
}

// ValidFor reports whether idx matches the expected source metadata.
func (idx *Index) ValidFor(format string, size, mtime int64, sha256Hex string) bool {
	if idx == nil || idx.Version != IndexVersion || idx.Format != format {
		return false
	}
	if idx.SourceSize != size {
		return false
	}
	if sha256Hex != "" && idx.SourceSHA256 != "" {
		return idx.SourceSHA256 == sha256Hex
	}
	return idx.SourceMtime == mtime
}

// SaveIndex writes idx atomically as JSON through sandbox.
func SaveIndex(sb *sandbox.Sandbox, cat sandbox.Category, path string, idx *Index) error {
	if sb == nil {
		return fmt.Errorf("dat index: nil sandbox")
	}
	if idx == nil {
		return fmt.Errorf("dat index: nil index")
	}
	data, err := json.Marshal(idx)
	if err != nil {
		return fmt.Errorf("dat index: marshal: %w", err)
	}
	return sb.WriteFileAtomic(cat, path, data)
}

// LoadIndex reads and validates a stored .idx file through sandbox.
// Returns (nil, false) when missing, malformed, or stale.
func LoadIndex(
	sb *sandbox.Sandbox,
	cat sandbox.Category,
	path string,
	expectedFormat string,
	expectedSize, expectedMtime int64,
	expectedSHA256 string,
) (*Index, bool) {
	if sb == nil || path == "" {
		return nil, false
	}
	data, err := sb.ReadFile(cat, path)
	if err != nil {
		return nil, false
	}
	var idx Index
	if err := json.Unmarshal(data, &idx); err != nil {
		logging.L.Debug("dat index: corrupt sidecar ignored", "path", path, "err", err)
		return nil, false
	}
	if !idx.ValidFor(expectedFormat, expectedSize, expectedMtime, expectedSHA256) {
		return nil, false
	}
	return &idx, true
}

// ─────────────────────────────────────────────────────────────────────────
//  Streaming protobuf wire reader (O(1) memory, sandbox-agnostic)
// ─────────────────────────────────────────────────────────────────────────

type streamReader struct {
	rs  io.ReadSeeker
	br  *bufio.Reader
	pos int64
	end int64 // total file length (for bounds checks)
}

func newStreamReader(rs io.ReadSeeker) (*streamReader, error) {
	end, err := rs.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, fmt.Errorf("dat stream: seek end: %w", err)
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("dat stream: seek start: %w", err)
	}
	return &streamReader{
		rs:  rs,
		br:  bufio.NewReaderSize(rs, streamBufSize),
		pos: 0,
		end: end,
	}, nil
}

func (sr *streamReader) seekTo(offset int64) error {
	if offset < 0 || offset > sr.end {
		return fmt.Errorf("dat stream: offset %d out of range [0,%d]", offset, sr.end)
	}
	if _, err := sr.rs.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	sr.br.Reset(sr.rs)
	sr.pos = offset
	return nil
}

func (sr *streamReader) readByte() (byte, error) {
	b, err := sr.br.ReadByte()
	if err != nil {
		return 0, err
	}
	sr.pos++
	return b, nil
}

func (sr *streamReader) varint() (uint64, error) {
	var v uint64
	var shift uint
	for {
		b, err := sr.readByte()
		if err != nil {
			if err == io.EOF {
				return 0, fmt.Errorf("unexpected EOF in varint")
			}
			return 0, err
		}
		v |= uint64(b&0x7f) << shift
		if b < 0x80 {
			return v, nil
		}
		shift += 7
		if shift >= 64 {
			return 0, fmt.Errorf("varint overflow")
		}
	}
}

func (sr *streamReader) key() (field, wireType int, err error) {
	startPos := sr.pos
	v, err := sr.varint()
	if err != nil {
		return 0, 0, fmt.Errorf("varint at pos %d: %w", startPos, err)
	}
	field = int(v >> 3)
	wireType = int(v & 7)
	if wireType == 6 || wireType == 7 {
		return 0, 0, fmt.Errorf("invalid wire type %d at pos %d", wireType, startPos)
	}
	return field, wireType, nil
}

func (sr *streamReader) skipBytes(n int64) error {
	if n < 0 {
		return fmt.Errorf("negative skip length %d", n)
	}
	if n > sr.end-sr.pos {
		return fmt.Errorf("skip length %d exceeds remaining data", n)
	}
	if n == 0 {
		return nil
	}
	buffered := int64(sr.br.Buffered())
	if n <= buffered {
		if _, err := sr.br.Discard(int(n)); err != nil {
			return err
		}
		sr.pos += n
		return nil
	}
	return sr.seekTo(sr.pos + n)
}

func (sr *streamReader) readLength() (int64, error) {
	n, err := sr.varint()
	if err != nil {
		return 0, err
	}
	rem := uint64(sr.end - sr.pos)
	if n > rem {
		return 0, fmt.Errorf("bytes length %d exceeds remaining data (%d)", n, rem)
	}
	return int64(n), nil
}

func (sr *streamReader) readBytes(n int64) ([]byte, error) {
	if n < 0 || n > sr.end-sr.pos {
		return nil, fmt.Errorf("bytes length %d exceeds remaining data", n)
	}
	if n > 64<<20 {
		return nil, fmt.Errorf("field length %d exceeds 64 MiB safety limit", n)
	}
	out := make([]byte, int(n))
	read, err := io.ReadFull(sr.br, out)
	sr.pos += int64(read)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (sr *streamReader) readString() (string, error) {
	n, err := sr.readLength()
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", nil
	}
	b, err := sr.readBytes(n)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (sr *streamReader) skip(wireType int) error {
	switch wireType {
	case 0: // varint
		_, err := sr.varint()
		return err
	case 1: // fixed64
		return sr.skipBytes(8)
	case 2: // length-delimited
		n, err := sr.readLength()
		if err != nil {
			return err
		}
		return sr.skipBytes(n)
	case 3: // start group
		for {
			_, wt, err := sr.key()
			if err != nil {
				return err
			}
			if wt == 4 {
				return nil
			}
			if err := sr.skip(wt); err != nil {
				return err
			}
		}
	case 4: // end group
		return nil
	case 5: // fixed32
		return sr.skipBytes(4)
	default:
		return fmt.Errorf("unsupported wire type %d", wireType)
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  Index builder
// ─────────────────────────────────────────────────────────────────────────

// BuildIndex scans a GeoIPList or GeoSiteList protobuf stream without
// decoding entry bodies, recording each section's tag, payload offset,
// payload length, and entry count.
//
// The caller supplies rs from sandbox.OpenReadSeek (or a test reader);
// BuildIndex never accesses the filesystem directly.
func BuildIndex(rs io.ReadSeeker, format string, size, mtime int64, sha256Hex string) (*Index, error) {
	if format != "geoip" && format != "geosite" {
		return nil, fmt.Errorf("dat index: unsupported format %q", format)
	}
	sr, err := newStreamReader(rs)
	if err != nil {
		return nil, err
	}
	if size <= 0 {
		size = sr.end
	}

	idx := &Index{
		Version:      IndexVersion,
		Format:       format,
		SourceSize:   size,
		SourceMtime:  mtime,
		SourceSHA256: sha256Hex,
	}

	for sr.pos < sr.end {
		field, wt, err := sr.key()
		if err != nil {
			return nil, fmt.Errorf("key: %w", err)
		}
		if field != 1 || wt != 2 {
			if err := sr.skip(wt); err != nil {
				return nil, fmt.Errorf("skip field %d: %w", field, err)
			}
			continue
		}

		entryLen, err := sr.readLength()
		if err != nil {
			return nil, fmt.Errorf("entry length: %w", err)
		}
		entryOffset := sr.pos
		entryLimit := entryOffset + entryLen

		var (
			code  string
			count int
		)
		for sr.pos < entryLimit {
			f, ewt, err := sr.key()
			if err != nil {
				return nil, fmt.Errorf("entry key: %w", err)
			}
			switch {
			case f == 1 && ewt == 2:
				code, err = sr.readString()
				if err != nil {
					return nil, err
				}
			case f == 2 && ewt == 2:
				subLen, err := sr.readLength()
				if err != nil {
					return nil, err
				}
				if err := sr.skipBytes(subLen); err != nil {
					return nil, err
				}
				count++
			default:
				if err := sr.skip(ewt); err != nil {
					return nil, err
				}
			}
		}
		if sr.pos != entryLimit {
			return nil, fmt.Errorf("entry overread: pos=%d limit=%d", sr.pos, entryLimit)
		}
		if code == "" {
			if format == "geoip" {
				return nil, fmt.Errorf("GeoIP without country_code")
			}
			return nil, fmt.Errorf("GeoSite without country_code")
		}

		idx.Sections = append(idx.Sections, SectionIndex{
			Tag:    code,
			Offset: entryOffset,
			Length: entryLen,
			Count:  count,
		})
	}

	logging.L.Debug("dat index: built",
		"format", format,
		"bytes", sr.end,
		"sections", len(idx.Sections))
	return idx, nil
}

// ─────────────────────────────────────────────────────────────────────────
//  Streaming single-tag extractors
// ─────────────────────────────────────────────────────────────────────────

// ExtractGeoIPPlainStream seeks directly to the section(s) matching tag
// in idx and streams CIDR lines ("ip/prefix\n") to w with O(1) memory.
func ExtractGeoIPPlainStream(rs io.ReadSeeker, idx *Index, tag string, w io.Writer) (int, error) {
	secs := idx.FindSections(tag)
	if len(secs) == 0 {
		return 0, fmt.Errorf("tag %q not found in .dat", tag)
	}
	sr, err := newStreamReader(rs)
	if err != nil {
		return 0, err
	}
	bw := bufio.NewWriterSize(w, streamBufSize)
	written := 0

	for _, sec := range secs {
		if err := sr.seekTo(sec.Offset); err != nil {
			return written, err
		}
		limit := sec.Offset + sec.Length
		for sr.pos < limit {
			f, wt, err := sr.key()
			if err != nil {
				return written, err
			}
			if f == 2 && wt == 2 {
				cidrLen, err := sr.readLength()
				if err != nil {
					return written, err
				}
				cidrBytes, err := sr.readBytes(cidrLen)
				if err != nil {
					return written, err
				}
				c, err := decodeCIDR(cidrBytes)
				if err != nil {
					return written, err
				}
				if _, err := fmt.Fprintf(bw, "%s/%d\n", net.IP(c.IP), c.Prefix); err != nil {
					return written, err
				}
				written++
			} else {
				if err := sr.skip(wt); err != nil {
					return written, err
				}
			}
		}
	}
	if err := bw.Flush(); err != nil {
		return written, err
	}
	return written, nil
}

// ExtractGeositeStream seeks directly to the section(s) matching tag in
// idx and streams rules to w with O(1) memory.
//
// When canonical is false, output matches WriteGeositePlain (bare domain
// rules, no attributes). When canonical is true, output matches
// WriteGeositeCanonical (explicit prefixes and sorted true @attr tokens).
func ExtractGeositeStream(rs io.ReadSeeker, idx *Index, tag string, w io.Writer, canonical bool) (int, error) {
	secs := idx.FindSections(tag)
	if len(secs) == 0 {
		return 0, fmt.Errorf("tag %q not found in .dat", tag)
	}
	sr, err := newStreamReader(rs)
	if err != nil {
		return 0, err
	}
	bw := bufio.NewWriterSize(w, streamBufSize)
	written := 0
	var attrs []string

	for _, sec := range secs {
		if err := sr.seekTo(sec.Offset); err != nil {
			return written, err
		}
		limit := sec.Offset + sec.Length
		for sr.pos < limit {
			f, wt, err := sr.key()
			if err != nil {
				return written, err
			}
			if f == 2 && wt == 2 {
				domLen, err := sr.readLength()
				if err != nil {
					return written, err
				}
				domBytes, err := sr.readBytes(domLen)
				if err != nil {
					return written, err
				}
				r, err := decodeDomain(domBytes)
				if err != nil {
					return written, fmt.Errorf("Domain: %w", err)
				}
				var prefix string
				switch r.Type {
				case TypePlain:
					prefix = "keyword:"
				case TypeRegex:
					prefix = "regexp:"
				case TypeDomain:
					if canonical {
						prefix = "domain:"
					}
				case TypeFull:
					prefix = "full:"
				default:
					continue
				}
				if prefix != "" {
					if _, err := bw.WriteString(prefix); err != nil {
						return written, err
					}
				}
				if _, err := bw.WriteString(r.Value); err != nil {
					return written, err
				}
				if canonical && len(r.Attrs) > 0 {
					attrs = attrs[:0]
					for k, v := range r.Attrs {
						if v && k != "" {
							attrs = append(attrs, k)
						}
					}
					sort.Strings(attrs)
					for _, a := range attrs {
						if _, err := bw.WriteString(" @"); err != nil {
							return written, err
						}
						if _, err := bw.WriteString(a); err != nil {
							return written, err
						}
					}
				}
				if err := bw.WriteByte('\n'); err != nil {
					return written, err
				}
				written++
			} else {
				if err := sr.skip(wt); err != nil {
					return written, err
				}
			}
		}
	}
	if err := bw.Flush(); err != nil {
		return written, err
	}
	return written, nil
}
