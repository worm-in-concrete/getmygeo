// Package sandbox confines filesystem operations to a set of
// allowed directories.
//
// The sandbox is organized around three categories of paths, each
// with its own list of allowed roots:
//
//	Tmp      — working files: downloads, intermediate conversions.
//	           Usually /tmp/getmygeo, lost on reboot.
//
//	Output   — compiled artifacts that VPN cores read: .dat, .srs,
//	           .txt. Usually /etc/dae or /usr/share/v2ray.
//
//	Configs  — directories holding VPN core configuration files.
//	           Usually /etc/sing-box. Used by commands that edit
//	           live configs, not by the update pipeline.
//
//	State    — persistent daemon metadata (state.json). Usually
//	           /var/lib/getmygeo. Never stores cached list bodies.
//
//	Input    — optional read-only local source files consumed by
//	           the update pipeline (e.g. /etc/getmygeo/input).
//
// The category is passed explicitly on every operation. This makes
// accidental cross-category writes impossible to miss: a deploy
// step that tries to write into /tmp is rejected, not silently
// accepted just because /tmp happens to be a sandbox root.
//
// # Safety
//
// The implementation is built on os.Root (Go 1.24+), which confines
// all operations to a directory at the kernel level. Unlike lexical
// path checks, os.Root is not vulnerable to symlink escapes or
// TOCTOU races: the kernel itself refuses to follow a symlink that
// would leave the root, and there is no window between validation
// and use.
//
// os.Root is not a full sandbox. It does not block bind mounts,
// special device files, or /proc-style filesystem behavior. It is
// a defense against unintentional path traversal, not a substitute
// for a container.
package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"getmygeo/internal/logging"
)

// Category selects which set of allowed roots a path is checked
// against. Every operation requires an explicit category so that a
// mistake is caught at the boundary rather than silently resolved
// against the wrong root.
type Category int

const (
	// Tmp holds temporary files: downloads, intermediate
	// conversions. Files here are expected to be short-lived.
	Tmp Category = iota

	// Output holds compiled artifacts consumed by VPN cores:
	// .dat, .srs, .txt.
	Output

	// Configs holds directories containing VPN core configuration
	// files, for commands that edit live configs.
	Configs

	// State holds persistent daemon metadata such as state.json.
	State

	// Input holds optional read-only local source files.
	Input
)

func (c Category) String() string {
	switch c {
	case Tmp:
		return "tmp"
	case Output:
		return "output"
	case Configs:
		return "configs"
	case State:
		return "state"
	case Input:
		return "input"
	default:
		return fmt.Sprintf("category(%d)", int(c))
	}
}

// numCategories is the number of Category values. Used to size the
// per-category arrays in Sandbox.
const numCategories = 5

// AtomicTempSuffix identifies temporary sibling files created by
// WriteFileAtomic and WriteStreamAtomic so startup recovery can prune them
// after an unclean shutdown without touching unrelated files.
const AtomicTempSuffix = ".gmg.tmp"

// Roots holds the configured directories for each category.
//
// A category with no paths is allowed: operations that target it
// will be rejected with a clear "category not configured" error,
// which is more informative than "permission denied" or "outside
// of sandbox".
type Roots struct {
	Tmp     []string
	Output  []string
	Configs []string
	State   []string
	Input   []string
}

// pathsFor returns the slice of paths for a category.
func (r Roots) pathsFor(cat Category) []string {
	switch cat {
	case Tmp:
		return r.Tmp
	case Output:
		return r.Output
	case Configs:
		return r.Configs
	case State:
		return r.State
	case Input:
		return r.Input
	default:
		return nil
	}
}

// Sandbox confines file operations to the configured roots.
//
// A Sandbox is safe for concurrent use. It is created once at
// daemon startup and lives for the process lifetime. Close should
// be called on graceful shutdown to release the underlying
// directory handles.
type Sandbox struct {
	// roots[cat][i] is the os.Root for paths[cat][i].
	roots [numCategories][]*os.Root
	paths [numCategories][]string

	mu sync.Mutex
}

