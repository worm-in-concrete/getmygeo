//go:build !linux

package broker

import (
	"errors"
	"os"
	"os/exec"
)

// ErrUnsupported is returned on platforms without Linux privilege separation.
var ErrUnsupported = errors.New("broker: privilege separation requires linux")

// LookupUser is unavailable on non-Linux hosts.
func LookupUser(string) (uint32, uint32, []uint32, error) {
	return 0, 0, nil, ErrUnsupported
}

// LookupGroup is unavailable on non-Linux hosts.
func LookupGroup(string) (int, error) {
	return -1, ErrUnsupported
}

// SocketPair is unavailable on non-Linux hosts.
func SocketPair() (*os.File, *os.File, error) {
	return nil, nil, ErrUnsupported
}

func setChildCredentials(*exec.Cmd, uint32, uint32, []uint32) {}

func isRoot() bool {
	return false
}

// DupFile is unavailable on non-Linux hosts.
func DupFile(*os.File) (*os.File, error) {
	return nil, ErrUnsupported
}

// POSIX permission bit masks for CheckPathAccess.
const (
	AccessRead  uint32 = 0o4
	AccessWrite uint32 = 0o2
	AccessExec  uint32 = 0o1
)

// CheckPathAccess is a no-op on non-Linux hosts.
func CheckPathAccess(string, uint32, uint32, []uint32, uint32) error {
	return nil
}

// CheckNodeAccess is a no-op on non-Linux hosts.
func CheckNodeAccess(string, uint32, uint32, []uint32, uint32) error {
	return nil
}

// OpenDirForUser is unavailable on non-Linux hosts.
func OpenDirForUser(string, uint32, uint32, []uint32, uint32) (*os.File, error) {
	return nil, ErrUnsupported
}

// OpenRootFromFD is unavailable on non-Linux hosts.
func OpenRootFromFD(*os.File) (*os.Root, error) {
	return nil, ErrUnsupported
}

// EnsureConfigReadable is a no-op on non-Linux hosts.
func EnsureConfigReadable(string, string) error {
	return nil
}

// SendJSONWithFD is unavailable on non-Linux hosts.
func SendJSONWithFD(*os.File, any, int) error {
	return ErrUnsupported
}

// RecvJSONWithFD is unavailable on non-Linux hosts.
func RecvJSONWithFD(*os.File, any) (*os.File, error) {
	return nil, ErrUnsupported
}

// CloseFD is a no-op on non-Linux hosts.
func CloseFD(int) {}

func shouldUseExeFD() bool {
	return false
}

func openExecutableRO(string) (*os.File, error) {
	return nil, ErrUnsupported
}
