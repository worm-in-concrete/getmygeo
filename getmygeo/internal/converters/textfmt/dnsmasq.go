package textfmt

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"getmygeo/internal/canonical"
)

// DnsmasqOptions configures dnsmasq output syntax.
type DnsmasqOptions struct {
	// Directive is "server", "address", "nftset", or "ipset".
	// Defaults to "server".
	Directive string

	// Target is the upstream resolver, IP, or set reference placed after
	// the second slash (e.g. "127.0.0.1#5353", "0.0.0.0", "4#inet#fw#set").
	// Defaults to "127.0.0.1" for server, "0.0.0.0" for address.
	Target string
}

// ParseDnsmasqTarget parses an optional format_target string of the form
// "<directive>:<target>" (e.g. "nftset:4#inet#fw#vpn") or a bare target
// (defaulting to directive "server").
func ParseDnsmasqTarget(raw string) DnsmasqOptions {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DnsmasqOptions{Directive: "server", Target: "127.0.0.1"}
	}
	if dir, tgt, ok := strings.Cut(raw, ":"); ok {
		dir = strings.ToLower(strings.TrimSpace(dir))
		tgt = strings.TrimSpace(tgt)
		switch dir {
		case "server", "address", "nftset", "ipset":
			return DnsmasqOptions{Directive: dir, Target: tgt}
		}
	}
	return DnsmasqOptions{Directive: "server", Target: raw}
}

// EncodeDnsmasq streams canonical domain rules into dnsmasq syntax.
// Non-domain rules (CIDR, keyword, regexp) are skipped safely.
func EncodeDnsmasq(r io.Reader, w io.Writer, opts DnsmasqOptions) (canonical.Stats, error) {
	dir := strings.ToLower(strings.TrimSpace(opts.Directive))
	if dir == "" {
		dir = "server"
	}
	switch dir {
	case "server", "address", "nftset", "ipset":
	default:
		return canonical.Stats{}, fmt.Errorf("dnsmasq: unsupported directive %q", dir)
	}

	target := strings.TrimSpace(opts.Target)
	if target == "" {
		switch dir {
		case "address":
			target = "0.0.0.0"
		case "server":
			target = "127.0.0.1"
		default:
			return canonical.Stats{}, fmt.Errorf("dnsmasq: target is required for %s", dir)
		}
	}
	if strings.ContainsAny(target, "\r\n/") {
		return canonical.Stats{}, fmt.Errorf("dnsmasq: invalid target %q", target)
	}

	bw := bufio.NewWriterSize(w, 32*1024)
	var stats canonical.Stats

	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("dnsmasq line %d: %w", lineNum, err)
		}
		if !ok {
			return nil
		}
		if cr.Kind != canonical.KindDomain && cr.Kind != canonical.KindFull {
			return nil
		}
		if strings.ContainsAny(cr.Value, "/\r\n") {
			return fmt.Errorf("dnsmasq line %d: unsafe domain %q", lineNum, cr.Value)
		}
		if _, err := bw.WriteString(dir); err != nil {
			return err
		}
		if _, err := bw.WriteString("=/"); err != nil {
			return err
		}
		if _, err := bw.WriteString(cr.Value); err != nil {
			return err
		}
		if err := bw.WriteByte('/'); err != nil {
			return err
		}
		if _, err := bw.WriteString(target); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
		stats.Domains++
		stats.Total++
		return nil
	})
	if err != nil {
		return stats, err
	}
	if err := bw.Flush(); err != nil {
		return stats, err
	}
	return stats, nil
}

// DecodeDnsmasq parses dnsmasq directives (server=/domain/..., address=/...,
// nftset=/..., ipset=/...) into canonical domain rules.
func DecodeDnsmasq(r io.Reader, w io.Writer) (canonical.Stats, error) {
	bw := bufio.NewWriterSize(w, 32*1024)
	var stats canonical.Stats

	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			return nil
		}
		var rest string
		switch {
		case strings.HasPrefix(line, "server=/"):
			rest = strings.TrimPrefix(line, "server=/")
		case strings.HasPrefix(line, "address=/"):
			rest = strings.TrimPrefix(line, "address=/")
		case strings.HasPrefix(line, "nftset=/"):
			rest = strings.TrimPrefix(line, "nftset=/")
		case strings.HasPrefix(line, "ipset=/"):
			rest = strings.TrimPrefix(line, "ipset=/")
		default:
			return nil
		}
		last := strings.LastIndexByte(rest, '/')
		if last < 0 {
			return fmt.Errorf("dnsmasq line %d: malformed directive %q", lineNum, line)
		}
		domainsPart := rest[:last]
		for _, d := range strings.Split(domainsPart, "/") {
			d = strings.TrimSpace(d)
			if d == "" || d == "#" {
				continue
			}
			cr, valid, err := canonical.ParseLine("domain:" + d)
			if err != nil {
				return fmt.Errorf("dnsmasq line %d: %w", lineNum, err)
			}
			if !valid {
				continue
			}
			if _, err := bw.WriteString(cr.Format()); err != nil {
				return err
			}
			if err := bw.WriteByte('\n'); err != nil {
				return err
			}
			stats.Domains++
			stats.Total++
		}
		return nil
	})
	if err != nil {
		return stats, err
	}
	if err := bw.Flush(); err != nil {
		return stats, err
	}
	return stats, nil
}
