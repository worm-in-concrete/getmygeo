//go:build !windows

package logging

import (
	"bytes"
	"log/syslog"
	"sync"
)

// SyslogSink writes each record to /dev/log.
//
// # Severity
//
// The sink inspects the serialized record for a level marker and
// calls the matching method on syslog.Writer, so that logd can
// filter by severity (logread -e daemon.err) without parsing the
// message text. Both handler shapes are recognized:
//
//	TextHandler: time=... level=ERROR msg=...
//	JSONHandler: {"time":"...","level":"ERROR","msg":"..."}
//
// Recovering the level from the bytes is deliberate. A Sink sees
// only the output of the handler chain, where the slog.Level has
// already been consumed and embedded as text. Parsing it back keeps
// the Sink interface uniform across transports; the alternative —
// a type implementing slog.Handler directly — would break that
// uniformity for one transport and require a separate wiring path
// in Init. The cost is a few bytes.Contains scans per record,
// negligible next to the syslog write itself.
//
// # Fallback
//
// SyslogSink is not a substitute for stderr; it is a parallel
// channel. On OpenWRT a daemon may keep both a WriterSink(stderr)
// and a SyslogSink behind a MultiSink when debugging is wanted on
// top of the normal logd flow.
type SyslogSink struct {
	mu     sync.Mutex
	w      *syslog.Writer
	closed bool
}

// NewSyslogSink opens a connection to the local syslog socket.
//
// tag is the program name, prefixed to every record (visible in
// logread). facility is the category, normally LOG_DAEMON for
// services; LOG_LOCAL0..LOG_LOCAL7 are convenient for debugging so
// that a service's records do not mix with system messages.
//
// Returns an error if /dev/log is unavailable — a container without
// a syslog daemon, or a Windows host. The caller is expected to
// provide a fallback (NewStderrSink).
func NewSyslogSink(tag string, facility syslog.Priority) (*SyslogSink, error) {
	w, err := syslog.New(facility|syslog.LOG_INFO, tag)
	if err != nil {
		return nil, err
	}
	return &SyslogSink{w: w}, nil
}

func (s *SyslogSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed || s.w == nil {
		return 0, nil
	}

	msg := sanitizeForSyslog(p)

	var err error
	switch {
	case hasLevel(p, "ERROR"):
		err = s.w.Err(msg)
	case hasLevel(p, "WARN"):
		err = s.w.Warning(msg)
	case hasLevel(p, "DEBUG"):
		err = s.w.Debug(msg)
	default:
		// INFO and any unrecognized level fall through to Info.
		// A missing marker is not an error — records from a
		// custom handler may not carry one.
		err = s.w.Info(msg)
	}
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

// Close is idempotent. syslog.Writer.Close may be called more than
// once, but the second call returns "use of closed network
// connection"; the flag prevents the second call from being made at
// all, so the return value stays meaningful on the first.
func (s *SyslogSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.w == nil {
		return nil
	}
	err := s.w.Close()
	s.w = nil
	return err
}

// hasLevel reports whether the serialized record carries the given
// level marker.
//
// Two shapes are recognized, matching the two standard handlers:
// TextHandler writes "level=ERROR", JSONHandler writes
// "level":"ERROR". For the text shape the marker must be preceded
// by a space, a tab, or start-of-buffer.
//
// This is a heuristic, not a parse. A record whose message happens
// to contain " level=ERROR" — an upstream error echoed into a log
// line, a config dump, a stack trace — is classified as ERROR even
// if its own level is INFO. The failure direction is safe: an
// over-classified record reaches logd at a higher severity than it
// deserves, not lower. Correct severity would require the level to
// be carried out of band, which the Sink interface does not provide;
// see the package comment for why the parse-back approach was
// chosen over a dedicated slog.Handler.
func hasLevel(p []byte, level string) bool {
	jsonMarker := []byte(`"level":"` + level + `"`)
	if bytes.Contains(p, jsonMarker) {
		return true
	}

	textMarker := []byte("level=" + level)
	idx := bytes.Index(p, textMarker)
	if idx < 0 {
		return false
	}
	if idx == 0 {
		return true
	}
	prev := p[idx-1]
	return prev == ' ' || prev == '\t'
}

// newlineSuffix is a package-level slice so that the trailing
// newline trim does not allocate a one-byte slice on every write.
// bytes.TrimSuffix does not mutate its suffix argument.
var newlineSuffix = []byte{'\n'}

// sanitizeForSyslog reduces a record to a single line.
//
// Syslog (and logd in particular) treats every '\n' byte as a hard
// boundary between log records: one multi-line record would be
// split into several independent entries. Even with JSONHandler
// there are edge cases — third-party handlers, manual writes — so
// the final guard belongs in the transport.
//
// Fast path: no '\n', no '\r', and no trailing separator — return
// the input slice unchanged, minus the one trailing '\n' that
// TextHandler always appends. The slow path fires only on genuinely
// multi-line records: stack traces, config dumps.
func sanitizeForSyslog(p []byte) string {
	p = bytes.TrimSuffix(p, newlineSuffix)

	if !bytes.ContainsAny(p, "\n\r") {
		return string(p)
	}

	buf := make([]byte, 0, len(p)+16)
	for _, b := range p {
		switch b {
		case '\n':
			buf = append(buf, '\\', 'n')
		case '\r':
			buf = append(buf, '\\', 'r')
		default:
			buf = append(buf, b)
		}
	}
	return string(buf)
}