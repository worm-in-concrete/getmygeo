package logging

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Default rotation sizes (in KiB) for file logging.
const (
	DefaultLogMaxKB    = 1024
	DefaultLogOldMaxKB = 2048
)

// RotatingOptions configures RotatingFileSink.
type RotatingOptions struct {
	Path         string
	OldPath      string // optional; defaults to OldLogPath(Path)
	MaxBytes     int64  // max size of active .log before rotating into .old (<= 0 disables size rotation)
	OldMaxBytes  int64  // max size of .old; older bytes discarded (<= 0 drops overflow without .old)
	RotateOnOpen bool   // if true, move existing non-empty .log into .old on open (-clear)
	Now          func() time.Time
}

// RotatingFileSink writes logs to Path and rotates overflow into OldPath
// with a timestamped separator. OldPath is trimmed to OldMaxBytes by
// discarding the oldest bytes (aligned to line boundaries when possible).
type RotatingFileSink struct {
	mu          sync.Mutex
	path        string
	oldPath     string
	maxBytes    int64
	oldMaxBytes int64
	now         func() time.Time

	f      *os.File
	size   int64
	closed bool
}

// OldLogPath derives the archive path for a log file:
// "/var/log/getmygeo.log" -> "/var/log/getmygeo.old",
// "/var/log/gmg" -> "/var/log/gmg.old".
func OldLogPath(path string) string {
	if strings.HasSuffix(path, ".log") {
		return strings.TrimSuffix(path, ".log") + ".old"
	}
	return path + ".old"
}

// OpenRotatingFileSink opens or creates the configured log file.
// When RotateOnOpen is set, any existing non-empty log file is rotated into
// OldPath with a restart separator before starting a fresh active log.
func OpenRotatingFileSink(opts RotatingOptions) (*RotatingFileSink, error) {
	if opts.Path == "" {
		return nil, fmt.Errorf("logging: empty log path")
	}
	path := filepath.Clean(opts.Path)
	oldPath := opts.OldPath
	if oldPath == "" {
		oldPath = OldLogPath(path)
	} else {
		oldPath = filepath.Clean(oldPath)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("logging: mkdir %s: %w", filepath.Dir(path), err)
	}

	flags := os.O_CREATE | os.O_WRONLY
	rotated := false
	if opts.RotateOnOpen {
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			if rerr := rotateFileToOld(path, oldPath, opts.OldMaxBytes, "rotated on restart", nowFn()); rerr != nil {
				return nil, fmt.Errorf("logging: rotate on restart: %w", rerr)
			}
			rotated = true
		}
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_APPEND
	}

	if opts.OldMaxBytes > 0 && !rotated {
		_ = trimFileToMax(oldPath, opts.OldMaxBytes)
	}

	f, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return nil, fmt.Errorf("logging: open %s: %w", path, err)
	}

	var size int64
	if !opts.RotateOnOpen {
		if info, serr := f.Stat(); serr == nil {
			size = info.Size()
		}
	}

	return &RotatingFileSink{
		path:        path,
		oldPath:     oldPath,
		maxBytes:    opts.MaxBytes,
		oldMaxBytes: opts.OldMaxBytes,
		now:         nowFn,
		f:           f,
		size:        size,
	}, nil
}

// Path returns the active .log file path.
func (s *RotatingFileSink) Path() string { return s.path }

// OldPath returns the archive .old file path.
func (s *RotatingFileSink) OldPath() string { return s.oldPath }

// Write appends p to the active log, rotating the existing active log into
// OldPath first when adding p would exceed MaxBytes.
func (s *RotatingFileSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.f == nil {
		return 0, os.ErrClosed
	}

	if s.maxBytes > 0 && s.size > 0 && s.size+int64(len(p)) > s.maxBytes {
		if err := s.rotateLocked("rotated"); err != nil {
			// Best-effort recovery: keep writing to the active file.
			if s.f == nil {
				f, oerr := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
				if oerr != nil {
					return 0, err
				}
				s.f = f
				if info, serr := f.Stat(); serr == nil {
					s.size = info.Size()
				}
			}
		}
	}

	n, err := s.f.Write(p)
	s.size += int64(n)
	return n, err
}

