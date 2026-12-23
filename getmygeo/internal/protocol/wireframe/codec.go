// Package wireframe defines a transport-agnostic request-response
// protocol for CLI-like daemons.
//
// This file defines the wire-level codec: the single place where
// Request and Response are converted to and from bytes. Every
// transport in the project (unix socket, rpcd shim, HTTP, tests)
// uses the same codec — the format is part of the protocol, not
// part of any specific transport.
//
// DEPENDENCY NOTE: this file uses only stdlib. It does not import
// logging or any project package. Errors are returned to the caller,
// which has the context needed to log them meaningfully.
package wireframe

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// DefaultMaxMessageSize is used when a Codec is constructed without
// an explicit size limit. One mebibyte covers every message currently
// in the protocol with room to spare:
//
//   - update request: list name, ~100 bytes;
//   - wait_events request: cursor + timeout, ~50 bytes;
//   - snapshot response: list of databases with metadata, ~10 KiB;
//   - inspect response: tag names from a .dat file, up to ~500 KiB
//     for large sources.
//
// The limit exists to protect the daemon from a client that sends
// unbounded input. On OpenWRT with 128 MiB RAM, a single 100 MiB
// message would exhaust the system.
const DefaultMaxMessageSize int64 = 1 << 20

var (
	// ErrMessageTooLarge is returned when a message exceeds the
	// codec's MaxSize. Transports may respond to this differently:
	// the socket server, for example, sends a Response{OK: false}
	// to the client before closing the connection.
	ErrMessageTooLarge = errors.New("wireframe: message exceeds size limit")

	// ErrEmptyMessage is returned when the reader is at EOF before
	// any document begins. This is not a client error: a health
	// probe that connects and immediately closes will produce this,
	// and that is normal.
	ErrEmptyMessage = errors.New("wireframe: empty message")
)

// Codec converts Request and Response values to and from their
// wire representation.
//
// A Codec is safe for concurrent use: encoding and decoding hold no
// state between calls. The only field, MaxSize, is read-only after
// construction.
//
// Each transport creates its own Codec with a limit appropriate to
// its channel. The unix socket uses DefaultMaxMessageSize. An HTTP
// transport might use a smaller limit for request bodies and a
// larger one for responses. Tests use whatever limit makes the
// test readable.
type Codec struct {
	// MaxSize is the maximum size in bytes of a single encoded
	// message. Zero means DefaultMaxMessageSize.
	MaxSize int64
}

// NewCodec returns a Codec with the given size limit.
//
// A size of zero or less selects DefaultMaxMessageSize. Negative
// values are not an error — they simply mean "use the default",
// which matches the zero-value semantics of the field.
func NewCodec(maxSize int64) *Codec {
	if maxSize <= 0 {
		maxSize = DefaultMaxMessageSize
	}
	return &Codec{MaxSize: maxSize}
}

// DefaultCodec returns a Codec with DefaultMaxMessageSize.
//
// Convenience for transports and tests that do not need a custom
// limit. Safe to call from multiple goroutines: the returned Codec
// is stateless.
func DefaultCodec() *Codec {
	return &Codec{MaxSize: DefaultMaxMessageSize}
}

// ─────────────────────────────────────────────────────────────────────────
//  Encoding
// ─────────────────────────────────────────────────────────────────────────

// EncodeRequest serializes req as JSON and writes it to w.
//
// json.Encoder appends a newline after each document. The newline is
// not required by the protocol — json.Decoder ignores it — but it
// makes the stream readable through socat or nc during debugging.
func (c *Codec) EncodeRequest(w io.Writer, req Request) error {
	if err := json.NewEncoder(w).Encode(req); err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	return nil
}

// EncodeResponse serializes resp as JSON and writes it to w.
func (c *Codec) EncodeResponse(w io.Writer, resp Response) error {
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		return fmt.Errorf("encode response: %w", err)
	}
	return nil
}

// ─────────────────────────────────────────────────────────────────────────
//  Decoding
// ─────────────────────────────────────────────────────────────────────────

// DecodeRequest reads one JSON document from r and returns it as a
// Request.
//
// Reading is limited to c.MaxSize bytes. A document that does not
// fit returns ErrMessageTooLarge. A reader at EOF before any document
// begins returns ErrEmptyMessage. A syntactically invalid or
// structurally incompatible document returns a wrapped json error.
//
// The function does not log. Callers have context — which transport,
// which caller — and are responsible for deciding whether a given
// failure is worth a log line. A syntax error from a client that
// immediately disconnects is not; a size violation that we want to
// report back is.
func (c *Codec) DecodeRequest(r io.Reader) (Request, error) {
	lr := &io.LimitedReader{R: r, N: c.MaxSize}

	var req Request
	if err := json.NewDecoder(lr).Decode(&req); err != nil {
		return Request{}, classifyDecodeError(err, lr)
	}
	return req, nil
}

// DecodeResponse reads one JSON document from r and returns it as a
// Response. Symmetric to DecodeRequest.
func (c *Codec) DecodeResponse(r io.Reader) (Response, error) {
	lr := &io.LimitedReader{R: r, N: c.MaxSize}

	var resp Response
	if err := json.NewDecoder(lr).Decode(&resp); err != nil {
		return Response{}, classifyDecodeError(err, lr)
	}
	return resp, nil
}

// ─────────────────────────────────────────────────────────────────────────
//  Internal
// ─────────────────────────────────────────────────────────────────────────

// classifyDecodeError turns a raw json decoder error into one of the
// codec's sentinel errors, or wraps it with context if it is neither
// a size violation nor an empty stream.
//
// The LimitedReader's remaining budget is the signal: if it is zero
// or negative, the decoder ran out of bytes before it could parse a
// complete document, which means the input was larger than MaxSize.
// If the budget is intact and the error is io.EOF, the reader was
// empty to begin with.
//
// Note that the decoder may have consumed part of a document before
// hitting the limit. That partial state is discarded — the function
// returns the zero value alongside the error.
func classifyDecodeError(err error, lr *io.LimitedReader) error {
	if lr.N <= 0 {
		return ErrMessageTooLarge
	}
	if errors.Is(err, io.EOF) {
		return ErrEmptyMessage
	}
	return fmt.Errorf("decode: %w", err)
}