// New opens a sandbox with the given roots.
//
// Every configured path is cleaned and opened with os.OpenRoot. If
// a directory does not exist, it is created first: on first boot
// the daemon's tmp and output directories may not be present yet.
//
// New does not require every category to be populated. A category
// with an empty path list is valid; operations against it will
// fail at resolve time with a clear error.
//
// Returns an error if any configured root cannot be created or
// opened. If construction fails partway through, every root that
// was already opened is closed before returning.
// RootOpener opens a configured root directory for cat and returns a kernel-
// confined *os.Root. Privilege-separated children supply an opener backed by
// broker SCM_RIGHTS descriptor passing so ancestor directory traverse modes do
// not block access to configured roots.
type RootOpener func(cat Category, path string) (*os.Root, error)

func New(r Roots) (*Sandbox, error) {
	return NewWithOpener(r, nil)
}

// NewWithOpener opens a sandbox with the given roots using opener when non-nil,
// or local os.OpenRoot (creating missing non-Input roots) when opener is nil.
func NewWithOpener(r Roots, opener RootOpener) (*Sandbox, error) {
	sb := &Sandbox{}

	catList := []struct {
		cat   Category
		paths []string
	}{
		{Tmp, r.Tmp},
		{Output, r.Output},
		{Configs, r.Configs},
		{State, r.State},
		{Input, r.Input},
	}

	// Detect roots that appear in more than one category. This is
	// not an error — a dev host may legitimately put everything
	// under one directory — but it usually means a configuration
	// mistake, and it defeats the whole point of categorization.
	seen := make(map[string]Category)
	for _, e := range catList {
		for _, p := range e.paths {
			cleaned := filepath.Clean(p)
			if prev, ok := seen[cleaned]; ok {
				logging.L.Warn("sandbox: root in multiple categories",
					"path", cleaned,
					"first", prev.String(),
					"second", e.cat.String())
			} else {
				seen[cleaned] = e.cat
			}
		}
	}

	for _, e := range catList {
		for _, p := range e.paths {
			if p == "" {
				continue
			}
			cleaned := filepath.Clean(p)

			var (
				root *os.Root
				err  error
			)
			if opener != nil {
				root, err = opener(e.cat, cleaned)
				if err != nil {
					sb.Close()
					logging.L.Error("sandbox: cannot open root",
						"category", e.cat.String(),
						"path", cleaned,
						"err", err)
					return nil, fmt.Errorf("sandbox: open root %s: %w", cleaned, err)
				}
			} else {
				// Input roots are read-only and user-managed; never try to
				// create them as a side effect of daemon startup.
				if e.cat != Input {
					if _, err := os.Stat(cleaned); err != nil {
						if !errors.Is(err, os.ErrNotExist) {
							sb.Close()
							logging.L.Error("sandbox: cannot access root",
								"category", e.cat.String(),
								"path", cleaned,
								"err", err)
							return nil, fmt.Errorf("sandbox: access root %s: %w", cleaned, err)
						}
						if err := os.MkdirAll(cleaned, 0755); err != nil {
							sb.Close()
							logging.L.Error("sandbox: cannot create root",
								"category", e.cat.String(),
								"path", cleaned,
								"err", err)
							return nil, fmt.Errorf("sandbox: create root %s: %w", cleaned, err)
						}
					}
				}

				root, err = os.OpenRoot(cleaned)
				if err != nil {
					sb.Close()
					logging.L.Error("sandbox: cannot open root",
						"category", e.cat.String(),
						"path", cleaned,
						"err", err)
					return nil, fmt.Errorf("sandbox: open root %s: %w", cleaned, err)
				}
			}

			sb.roots[e.cat] = append(sb.roots[e.cat], root)
			sb.paths[e.cat] = append(sb.paths[e.cat], cleaned)
			logging.L.Debug("sandbox: root opened",
				"category", e.cat.String(),
				"path", cleaned)
		}
	}

	total := 0
	for _, r := range sb.roots {
		total += len(r)
	}
	if total == 0 {
		return nil, errors.New("sandbox: no roots configured")
	}

	logging.L.Info("sandbox: initialized",
		"tmp", len(sb.roots[Tmp]),
		"output", len(sb.roots[Output]),
		"configs", len(sb.roots[Configs]),
		"state", len(sb.roots[State]),
		"input", len(sb.roots[Input]))
	return sb, nil
}

