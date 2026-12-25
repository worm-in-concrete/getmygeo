// Package state stores persistent per-list metadata in state.json
// inside the configured state directory (sandbox.State).
//
// state.json deliberately contains metadata only — never cached list
// bodies or raw downloads. It tracks HTTP validators (ETag,
// Last-Modified), content hash, deployed size, source format, timestamps,
// last error, and record counts (used by sanity checks and UI counters).
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"

	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
)

const (
	// FileName is the metadata store filename inside state_dir.
	FileName = "state.json"

	// schemaVersion is bumped on incompatible layout changes.
	schemaVersion = 1
)

// SourceValidator holds HTTP caching metadata for one source URL in a
// multi-source list.
type SourceValidator struct {
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
	SHA256       string `json:"sha256,omitempty"`
}

// Entry holds metadata for a single configured list.
type Entry struct {
	ETag             string                     `json:"etag,omitempty"`
	LastModified     string                     `json:"last_modified,omitempty"`
	SHA256           string                     `json:"sha256,omitempty"`
	Size             int64                      `json:"size,omitempty"`
	SourceFormat     string                     `json:"source_format,omitempty"`
	SourceValidators map[string]SourceValidator `json:"source_validators,omitempty"`
	LastChecked      int64                      `json:"last_checked,omitempty"`
	LastUpdated      int64                      `json:"last_updated,omitempty"`
	LastError        string                     `json:"last_error,omitempty"`
	RecordCount      int                        `json:"record_count,omitempty"`
	BaselineCount    int                        `json:"baseline_count,omitempty"`
	NotModified      bool                       `json:"not_modified,omitempty"`
}

type fileData struct {
	Version int              `json:"version"`
	Lists   map[string]Entry `json:"lists"`
}

// Store is a thread-safe, metadata-only JSON store.
//
// In-memory mutations are guarded by mu; disk writes are serialized by
// saveMu and always go through sandbox.WriteFileAtomic(sandbox.State, ...)
// so concurrent pipeline completions cannot race on the temp file.
type Store struct {
	mu     sync.RWMutex
	saveMu sync.Mutex
	path   string
	data   fileData
}

// New creates an empty metadata store bound to the given state.json path.
func New(path string) *Store {
	return &Store{
		path: path,
		data: fileData{
			Version: schemaVersion,
			Lists:   make(map[string]Entry),
		},
	}
}

// Path returns the current state.json path.
func (s *Store) Path() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.path
}

// SetPath updates the target state.json path (for example after a
// config reload changes path_state_dir).
func (s *Store) SetPath(path string) {
	s.mu.Lock()
	s.path = path
	s.mu.Unlock()
}

// Load reads state.json through sb (sandbox.State).
//
// A missing file is treated as an empty store. Corrupt JSON is logged
// and reset to an empty store so a damaged metadata file never prevents
// the daemon from starting.
func (s *Store) Load(sb *sandbox.Sandbox) error {
	if sb == nil {
		return errors.New("state: nil sandbox")
	}
	s.mu.RLock()
	path := s.path
	s.mu.RUnlock()

	if path == "" {
		return errors.New("state: empty path")
	}

	raw, err := sb.ReadFile(sandbox.State, path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			logging.L.Debug("state: file not present, starting empty", "path", path)
			return nil
		}
		return fmt.Errorf("state: read %s: %w", path, err)
	}

	var parsed fileData
	if err := json.Unmarshal(raw, &parsed); err != nil {
		logging.L.Warn("state: corrupt metadata file, resetting",
			"path", path, "err", err)
		s.mu.Lock()
		s.data = fileData{
			Version: schemaVersion,
			Lists:   make(map[string]Entry),
		}
		s.mu.Unlock()
		return nil
	}
	if parsed.Lists == nil {
		parsed.Lists = make(map[string]Entry)
	}
	parsed.Version = schemaVersion

	s.mu.Lock()
	s.data = parsed
	s.mu.Unlock()

	logging.L.Info("state: loaded metadata",
		"path", path,
		"entries", len(parsed.Lists))
	return nil
}

// Get returns a copy of the metadata entry for name.
func (s *Store) Get(name string) (Entry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.data.Lists[name]
	return e, ok
}

// Update mutates the metadata entry for name in place (creating a zero
// entry if absent) and returns the updated value.
func (s *Store) Update(name string, fn func(*Entry)) Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.Lists == nil {
		s.data.Lists = make(map[string]Entry)
	}
	e := s.data.Lists[name]
	if fn != nil {
		fn(&e)
	}
	s.data.Lists[name] = e
	return e
}

// Rename moves metadata from oldName to newName if present.
func (s *Store) Rename(oldName, newName string) {
	if oldName == newName || oldName == "" || newName == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.data.Lists[oldName]
	if !ok {
		return
	}
	if s.data.Lists == nil {
		s.data.Lists = make(map[string]Entry)
	}
	s.data.Lists[newName] = e
	delete(s.data.Lists, oldName)
}

// Delete removes the metadata entry for name.
func (s *Store) Delete(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data.Lists, name)
}

// Snapshot returns a shallow copy of all entries.
func (s *Store) Snapshot() map[string]Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]Entry, len(s.data.Lists))
	for k, v := range s.data.Lists {
		out[k] = v
	}
	return out
}

// Save atomically persists the current metadata snapshot through sb
// (sandbox.State).
func (s *Store) Save(sb *sandbox.Sandbox) error {
	if sb == nil {
		return errors.New("state: nil sandbox")
	}

	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	s.mu.RLock()
	path := s.path
	snap := fileData{
		Version: schemaVersion,
		Lists:   make(map[string]Entry, len(s.data.Lists)),
	}
	for k, v := range s.data.Lists {
		snap.Lists[k] = v
	}
	s.mu.RUnlock()

	if path == "" {
		return errors.New("state: empty path")
	}

	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("state: marshal: %w", err)
	}
	raw = append(raw, '\n')

	if err := sb.WriteFileAtomic(sandbox.State, path, raw); err != nil {
		return fmt.Errorf("state: save %s: %w", path, err)
	}
	return nil
}
