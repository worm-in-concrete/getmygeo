//go:build !(linux || darwin || freebsd || openbsd || netbsd)

package pipeline

// CheckFreeSpace is a no-op on non-Unix platforms.
func CheckFreeSpace(_ string, _ uint64) error {
	return nil
}
