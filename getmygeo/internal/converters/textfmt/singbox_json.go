// Package textfmt implements pure-stdlib streaming encoders and decoders
// for text-based rule-list formats: sing-box JSON (v1-v3), dnsmasq,
// nftables sets, AdBlock (||domain^), and mihomo YAML payload lists.
//
// Every codec converts to or from the canonical plain-text format defined
// in internal/canonical, so filtering, overrides, merge, aggregation, and
// sanity checks stay in one place.
package textfmt

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"getmygeo/internal/canonical"
)

// DefaultSingBoxVersion is used when no explicit version (1..3) is set.
const DefaultSingBoxVersion = 3

type singBoxRuleSet struct {
	Version int           `json:"version"`
	Rules   []singBoxRule `json:"rules"`
}

type singBoxRule struct {
	Domain        []string `json:"domain,omitempty"`
	DomainSuffix  []string `json:"domain_suffix,omitempty"`
	DomainKeyword []string `json:"domain_keyword,omitempty"`
	DomainRegex   []string `json:"domain_regex,omitempty"`
	IPCIDR        []string `json:"ip_cidr,omitempty"`
}

// EncodeSingBoxJSON converts canonical plain text from r into a sing-box
// source rule-set JSON document (version 1, 2, or 3).
func EncodeSingBoxJSON(r io.Reader, w io.Writer, version int) (canonical.Stats, error) {
	if version == 0 {
		version = DefaultSingBoxVersion
	}
	if version < 1 || version > 3 {
		return canonical.Stats{}, fmt.Errorf("singbox json: unsupported version %d (want 1..3)", version)
	}

	var (
		rule  singBoxRule
		stats canonical.Stats
	)

	err := scanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("singbox json line %d: %w", lineNum, err)
		}
		if !ok {
			return nil
		}
		switch cr.Kind {
		case canonical.KindFull:
			rule.Domain = append(rule.Domain, cr.Value)
			stats.Domains++
		case canonical.KindDomain:
			rule.DomainSuffix = append(rule.DomainSuffix, cr.Value)
			stats.Domains++
		case canonical.KindKeyword:
			rule.DomainKeyword = append(rule.DomainKeyword, cr.Value)
			stats.Domains++
		case canonical.KindRegexp:
			rule.DomainRegex = append(rule.DomainRegex, cr.Value)
			stats.Domains++
		case canonical.KindCIDR:
			rule.IPCIDR = append(rule.IPCIDR, cr.Prefix.Masked().String())
			stats.CIDRs++
		}
		stats.Total++
		return nil
	})
	if err != nil {
		return stats, err
	}

	rs := singBoxRuleSet{Version: version}
	if stats.Total > 0 {
		rs.Rules = []singBoxRule{rule}
	} else {
		rs.Rules = []singBoxRule{}
	}

	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rs); err != nil {
		return stats, fmt.Errorf("singbox json encode: %w", err)
	}
	return stats, nil
}

// DecodeSingBoxJSON parses a sing-box source rule-set JSON document (v1-v3)
// into canonical plain-text rules.
func DecodeSingBoxJSON(r io.Reader, w io.Writer) (canonical.Stats, error) {
	var rs singBoxRuleSet
	dec := json.NewDecoder(r)
	if err := dec.Decode(&rs); err != nil {
		return canonical.Stats{}, fmt.Errorf("singbox json decode: %w", err)
	}
	if rs.Version < 0 || rs.Version > 4 {
		return canonical.Stats{}, fmt.Errorf("singbox json: unsupported version %d", rs.Version)
	}

	bw := bufio.NewWriterSize(w, 32*1024)
	var stats canonical.Stats

	writeRule := func(raw string) error {
		cr, ok, err := canonical.ParseLine(raw)
		if err != nil {
			return fmt.Errorf("singbox json rule %q: %w", raw, err)
		}
		if !ok {
			return nil
		}
		if _, err := bw.WriteString(cr.Format()); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
		stats.Total++
		if cr.Kind == canonical.KindCIDR {
			stats.CIDRs++
		} else {
			stats.Domains++
		}
		return nil
	}

	for _, rule := range rs.Rules {
		for _, v := range rule.Domain {
			if err := writeRule("full:" + strings.TrimSpace(v)); err != nil {
				return stats, err
			}
		}
		for _, v := range rule.DomainSuffix {
			v = strings.TrimPrefix(strings.TrimSpace(v), ".")
			if err := writeRule("domain:" + v); err != nil {
				return stats, err
			}
		}
		for _, v := range rule.DomainKeyword {
			if err := writeRule("keyword:" + strings.TrimSpace(v)); err != nil {
				return stats, err
			}
		}
		for _, v := range rule.DomainRegex {
			if err := writeRule("regexp:" + strings.TrimSpace(v)); err != nil {
				return stats, err
			}
		}
		for _, v := range rule.IPCIDR {
			if err := writeRule("cidr:" + strings.TrimSpace(v)); err != nil {
				return stats, err
			}
		}
	}

	if err := bw.Flush(); err != nil {
		return stats, err
	}
	return stats, nil
}

// scanLines reads lines of arbitrary length without buffering the entire
// input stream in memory.
func scanLines(r io.Reader, fn func(lineNum int, line string) error) error {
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
