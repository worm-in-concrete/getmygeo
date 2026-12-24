// Package canonical defines the canonical plain-text rule format used
// as the safe intermediate representation between input decoders,
// filters/overrides/merge orchestration, and output encoders.
//
// Supported rule forms:
//
//	full:example.com        — exact domain match
//	domain:example.com      — domain and subdomain match (bare names default here)
//	keyword:tracker         — substring match
//	regexp:^ad\..*\.com$    — Go regular expression
//	cidr:1.2.3.0/24         — IPv4/IPv6 CIDR (bare IPs/CIDRs default here)
//
// Optional trailing v2fly-style attributes (@cn, @ads, ...) are parsed
// and preserved cleanly in sorted, deduplicated order.
package canonical

import (
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"
)

// RuleKind identifies the canonical rule type.
type RuleKind int

const (
	KindDomain RuleKind = iota
	KindFull
	KindKeyword
	KindRegexp
	KindCIDR
)

func (k RuleKind) String() string {
	switch k {
	case KindDomain:
		return "domain"
	case KindFull:
		return "full"
	case KindKeyword:
		return "keyword"
	case KindRegexp:
		return "regexp"
	case KindCIDR:
		return "cidr"
	default:
		return "unknown"
	}
}

// IsDomain returns true for domain-oriented rules (domain, full,
// keyword, regexp).
func (k RuleKind) IsDomain() bool {
	return k == KindDomain || k == KindFull || k == KindKeyword || k == KindRegexp
}

// Rule is a single canonical entry.
type Rule struct {
	Kind   RuleKind
	Value  string
	Prefix netip.Prefix // valid when Kind == KindCIDR
	Attrs  []string     // sorted, deduplicated, without leading '@'
}

// Key returns a stable deduplication key for r (ignoring attributes).
func (r Rule) Key() string {
	if r.Kind == KindCIDR && r.Prefix.IsValid() {
		return "cidr:" + r.Prefix.Masked().String()
	}
	return r.Kind.String() + ":" + r.Value
}

// Format returns the canonical plain-text representation of r.
// Newlines and control characters are never emitted.
func (r Rule) Format() string {
	var b strings.Builder
	if r.Kind == KindCIDR && r.Prefix.IsValid() {
		b.WriteString("cidr:")
		b.WriteString(r.Prefix.Masked().String())
	} else {
		b.WriteString(r.Kind.String())
		b.WriteByte(':')
		b.WriteString(r.Value)
	}
	for _, a := range r.Attrs {
		if a == "" {
			continue
		}
		b.WriteString(" @")
		b.WriteString(a)
	}
	return b.String()
}

// ParseLine parses one line into a canonical Rule.
//
// Returns (rule, true, nil) for a parsed rule, (zero, false, nil) for
// blank or comment-only lines, and an error for malformed or unsafe
// input (for example control characters or invalid CIDR/regexp).
func ParseLine(raw string) (Rule, bool, error) {
	if containsForbiddenControl(raw) {
		return Rule{}, false, fmt.Errorf("line contains forbidden control character")
	}

	line := strings.TrimSpace(raw)
	if line == "" || strings.HasPrefix(line, "#") {
		return Rule{}, false, nil
	}

	line = stripInlineComment(line)
	line = strings.TrimSpace(line)
	if line == "" {
		return Rule{}, false, nil
	}

	fields := strings.Fields(line)
	if len(fields) == 0 {
		return Rule{}, false, nil
	}

	head := fields[0]
	tail := fields[1:]

	// Ignore v2fly include:/affiliation tokens in plain text only when
	// parsing standalone lines? No: fail loudly on unexpected tokens so
	// broken sources do not silently drop data.
	attrs, err := parseAttrs(tail)
	if err != nil {
		return Rule{}, false, err
	}

	r, err := parseHead(head)
	if err != nil {
		return Rule{}, false, err
	}
	r.Attrs = attrs
	return r, true, nil
}

