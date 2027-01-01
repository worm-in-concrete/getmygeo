// Package version parses release tags, compares versions, and checks GitHub
// Releases for updates using a fixed allowlisted endpoint.
package version

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	RepoOwner   = "worm-in-concrete"
	RepoName    = "getmygeo"
	RepoURL     = "https://github.com/" + RepoOwner + "/" + RepoName
	ReleasesURL = RepoURL + "/releases"
	IssuesURL   = RepoURL + "/issues"

	// DefaultTimeout bounds outbound update checks.
	DefaultTimeout = 8 * time.Second
	maxBodyBytes   = 1024 * 1024
)

// releasesAPI is the fixed GitHub Releases API endpoint; overridden only
// in unit tests so CI runs offline.
var releasesAPI = "https://api.github.com/repos/" + RepoOwner + "/" + RepoName + "/releases?per_page=10"

// SemVer holds numeric major.minor.patch components parsed from a release tag.
type SemVer struct {
	Major int
	Minor int
	Patch int
}

// UpdateInfo describes the result of checking GitHub Releases against current.
type UpdateInfo struct {
	Current         string `json:"current"`
	Latest          string `json:"latest,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	IsPrerelease    bool   `json:"is_prerelease,omitempty"`
	IsDev           bool   `json:"is_dev,omitempty"`
	NoReleases      bool   `json:"no_releases,omitempty"`
	ReleaseURL      string `json:"release_url,omitempty"`
	PublishedAt     string `json:"published_at,omitempty"`
	RepoURL         string `json:"repo_url"`
	IssuesURL       string `json:"issues_url"`
	CheckedAt       int64  `json:"checked_at"`
}

// Parse parses "0.1", "v0.1", "0.1.2", or "v0.1.2" (ignoring any -pre/+meta).
func Parse(raw string) (SemVer, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return SemVer{}, false
	}
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return SemVer{}, false
	}
	nums := make([]int, 3)
	for i, p := range parts {
		if p == "" {
			return SemVer{}, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return SemVer{}, false
		}
		nums[i] = n
	}
	return SemVer{Major: nums[0], Minor: nums[1], Patch: nums[2]}, true
}

// Compare returns -1 if a < b, 0 if a == b, +1 if a > b. ok is false if either
// value cannot be parsed as a numeric version (for example "dev").
func Compare(a, b string) (int, bool) {
	va, okA := Parse(a)
	vb, okB := Parse(b)
	if !okA || !okB {
		return 0, false
	}
	if va.Major != vb.Major {
		if va.Major < vb.Major {
			return -1, true
		}
		return 1, true
	}
	if va.Minor != vb.Minor {
		if va.Minor < vb.Minor {
			return -1, true
		}
		return 1, true
	}
	if va.Patch != vb.Patch {
		if va.Patch < vb.Patch {
			return -1, true
		}
		return 1, true
	}
	return 0, true
}

// IsDev reports whether current looks like a development build.
func IsDev(current string) bool {
	s := strings.ToLower(strings.TrimSpace(current))
	return s == "" || s == "dev" || strings.Contains(s, "-dev")
}

// SafeReleaseURL ensures release links stay on HTTPS under the official repo.
func SafeReleaseURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ReleasesURL
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") {
		return ReleasesURL
	}
	prefix := "/" + RepoOwner + "/" + RepoName + "/"
	if !strings.HasPrefix(u.Path, prefix) {
		return ReleasesURL
	}
	return u.String()
}

type githubRelease struct {
	TagName     string `json:"tag_name"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
	Prerelease  bool   `json:"prerelease"`
	Draft       bool   `json:"draft"`
}

func selectLatestRelease(releases []githubRelease) (githubRelease, bool) {
	var (
		best       githubRelease
		hasBest    bool
		hasBestVer bool
	)
	for _, rel := range releases {
		if rel.Draft || strings.TrimSpace(rel.TagName) == "" {
			continue
		}
		_, okVer := Parse(rel.TagName)
		if !hasBest {
			best = rel
			hasBest = true
			hasBestVer = okVer
			continue
		}
		if okVer && !hasBestVer {
			best = rel
			hasBestVer = true
			continue
		}
		if okVer && hasBestVer {
			cmp, ok := Compare(best.TagName, rel.TagName)
			if ok && (cmp < 0 || (cmp == 0 && best.Prerelease && !rel.Prerelease)) {
				best = rel
			}
		}
	}
	return best, hasBest
}

// CheckLatest queries GitHub Releases (including pre-releases, excluding drafts)
// and compares the newest release with current. If no published release exists
// yet, it returns NoReleases=true with a nil error.
func CheckLatest(ctx context.Context, client *http.Client, current string) (UpdateInfo, error) {
	if client == nil {
		client = &http.Client{Timeout: DefaultTimeout}
	}
	cur := strings.TrimSpace(current)
	if cur == "" {
		cur = "dev"
	}
	info := UpdateInfo{
		Current:    cur,
		IsDev:      IsDev(cur),
		ReleaseURL: ReleasesURL,
		RepoURL:    RepoURL,
		IssuesURL:  IssuesURL,
		CheckedAt:  time.Now().Unix(),
	}

	reqCtx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, releasesAPI, nil)
	if err != nil {
		return info, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", RepoName+"/"+cur)
	req.Close = true

	resp, err := client.Do(req)
	if err != nil {
		return info, fmt.Errorf("release check failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		info.NoReleases = true
		return info, nil
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return info, fmt.Errorf("release check returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return info, fmt.Errorf("read release response: %w", err)
	}
	if len(body) > maxBodyBytes {
		return info, fmt.Errorf("release response exceeded %d bytes", maxBodyBytes)
	}

	var releases []githubRelease
	if err := json.Unmarshal(body, &releases); err != nil {
		return info, fmt.Errorf("parse release response: %w", err)
	}

	rel, ok := selectLatestRelease(releases)
	if !ok {
		info.NoReleases = true
		return info, nil
	}

	latest := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	latest = strings.TrimPrefix(latest, "V")
	info.Latest = latest
	info.IsPrerelease = rel.Prerelease
	info.ReleaseURL = SafeReleaseURL(rel.HTMLURL)
	info.PublishedAt = strings.TrimSpace(rel.PublishedAt)

	if !info.IsDev {
		if cmp, ok := Compare(cur, info.Latest); ok && cmp < 0 {
			info.UpdateAvailable = true
		}
	}
	return info, nil
}