// Close releases all directory handles. Idempotent.
func (s *Sandbox) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var firstErr error
	for cat := range s.roots {
		for i, root := range s.roots[cat] {
			if root == nil {
				continue
			}
			if err := root.Close(); err != nil {
				logging.L.Warn("sandbox: root close failed",
					"category", Category(cat).String(),
					"path", s.paths[cat][i],
					"err", err)
				if firstErr == nil {
					firstErr = err
				}
			}
		}
	}
	s.roots = [numCategories][]*os.Root{}
	s.paths = [numCategories][]string{}
	return firstErr
}

// Root returns the first configured path for a category, or "" if
// the category is not configured.
//
// Callers that need to build a path (say, a temporary download
// file) use this to find out where to put it. Sandbox does not
// construct paths itself: names, extensions, and directory layouts
// are the caller's domain.
func (s *Sandbox) Root(cat Category) string {
	if cat < 0 || int(cat) >= numCategories {
		return ""
	}
	if len(s.paths[cat]) == 0 {
		return ""
	}
	return s.paths[cat][0]
}

// Roots returns every configured path for a category as a copy.
// Modifying the result does not affect the sandbox.
func (s *Sandbox) Roots(cat Category) []string {
	if cat < 0 || int(cat) >= numCategories {
		return nil
	}
	out := make([]string, len(s.paths[cat]))
	copy(out, s.paths[cat])
	return out
}

// ─────────────────────────────────────────────────────────────────────────
//  Path resolution
// ─────────────────────────────────────────────────────────────────────────

// resolve maps an absolute path to one of the roots of the given
// category and returns the root handle plus a relative path
// suitable for os.Root.
//
// The relative path is slash-separated on all platforms, which is
// what os.Root expects. Root selection is based on filepath.Rel:
// if the relative path does not start with "..", the target is
// inside the root.
//
// This check is lexical. The actual escape prevention happens
// inside os.Root at the kernel level; resolve only picks the right
// root and produces a clean relative path.
func (s *Sandbox) resolve(cat Category, path string) (*os.Root, string, error) {
	if cat < 0 || int(cat) >= numCategories {
		return nil, "", fmt.Errorf("sandbox: invalid category %d", int(cat))
	}
	if path == "" {
		return nil, "", errors.New("sandbox: empty path")
	}
	if len(s.roots[cat]) == 0 {
		return nil, "", fmt.Errorf("sandbox: category %s not configured", cat)
	}

	cleaned := filepath.Clean(path)

	for i, rootPath := range s.paths[cat] {
		rel, err := filepath.Rel(rootPath, cleaned)
		if err != nil {
			continue
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			continue
		}

		rel = filepath.ToSlash(rel)
		if rel == "" {
			rel = "."
		}
		return s.roots[cat][i], rel, nil
	}

	return nil, "", fmt.Errorf("sandbox: path %q is outside of %s roots",
		path, cat)
}

// ─────────────────────────────────────────────────────────────────────────
//  Write operations
// ─────────────────────────────────────────────────────────────────────────

// resolveWrite rejects mutations against read-only categories before
// delegating to resolve.
func (s *Sandbox) resolveWrite(cat Category, path string) (*os.Root, string, error) {
	if cat == Input {
		return nil, "", errors.New("sandbox: input category is read-only")
	}
	return s.resolve(cat, path)
}

// WriteFile writes data to path in the given category.
//
// The parent directory is created if necessary. The write is not
// atomic: readers may see a partial file. For atomic replacement
// use WriteFileAtomic.
func (s *Sandbox) WriteFile(cat Category, path string, data []byte) error {
	root, rel, err := s.resolveWrite(cat, path)
	if err != nil {
		logging.L.Warn("sandbox: write rejected",
			"category", cat.String(),
			"path", path,
			"err", err)
		return err
	}

	if dir := filepath.Dir(rel); dir != "." {
		if err := root.MkdirAll(filepath.ToSlash(dir), 0755); err != nil {
			logging.L.Error("sandbox: mkdir failed",
				"category", cat.String(),
				"path", path,
				"dir", dir,
				"err", err)
			return fmt.Errorf("sandbox: mkdir %s: %w", dir, err)
		}
	}

	if err := root.WriteFile(rel, data, 0644); err != nil {
		logging.L.Error("sandbox: write failed",
			"category", cat.String(),
			"path", path,
			"err", err)
		return fmt.Errorf("sandbox: write %s: %w", path, err)
	}

	logging.L.Debug("sandbox: wrote",
		"category", cat.String(),
		"path", path,
		"size", len(data))
	return nil
}