// Close closes the underlying active log file. Idempotent.
func (s *RotatingFileSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.f == nil {
		return nil
	}
	err := s.f.Close()
	s.f = nil
	return err
}

func (s *RotatingFileSink) rotateLocked(reason string) error {
	if s.f != nil {
		_ = s.f.Close()
		s.f = nil
	}
	if err := rotateFileToOld(s.path, s.oldPath, s.oldMaxBytes, reason, s.now()); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	s.f = f
	s.size = 0
	return nil
}

func rotateFileToOld(logPath, oldPath string, oldMaxBytes int64, reason string, at time.Time) error {
	if oldMaxBytes <= 0 {
		return nil
	}
	info, err := os.Stat(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	logSize := info.Size()
	if logSize <= 0 {
		return nil
	}

	sep := []byte(fmt.Sprintf("--- %s %s ---\n", reason, at.UTC().Format(time.RFC3339)))

	var out []byte
	switch {
	case int64(len(sep)) >= oldMaxBytes:
		tail, rerr := readFileTail(logPath, oldMaxBytes, true)
		if rerr != nil {
			return rerr
		}
		out = tail

	case logSize+int64(len(sep)) >= oldMaxBytes:
		budget := oldMaxBytes - int64(len(sep))
		tail, rerr := readFileTail(logPath, budget, true)
		if rerr != nil {
			return rerr
		}
		out = make([]byte, 0, len(sep)+len(tail))
		out = append(out, sep...)
		out = append(out, tail...)

	default:
		logData, rerr := readFileTail(logPath, logSize, false)
		if rerr != nil {
			return rerr
		}
		keepOld := oldMaxBytes - int64(len(sep)) - int64(len(logData))
		var oldTail []byte
		if keepOld > 0 {
			oldTail, rerr = readFileTail(oldPath, keepOld, true)
			if rerr != nil && !os.IsNotExist(rerr) {
				return rerr
			}
		}
		if len(oldTail) > 0 && oldTail[len(oldTail)-1] != '\n' {
			if int64(len(oldTail))+1+int64(len(sep))+int64(len(logData)) > oldMaxBytes {
				oldTail = dropLeadingBytes(oldTail, 1)
			}
			out = make([]byte, 0, len(oldTail)+1+len(sep)+len(logData))
			out = append(out, oldTail...)
			out = append(out, '\n')
			out = append(out, sep...)
			out = append(out, logData...)
		} else {
			out = make([]byte, 0, len(oldTail)+len(sep)+len(logData))
			out = append(out, oldTail...)
			out = append(out, sep...)
			out = append(out, logData...)
		}
	}

	return writeFileAtomic(oldPath, out, 0o644)
}

func trimFileToMax(path string, maxBytes int64) error {
	if maxBytes <= 0 {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() <= maxBytes {
		return err
	}
	tail, err := readFileTail(path, maxBytes, true)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, tail, 0o644)
}

func readFileTail(path string, maxBytes int64, alignLine bool) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size == 0 {
		return nil, nil
	}
	start := int64(0)
	if size > maxBytes {
		start = size - maxBytes
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return nil, err
		}
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, err
	}
	if alignLine && start > 0 {
		if idx := bytes.IndexByte(buf, '\n'); idx >= 0 && idx+1 < len(buf) {
			buf = buf[idx+1:]
		}
	}
	return buf, nil
}

func dropLeadingBytes(b []byte, n int) []byte {
	if n >= len(b) {
		return nil
	}
	out := b[n:]
	if idx := bytes.IndexByte(out, '\n'); idx >= 0 && idx+1 < len(out) {
		return out[idx+1:]
	}
	return out
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
