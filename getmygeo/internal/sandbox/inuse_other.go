//go:build !linux

package sandbox

import "os"

func checkRootFileInUse(_ *os.Root, _ string) (*FileHolder, error) {
	return nil, nil
}