// WriteFileAtomic writes data to path using a temporary file and a
// rename, so that readers never observe a partially written file.
//
// The temporary file is created in the same directory as the
// target, so the final rename stays within one filesystem and is
// therefore atomic.
func (s *Sandbox) WriteFileAtomic(cat Category, path string, data []byte) error {
	root, rel, err := s.resolveWrite(cat, path)
	if err != nil {
		logging.L.Warn("sandbox: atomic write rejected",
			"category", cat.String(),
			"path", path,
			"err", err)
		return err
	}

	if dir := filepath.Dir(rel); dir != "." {
		if err := root.MkdirAll(filepath.ToSlash(dir), 0755); err != nil {
			logging.L.Error("sandbox: mkdir failed",
				"category", cat.String(),
				"path", path,
				"dir", dir,
				"err", err)
			return fmt.Errorf("sandbox: mkdir %s: %w", dir, err)
		}
	}

	tmpRel := rel + AtomicTempSuffix
	f, err := root.Create(tmpRel)
	if err != nil {
		logging.L.Error("sandbox: create temp failed",
			"category", cat.String(),
			"path", path,
			"tmp", tmpRel,
			"err", err)
		return fmt.Errorf("sandbox: create temp %s: %w", tmpRel, err)
	}

	if _, err := f.Write(data); err != nil {
		f.Close()
		_ = root.Remove(tmpRel)
		logging.L.Error("sandbox: write temp failed",
			"category", cat.String(),
			"path", path,
			"tmp", tmpRel,
			"err", err)
		return fmt.Errorf("sandbox: write temp %s: %w", tmpRel, err)
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmpRel)
		logging.L.Error("sandbox: close temp failed",
			"category", cat.String(),
			"path", path,
			"tmp", tmpRel,
			"err", err)
		return fmt.Errorf("sandbox: close temp %s: %w", tmpRel, err)
	}

	if err := root.Rename(tmpRel, rel); err != nil {
		_ = root.Remove(tmpRel)
		logging.L.Error("sandbox: rename failed",
			"category", cat.String(),
			"path", path,
			"tmp", tmpRel,
			"err", err)
		return fmt.Errorf("sandbox: rename %s -> %s: %w", tmpRel, rel, err)
	}

	logging.L.Debug("sandbox: atomic write",
		"category", cat.String(),
		"path", path,
		"size", len(data))
	return nil
}

// WriteStream writes src to path. The parent directory is created
// if necessary. The write is not atomic.
func (s *Sandbox) WriteStream(cat Category, path string, src io.Reader) error {
	root, rel, err := s.resolveWrite(cat, path)
	if err != nil {
		logging.L.Warn("sandbox: stream write rejected",
			"category", cat.String(),
			"path", path,
			"err", err)
		return err
	}

	if dir := filepath.Dir(rel); dir != "." {
		if err := root.MkdirAll(filepath.ToSlash(dir), 0755); err != nil {
			logging.L.Error("sandbox: mkdir failed",
				"category", cat.String(),
				"path", path,
				"dir", dir,
				"err", err)
			return fmt.Errorf("sandbox: mkdir %s: %w", dir, err)
		}
	}

	f, err := root.Create(rel)
	if err != nil {
		logging.L.Error("sandbox: create failed",
			"category", cat.String(),
			"path", path,
			"err", err)
		return fmt.Errorf("sandbox: create %s: %w", path, err)
	}
	defer f.Close()

	if _, err := io.Copy(f, src); err != nil {
		logging.L.Error("sandbox: stream copy failed",
			"category", cat.String(),
			"path", path,
			"err", err)
		return fmt.Errorf("sandbox: write stream %s: %w", path, err)
	}

	logging.L.Debug("sandbox: stream wrote",
		"category", cat.String(),
		"path", path)
	return nil
}

