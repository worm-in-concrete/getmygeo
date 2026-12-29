package pipeline

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"getmygeo/internal/logging"
)

// Scratch chooses a working directory for one pipeline run.
//
// The pipeline never touches cfg.TmpDirs directly: it asks Scratch
// for a workspace, and Scratch decides which configured directory
// to use. This indirection exists so that the selection policy can
// change without touching any pipeline step — for example, sending
// small downloads to a tmpfs and large ones to flash storage.
//
// A Scratch implementation must be safe for concurrent use:
// several pipeline runs may call Allocate at the same time.
type Scratch interface {
	// Allocate creates a fresh working directory and returns its
	// absolute path. The caller is responsible for removing the
	// directory when the run completes.
	//
	// hint is used only for logging and for making the directory
	// name human-readable; it carries no semantic meaning and may
	// be empty.
	Allocate(hint string) (string, error)
}

// ─────────────────────────────────────────────────────────────────────────
//  FirstRootScratch — always the first configured tmp directory
// ─────────────────────────────────────────────────────────────────────────

// FirstRootScratch allocates every workspace in the first path of
// the configured tmp list.
//
// This is the behaviour the daemon used before multiple tmp roots
// were supported, and it remains the default for single-directory
// setups. When several tmp roots are configured, it will happily
// ignore all but the first — use RoundRobinScratch or a custom
// implementation if distribution matters.
type FirstRootScratch struct {
	root string
}

// NewFirstRootScratch returns a Scratch bound to a single root.
// An empty root is a construction error: a scratch that cannot
// allocate anything is not a useful scratch.
func NewFirstRootScratch(root string) (*FirstRootScratch, error) {
	if root == "" {
		return nil, errors.New("scratch: empty root")
	}
	return &FirstRootScratch{root: filepath.Clean(root)}, nil
}

func (s *FirstRootScratch) Allocate(hint string) (string, error) {
	dir, err := makeWorkspace(s.root, hint)
	if err != nil {
		logging.L.Error("scratch: allocate failed",
			"root", s.root, "hint", hint, "err", err)
		return "", err
	}
	logging.L.Debug("scratch: workspace created",
		"strategy", "first-root", "dir", dir, "hint", hint)
	return dir, nil
}

// ─────────────────────────────────────────────────────────────────────────
//  RoundRobinScratch — distributes workspaces across the roots
// ─────────────────────────────────────────────────────────────────────────

// RoundRobinScratch cycles through the configured tmp roots. Each
// Allocate call advances a counter; after the last root it wraps
// back to the first.
//
// Round-robin is a simple way to spread load across two storage
// devices — say, a tmpfs and a flash partition — without needing
// to know anything about file sizes. It is not a load balancer:
// if one directory is slow, runs allocated to it will be slow.
type RoundRobinScratch struct {
	roots   []string
	counter atomic.Uint64

	mu sync.Mutex // reserved for future use; not on the hot path
}

// NewRoundRobinScratch returns a Scratch cycling through the given
// roots. An empty list is a construction error.
func NewRoundRobinScratch(roots []string) (*RoundRobinScratch, error) {
	clean := make([]string, 0, len(roots))
	for _, r := range roots {
		if r = filepath.Clean(r); r != "" && r != "." {
			clean = append(clean, r)
		}
	}
	if len(clean) == 0 {
		return nil, errors.New("scratch: no roots")
	}
	return &RoundRobinScratch{roots: clean}, nil
}

func (s *RoundRobinScratch) Allocate(hint string) (string, error) {
	idx := s.counter.Add(1) - 1
	root := s.roots[idx%uint64(len(s.roots))]

	dir, err := makeWorkspace(root, hint)
	if err != nil {
		logging.L.Error("scratch: allocate failed",
			"root", root, "hint", hint, "err", err)
		return "", err
	}
	logging.L.Debug("scratch: workspace created",
		"strategy", "round-robin",
		"root", root,
		"dir", dir,
		"hint", hint)
	return dir, nil
}

// ─────────────────────────────────────────────────────────────────────────
//  Common helpers
// ─────────────────────────────────────────────────────────────────────────

// WorkspacePrefix identifies getmygeo scratch subdirectories so startup cleanup
// can safely remove orphaned workspaces even in shared temporary directories.
const WorkspacePrefix = "gmg-ws-"

// makeWorkspace creates a uniquely-named subdirectory under root.
//
// The name combines the hint (typically a list name) with a random
// suffix so that two concurrent runs for the same list never
// collide. The hint is sanitized: path separators and control
// characters are removed so that a list name cannot escape the
// root by embedding ".." or "/".
func makeWorkspace(root, hint string) (string, error) {
	if err := os.MkdirAll(root, 0755); err != nil {
		return "", fmt.Errorf("scratch: mkdir %s: %w", root, err)
	}

	prefix := sanitizeHint(hint)
	if prefix == "" {
		prefix = "run"
	}

	// os.MkdirTemp generates a random suffix and retries on
	// collision, which is exactly what we want here: the caller
	// does not have to think about uniqueness.
	dir, err := os.MkdirTemp(root, WorkspacePrefix+prefix+"-")
	if err != nil {
		return "", fmt.Errorf("scratch: mkdtemp in %s: %w", root, err)
	}
	return dir, nil
}

// sanitizeHint strips anything that could be misinterpreted as a
// path component. Only [A-Za-z0-9._-] survive; everything else is
// replaced by '_'. A hint of all-invalid characters collapses to
// the empty string, which the caller handles by using a default.
func sanitizeHint(s string) string {
	if s == "" {
		return ""
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z',
			c >= 'A' && c <= 'Z',
			c >= '0' && c <= '9',
			c == '.', c == '_', c == '-':
			b = append(b, c)
		default:
			b = append(b, '_')
		}
	}
	return string(b)
}
