// Package search implements bounded, streaming O(1)-memory rule search across
// all compiled geodata and text formats supported by getmygeo.
package search

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"path/filepath"
	"regexp"
	"strings"

	"getmygeo/internal/converters/dat"
	"getmygeo/internal/converters/mrs"
	"getmygeo/internal/converters/srs"
	"getmygeo/internal/converters/textfmt"
)

const (
	MaxQueryLen  = 256
	DefaultLimit = 100
	MaxLimit     = 500

	maxScanLineBytes = 64 * 1024
)

// Mode selects how rule lines are matched against a query.
type Mode string

const (
	ModeAuto      Mode = "auto"
	ModeSubstring Mode = "substring"
	ModeExact     Mode = "exact"
	ModeRegex     Mode = "regex"
)

// Match describes one matching rule entry inside a list or file.
type Match struct {
	List    string `json:"list,omitempty"`
	File    string `json:"file,omitempty"`
	OutType string `json:"output_type"`
	Tag     string `json:"tag,omitempty"`
	Rule    string `json:"rule"`
}

// Matcher validates a query and evaluates candidate rule lines safely.
type Matcher struct {
	query         string
	lowerQuery    string
	mode          Mode
	re            *regexp.Regexp
	hasAddr       bool
	queryAddr     netip.Addr
	hasPrefix     bool
	queryPrefix   netip.Prefix
	isDomainQuery bool
}

var errLimitReached = errors.New("search limit reached")

// NormalizeMode validates and canonicalizes a search mode string.
func NormalizeMode(raw string) (Mode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto", "smart":
		return ModeAuto, nil
	case "substring", "substr", "contains":
		return ModeSubstring, nil
	case "exact":
		return ModeExact, nil
	case "regex", "regexp":
		return ModeRegex, nil
	default:
		return "", fmt.Errorf("unsupported search mode %q (want auto, substring, exact, or regex)", raw)
	}
}

// NewMatcher validates query and mode and prepares a reusable rule Matcher.
// Regex mode compiles using Go's RE2 engine (linear-time, ReDoS-safe).
func NewMatcher(query, modeRaw string) (*Matcher, error) {
	for _, r := range query {
		if r < 0x20 || r == 0x7f {
			return nil, fmt.Errorf("query contains control characters")
		}
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, fmt.Errorf("query is empty")
	}
	if len(q) > MaxQueryLen {
		return nil, fmt.Errorf("query exceeds %d characters", MaxQueryLen)
	}

	mode, err := NormalizeMode(modeRaw)
	if err != nil {
		return nil, err
	}

	m := &Matcher{
		query:      q,
		lowerQuery: strings.ToLower(q),
		mode:       mode,
	}

	switch mode {
	case ModeRegex:
		re, err := regexp.Compile(q)
		if err != nil {
			return nil, fmt.Errorf("invalid regex: %w", err)
		}
		m.re = re
	case ModeAuto:
		if addr, err := netip.ParseAddr(q); err == nil {
			m.hasAddr = true
			m.queryAddr = addr.Unmap()
		} else if pfx, err := netip.ParsePrefix(q); err == nil {
			m.hasPrefix = true
			m.queryPrefix = pfx.Masked()
		} else if looksLikeDomain(m.lowerQuery) {
			m.isDomainQuery = true
		}
	}

	return m, nil
}

func looksLikeDomain(q string) bool {
	if q == "" || !strings.Contains(q, ".") {
		return false
	}
	return !strings.ContainsAny(q, " \t/\x5c:*?[](){}^$")
}

// Mode returns the canonical search mode.
func (m *Matcher) Mode() Mode {
	return m.mode
}

// Query returns the trimmed search query.
func (m *Matcher) Query() string {
	return m.query
}

