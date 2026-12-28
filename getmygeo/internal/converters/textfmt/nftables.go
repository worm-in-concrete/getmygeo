package textfmt

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"getmygeo/internal/canonical"
)

// DefaultNftablesSetName is used when format_target is empty.
const DefaultNftablesSetName = "getmygeo"

// EncodeNftablesFromSorted streams pre-sorted and aggregated CIDR lines
// (IPv4 before IPv6, as emitted by canonical.ProcessChunked) directly into
// nftables interval sets (<name>_v4 and <name>_v6) with O(1) memory.
func EncodeNftablesFromSorted(r io.Reader, w io.Writer, setName string) (canonical.Stats, error) {
	setName = strings.TrimSpace(setName)
	if setName == "" {
		setName = DefaultNftablesSetName
	}
	if !validNftSetName(setName) {
		return canonical.Stats{}, fmt.Errorf("nftables: invalid set name %q", setName)
	}

	bw := bufio.NewWriterSize(w, 32*1024)
	var (
		stats    canonical.Stats
		curFam   int // 0 = none, 4 = ipv4, 6 = ipv6
		firstElt bool
	)

	openSet := func(fam int) error {
		name := setName + "_v4"
		typ := "ipv4_addr"
		if fam == 6 {
			name = setName + "_v6"
			typ = "ipv6_addr"
		}
		_, err := fmt.Fprintf(bw, "set %s {\n\ttype %s\n\tflags interval\n\tauto-merge\n\telements = {\n", name, typ)
		curFam = fam
		firstElt = true
		return err
	}
	closeSet := func() error {
		if curFam == 0 {
			return nil
		}
		_, err := bw.WriteString("\n\t}\n}\n")
		curFam = 0
		return err
	}

	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("nftables line %d: %w", lineNum, err)
		}
		if !ok || cr.Kind != canonical.KindCIDR {
			return nil
		}
		p := cr.Prefix.Masked()
		fam := 6
		if p.Addr().Is4() {
			fam = 4
		}
		if curFam != fam {
			if err := closeSet(); err != nil {
				return err
			}
			if err := openSet(fam); err != nil {
				return err
			}
		}
		if !firstElt {
			if _, err := bw.WriteString(",\n"); err != nil {
				return err
			}
		}
		firstElt = false
		if _, err := bw.WriteString("\t\t"); err != nil {
			return err
		}
		if _, err := bw.WriteString(p.String()); err != nil {
			return err
		}
		stats.CIDRs++
		stats.Total++
		return nil
	})
	if err != nil {
		return stats, err
	}
	if err := closeSet(); err != nil {
		return stats, err
	}
	if err := bw.Flush(); err != nil {
		return stats, err
	}
	return stats, nil
}

// DecodeNftables extracts IPv4/IPv6 addresses and CIDR prefixes from
// nftables set element blocks into canonical plain text.
func DecodeNftables(r io.Reader, w io.Writer) (canonical.Stats, error) {
	bw := bufio.NewWriterSize(w, 32*1024)
	var stats canonical.Stats
	inElements := false

	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			return nil
		}
		if !inElements {
			if idx := strings.Index(line, "elements"); idx >= 0 {
				if brace := strings.IndexByte(line[idx:], '{'); brace >= 0 {
					inElements = true
					line = line[idx+brace+1:]
				} else {
					return nil
				}
			} else {
				return nil
			}
		}
		if closeIdx := strings.IndexByte(line, '}'); closeIdx >= 0 {
			inElements = false
			line = line[:closeIdx]
		}
		for _, tok := range strings.FieldsFunc(line, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t'
		}) {
			cr, ok, err := canonical.ParseLine("cidr:" + tok)
			if err != nil {
				return fmt.Errorf("nftables line %d: %w", lineNum, err)
			}
			if !ok {
				continue
			}
			if _, err := bw.WriteString(cr.Format()); err != nil {
				return err
			}
			if err := bw.WriteByte('\n'); err != nil {
				return err
			}
			stats.CIDRs++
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

func validNftSetName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}
