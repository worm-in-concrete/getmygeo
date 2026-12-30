//go:build linux

package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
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

// CheckNodeAccess verifies that uid/gid (and supplementary groups) hold need
// permission bits on path itself, ignoring ancestor directory modes.
func CheckNodeAccess(path string, uid, gid uint32, groups []uint32, need uint32) error {
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return fmt.Errorf("resolve %s: %w", path, err)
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

// OpenDirForUser opens path as a directory without following a symlink at the
// final component and checks via fstat that uid/gid/groups hold need bits on
// the opened directory inode itself (bypassing ancestor traverse modes).
func OpenDirForUser(path string, uid, gid uint32, groups []uint32, need uint32) (*os.File, error) {
	cleaned := filepath.Clean(path)
	if !filepath.IsAbs(cleaned) {
		return nil, fmt.Errorf("broker: root path %q must be absolute", path)
	}
	fd, err := syscall.Open(cleaned, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("broker: open root %s: %w", cleaned, err)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("broker: fstat root %s: %w", cleaned, err)
	}
	if (st.Mode & syscall.S_IFMT) != syscall.S_IFDIR {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("broker: root %s is not a directory", cleaned)
	}
	mode := uint32(st.Mode) & 0o777
	if missing := missingPermBits(mode, st.Uid, st.Gid, uid, gid, groups, need); missing != 0 {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("broker: root %s mode %04o (owner %d:%d), missing %s for uid=%d gid=%d",
			cleaned, mode, st.Uid, st.Gid, formatAccessBits(missing), uid, gid)
	}
	return os.NewFile(uintptr(fd), cleaned), nil
}

// OpenRootFromFD wraps an open directory descriptor into an *os.Root through
// /proc/self/fd without traversing ancestor directories. The caller retains
// ownership of f and may close it after OpenRootFromFD returns.
func OpenRootFromFD(f *os.File) (*os.Root, error) {
	if f == nil {
		return nil, errors.New("broker: nil directory descriptor")
	}
	defer runtime.KeepAlive(f)
	root, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	if err != nil {
		return nil, fmt.Errorf("broker: open root from fd: %w", err)
	}
	return root, nil
}

// SendJSONWithFD sends a newline-delimited JSON frame alongside an SCM_RIGHTS
// file descriptor over a Unix stream socket.
func SendJSONWithFD(conn *os.File, v any, fd int) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data)+1 > MaxFrameSize {
		return ErrFrameTooLarge
	}
	data = append(data, '\n')
	oob := syscall.UnixRights(fd)

	rc, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var sendErr error
	ctrlErr := rc.Write(func(sockFD uintptr) bool {
		for len(data) > 0 {
			n, serr := syscall.SendmsgN(int(sockFD), data, oob, nil, 0)
			if serr == syscall.EINTR {
				continue
			}
			if serr == syscall.EAGAIN {
				return false
			}
			if serr != nil {
				sendErr = serr
				return true
			}
			if n == 0 {
				sendErr = io.ErrShortWrite
				return true
			}
			oob = nil
			data = data[n:]
		}
		return true
	})
	if ctrlErr != nil {
		return ctrlErr
	}
	return sendErr
}