// Matches reports whether line matches m.
func (m *Matcher) Matches(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return false
	}

	switch m.mode {
	case ModeSubstring:
		return strings.Contains(strings.ToLower(trimmed), m.lowerQuery)
	case ModeRegex:
		return m.re != nil && m.re.MatchString(trimmed)
	}

	canon, bare, isDomainRule, isFullOnly := parseRuleValue(trimmed)
	lowerCanon := strings.ToLower(canon)
	lowerBare := strings.ToLower(bare)

	if m.mode == ModeExact {
		return lowerCanon == m.lowerQuery ||
			(lowerBare != "" && lowerBare == m.lowerQuery) ||
			strings.ToLower(trimmed) == m.lowerQuery
	}

	// ModeAuto: substring + CIDR/IP containment + parent domain matching.
	if strings.Contains(strings.ToLower(trimmed), m.lowerQuery) {
		return true
	}
	if m.hasAddr && bare != "" {
		if pfx, err := netip.ParsePrefix(bare); err == nil {
			if pfx.Contains(m.queryAddr) {
				return true
			}
		} else if addr, err := netip.ParseAddr(bare); err == nil {
			if addr.Unmap() == m.queryAddr {
				return true
			}
		}
	}
	if m.hasPrefix && bare != "" {
		if pfx, err := netip.ParsePrefix(bare); err == nil {
			if pfx.Overlaps(m.queryPrefix) {
				return true
			}
		} else if addr, err := netip.ParseAddr(bare); err == nil {
			if m.queryPrefix.Contains(addr.Unmap()) {
				return true
			}
		}
	}
	if m.isDomainQuery && isDomainRule && lowerBare != "" {
		if m.lowerQuery == lowerBare {
			return true
		}
		if !isFullOnly && strings.HasSuffix(m.lowerQuery, "."+lowerBare) {
			return true
		}
	}
	return false
}

func parseRuleValue(line string) (canon, bare string, isDomainRule, isFullOnly bool) {
	canon = line
	if idx := strings.Index(canon, " @"); idx >= 0 {
		canon = strings.TrimSpace(canon[:idx])
	}
	lower := strings.ToLower(canon)
	switch {
	case strings.HasPrefix(lower, "domain:"):
		bare = canon[len("domain:"):]
		isDomainRule = true
	case strings.HasPrefix(lower, "full:"):
		bare = canon[len("full:"):]
		isDomainRule = true
		isFullOnly = true
	case strings.HasPrefix(lower, "keyword:"):
		bare = canon[len("keyword:"):]
	case strings.HasPrefix(lower, "regexp:"):
		bare = canon[len("regexp:"):]
	case strings.HasPrefix(lower, "cidr:"):
		bare = canon[len("cidr:"):]
	default:
		bare = canon
		if !strings.Contains(bare, "/") && !strings.Contains(bare, ":") {
			_, addrErr := netip.ParseAddr(bare)
			isDomainRule = addrErr != nil
		}
	}
	bare = strings.TrimSpace(bare)
	return canon, bare, isDomainRule, isFullOnly
}

// DetectFormat guesses a list/file format from its filename extension.
func DetectFormat(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".dat":
		return "dat"
	case ".srs":
		return "srs"
	case ".mrs":
		return "mrs"
	case ".json":
		return "json"
	case ".dnsmasq", ".conf":
		return "dnsmasq"
	case ".nft", ".nftables":
		return "nftables"
	case ".adblock":
		return "adblock"
	case ".yaml", ".yml", ".mihomo":
		return "mihomo"
	case ".txt", ".list", ".plain":
		return "plain"
	default:
		return "plain"
	}
}

// BuildDatIndexAuto parses a .dat ReadSeeker as geosite or geoip using formatHint
// ("geoip", "geosite", or ""/"auto") and filename hints.
func BuildDatIndexAuto(rs io.ReadSeeker, path string, size, mtime int64, formatHint string) (*dat.Index, error) {
	switch strings.ToLower(strings.TrimSpace(formatHint)) {
	case "geosite", "geoip":
		return dat.BuildIndex(rs, strings.ToLower(strings.TrimSpace(formatHint)), size, mtime, "")
	case "", "auto", "dat":
		base := strings.ToLower(filepath.Base(path))
		candidates := []string{"geosite", "geoip"}
		if strings.Contains(base, "geoip") || strings.Contains(base, "_ip") || strings.Contains(base, "-ip") {
			candidates = []string{"geoip", "geosite"}
		}
		var lastErr error
		for _, cand := range candidates {
			if _, err := rs.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
			idx, err := dat.BuildIndex(rs, cand, size, mtime, "")
			if err == nil && len(idx.Sections) > 0 {
				return idx, nil
			}
			if err != nil {
				lastErr = err
			}
		}
		if lastErr != nil {
			return nil, fmt.Errorf("dat auto-detect failed: %w", lastErr)
		}
		return dat.BuildIndex(rs, candidates[0], size, mtime, "")
	default:
		return nil, fmt.Errorf("unsupported dat format %q", formatHint)
	}
}

