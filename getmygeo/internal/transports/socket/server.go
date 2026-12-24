// Package socket implements the transport layer for a wireframe panel
// over a unix domain socket.
//
// server.go owns the accept loop and the per-connection lifecycle.
// It is the only file in this package that knows about the panel:
// listener.go owns the socket file, codec.go (in wireframe) owns the
// message format, and this file ties them together.
//
// The server knows nothing about tags, store, orchestration, or any
// other domain concept. It receives a Request, asks an Executor to
// dispatch it, and writes the Response back. Everything else is
// policy, and policy lives elsewhere.
//
// DEPENDENCY NOTE: this file references peerCred, which is defined
// in peercred_linux.go and peercred_other.go (build-tagged). It
// does not import logging/redact — payload is never logged in
// plaintext here, only its size and the caller identity.
package socket

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"getmygeo/internal/logging"
	"getmygeo/internal/protocol/wireframe"
)

const (
	// defaultConnTimeout bounds the entire lifetime of a single
	// connection: read one request, dispatch through the panel,
	// write one response. A client that connects and then stalls
	// indefinitely is disconnected, freeing its goroutine and its
	// file descriptor.
	//
	// Thirty seconds is generous for a local unix socket — a
	// legitimate request takes single-digit milliseconds. The
	// timeout exists to bound the worst case, not the typical one.
	defaultConnTimeout = 30 * time.Second
)

// Executor is the interface the server uses to dispatch requests.
//
// *wireframe.Panel satisfies it. Declared here, not in wireframe,
// to keep the socket package decoupled from the concrete panel
// type: tests can pass a fake, and future transports can share
// the same contract without importing wireframe's internals.
type Executor interface {
	Execute(ctx context.Context, caller wireframe.Caller, req wireframe.Request) wireframe.Response
}

// Server accepts connections on a Listener and dispatches requests
// through an Executor.
//
// The Server owns the accept loop and the per-connection goroutines.
// It does not own the Listener — the caller creates and closes it.
// This makes the Server testable with a fake listener, and lets the
// daemon own the socket path lifecycle separately from the accept
// loop.
//
// A Server is used once. Calling Serve twice on the same instance
// would race on the listener and the WaitGroup.
type Server struct {
	listener    *Listener
	codec       *wireframe.Codec
	connTimeout time.Duration
	transport   wireframe.Transport

	wg sync.WaitGroup
}

// ServerOptions configures a Server.
type ServerOptions struct {
	// Codec is used for encoding and decoding messages. If nil,
	// wireframe.DefaultCodec() is used, which limits messages to
	// wireframe.DefaultMaxMessageSize.
	Codec *wireframe.Codec

	// ConnTimeout bounds the entire lifetime of a single connection.
	// Zero selects defaultConnTimeout. Negative means no timeout —
	// not recommended: a stalled client would leak its goroutine
	// until the process exits.
	ConnTimeout time.Duration

	// Transport identifies callers arriving on this listener (for example
	// "socket" for the admin socket or "rpcd" for the rpcd socket).
	// Empty defaults to "socket".
	Transport wireframe.Transport
}

// NewServer constructs a Server around an already-configured Listener.
//
// The listener is not opened here. The caller is expected to call
// listener.Open() before Serve — this allows the daemon to fail
// fast on socket conflicts (another instance already running) before
// wiring up the rest of its state.
//
// Panics on nil listener: that is a programmer error detected at
// startup, not a runtime condition.
func NewServer(l *Listener, opts ServerOptions) *Server {
	if l == nil {
		panic("socket: NewServer with nil listener")
	}

	codec := opts.Codec
	if codec == nil {
		codec = wireframe.DefaultCodec()
	}

	connTimeout := opts.ConnTimeout
	if connTimeout == 0 {
		connTimeout = defaultConnTimeout
	}

	transport := opts.Transport
	if transport == "" {
		transport = wireframe.Transport("socket")
	}

	return &Server{
		listener:    l,
		codec:       codec,
		connTimeout: connTimeout,
		transport:   transport,
	}
}