// RecvJSONWithFD reads a single newline-delimited JSON frame and optional
// SCM_RIGHTS file descriptor from a Unix stream socket. Any unexpected extra
// descriptors are closed immediately to prevent leaks.
func RecvJSONWithFD(conn *os.File, dst any) (*os.File, error) {
	rc, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}

	var (
		buf   []byte
		chunk = make([]byte, 4096)
		oob   = make([]byte, syscall.CmsgSpace(4*4))
		gotFD = -1
	)
	closeGot := func() {
		if gotFD >= 0 {
			_ = syscall.Close(gotFD)
			gotFD = -1
		}
	}

	for {
		var (
			n         int
			oobn      int
			recvflags int
			rerr      error
		)
		ctrlErr := rc.Read(func(sockFD uintptr) bool {
			for {
				n, oobn, recvflags, _, rerr = syscall.Recvmsg(int(sockFD), chunk, oob, syscall.MSG_CMSG_CLOEXEC)
				if rerr == syscall.EINTR {
					continue
				}
				if rerr == syscall.EAGAIN {
					return false
				}
				return true
			}
		})
		if ctrlErr != nil {
			closeGot()
			return nil, ctrlErr
		}
		if rerr != nil {
			closeGot()
			return nil, rerr
		}

		if oobn > 0 {
			msgs, parseErr := syscall.ParseSocketControlMessage(oob[:oobn])
			if parseErr != nil {
				closeGot()
				return nil, fmt.Errorf("broker: parse control message: %w", parseErr)
			}
			for i := range msgs {
				fds, uerr := syscall.ParseUnixRights(&msgs[i])
				if uerr != nil {
					continue
				}
				for _, fd := range fds {
					if gotFD < 0 {
						syscall.CloseOnExec(fd)
						gotFD = fd
					} else {
						_ = syscall.Close(fd)
					}
				}
			}
		}

		if recvflags&syscall.MSG_CTRUNC != 0 {
			closeGot()
			return nil, errors.New("broker: control message truncated")
		}
		if n == 0 {
			closeGot()
			return nil, io.EOF
		}
		if len(buf)+n > MaxFrameSize {
			closeGot()
			return nil, ErrFrameTooLarge
		}
		buf = append(buf, chunk[:n]...)

		if idx := bytes.IndexByte(buf, '\n'); idx >= 0 {
			if idx+1 < len(buf) {
				closeGot()
				return nil, errors.New("broker: unexpected trailing bytes after ipc frame")
			}
			if err := json.Unmarshal(buf[:idx], dst); err != nil {
				closeGot()
				return nil, err
			}
			if gotFD < 0 {
				return nil, nil
			}
			return os.NewFile(uintptr(gotFD), "broker-root"), nil
		}
	}
}

// CloseFD closes a raw inherited descriptor (e.g. GETMYGEO_EXE_FD in the child).
func CloseFD(fd int) {
	if fd >= 0 {
		_ = syscall.Close(fd)
	}
}

// shouldUseExeFD reports whether /proc/self/fd is available for executing an
// already-opened binary descriptor without traversing restricted parent dirs.
func shouldUseExeFD() bool {
	info, err := os.Stat("/proc/self/fd")
	return err == nil && info.IsDir()
}

// openExecutableRO opens path strictly read-only (O_RDONLY) and verifies it is
// a regular file with at least one execute bit set.
func openExecutableRO(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("executable %s is not a regular file", path)
	}
	if info.Mode().Perm()&0o111 == 0 {
		_ = f.Close()
		return nil, fmt.Errorf("executable %s has no execute bit set", path)
	}
	return f, nil
}

// openRegularNoFollow opens path read-only without following symlinks and
// verifies it refers to a regular file.
func openRegularNoFollow(path string) (*os.File, os.FileInfo, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("broker: %s is not a regular file", path)
	}
	return f, info, nil
}

// EnsureConfigReadable restores root:<user-gid> 0640 on path when running as
// root. This protects against OpenWrt libuci commits (e.g. LuCI uci.apply)
// replacing /etc/config/getmygeo with root:root 0600 via rename.
func EnsureConfigReadable(path, userName string) error {
	if !isRoot() || path == "" || userName == "" {
		return nil
	}
	_, gid, _, err := LookupUser(userName)
	if err != nil {
		return err
	}
	if gid > math.MaxInt32 {
		return fmt.Errorf("broker: gid %d out of int range for %q", gid, userName)
	}
	f, info, err := openRegularNoFollow(path)
	if err != nil {
		return fmt.Errorf("broker: open config %s: %w", path, err)
	}
	defer f.Close()

	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if st.Uid != 0 || st.Gid != gid {
			if err := f.Chown(0, int(gid)); err != nil {
				return fmt.Errorf("broker: chown config %s: %w", path, err)
			}
		}
	}
	if info.Mode().Perm() != 0o640 {
		if err := f.Chmod(0o640); err != nil {
			return fmt.Errorf("broker: chmod config %s: %w", path, err)
		}
	}
	return nil
}
