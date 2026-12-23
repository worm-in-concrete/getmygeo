// Package dat encodes and decodes v2ray-compatible geodata files:
// GeoIPList and GeoSiteList in protobuf wire format.
//
// The package is deliberately independent of the daemon: it takes
// bytes or paths, returns structs, and does not touch configuration,
// logging levels, or the sandbox beyond a single WriteFile call at
// the end of encoding. The pipeline is responsible for staging
// inputs into a sandboxed directory and for reporting errors.
package dat

import (
	"fmt"
	"unsafe"
)

// ─────────────────────────────────────────────────────────────────────────
//  Reader
// ─────────────────────────────────────────────────────────────────────────

// reader is a minimal protobuf wire reader. Only wire types 0
// (varint), 1 (fixed64), 2 (length-delimited), 3 (start group),
// 4 (end group), and 5 (fixed32) are recognized; anything else is
// a malformed input.
type reader struct {
	data []byte
	pos  int
}

func (r *reader) hasMore() bool { return r.pos < len(r.data) }

// varint decodes a protobuf varint. A varint longer than 10 bytes
// is an error: uint64 cannot represent it.
func (r *reader) varint() (uint64, error) {
	var v uint64
	var shift uint
	for {
		if r.pos >= len(r.data) {
			return 0, fmt.Errorf("unexpected EOF in varint")
		}
		b := r.data[r.pos]
		r.pos++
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

// key decodes a field key: field number in the upper bits, wire
// type in the low three. Wire types 6 and 7 are reserved and never
// appear in valid protobuf.
func (r *reader) key() (field, wireType int, err error) {
	startPos := r.pos
	v, err := r.varint()
	if err != nil {
		return 0, 0, fmt.Errorf("varint at pos %d: %w", startPos, err)
	}
	field = int(v >> 3)
	wireType = int(v & 7)
	if wireType == 6 || wireType == 7 {
		return 0, 0, fmt.Errorf(
			"invalid wire type %d at pos %d (varint value: %d, hex: %x)",
			wireType, startPos, v, r.data[startPos:r.pos])
	}
	return field, wireType, nil
}

// bytes reads a length-delimited chunk.
func (r *reader) bytes() ([]byte, error) {
	length, err := r.varint()
	if err != nil {
		return nil, err
	}
	if length > uint64(len(r.data)-r.pos) {
		return nil, fmt.Errorf("bytes length %d exceeds remaining data", length)
	}
	b := r.data[r.pos : r.pos+int(length)]
	r.pos += int(length)
	return b, nil
}

// string reads a length-delimited chunk as a UTF-8 string. No
// validation is performed: the wire format does not enforce UTF-8,
// and the decoders downstream treat the value as bytes.
func (r *reader) string() (string, error) {
	b, err := r.bytes()
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// skip advances past a field whose wire type is not recognized.
//
// Wire types 3 and 4 are the deprecated "group" mechanism; they are
// handled recursively so that older files with groups still decode
// rather than failing outright.
func (r *reader) skip(wireType int) error {
	switch wireType {
	case 0: // varint
		_, err := r.varint()
		return err
	case 1: // fixed64
		if r.pos+8 > len(r.data) {
			return fmt.Errorf("64-bit fixed exceeds remaining data")
		}
		r.pos += 8
		return nil
	case 2: // length-delimited
		_, err := r.bytes()
		return err
	case 3: // start group
		for {
			_, wt, err := r.key()
			if err != nil {
				return err
			}
			if wt == 4 {
				return nil
			}
			if err := r.skip(wt); err != nil {
				return err
			}
		}
	case 4: // end group (terminated by the enclosing start-group)
		return nil
	case 5: // fixed32
		if r.pos+4 > len(r.data) {
			return fmt.Errorf("32-bit fixed exceeds remaining data")
		}
		r.pos += 4
		return nil
	default:
		return fmt.Errorf("unsupported wire type %d", wireType)
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  Writer
// ─────────────────────────────────────────────────────────────────────────

// buf is a minimal protobuf wire writer. Only wire types 0
// (varint) and 2 (length-delimited) are produced, which is all the
// GeoIPList and GeoSiteList formats use.
//
// IMPORTANT: bytesField (and its derivatives stringField and
// message) COPY their input into the buffer via append. This is
// what makes the unsafe zero-copy slice in stringField safe: the
// data reaches the buffer before the source string can be
// collected.
//
// If anyone ever changes bytesField to hold a reference instead of
// copying, stringField becomes a use-after-free. Do not do that.
type buf []byte

// Reset clears the buffer while keeping its capacity, so that a
// reused buf allocates only on its first growth.
func (b *buf) Reset() { *b = (*b)[:0] }

func (b *buf) varint(v uint64) {
	for v >= 0x80 {
		*b = append(*b, byte(v)|0x80)
		v >>= 7
	}
	*b = append(*b, byte(v))
}

func (b *buf) key(field, wireType int) {
	b.varint(uint64(field)<<3 | uint64(wireType))
}

// bytesField writes a length-delimited field. The data is copied;
// see the package-level note on buf.
func (b *buf) bytesField(field int, data []byte) {
	b.key(field, 2)
	b.varint(uint64(len(data)))
	*b = append(*b, data...)
}

// stringField writes a length-delimited field from a string without
// allocating an intermediate []byte. Requires Go 1.20+ for
// unsafe.StringData; safe because bytesField copies immediately.
func (b *buf) stringField(field int, s string) {
	if len(s) == 0 {
		b.bytesField(field, nil)
		return
	}
	src := unsafe.Slice(unsafe.StringData(s), len(s))
	b.bytesField(field, src)
}

func (b *buf) varintField(field int, v uint64) { b.key(field, 0); b.varint(v) }
func (b *buf) enum(field, v int)               { b.varintField(field, uint64(v)) }
func (b *buf) uint32(field int, v uint32)      { b.varintField(field, uint64(v)) }
func (b *buf) message(field int, msg []byte)   { b.bytesField(field, msg) }