// WriteStreamAtomic streams src to a temporary sibling file and
// atomically renames it into place so readers never observe a
// partial file and large payloads never need to be buffered in RAM.
func (s *Sandbox) WriteStreamAtomic(cat Category, path string, src io.Reader) (int64, error) {
	root, rel, err := s.resolveWrite(cat, path)
	if err != nil {
		logging.L.Warn("sandbox: atomic stream write rejected",
			"category", cat.String(),
			"path", path,
			"err", err)
		return 0, err
	}

	if dir := filepath.Dir(rel); dir != "." {
		if err := root.MkdirAll(filepath.ToSlash(dir), 0755); err != nil {
			logging.L.Error("sandbox: mkdir failed",
				"category", cat.String(),
				"path", path,
				"dir", dir,
				"err", err)
			return 0, fmt.Errorf("sandbox: mkdir %s: %w", dir, err)
		}
	}

	tmpRel := rel + AtomicTempSuffix
	f, err := root.Create(tmpRel)
	if err != nil {
		logging.L.Error("sandbox: create temp failed",
			"category", cat.String(),
			"path", path,
			"tmp", tmpRel,
			"err", err)
		return 0, fmt.Errorf("sandbox: create temp %s: %w", tmpRel, err)
	}

	n, err := io.Copy(f, src)
	if err != nil {
		f.Close()
		_ = root.Remove(tmpRel)
		logging.L.Error("sandbox: stream temp copy failed",
			"category", cat.String(),
			"path", path,
			"tmp", tmpRel,
			"err", err)
		return 0, fmt.Errorf("sandbox: write stream temp %s: %w", tmpRel, err)
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmpRel)
		logging.L.Error("sandbox: close temp failed",
			"category", cat.String(),
			"path", path,
			"tmp", tmpRel,
			"err", err)
		return 0, fmt.Errorf("sandbox: close temp %s: %w", tmpRel, err)
	}

	if err := root.Rename(tmpRel, rel); err != nil {
		_ = root.Remove(tmpRel)
		logging.L.Error("sandbox: rename failed",
			"category", cat.String(),
			"path", path,
			"tmp", tmpRel,
			"err", err)
		return 0, fmt.Errorf("sandbox: rename %s -> %s: %w", tmpRel, rel, err)
	}

	logging.L.Debug("sandbox: atomic stream wrote",
		"category", cat.String(),
		"path", path,
		"size", n)
	return n, nil
}

// MkdirAll creates a directory and any missing parents inside the
// sandbox.
func (s *Sandbox) MkdirAll(cat Category, path string, perm os.FileMode) error {
	root, rel, err := s.resolveWrite(cat, path)
	if err != nil {
		logging.L.Warn("sandbox: mkdir rejected",
			"category", cat.String(),
			"path", path,
			"err", err)
		return err
	}

	if err := root.MkdirAll(filepath.ToSlash(rel), perm); err != nil {
		logging.L.Error("sandbox: mkdir failed",
			"category", cat.String(),
			"path", path,
			"err", err)
		return fmt.Errorf("sandbox: mkdir %s: %w", path, err)
	}

	logging.L.Debug("sandbox: mkdir",
		"category", cat.String(),
		"path", path)
	return nil
}

// Remove deletes path. If path is a directory, it must be empty.
func (s *Sandbox) Remove(cat Category, path string) error {
	root, rel, err := s.resolveWrite(cat, path)
	if err != nil {
		logging.L.Warn("sandbox: remove rejected",
			"category", cat.String(),
			"path", path,
			"err", err)
		return err
	}

	if err := root.Remove(rel); err != nil {
		logging.L.Error("sandbox: remove failed",
			"category", cat.String(),
			"path", path,
			"err", err)
		return fmt.Errorf("sandbox: remove %s: %w", path, err)
	}

	logging.L.Debug("sandbox: removed",
		"category", cat.String(),
		"path", path)
	return nil
}

// RemoveAll removes path and everything below it. If path resolves
// to the root of a category, the operation is refused: removing
// the root itself would defeat the purpose of the sandbox.
func (s *Sandbox) RemoveAll(cat Category, path string) error {
	root, rel, err := s.resolveWrite(cat, path)
	if err != nil {
		logging.L.Warn("sandbox: removeall rejected",
			"category", cat.String(),
			"path", path,
			"err", err)
		return err
	}
	if rel == "." {
		return errors.New("sandbox: refusing to remove a root")
	}

	if err := root.RemoveAll(rel); err != nil {
		logging.L.Error("sandbox: removeall failed",
			"category", cat.String(),
			"path", path,
			"err", err)
		return fmt.Errorf("sandbox: removeall %s: %w", path, err)
	}

	logging.L.Debug("sandbox: removeall",
		"category", cat.String(),
		"path", path)
	return nil
}

