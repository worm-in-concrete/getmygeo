//go:build linux

package broker

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// POSIX permission bit masks for CheckPathAccess.
const (
	AccessRead  uint32 = 0o4
	AccessWrite uint32 = 0o2
	AccessExec  uint32 = 0o1
)

// LookupUser resolves a local Unix user into numeric UID/GID and
// supplementary group IDs. Works with CGO_ENABLED=0 via pure-Go /etc/passwd.
func LookupUser(name string) (uid, gid uint32, groups []uint32, err error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("broker: lookup user %q: %w", name, err)
	}
	uid64, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("broker: parse uid %q: %w", u.Uid, err)
	}
	gid64, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("broker: parse gid %q: %w", u.Gid, err)
	}
	gids, err := u.GroupIds()
	if err == nil {
		for _, gs := range gids {
			g, parseErr := strconv.ParseUint(gs, 10, 32)
			if parseErr == nil && uint32(g) != uint32(gid64) {
				groups = append(groups, uint32(g))
			}
		}
	}
	return uint32(uid64), uint32(gid64), groups, nil
}

// LookupGroup resolves a local Unix group name into its numeric GID.
func LookupGroup(name string) (int, error) {
	g, err := user.LookupGroup(name)
	if err != nil {
		return -1, fmt.Errorf("broker: lookup group %q: %w", name, err)
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil {
		return -1, fmt.Errorf("broker: parse gid %q: %w", g.Gid, err)
	}
	return gid, nil
}

// SocketPair creates a connected Unix stream socketpair with SOCK_CLOEXEC.
func SocketPair() (parent, child *os.File, err error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("broker: socketpair: %w", err)
	}
	parent = os.NewFile(uintptr(fds[0]), "broker-parent")
	child = os.NewFile(uintptr(fds[1]), "broker-child")
	return parent, child, nil
}

// setChildCredentials configures cmd to drop privileges and receive SIGTERM
// when the broker exits unexpectedly.
func setChildCredentials(cmd *exec.Cmd, uid, gid uint32, groups []uint32) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{
			Uid:    uid,
			Gid:    gid,
			Groups: groups,
		},
		Pdeathsig: syscall.SIGTERM,
	}
}

// isRoot reports whether the current process has effective UID 0.
func isRoot() bool {
	return os.Geteuid() == 0
}

// DupFile returns a close-on-exec duplicate of f suitable for passing to a
// child process via exec.Cmd.ExtraFiles while the parent keeps using f.
func DupFile(f *os.File) (*os.File, error) {
	if f == nil {
		return nil, nil
	}
	syscall.ForkLock.RLock()
	fd, err := syscall.Dup(int(f.Fd()))
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, fmt.Errorf("broker: dup fd: %w", err)
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}

// CheckPathAccess verifies that the given numeric uid/gid (and supplementary
// groups) can traverse every parent directory of path and holds the requested
// permission bits (AccessRead/AccessWrite/AccessExec) on path itself.
func CheckPathAccess(path string, uid, gid uint32, groups []uint32, need uint32) error {
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return fmt.Errorf("resolve %s: %w", path, err)
	}

	// Check execute (traverse) bit on every ancestor directory from / down.
	parent := filepath.Dir(abs)
	var ancestors []string
	for {
		ancestors = append(ancestors, parent)
		next := filepath.Dir(parent)
		if next == parent {
			break
		}
		parent = next
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		dir := ancestors[i]
		if dir == abs {
			continue
		}
		if err := checkNodeAccess(dir, uid, gid, groups, AccessExec); err != nil {
			return fmt.Errorf("parent %s: %w", dir, err)
		}
	}

	return checkNodeAccess(abs, uid, gid, groups, need)
}

func checkNodeAccess(path string, uid, gid uint32, groups []uint32, need uint32) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	mode := uint32(info.Mode().Perm())
	if missing := missingPermBits(mode, st.Uid, st.Gid, uid, gid, groups, need); missing != 0 {
		return fmt.Errorf("mode %04o (owner %d:%d), missing %s for uid=%d gid=%d",
			mode, st.Uid, st.Gid, formatAccessBits(missing), uid, gid)
	}
	return nil
}

func missingPermBits(mode, fileUID, fileGID, uid, gid uint32, groups []uint32, need uint32) uint32 {
	if uid == 0 {
		// Root bypasses r/w checks; exec requires at least one x bit.
		if (need&AccessExec) != 0 && (mode&0o111) == 0 {
			return AccessExec
		}
		return 0
	}
	var granted uint32
	switch {
	case uid == fileUID:
		granted = (mode >> 6) & 0o7
	case inGroup(fileGID, gid, groups):
		granted = (mode >> 3) & 0o7
	default:
		granted = mode & 0o7
	}
	return need &^ granted
}

func inGroup(fileGID, primaryGID uint32, groups []uint32) bool {
	if fileGID == primaryGID {
		return true
	}
	for _, g := range groups {
		if g == fileGID {
			return true
		}
	}
	return false
}

func formatAccessBits(bits uint32) string {
	var parts []string
	if bits&AccessRead != 0 {
		parts = append(parts, "read")
	}
	if bits&AccessWrite != 0 {
		parts = append(parts, "write")
	}
	if bits&AccessExec != 0 {
		parts = append(parts, "execute")
	}
	return strings.Join(parts, "/")
}
