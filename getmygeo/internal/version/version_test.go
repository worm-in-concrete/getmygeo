package version

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseAndCompare(t *testing.T) {
	tests := []struct {
		a, b string
		want int
		ok   bool
	}{
		{"0.1", "0.1.0", 0, true},
		{"v0.1", "v0.2", -1, true},
		{"0.10", "0.9", 1, true},
		{"1.0", "0.99.5", 1, true},
		{"0.2.1", "0.2.0", 1, true},
		{"dev", "0.1", 0, false},
		{"0.1-dev.abc", "0.1", 0, true},
	}
	for _, tc := range tests {
		got, ok := Compare(tc.a, tc.b)
		if ok != tc.ok || got != tc.want {
			t.Errorf("Compare(%q, %q) = (%d, %v), want (%d, %v)", tc.a, tc.b, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSafeReleaseURL(t *testing.T) {
	valid := "https://github.com/worm-in-concrete/getmygeo/releases/tag/v0.2"
	if got := SafeReleaseURL(valid); got != valid {
		t.Errorf("SafeReleaseURL(valid) = %q", got)
	}
	for _, bad := range []string{
		"",
		"http://github.com/worm-in-concrete/getmygeo/releases/tag/v0.2",
		"javascript:alert(1)",
		"https://evil.example/worm-in-concrete/getmygeo/releases/tag/v0.2",
		"https://github.com/other/repo/releases/tag/v0.2",
	} {
		if got := SafeReleaseURL(bad); got != ReleasesURL {
			t.Errorf("SafeReleaseURL(%q) = %q, want %q", bad, got, ReleasesURL)
		}
	}
}

func TestCheckLatest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tag_name":"v0.5","html_url":"https://github.com/worm-in-concrete/getmygeo/releases/tag/v0.5","published_at":"2026-12-28T00:00:00Z"}`))
		case "/empty":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	orig := latestReleaseAPI
	defer func() { latestReleaseAPI = orig }()

	latestReleaseAPI = srv.URL + "/latest"
	info, err := CheckLatest(context.Background(), srv.Client(), "0.4")
	if err != nil {
		t.Fatalf("CheckLatest: %v", err)
	}
	if !info.UpdateAvailable || info.Latest != "0.5" || info.IsDev {
		t.Fatalf("unexpected info: %+v", info)
	}

	devInfo, err := CheckLatest(context.Background(), srv.Client(), "dev")
	if err != nil {
		t.Fatalf("CheckLatest(dev): %v", err)
	}
	if !devInfo.IsDev || devInfo.UpdateAvailable || devInfo.Latest != "0.5" {
		t.Fatalf("unexpected devInfo: %+v", devInfo)
	}

	latestReleaseAPI = srv.URL + "/empty"
	noRel, err := CheckLatest(context.Background(), srv.Client(), "0.4")
	if err != nil {
		t.Fatalf("CheckLatest(404): %v", err)
	}
	if !noRel.NoReleases || noRel.UpdateAvailable {
		t.Fatalf("unexpected noRel: %+v", noRel)
	}
}
