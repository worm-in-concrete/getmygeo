package textfmt

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"getmygeo/internal/canonical"
)

// EncodeMihomoYAML streams canonical rules as a Mihomo YAML rule-provider
// payload list using pure stdlib (zero external dependencies).
//
// Supported behaviors:
//   - "domain"    -> "+.example.com" (suffix) / "api.example.com" (full)
//   - "ipcidr"    -> "10.0.0.0/24"
//   - "classical" -> "DOMAIN-SUFFIX,...", "DOMAIN,...", "DOMAIN-KEYWORD,...",
//     "IP-CIDR,...", "IP-CIDR6,..."
//
// An empty behavior defaults to "classical".
func EncodeMihomoYAML(r io.Reader, w io.Writer, behavior string) (canonical.Stats, error) {
	behavior = strings.ToLower(strings.TrimSpace(behavior))
	if behavior == "" {
		behavior = "classical"
	}
	switch behavior {
	case "domain", "ipcidr", "classical":
	default:
		return canonical.Stats{}, fmt.Errorf("mihomo: unsupported behavior %q", behavior)
	}

	bw := bufio.NewWriterSize(w, 32*1024)
	if _, err := bw.WriteString("payload:\n"); err != nil {
		return canonical.Stats{}, err
	}

	var stats canonical.Stats
	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("mihomo line %d: %w", lineNum, err)
		}
		if !ok {
			return nil
		}

		var item string
		switch behavior {
		case "domain":
			switch cr.Kind {
			case canonical.KindDomain:
				item = "+." + cr.Value
			case canonical.KindFull:
				item = cr.Value
			default:
				return nil
			}
			stats.Domains++
		case "ipcidr":
			if cr.Kind != canonical.KindCIDR {
				return nil
			}
			item = cr.Prefix.Masked().String()
			stats.CIDRs++
		case "classical":
			switch cr.Kind {
			case canonical.KindDomain:
				item = "DOMAIN-SUFFIX," + cr.Value
				stats.Domains++
			case canonical.KindFull:
				item = "DOMAIN," + cr.Value
				stats.Domains++
			case canonical.KindKeyword:
				item = "DOMAIN-KEYWORD," + cr.Value
				stats.Domains++
			case canonical.KindCIDR:
				p := cr.Prefix.Masked()
				if p.Addr().Is4() {
					item = "IP-CIDR," + p.String()
				} else {
					item = "IP-CIDR6," + p.String()
				}
				stats.CIDRs++
			case canonical.KindRegexp:
				stats.SkippedInvalid++
				return nil
			default:
				return nil
			}
		}

		if _, err := bw.WriteString("  - "); err != nil {
			return err
		}
		if _, err := bw.WriteString(quoteYAMLSingle(item)); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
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

// DecodeMihomoYAML parses a Mihomo YAML "payload:" rule-provider into
// canonical plain text without external YAML dependencies.
func DecodeMihomoYAML(r io.Reader, w io.Writer) (canonical.Stats, error) {
	bw := bufio.NewWriterSize(w, 32*1024)
	var stats canonical.Stats
	inPayload := false

	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			return nil
		}
		if strings.HasPrefix(trimmed, "payload:") {
			inPayload = true
			return nil
		}
		if !inPayload {
			return nil
		}
		// Leave payload section on the next top-level key.
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") && !strings.HasPrefix(trimmed, "-") {
			inPayload = false
			return nil
		}
		if !strings.HasPrefix(trimmed, "-") {
			return nil
		}

		val := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
		val = unquoteYAML(val)
		val = strings.TrimSpace(val)
		if val == "" {
			return nil
		}

		candidate, ok := mihomoItemToCanonical(val)
		if !ok {
			return nil
		}
		cr, valid, err := canonical.ParseLine(candidate)
		if err != nil {
			return fmt.Errorf("mihomo line %d (%q): %w", lineNum, val, err)
		}
		if !valid {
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
	})
	if err != nil {
		return stats, err
	}
	if err := bw.Flush(); err != nil {
		return stats, err
	}
	return stats, nil
}

func mihomoItemToCanonical(item string) (string, bool) {
	if strings.HasPrefix(item, "+.") {
		return "domain:" + strings.TrimPrefix(item, "+."), true
	}
	if strings.HasPrefix(item, ".") {
		return "domain:" + strings.TrimPrefix(item, "."), true
	}
	parts := strings.Split(item, ",")
	if len(parts) >= 2 {
		kind := strings.ToUpper(strings.TrimSpace(parts[0]))
		val := strings.TrimSpace(parts[1])
		switch kind {
		case "DOMAIN-SUFFIX":
			return "domain:" + val, true
		case "DOMAIN":
			return "full:" + val, true
		case "DOMAIN-KEYWORD":
			return "keyword:" + val, true
		case "DOMAIN-REGEX":
			return "regexp:" + val, true
		case "IP-CIDR", "IP-CIDR6":
			return "cidr:" + val, true
		default:
			return "", false
		}
	}
	return item, true
}

func quoteYAMLSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func unquoteYAML(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '\'' {
		for i := 1; i < len(s); i++ {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				return strings.ReplaceAll(s[1:i], "''", "'")
			}
		}
		return s
	}
	if len(s) >= 2 && s[0] == '"' {
		var b strings.Builder
		b.Grow(len(s))
		for i := 1; i < len(s); i++ {
			c := s[i]
			if c == '\\' && i+1 < len(s) {
				i++
				switch s[i] {
				case '"', '\\', '/':
					b.WriteByte(s[i])
				case 'n':
					b.WriteByte('\n')
				case 't':
					b.WriteByte('\t')
				default:
					b.WriteByte('\\')
					b.WriteByte(s[i])
				}
				continue
			}
			if c == '"' {
				return b.String()
			}
			b.WriteByte(c)
		}
		return s
	}
	if idx := strings.Index(s, " #"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}
