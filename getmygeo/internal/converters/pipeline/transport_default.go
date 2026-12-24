//go:build !utls

package pipeline

import "net/http"

// utlsEnabled reports whether the binary was compiled with -tags utls.
const utlsEnabled = false

func newHTTPClient(cfg transportConfig) (*http.Client, error) {
	tr, err := buildBaseTransport(cfg)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: tr,
		Timeout:   cfg.timeout,
	}, nil
}