// SearchDat streams through all sections in idx with O(1) memory, collecting up
// to limit matches. When limit == 0, all matching entries are returned.
func SearchDat(
	ctx context.Context,
	rs io.ReadSeeker,
	idx *dat.Index,
	listName, filePath string,
	m *Matcher,
	limit int,
) (matches []Match, truncated bool, err error) {
	var seen int
	err = dat.StreamAllRules(rs, idx, true, func(tag, line string) (bool, error) {
		seen++
		if seen&0xff == 0 {
			if cerr := ctx.Err(); cerr != nil {
				return false, cerr
			}
		}
		if !m.Matches(line) {
			return true, nil
		}
		if limit > 0 && len(matches) >= limit {
			truncated = true
			return false, nil
		}
		matches = append(matches, Match{
			List:    listName,
			File:    filePath,
			OutType: "dat",
			Tag:     tag,
			Rule:    line,
		})
		return true, nil
	})
	if err != nil {
		return matches, truncated, err
	}
	return matches, truncated, nil
}

// SearchStream decodes r in a streaming pipeline for format ("srs", "mrs",
// "json", "dnsmasq", "nftables", "adblock", "mihomo", "plain") and returns up
// to limit matching rule lines.
func SearchStream(
	ctx context.Context,
	r io.Reader,
	format, listName, filePath string,
	m *Matcher,
	limit int,
) (matches []Match, truncated bool, err error) {
	if m == nil {
		return nil, false, fmt.Errorf("nil search matcher")
	}

	if format == "plain" || format == "" {
		format = "plain"
		return scanMatchingLines(ctx, r, format, listName, filePath, m, limit)
	}

	decodeFn, err := streamDecoderFor(format)
	if err != nil {
		return nil, false, err
	}

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		derr := decodeFn(r, pw)
		_ = pw.CloseWithError(derr)
		errCh <- derr
	}()

	matches, truncated, scanErr := scanMatchingLines(ctx, pr, format, listName, filePath, m, limit)
	_ = pr.Close()
	decErr := <-errCh
	if scanErr != nil {
		return matches, truncated, scanErr
	}
	if decErr != nil && !truncated {
		return matches, truncated, decErr
	}
	return matches, truncated, nil
}

func scanMatchingLines(
	ctx context.Context,
	r io.Reader,
	format, listName, filePath string,
	m *Matcher,
	limit int,
) (matches []Match, truncated bool, err error) {
	sc := bufio.NewScanner(r)
	buf := make([]byte, 4096)
	sc.Buffer(buf, maxScanLineBytes)

	var lines int
	for sc.Scan() {
		lines++
		if lines&0xff == 0 {
			if cerr := ctx.Err(); cerr != nil {
				return matches, truncated, cerr
			}
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !m.Matches(line) {
			continue
		}
		if limit > 0 && len(matches) >= limit {
			return matches, true, nil
		}
		matches = append(matches, Match{
			List:    listName,
			File:    filePath,
			OutType: format,
			Rule:    line,
		})
	}
	if serr := sc.Err(); serr != nil {
		return matches, truncated, serr
	}
	return matches, false, nil
}

func streamDecoderFor(format string) (func(io.Reader, io.Writer) error, error) {
	switch format {
	case "srs":
		return func(r io.Reader, w io.Writer) error {
			_, _, err := srs.Decode(r, w)
			return err
		}, nil
	case "mrs":
		return func(r io.Reader, w io.Writer) error {
			_, err := mrs.Decode(r, w)
			return err
		}, nil
	case "json":
		return func(r io.Reader, w io.Writer) error {
			_, err := textfmt.DecodeSingBoxJSON(r, w)
			return err
		}, nil
	case "dnsmasq":
		return func(r io.Reader, w io.Writer) error {
			_, err := textfmt.DecodeDnsmasq(r, w)
			return err
		}, nil
	case "nftables":
		return func(r io.Reader, w io.Writer) error {
			_, err := textfmt.DecodeNftables(r, w)
			return err
		}, nil
	case "adblock":
		return func(r io.Reader, w io.Writer) error {
			_, err := textfmt.DecodeAdBlock(r, w)
			return err
		}, nil
	case "mihomo":
		return func(r io.Reader, w io.Writer) error {
			_, err := textfmt.DecodeMihomoYAML(r, w)
			return err
		}, nil
	default:
		return nil, fmt.Errorf("unsupported search format %q", format)
	}
}
