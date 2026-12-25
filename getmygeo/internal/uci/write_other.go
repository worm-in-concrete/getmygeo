//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd

package uci

import (
	"fmt"
	"os"
)

func preserveFileMeta(existingPath, tmpPath string) error {
	mode := os.FileMode(0644)
	if info, err := os.Stat(existingPath); err == nil {
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("uci: stat existing: %w", err)
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return fmt.Errorf("uci: chmod temp: %w", err)
	}
	return nil
}