// Serve runs the accept loop until ctx is cancelled or the listener
// is closed.
//
// On return, all in-flight connections have completed. The method
// is synchronous: it blocks the caller for the lifetime of the
// daemon. Typical usage:
//
//	ctx, stop := signal.NotifyContext(...)
//	defer stop()
//
//	if err := srv.Serve(ctx, panel); err != nil {
//	    logging.L.Error("serve failed", "err", err)
//	}
//
// Graceful shutdown: when ctx is cancelled, the listener is closed,
// which unblocks Accept. The accept loop exits, and Serve waits for
// active connections to finish before returning. A connection that
// is mid-request is not interrupted — it completes its exchange,
// up to connTimeout.
func (s *Server) Serve(ctx context.Context, panel Executor) error {
	if panel == nil {
		panic("socket: Serve with nil panel")
	}

	// Watch for shutdown. Closing the listener unblocks Accept;
	// this is the only reliable way to break out of the loop when
	// the daemon is asked to stop.
	shutdownDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			s.listener.Close()
		case <-shutdownDone:
		}
	}()
	defer close(shutdownDone)

	logging.L.Info("socket: accept loop starting",
		"path", s.listener.Path(),
		"codec_max", s.codec.MaxSize,
		"conn_timeout", s.connTimeout,
	)

	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				break
			}
			logging.L.Error("socket: accept failed",
				"path", s.listener.Path(),
				"err", err,
			)
			return err
		}
		s.spawnConn(ctx, panel, conn)
	}

	logging.L.Info("socket: accept loop stopped, draining connections")
	s.wg.Wait()
	logging.L.Info("socket: all connections closed")
	return nil
}

// spawnConn launches a goroutine for one connection.
//
// The order of the two defers is deliberate:
//
//	defer s.wg.Done()          — registered first, runs last
//	defer logging.Recover(ctx) — registered second, runs first
//
// With LIFO, Recover runs before wg.Done. If a panic occurs and
// Recover logs it, the log entry is flushed before the WaitGroup
// is decremented. This means Serve's wg.Wait() cannot return
// before a panic has been recorded — otherwise the daemon could
// shut down and close the sink while a panic log entry was still
// in flight.
//
// The outer Recover uses the ctx as it was when Serve was called:
// no caller, no tag. Its job is to catch panics in buildCaller
// itself and in any code before serveConn installs its own, more
// specific recover. Panics after that point are caught inside
// serveConn, where the log entry has caller context.
func (s *Server) spawnConn(ctx context.Context, panel Executor, conn net.Conn) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer logging.Recover(ctx)
		s.serveConn(ctx, panel, conn)
	}()
}

// serveConn handles one connection end to end.
//
// Sequence:
//
//  1. Apply a deadline for the entire connection lifetime.
//  2. Extract peer credentials and build a Caller.
//  3. Enrich ctx with caller, install a recover that captures it.
//  4. Decode one Request from the wire.
//  5. Dispatch through the panel.
//  6. Encode the Response back.
//  7. Close the connection.
//
// The function returns after one request-response exchange. The
// protocol is not multiplexed and not keep-alive: one connection,
// one message in each direction, close. This keeps the per-
// connection state trivial and the codec free of framing logic.
func (s *Server) serveConn(ctx context.Context, panel Executor, conn net.Conn) {
	defer conn.Close()

	if s.connTimeout > 0 {
		if err := conn.SetDeadline(time.Now().Add(s.connTimeout)); err != nil {
			// SetDeadline fails only if the conn is already closed
			// or does not support deadlines. Both are unusual, but
			// neither is fatal — the read/write will fail on their
			// own if the conn is unusable.
			logging.L.Debug("socket: SetDeadline failed",
				"err", err)
		}
	}

	caller := s.buildCaller(conn)
	ctx = logging.With(ctx, slog.String("caller", caller.String()))

	// Caller-aware recover. Panics in decode, dispatch, and encode
	// are logged with the caller identity attached.
	defer logging.Recover(ctx)

	req, err := s.codec.DecodeRequest(conn)
	if err != nil {
		s.handleDecodeError(conn, caller, err)
		return
	}

	ctx = logging.With(ctx, slog.String("tag", req.Tag))

	logging.L.Debug("socket: request received",
		"caller", caller.String(),
		"tag", req.Tag,
		"payload_size", len(req.Payload),
	)

	resp := panel.Execute(ctx, caller, req)

	if err := s.codec.EncodeResponse(conn, resp); err != nil {
		logging.L.Warn("socket: failed to send response",
			"caller", caller.String(),
			"tag", req.Tag,
			"err", err,
		)
		return
	}

	logging.L.Debug("socket: response sent",
		"caller", caller.String(),
		"tag", req.Tag,
		"ok", resp.OK,
	)
}

