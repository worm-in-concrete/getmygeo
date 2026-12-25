//go:build linux

package broker

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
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
