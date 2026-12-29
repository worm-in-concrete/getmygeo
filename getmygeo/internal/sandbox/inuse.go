package sandbox

import (
	"fmt"
	"os"
)

// FileHolder describes a running process holding an open descriptor or memory
// mapping to a target artifact.
type FileHolder struct {
	PID  int
	Comm string
	Via  string // "fd" or "mmap"
}

func (h *FileHolder) String() string {
	if h == nil {
		return ""
	}
	if h.Comm != "" {
		return fmt.Sprintf("pid=%d comm=%s via=%s", h.PID, h.Comm, h.Via)
	}
	return fmt.Sprintf("pid=%d via=%s", h.PID, h.Via)
}

// CheckInUse reports whether path under cat is currently held open by any
// accessible running process (open file descriptor or memory mapping).
// Missing files return (nil, nil).
func (s *Sandbox) CheckInUse(cat Category, path string) (*FileHolder, error) {
	root, rel, err := s.resolve(cat, path)
	if err != nil {
		return nil, err
	}
	return CheckRootFileInUse(root, rel)
}

// CheckRootFileInUse checks whether rel inside root is currently held open by
// any accessible running process. Missing files return (nil, nil).
func CheckRootFileInUse(root *os.Root, rel string) (*FileHolder, error) {
	if root == nil || rel == "" {
		return nil, nil
	}
	return checkRootFileInUse(root, rel)
}