// ─────────────────────────────────────────────────────────────────────────
//  Read operations
// ─────────────────────────────────────────────────────────────────────────

// ReadFile reads path in the given category and returns its
// contents.
func (s *Sandbox) ReadFile(cat Category, path string) ([]byte, error) {
	root, rel, err := s.resolve(cat, path)
	if err != nil {
		logging.L.Warn("sandbox: read rejected",
			"category", cat.String(),
			"path", path,
			"err", err)
		return nil, err
	}

	data, err := root.ReadFile(rel)
	if err != nil {
		// Read errors are common (file not found) and are logged
		// at Debug: the caller decides whether the absence is
		// worth reporting.
		logging.L.Debug("sandbox: read failed",
			"category", cat.String(),
			"path", path,
			"err", err)
		return nil, fmt.Errorf("sandbox: read %s: %w", path, err)
	}

	logging.L.Debug("sandbox: read",
		"category", cat.String(),
		"path", path,
		"size", len(data))
	return data, nil
}

// Open opens path in the given category for streaming reads.
// The caller must close the returned reader.
func (s *Sandbox) Open(cat Category, path string) (io.ReadCloser, error) {
	root, rel, err := s.resolve(cat, path)
	if err != nil {
		logging.L.Warn("sandbox: open rejected",
			"category", cat.String(),
			"path", path,
			"err", err)
		return nil, err
	}

	f, err := root.Open(rel)
	if err != nil {
		logging.L.Debug("sandbox: open failed",
			"category", cat.String(),
			"path", path,
			"err", err)
		return nil, fmt.Errorf("sandbox: open %s: %w", path, err)
	}
	return f, nil
}

// ReadSeekCloser is returned by OpenReadSeek for streaming readers
// that need random-access skips (for example protobuf section
// indexing) while staying confined to os.Root.
type ReadSeekCloser interface {
	io.Reader
	io.Seeker
	io.Closer
}

// OpenReadSeek opens path in the given category for streaming reads
// with Seek support. The caller must close the returned handle.
func (s *Sandbox) OpenReadSeek(cat Category, path string) (ReadSeekCloser, error) {
	root, rel, err := s.resolve(cat, path)
	if err != nil {
		logging.L.Warn("sandbox: open read-seek rejected",
			"category", cat.String(),
			"path", path,
			"err", err)
		return nil, err
	}

	f, err := root.Open(rel)
	if err != nil {
		logging.L.Debug("sandbox: open read-seek failed",
			"category", cat.String(),
			"path", path,
			"err", err)
		return nil, fmt.Errorf("sandbox: open %s: %w", path, err)
	}
	return f, nil
}

// Stat returns file metadata for path in the given category.
func (s *Sandbox) Stat(cat Category, path string) (os.FileInfo, error) {
	root, rel, err := s.resolve(cat, path)
	if err != nil {
		logging.L.Warn("sandbox: stat rejected",
			"category", cat.String(),
			"path", path,
			"err", err)
		return nil, err
	}

	info, err := root.Stat(rel)
	if err != nil {
		logging.L.Debug("sandbox: stat failed",
			"category", cat.String(),
			"path", path,
			"err", err)
		return nil, fmt.Errorf("sandbox: stat %s: %w", path, err)
	}

	logging.L.Debug("sandbox: stat",
		"category", cat.String(),
		"path", path,
		"size", info.Size(),
		"mode", info.Mode())
	return info, nil
}

// CleanReport counts orphaned artifacts removed by CleanOrphans.
type CleanReport struct {
	TmpRemoved     int
	AtomicRemoved  int
	SidecarRemoved int
}

