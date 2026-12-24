package canonical

import (
	"bufio"
	"fmt"
	"io"
	"net/netip"
	"strings"
)

// Mode selects which rule kinds are kept when processing a stream.
type Mode int

const (
	ModeAll Mode = iota
	ModeDomain
	ModeIP
)

// Stats summarizes a canonical stream or merge pass.
type Stats struct {
	Total            int
	Domains          int
	CIDRs            int
	DroppedByAttr    int
	DroppedByExclude int
	SkippedInvalid   int
}

// Options configures filtering, overrides, deduplication, and CIDR
// aggregation during stream processing.
type Options struct {
	Mode       Mode
	AttrFilter AttrFilter
	Include    []string // extra canonical rule lines to append
	Exclude    []string // canonical rule lines to drop (exact key match)
	Dedup      bool     // deduplicate domain rules & CIDRs (uses memory)
	Aggregate  bool     // merge overlapping/adjacent CIDRs and dedup domains (uses memory)
	SkipBad    bool     // skip malformed lines instead of aborting
}

// SanityOptions governs pre-deploy sanity checks.
type SanityOptions struct {
	// Force bypasses empty-list and drop-percentage checks (never sandbox).
	Force bool

	// MaxDropPct is the maximum allowed relative drop compared to the
	// baseline count (1..99). Zero selects DefaultMaxDropPct (80).
	MaxDropPct int
}

// DefaultMaxDropPct rejects updates that shrink a list by more than 80%
// relative to the previous baseline count.
const DefaultMaxDropPct = 80

// CheckSanity verifies that a processed list looks healthy before
// replacing the live output file.
func CheckSanity(stats Stats, prevBaseline int, opts SanityOptions) error {
	if opts.Force {
		return nil
	}
	if stats.Total <= 0 {
		return fmt.Errorf("sanity check failed: list contains 0 valid records")
	}
	if prevBaseline <= 0 {
		return nil
	}
	maxDrop := opts.MaxDropPct
	if maxDrop <= 0 || maxDrop >= 100 {
		maxDrop = DefaultMaxDropPct
	}
	minAllowed := (prevBaseline * (100 - maxDrop)) / 100
	if minAllowed < 1 {
		minAllowed = 1
	}
	if stats.Total < minAllowed {
		return fmt.Errorf(
			"sanity check failed: sudden drop from %d to %d records (exceeds %d%% max drop)",
			prevBaseline, stats.Total, maxDrop,
		)
	}
	return nil
}

// ProcessStream reads lines from r, normalizes them into canonical rules,
// applies filters/overrides, and writes canonical plain text to w.
//
// When Dedup and Aggregate are both false, memory usage is O(1) with
// respect to input size (safe for 90+ MB lists on low-RAM routers).
func ProcessStream(r io.Reader, w io.Writer, opts Options) (Stats, error) {
	return MergeStreams([]io.Reader{r}, w, opts)
}

// MergeStreams feeds one or more plain-text readers through the same
// canonical pipeline, applies attribute filters and include/exclude
// overrides, and writes canonical plain text to w.
func MergeStreams(sources []io.Reader, w io.Writer, opts Options) (Stats, error) {
	excludeSet, err := buildExcludeSet(opts.Exclude)
	if err != nil {
		return Stats{}, err
	}
	includeRules, err := parseIncludeRules(opts.Include)
	if err != nil {
		return Stats{}, err
	}

	bw := bufio.NewWriterSize(w, 32*1024)
	inMem := opts.Dedup || opts.Aggregate

	var (
		stats   Stats
		domains []Rule
		cidrs   []netip.Prefix
	)

	emit := func(rule Rule) error {
		if !modeMatches(opts.Mode, rule.Kind) {
			return nil
		}
		if len(excludeSet) > 0 && excludeSet[rule.Key()] {
			stats.DroppedByExclude++
			return nil
		}
		if inMem {
			if rule.Kind == KindCIDR {
				cidrs = append(cidrs, rule.Prefix)
			} else {
				domains = append(domains, rule)
			}
			return nil
		}
		if _, err := bw.WriteString(rule.Format()); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
		stats.Total++
		if rule.Kind == KindCIDR {
			stats.CIDRs++
		} else {
			stats.Domains++
		}
		return nil
	}

	for srcIdx, src := range sources {
		if src == nil {
			continue
		}
		if err := ScanLines(src, func(lineNum int, line string) error {
			rule, ok, err := ParseLine(line)
			if err != nil {
				if opts.SkipBad {
					stats.SkippedInvalid++
					return nil
				}
				return fmt.Errorf("source %d line %d: %w", srcIdx+1, lineNum, err)
			}
			if !ok {
				return nil
			}
			if !opts.AttrFilter.Match(rule.Attrs) {
				stats.DroppedByAttr++
				return nil
			}
			return emit(rule)
		}); err != nil {
			return stats, err
		}
	}

	// Include overrides are always appended after source filtering so
	// operators can force-add entries even if an attr filter is active.
	for _, rule := range includeRules {
		if err := emit(rule); err != nil {
			return stats, err
		}
	}

	if inMem {
		domains = DedupAndSortDomains(domains)
		if opts.Aggregate {
			cidrs = AggregateCIDRs(cidrs)
		} else {
			cidrs = dedupExactPrefixes(cidrs)
		}
		for _, d := range domains {
			if _, err := bw.WriteString(d.Format()); err != nil {
				return stats, err
			}
			if err := bw.WriteByte('\n'); err != nil {
				return stats, err
			}
			stats.Domains++
			stats.Total++
		}
		for _, p := range cidrs {
			if _, err := bw.WriteString("cidr:"); err != nil {
				return stats, err
			}
			if _, err := bw.WriteString(p.Masked().String()); err != nil {
				return stats, err
			}
			if err := bw.WriteByte('\n'); err != nil {
				return stats, err
			}
			stats.CIDRs++
			stats.Total++
		}
	}

	if err := bw.Flush(); err != nil {
		return stats, err
	}
	return stats, nil
}