func parseHead(head string) (Rule, error) {
	switch {
	case strings.HasPrefix(head, "full:"):
		v := normalizeDomain(strings.TrimPrefix(head, "full:"))
		if err := validateDomain(v); err != nil {
			return Rule{}, fmt.Errorf("invalid full domain %q: %w", v, err)
		}
		return Rule{Kind: KindFull, Value: v}, nil

	case strings.HasPrefix(head, "domain:"):
		v := normalizeDomain(strings.TrimPrefix(head, "domain:"))
		if err := validateDomain(v); err != nil {
			return Rule{}, fmt.Errorf("invalid domain %q: %w", v, err)
		}
		return Rule{Kind: KindDomain, Value: v}, nil

	case strings.HasPrefix(head, "keyword:"):
		v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(head, "keyword:")))
		if v == "" || strings.ContainsAny(v, " \t") {
			return Rule{}, fmt.Errorf("invalid keyword %q", v)
		}
		return Rule{Kind: KindKeyword, Value: v}, nil

	case strings.HasPrefix(head, "regexp:"):
		v := strings.TrimPrefix(head, "regexp:")
		if v == "" {
			return Rule{}, fmt.Errorf("empty regexp")
		}
		if _, err := regexp.Compile(v); err != nil {
			return Rule{}, fmt.Errorf("invalid regexp %q: %w", v, err)
		}
		return Rule{Kind: KindRegexp, Value: v}, nil

	case strings.HasPrefix(head, "cidr:"):
		p, err := parsePrefixOrAddr(strings.TrimPrefix(head, "cidr:"))
		if err != nil {
			return Rule{}, fmt.Errorf("invalid cidr %q: %w", head, err)
		}
		return Rule{Kind: KindCIDR, Value: p.String(), Prefix: p}, nil
	}

	// Auto-detect bare IP address or CIDR prefix.
	if p, err := parsePrefixOrAddr(head); err == nil {
		return Rule{Kind: KindCIDR, Value: p.String(), Prefix: p}, nil
	}

	// Otherwise treat as bare domain rule.
	v := normalizeDomain(head)
	if err := validateDomain(v); err != nil {
		return Rule{}, fmt.Errorf("invalid entry %q: %w", head, err)
	}
	return Rule{Kind: KindDomain, Value: v}, nil
}

func parsePrefixOrAddr(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Prefix{}, fmt.Errorf("empty address")
	}
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, err
		}
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()), nil
}

func normalizeDomain(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, ".")
	return s
}

func validateDomain(s string) error {
	if s == "" {
		return fmt.Errorf("empty domain")
	}
	if len(s) > 253 {
		return fmt.Errorf("domain too long")
	}
	if strings.HasPrefix(s, ".") || strings.Contains(s, "..") {
		return fmt.Errorf("invalid dot placement")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_'
		if !ok {
			return fmt.Errorf("invalid character %q", c)
		}
	}
	return nil
}

func parseAttrs(tokens []string) ([]string, error) {
	if len(tokens) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(tokens))
	seen := make(map[string]bool, len(tokens))
	for _, t := range tokens {
		if strings.HasPrefix(t, "&") {
			// Skip affiliation markers when normalizing plain text.
			continue
		}
		if !strings.HasPrefix(t, "@") {
			return nil, fmt.Errorf("unexpected token %q", t)
		}
		name := strings.ToLower(strings.TrimPrefix(t, "@"))
		if !ValidAttrName(name) {
			return nil, fmt.Errorf("invalid attribute %q", t)
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	sort.Strings(out)
	return out, nil
}

// ValidAttrName reports whether name is a safe attribute identifier
// (lowercase ASCII letters, digits, '_', '-', '.').
func ValidAttrName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

// stripInlineComment removes trailing comments starting with '#'.
// For regexp: rules, only whitespace-prefixed '#' starts a comment so
// regular expressions containing '#' remain intact.
func stripInlineComment(line string) string {
	if strings.HasPrefix(line, "regexp:") {
		for i := 1; i < len(line); i++ {
			if line[i] == '#' && (line[i-1] == ' ' || line[i-1] == '\t') {
				return line[:i]
			}
		}
		return line
	}
	if idx := strings.IndexByte(line, '#'); idx >= 0 {
		return line[:idx]
	}
	return line
}

// containsForbiddenControl rejects ASCII control bytes except '\t',
// '\r', and '\n', preventing control/header/line injection.
func containsForbiddenControl(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\t' || c == '\r' || c == '\n' {
			continue
		}
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}
