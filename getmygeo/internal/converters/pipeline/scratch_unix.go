//go:build linux || darwin || freebsd || openbsd || netbsd

package pipeline

import (
	"fmt"
	"syscall"
)

// CheckFreeSpace verifies that dir's filesystem has at least minBytes
// available for unprivileged writes. Passing minBytes <= 0 is a no-op.
func CheckFreeSpace(dir string, minBytes uint64) error {
	if minBytes == 0 || dir == "" {
		return nil
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return fmt.Errorf("scratch: statfs %s: %w", dir, err)
	}
	avail := uint64(st.Bavail) * uint64(st.Bsize)
	if avail < minBytes {
		return fmt.Errorf("scratch: insufficient free space in %s (available %d bytes, need at least %d bytes)", dir, avail, minBytes)
	}
	return nil
}