// SplitStream splits a mixed domain+IP canonical stream into two
// separate streams in a single constant-memory pass.
func SplitStream(r io.Reader, domainW, ipW io.Writer, opts Options) (Stats, error) {
	excludeSet, err := buildExcludeSet(opts.Exclude)
	if err != nil {
		return Stats{}, err
	}
	includeRules, err := parseIncludeRules(opts.Include)
	if err != nil {
		return Stats{}, err
	}

	domBW := bufio.NewWriterSize(domainW, 32*1024)
	ipBW := bufio.NewWriterSize(ipW, 32*1024)

	var stats Stats
	writeRule := func(rule Rule) error {
		if len(excludeSet) > 0 && excludeSet[rule.Key()] {
			stats.DroppedByExclude++
			return nil
		}
		var target *bufio.Writer
		if rule.Kind == KindCIDR {
			target = ipBW
			stats.CIDRs++
		} else {
			target = domBW
			stats.Domains++
		}
		stats.Total++
		if _, err := target.WriteString(rule.Format()); err != nil {
			return err
		}
		return target.WriteByte('\n')
	}

	if err := ScanLines(r, func(lineNum int, line string) error {
		rule, ok, err := ParseLine(line)
		if err != nil {
			if opts.SkipBad {
				stats.SkippedInvalid++
				return nil
			}
			return fmt.Errorf("line %d: %w", lineNum, err)
		}
		if !ok {
			return nil
		}
		if !opts.AttrFilter.Match(rule.Attrs) {
			stats.DroppedByAttr++
			return nil
		}
		return writeRule(rule)
	}); err != nil {
		return stats, err
	}

	for _, rule := range includeRules {
		if err := writeRule(rule); err != nil {
			return stats, err
		}
	}

	if err := domBW.Flush(); err != nil {
		return stats, err
	}
	if err := ipBW.Flush(); err != nil {
		return stats, err
	}
	return stats, nil
}

func modeMatches(mode Mode, k RuleKind) bool {
	switch mode {
	case ModeDomain:
		return k.IsDomain()
	case ModeIP:
		return k == KindCIDR
	default:
		return true
	}
}

func buildExcludeSet(lines []string) (map[string]bool, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	out := make(map[string]bool, len(lines))
	for _, line := range lines {
		rule, ok, err := ParseLine(line)
		if err != nil {
			return nil, fmt.Errorf("invalid exclude rule %q: %w", line, err)
		}
		if !ok {
			continue
		}
		out[rule.Key()] = true
	}
	return out, nil
}

func parseIncludeRules(lines []string) ([]Rule, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	out := make([]Rule, 0, len(lines))
	for _, line := range lines {
		rule, ok, err := ParseLine(line)
		if err != nil {
			return nil, fmt.Errorf("invalid include rule %q: %w", line, err)
		}
		if !ok {
			continue
		}
		out = append(out, rule)
	}
	return out, nil
}

func dedupExactPrefixes(in []netip.Prefix) []netip.Prefix {
	if len(in) < 2 {
		return in
	}
	seen := make(map[netip.Prefix]bool, len(in))
	out := make([]netip.Prefix, 0, len(in))
	for _, p := range in {
		if !p.IsValid() {
			continue
		}
		norm := normalizePrefix(p)
		if seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

// ScanLines reads lines of arbitrary length without buffering the whole
// input in memory.
func ScanLines(r io.Reader, fn func(lineNum int, line string) error) error {
	br := bufio.NewReaderSize(r, 32*1024)
	lineNum := 0
	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			lineNum++
			line = strings.TrimRight(line, "\r\n")
			if cbErr := fn(lineNum, line); cbErr != nil {
				return cbErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