// handleDecodeError classifies a decode failure and decides how to
// respond.
//
// Three classes:
//
//   - ErrMessageTooLarge: the client sent more than the codec's
//     MaxSize. This is a real protocol violation and gets a Warn
//     log with the limit spelled out, plus a best-effort error
//     response so the client knows why it was rejected.
//
//   - ErrEmptyMessage: the connection closed before any document.
//     Health probes (listener.probeStale) do exactly this. Not an
//     error, log at Debug only.
//
//   - Anything else: malformed JSON, wrong types, truncated
//     document. Warn log with the raw error, generic "bad request"
//     response.
//
// In all three cases the connection is closed by the caller
// (serveConn's deferred conn.Close).
func (s *Server) handleDecodeError(conn net.Conn, caller wireframe.Caller, err error) {
	switch {
	case errors.Is(err, wireframe.ErrMessageTooLarge):
		logging.L.Warn("socket: message exceeds limit",
			"caller", caller.String(),
			"limit", s.codec.MaxSize,
		)
		s.trySendError(conn, caller, "message too large")

	case errors.Is(err, wireframe.ErrEmptyMessage):
		// A client that connects and immediately closes. Common
		// during listener probing and service discovery. Not
		// worth a Warn.
		logging.L.Debug("socket: empty message",
			"caller", caller.String(),
		)

	default:
		logging.L.Warn("socket: malformed request",
			"caller", caller.String(),
			"err", err,
		)
		s.trySendError(conn, caller, "bad request")
	}
}

// trySendError writes a minimal failure Response and swallows the
// write error.
//
// By the time we are here, the connection is already in a bad
// state: either the client sent something unparseable, or it sent
// too much and we stopped reading mid-document. A write may fail
// because the client has already gone, or because the decoder left
// unread bytes in the socket buffer that the client is not going
// to drain.
//
// None of this is actionable. The client sees a closed connection
// either way. Log at Debug so the failure is visible during
// troubleshooting without polluting normal operation.
func (s *Server) trySendError(conn net.Conn, caller wireframe.Caller, msg string) {
	resp := wireframe.Response{OK: false, Error: msg}
	if err := s.codec.EncodeResponse(conn, resp); err != nil {
		logging.L.Debug("socket: could not send error response",
			"caller", caller.String(),
			"err", err,
		)
	}
}

// buildCaller extracts peer credentials from the connection and
// assembles a wireframe.Caller.
//
// Transport is "socket" for external connections. When the peer's
// PID matches this process, the transport is "internal" — that
// case arises when a component inside the daemon connects to the
// socket instead of calling the panel directly. Policy can use
// this distinction to allow richer behaviour for self-calls
// without weakening the rules for external clients.
//
// Identity is always empty. rpcd does not pass session information
// through exec, and the daemon has no other way to authenticate a
// socket client beyond the kernel-provided UID/GID/PID. Any claim
// of user identity in the request body (CallerMeta) is unverified
// and deliberately ignored here — the policy layer decides whether
// to trust such claims, not the transport.
//
// peerCred returns PeerInfo{Available: false} on platforms without
// SO_PEERCRED (Windows, and any transport that cannot query the
// kernel). In that case Transport stays "socket", Peer.Available
// stays false, and the policy sees a caller with no identity at
// all — which is the safest possible default.
func (s *Server) buildCaller(conn net.Conn) wireframe.Caller {
	peer := peerCred(conn)

	transport := s.transport
	if transport == "" {
		transport = wireframe.Transport("socket")
	}
	if transport == "socket" && peer.Available && peer.PID == uint32(os.Getpid()) {
		transport = "internal"
	}

	return wireframe.Caller{
		Transport: transport,
		Peer:      peer,
	}
}
