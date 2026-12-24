//go:build utls

package pipeline

import (
	"net/http"
	"sync"

	"getmygeo/internal/logging"
)

// utlsEnabled reports whether the binary was compiled with -tags utls.
//
// This build-tagged hook keeps zero unverified external dependencies in
// go.mod/go.sum until github.com/refraction-networking/utls is fetched
// with `go get github.com/refraction-networking/utls`. Once added, wire
// tr.DialTLSContext here to perform uTLS ClientHello fingerprinting.
const utlsEnabled = true

var utlsWarnOnce sync.Once

func newHTTPClient(cfg transportConfig) (*http.Client, error) {
	utlsWarnOnce.Do(func() {
		logging.L.Warn("pipeline: built with -tags utls, but refraction-networking/utls is not wired into go.mod yet; falling back to stdlib TLS")
	})
	tr, err := buildBaseTransport(cfg)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: tr,
		Timeout:   cfg.timeout,
	}, nil
}