// CleanOrphans removes leftover scratch directories, crashed atomic-write
// temporary siblings (*.gmg.tmp), and orphaned inspect .idx sidecars after an
// unclean shutdown.
//
// In Tmp roots whose directory basename contains "getmygeo" (dedicated
// scratch directories), every leftover entry is removed. In shared Tmp roots
// (such as /tmp), only entries prefixed with "gmg-ws-" or suffixed with
// ".gmg.tmp" are removed so unrelated user or OS files are never touched.
//
// When validInspectSidecars is non-nil, regular *.idx files in State/inspect
// whose basename is absent from the set are removed as orphans.
func (s *Sandbox) CleanOrphans(validInspectSidecars map[string]bool) CleanReport {
	var rep CleanReport

	s.mu.Lock()
	snapshot := func(cat Category) ([]*os.Root, []string) {
		rs := make([]*os.Root, len(s.roots[cat]))
		copy(rs, s.roots[cat])
		ps := make([]string, len(s.paths[cat]))
		copy(ps, s.paths[cat])
		return rs, ps
	}
	tmpRoots, tmpPaths := snapshot(Tmp)
	outRoots, _ := snapshot(Output)
	cfgRoots, _ := snapshot(Configs)
	stateRoots, _ := snapshot(State)
	s.mu.Unlock()

	for i, root := range tmpRoots {
		if root == nil {
			continue
		}
		dedicated := i < len(tmpPaths) && isDedicatedTmpRoot(tmpPaths[i])
		rep.TmpRemoved += cleanTmpRoot(root, dedicated)
	}

	for _, group := range [][]*os.Root{outRoots, cfgRoots, stateRoots} {
		for _, root := range group {
			if root == nil {
				continue
			}
			rep.AtomicRemoved += cleanAtomicTempsInRoot(root, ".", 0)
		}
	}

	if validInspectSidecars != nil {
		for _, root := range stateRoots {
			if root == nil {
				continue
			}
			rep.SidecarRemoved += cleanInspectSidecarsInRoot(root, validInspectSidecars)
		}
	}

	if total := rep.TmpRemoved + rep.AtomicRemoved + rep.SidecarRemoved; total > 0 {
		logging.L.Info("sandbox: cleaned crash orphans",
			"tmp_removed", rep.TmpRemoved,
			"atomic_removed", rep.AtomicRemoved,
			"sidecars_removed", rep.SidecarRemoved)
	}
	return rep
}

func isDedicatedTmpRoot(path string) bool {
	cleaned := filepath.Clean(path)
	base := strings.ToLower(filepath.Base(cleaned))
	if strings.Contains(base, "getmygeo") {
		return true
	}
	parentBase := strings.ToLower(filepath.Base(filepath.Dir(cleaned)))
	return base == "tmp" && strings.Contains(parentBase, "getmygeo")
}

func cleanTmpRoot(root *os.Root, dedicated bool) int {
	f, err := root.Open(".")
	if err != nil {
		return 0
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return 0
	}
	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || name == "." || name == ".." {
			continue
		}
		if !dedicated && !strings.HasPrefix(name, "gmg-ws-") && !strings.HasSuffix(name, AtomicTempSuffix) {
			continue
		}
		if err := removeAllInRoot(root, name, 0); err == nil {
			removed++
		}
	}
	return removed
}

func removeAllInRoot(root *os.Root, rel string, depth int) error {
	if depth > 64 {
		return fmt.Errorf("sandbox: cleanup max depth exceeded at %s", rel)
	}
	info, err := root.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return root.Remove(rel)
	}
	f, err := root.Open(rel)
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || name == "." || name == ".." {
			continue
		}
		child := rel + "/" + name
		if err := removeAllInRoot(root, child, depth+1); err != nil {
			return err
		}
	}
	return root.Remove(rel)
}

func cleanAtomicTempsInRoot(root *os.Root, rel string, depth int) int {
	if depth > 8 {
		return 0
	}
	f, err := root.Open(rel)
	if err != nil {
		return 0
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return 0
	}
	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || name == "." || name == ".." {
			continue
		}
		child := name
		if rel != "." {
			child = rel + "/" + name
		}
		info, lerr := root.Lstat(child)
		if lerr != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if strings.HasSuffix(name, AtomicTempSuffix) {
				if err := root.Remove(child); err == nil {
					removed++
				}
			}
			continue
		}
		if info.IsDir() {
			removed += cleanAtomicTempsInRoot(root, child, depth+1)
			continue
		}
		if strings.HasSuffix(name, AtomicTempSuffix) {
			if err := root.Remove(child); err == nil {
				removed++
			}
		}
	}
	return removed
}

func cleanInspectSidecarsInRoot(root *os.Root, valid map[string]bool) int {
	f, err := root.Open("inspect")
	if err != nil {
		return 0
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return 0
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".idx") {
			continue
		}
		if valid[name] {
			continue
		}
		if err := root.Remove("inspect/" + name); err == nil {
			removed++
		}
	}
	return removed
}
