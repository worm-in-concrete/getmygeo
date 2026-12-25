//go:build linux || darwin || freebsd || openbsd || netbsd

package uci

import (
	"fmt"
	"os"
	"syscall"
)

// preserveFileMeta copies permissions and ownership from existingPath onto
// tmpPath so atomic rewrites do not widen a hardened config (e.g. 0640
// root:getmygeo). When existingPath does not exist yet, tmpPath defaults
// to 0644.
func preserveFileMeta(existingPath, tmpPath string) error {
	info, err := os.Stat(existingPath)
	if err != nil {
		if os.IsNotExist(err) {
			if cerr := os.Chmod(tmpPath, 0644); cerr != nil {
				return fmt.Errorf("uci: chmod temp: %w", cerr)
			}
			return nil
		}
		return fmt.Errorf("uci: stat existing: %w", err)
	}

	if cerr := os.Chmod(tmpPath, info.Mode().Perm()); cerr != nil {
		return fmt.Errorf("uci: chmod temp: %w", cerr)
	}

	if st, ok := info.Sys().(*syscall.Stat_t); ok && os.Geteuid() == 0 {
		if cerr := os.Chown(tmpPath, int(st.Uid), int(st.Gid)); cerr != nil {
			return fmt.Errorf("uci: chown temp: %w", cerr)
		}
	}
	return nil
}
