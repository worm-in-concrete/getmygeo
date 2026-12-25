package textfmt

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"getmygeo/internal/canonical"
)

// EncodeAdBlock streams canonical domain rules as AdBlock "||domain^" entries.
// Non-domain rules (CIDR, keyword, regexp) are skipped.
func EncodeAdBlock(r io.Reader, w io.Writer) (canonical.Stats, error) {
	bw := bufio.NewWriterSize(w, 32*1024)
	var stats canonical.Stats

	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("adblock line %d: %w", lineNum, err)
		}
		if !ok {
			return nil
		}
		if cr.Kind != canonical.KindDomain && cr.Kind != canonical.KindFull {
			return nil
		}
		if _, err := bw.WriteString("||"); err != nil {
			return err
		}
		if _, err := bw.WriteString(cr.Value); err != nil {
			return err
		}
		if _, err := bw.WriteString("^\n"); err != nil {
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

// DecodeAdBlock streams AdBlock/AdGuard filter rules ("||domain^") into
// canonical plain text. Comments ('!', '[Adblock...]'), exception rules
// ("@@||..."), and cosmetic rules ('##'/'#@#') are safely ignored.
func DecodeAdBlock(r io.Reader, w io.Writer) (canonical.Stats, error) {
	bw := bufio.NewWriterSize(w, 32*1024)
	var stats canonical.Stats

	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		line = strings.TrimSpace(line)
		if line == "" ||
			strings.HasPrefix(line, "!") ||
			strings.HasPrefix(line, "#") ||
			strings.HasPrefix(line, "[") ||
			strings.HasPrefix(line, "@@") {
			return nil
		}
		if strings.Contains(line, "##") || strings.Contains(line, "#@#") {
			return nil
		}

		// Strip optional modifier suffix ($important, $third-party, ...).
		if idx := strings.IndexByte(line, '$'); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			return nil
		}

		var candidate string
		if strings.HasPrefix(line, "||") {
			body := strings.TrimPrefix(line, "||")
			body = strings.TrimSuffix(body, "^")
			if idx := strings.IndexByte(body, '^'); idx >= 0 {
				body = body[:idx]
			}
			// Count rules carrying URL paths or wildcards as skipped.
			if strings.ContainsAny(body, "/*?") {
				stats.SkippedInvalid++
				return nil
			}
			candidate = "domain:" + strings.TrimSpace(body)
		} else {
			if strings.ContainsAny(line, "/*?^") {
				stats.SkippedInvalid++
				return nil
			}
			candidate = line
		}

		cr, ok, err := canonical.ParseLine(candidate)
		if err != nil {
			stats.SkippedInvalid++
			return nil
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
	})
	if err != nil {
		return stats, err
	}
	if err := bw.Flush(); err != nil {
		return stats, err
	}
	return stats, nil
}
