// Package mrs defines the extension point for Mihomo binary rule-set
// (.mrs) encoding and decoding.
//
// The .mrs wire format uses Zstandard (zstd) compression, which is not
// part of the Go standard library. Keeping this package dependency-free
// preserves zero external dependencies in default builds; full zstd
// support can be wired in a future build-tagged module.
package mrs

import (
	"errors"
	"io"

	"getmygeo/internal/canonical"
)

// ErrUnsupported indicates that binary .mrs encoding/decoding is not
// compiled into this build (use output_type "mihomo" for YAML payload
// rule-providers).
var ErrUnsupported = errors.New("mrs: binary .mrs requires zstd support; use output_type \"mihomo\" for YAML rule-providers")

// Encode is reserved for future zstd-backed .mrs compilation.
func Encode(_ io.Reader, _ io.Writer, _ string) (canonical.Stats, error) {
	return canonical.Stats{}, ErrUnsupported
}

// Decode is reserved for future zstd-backed .mrs decoding.
func Decode(_ io.Reader, _ io.Writer) (canonical.Stats, error) {
	return canonical.Stats{}, ErrUnsupported
}
