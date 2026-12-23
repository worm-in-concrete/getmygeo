package logging

import (
	"io"
	"os"
	"sync"
)

// Sink is the destination for serialized log records.
//
// In this architecture the logger is a streaming translator: a
// slog.Record becomes bytes through TextHandler/JSONHandler and is
// handed to a Sink. Where those bytes go is the Sink's concern, not
// the logger's. The logger knows nothing about syslog, files,
// rotation, or the network.
//
// CONTRACT:
//   - Write must be safe for concurrent use. The global L may write
//     from any goroutine, and a Sink cannot assume otherwise.
//   - Close is called once during graceful shutdown. After Close,
//     Write is not called.
//   - Close must be idempotent: a second call is not an error.
type Sink interface {
	io.Writer
	Close() error
}

// ─────────────────────────────────────────────────────────────────────────
//  WriterSink — adapter for any io.Writer
// ─────────────────────────────────────────────────────────────────────────

// WriterSink adapts an arbitrary io.Writer to a Sink.
//
// The mutex protects against races between goroutines writing
// through one Writer when the Writer itself is not thread-safe
// (bytes.Buffer, for example). os.File and net.Conn are thread-safe
// on their own, but holding the mutex here is cheaper than proving
// that in every case.
//
// Ownership is a construction-time decision. A sink built with
// NewWriterSink does not close its Writer on Close — this is the
// right default for os.Stderr, whose lifetime belongs to the
// runtime, and for resources opened by the caller. A sink built
// with NewOwnedWriterSink does close its Writer; use it when the
// sink is the sole owner, such as a log file opened by pickSink.
type WriterSink struct {
	mu     sync.Mutex
	w      io.Writer
	owned  bool
	closed bool
}

// NewWriterSink returns a non-owning Sink around w.
//
// Close is a no-op. This is safe to call any number of times on the
// same writer; closing os.Stderr for the whole process from one
// sink is exactly the class of bug this constructor avoids.
func NewWriterSink(w io.Writer) *WriterSink {
	return &WriterSink{w: w}
}

// NewOwnedWriterSink returns a Sink that closes w on Close.
//
// The Writer must also implement io.Closer for the close to happen;
// a plain io.Writer is accepted but its Close is a no-op. Failing
// hard on a non-closer would turn a shutdown into a crash over a
// logging resource — worse than leaking one fd in a process that is
// about to exit.
func NewOwnedWriterSink(w io.Writer) *WriterSink {
	return &WriterSink{w: w, owned: true}
}

// NewStderrSink returns a Sink that writes to stderr.
//
// This is the universal fallback that works everywhere: on OpenWRT
// under procd, stderr goes to logd automatically; on systemd, to
// the journal; on a dev host, to the terminal. The sink does not
// try to open /dev/log itself — for explicit syslog, use
// NewSyslogSink.
func NewStderrSink() *WriterSink {
	return NewWriterSink(os.Stderr)
}

func (s *WriterSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// Close releases the underlying Writer if the sink owns it.
//
// Idempotent: a second call returns nil without touching the
// resource. A non-owning sink records the close but leaves the
// Writer alone, so NewStderrSink can be instantiated repeatedly
// without one instance tearing down stderr for the process.
func (s *WriterSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if !s.owned {
		return nil
	}
	if c, ok := s.w.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// ─────────────────────────────────────────────────────────────────────────
//  NopSink — stub
// ─────────────────────────────────────────────────────────────────────────

// NopSink discards every record. Useful in tests that need an
// initialized logger without producing output, and for the "logging
// fully disabled" mode without rebuilding the handler chain.
type NopSink struct{}

func (NopSink) Write(p []byte) (int, error) { return len(p), nil }
func (NopSink) Close() error                { return nil }

// ─────────────────────────────────────────────────────────────────────────
//  MultiSink — fan-out to several sinks
// ─────────────────────────────────────────────────────────────────────────

// MultiSink duplicates every record into all nested sinks.
//
// Useful in transitional modes: write to stderr for terminal
// debugging and to syslog for production at the same time, for
// example.
//
// No mutex is needed here: MultiSink has no mutable state of its
// own, and the sink list is immutable after construction. Each
// nested sink is responsible for its own thread safety (see the
// Sink contract).
//
// Ordering between different sinks is not guaranteed: two
// concurrent writes may arrive at sink1 in one order and at sink2
// in another. For logging this does not matter — records are
// separated in time anyway, and cross-sink ordering is not
// something anyone checks.
//
// A write is considered successful if at least one sink accepted
// it. Otherwise slog would start returning errors from Handle with
// nowhere to report them — we would be stuck. Logging is best
// effort.
type MultiSink struct {
	sinks []Sink
}

func NewMultiSink(sinks ...Sink) *MultiSink {
	return &MultiSink{sinks: sinks}
}

func (m *MultiSink) Write(p []byte) (int, error) {
	// Fast path: a single sink — skip the loop and the error
	// collection.
	if len(m.sinks) == 1 {
		return m.sinks[0].Write(p)
	}

	var firstErr error
	for _, s := range m.sinks {
		if _, err := s.Write(p); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return len(p), firstErr
}

// Close closes every nested sink. Idempotent at the MultiSink level
// to the extent each nested sink is idempotent; a second Close
// delegates to the same sinks and returns whatever they return on
// their second call.
func (m *MultiSink) Close() error {
	if len(m.sinks) == 1 {
		return m.sinks[0].Close()
	}

	var firstErr error
	for _, s := range m.sinks {
		if err := s.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}