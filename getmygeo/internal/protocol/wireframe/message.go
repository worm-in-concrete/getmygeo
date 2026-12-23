// Package wireframe defines a transport-agnostic request-response
// protocol for CLI-like daemons.
//
// This file defines the wire-level message shapes: Request and
// Response. Concrete tags, payload types, and command handlers live
// in separate application packages — wireframe never knows what
// commands exist.
//
// DEPENDENCY NOTE: this file imports getmygeo/internal/logging.
// The wireframe package is intended to be copy-pasteable into other
// projects; copy the logging package alongside it, or replace the
// logging calls with your own logger. Nothing else in wireframe
// depends on the surrounding project.
package wireframe

import (
	"encoding/json"
	"fmt"

	"getmygeo/internal/logging"
)

// ─────────────────────────────────────────────────────────────────────────
//  Request
// ─────────────────────────────────────────────────────────────────────────

// CallerMeta carries client-claimed identity information.
//
// NOT VERIFIED. Any process can set these fields and send them over
// the wire. CallerMeta is a CLAIM, not an identity. It becomes useful
// only when the transport has confirmed that the sender is trusted
// (e.g. rpcd running as root, passing RPC_USER from an authenticated
// LuCI session) — then the transport copies these fields into the
// verified Caller.
//
// A random process pretending to be rpcd can put "root" here. The
// transport layer is responsible for rejecting such claims; see
// caller.go for how the verified Caller is built from CallerMeta
// plus kernel-provided peer credentials.
type CallerMeta struct {
	// User is the claimed authenticated user name. Typically set by
	// rpcd from an environment variable describing the LuCI session.
	User string `json:"user,omitempty"`

	// SessionID is the claimed session identifier, for tracing
	// multiple calls that belong to one logical session.
	SessionID string `json:"session_id,omitempty"`

	// RemoteIP is the claimed client address for network transports.
	// Empty for local calls.
	RemoteIP string `json:"remote_ip,omitempty"`
}

// Request is one incoming message on the wire.
//
// Tag identifies the command. Payload is the command-specific body,
// stored raw so wireframe does not need to know about concrete
// payload types — those are registered separately with Register[P],
// which decodes Payload into the right P before validators and
// handlers see it.
//
// Caller carries unverified client claims about identity. The
// transport merges them with kernel-provided peer credentials before
// building the final Caller that reaches the panel; the unverified
// CallerMeta never passes any further than the transport layer.
type Request struct {
	Tag     string          `json:"tag"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Caller  CallerMeta      `json:"caller,omitempty"`
}

// DecodePayload unmarshals the request payload into v.
//
// Returns nil when Payload is empty: commands with no arguments are
// valid, and v stays at its zero value. This lets handlers assume
// that after DecodePayload returns nil, v is fully populated.
//
// On failure logs at Debug — the panel is expected to log the same
// failure at a higher level with more context (which command, which
// caller, which transport). The Debug entry here exists so that a
// developer running with -debug sees the decode attempt even if
// the panel's own logging is filtered.
func (r Request) DecodePayload(v any) error {
	if len(r.Payload) == 0 {
		return nil
	}
	if err := json.Unmarshal(r.Payload, v); err != nil {
		logging.L.Debug("wireframe: decode request payload",
			"tag", r.Tag, "err", err)
		return fmt.Errorf("decode payload for %q: %w", r.Tag, err)
	}
	return nil
}

// ─────────────────────────────────────────────────────────────────────────
//  Response
// ─────────────────────────────────────────────────────────────────────────

// Response is one outgoing message on the wire.
//
// OK and Error carry the outcome of the command. A successful
// response has OK=true and Error==""; a failed response has OK=false
// and Error set to a human-readable message. Data is present only on
// success, and only for commands that return one.
//
// Seq and OldestSeq describe the server's event-ring position at the
// moment the response was produced. Clients use them for long-polling
// cursor management: Seq advances the cursor to the latest event,
// OldestSeq tells whether the ring has rotated past the client's
// cursor (in which case the client must resynchronise via snapshot).
// Both fields are zero-valued on servers that do not maintain an
// event ring.
//
// Data is stored raw for the same reason as Request.Payload: the
// wireframe package does not know the concrete response types for
// any command. The client, which knows what command it sent,
// unmarshals Data into the matching type via DecodeData.
type Response struct {
	OK        bool            `json:"ok"`
	Error     string          `json:"error,omitempty"`
	Seq       int64           `json:"seq,omitempty"`
	OldestSeq int64           `json:"oldest_seq,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// DecodeData unmarshals the response data into v.
//
// Symmetric to Request.DecodePayload. Returns nil when Data is empty.
// On failure logs at Debug; the client is expected to log the same
// failure at a higher level with the command name.
func (r Response) DecodeData(v any) error {
	if len(r.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(r.Data, v); err != nil {
		logging.L.Debug("wireframe: decode response data", "err", err)
		return fmt.Errorf("decode response data: %w", err)
	}
	return nil
}

// ─────────────────────────────────────────────────────────────────────────
//  Constructors
// ─────────────────────────────────────────────────────────────────────────

// NewOK returns a successful response with no data.
//
// Used by commands whose only purpose is to acknowledge receipt
// (shutdown, reload) and by handlers that already wrote their result
// through an event ring and only need to signal success.
func NewOK() Response {
	return Response{OK: true}
}

// NewData returns a successful response carrying a marshalled payload.
//
// v is marshalled with encoding/json. If marshalling fails — which is
// a programming error, not a client error — the failure is logged at
// Error level and converted into a generic internal-error response.
// The client never sees the underlying marshal error, which could
// leak internal type names.
//
// nil v is treated as an empty OK response: it means "no data",
// which is a valid result for many commands.
func NewData(v any) Response {
	if v == nil {
		return Response{OK: true}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		logging.L.Error("wireframe: marshal response data", "err", err)
		return Response{OK: false, Error: "internal error"}
	}
	return Response{OK: true, Data: raw}
}

// NewError returns a failed response carrying err.Error().
//
// The failure is logged at Debug level — by the time an error reaches
// this constructor it has already been classified by the caller:
// validation failures, business rejections, and internal errors all
// end up here, and Error-level logging would drown the operator in
// expected rejections. Debug-level entries are visible only when
// debug mode is enabled, which is exactly when every failure matters.
//
// nil err is treated as a programming mistake and converted into an
// OK response, avoiding a misleading "failed: <nil>" on the wire.
func NewError(err error) Response {
	if err == nil {
		return Response{OK: true}
	}
	logging.L.Debug("wireframe: error response", "err", err)
	return Response{OK: false, Error: err.Error()}
}

// NewErrorf is a convenience wrapper around NewError for formatted
// error messages.
func NewErrorf(format string, args ...any) Response {
	return NewError(fmt.Errorf(format, args...))
}