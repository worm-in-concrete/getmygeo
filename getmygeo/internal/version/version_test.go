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
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/stable":
			_, _ = w.Write([]byte(`[{"tag_name":"v0.5","html_url":"https://github.com/worm-in-concrete/getmygeo/releases/tag/v0.5","published_at":"2026-12-28T00:00:00Z","prerelease":false,"draft":false}]`))
		case "/prerelease":
			_, _ = w.Write([]byte(`[{"tag_name":"v0.7","prerelease":true,"draft":true},{"tag_name":"v0.6","html_url":"https://github.com/worm-in-concrete/getmygeo/releases/tag/v0.6","published_at":"2026-12-29T00:00:00Z","prerelease":true,"draft":false},{"tag_name":"v0.5","html_url":"https://github.com/worm-in-concrete/getmygeo/releases/tag/v0.5","published_at":"2026-12-28T00:00:00Z","prerelease":false,"draft":false}]`))
		case "/empty-list":
			_, _ = w.Write([]byte(`[{"tag_name":"v0.9","draft":true}]`))
		case "/empty":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	orig := releasesAPI
	defer func() { releasesAPI = orig }()

	releasesAPI = srv.URL + "/stable"
	info, err := CheckLatest(context.Background(), srv.Client(), "0.4")
	if err != nil {
		t.Fatalf("CheckLatest(stable): %v", err)
	}
	if !info.UpdateAvailable || info.IsPrerelease || info.Latest != "0.5" || info.IsDev {
		t.Fatalf("unexpected stable info: %+v", info)
	}

	releasesAPI = srv.URL + "/prerelease"
	preInfo, err := CheckLatest(context.Background(), srv.Client(), "0.5")
	if err != nil {
		t.Fatalf("CheckLatest(prerelease): %v", err)
	}
	if !preInfo.UpdateAvailable || !preInfo.IsPrerelease || preInfo.Latest != "0.6" || preInfo.IsDev {
		t.Fatalf("unexpected preInfo: %+v", preInfo)
	}

	curPre, err := CheckLatest(context.Background(), srv.Client(), "0.6")
	if err != nil {
		t.Fatalf("CheckLatest(current prerelease): %v", err)
	}
	if curPre.UpdateAvailable || !curPre.IsPrerelease || curPre.Latest != "0.6" {
		t.Fatalf("unexpected curPre: %+v", curPre)
	}

	devInfo, err := CheckLatest(context.Background(), srv.Client(), "dev")
	if err != nil {
		t.Fatalf("CheckLatest(dev): %v", err)
	}
	if !devInfo.IsDev || devInfo.UpdateAvailable || !devInfo.IsPrerelease || devInfo.Latest != "0.6" {
		t.Fatalf("unexpected devInfo: %+v", devInfo)
	}

	releasesAPI = srv.URL + "/empty-list"
	noDrafts, err := CheckLatest(context.Background(), srv.Client(), "0.4")
	if err != nil {
		t.Fatalf("CheckLatest(draft-only): %v", err)
	}
	if !noDrafts.NoReleases || noDrafts.UpdateAvailable {
		t.Fatalf("unexpected noDrafts: %+v", noDrafts)
	}

	releasesAPI = srv.URL + "/empty"
	noRel, err := CheckLatest(context.Background(), srv.Client(), "0.4")
	if err != nil {
		t.Fatalf("CheckLatest(404): %v", err)
	}
	if !noRel.NoReleases || noRel.UpdateAvailable {
		t.Fatalf("unexpected noRel: %+v", noRel)
	}
}
