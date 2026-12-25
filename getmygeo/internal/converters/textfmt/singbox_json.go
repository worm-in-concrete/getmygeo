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
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"getmygeo/internal/canonical"
	"getmygeo/internal/sandbox"
)

// DefaultSingBoxVersion is used when no explicit version (1..3) is set.
const DefaultSingBoxVersion = 3

var singBoxBuckets = []string{
	"domain",
	"domain_suffix",
	"domain_keyword",
	"domain_regex",
	"ip_cidr",
}

// EncodeSingBoxJSON converts canonical plain text from r into a sing-box
// source rule-set JSON document (version 1, 2, or 3).
//
// For large lists on low-RAM routers, prefer EncodeSingBoxJSONStream so
// rule arrays are staged in sandbox.Tmp bucket files instead of memory.
func EncodeSingBoxJSON(r io.Reader, w io.Writer, version int) (canonical.Stats, error) {
	if version == 0 {
		version = DefaultSingBoxVersion
	}
	if version < 1 || version > 3 {
		return canonical.Stats{}, fmt.Errorf("singbox json: unsupported version %d (want 1..3)", version)
	}

	buckets := make(map[string][]string, len(singBoxBuckets))
	var stats canonical.Stats

	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("singbox json line %d: %w", lineNum, err)
		}
		if !ok {
			return nil
		}
		key, val := canonicalToSingBoxBucket(cr)
		if key == "" {
			return nil
		}
		buckets[key] = append(buckets[key], val)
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

	bw := bufio.NewWriterSize(w, 32*1024)
	if stats.Total == 0 {
		if _, err := fmt.Fprintf(bw, "{\n  \"version\": %d,\n  \"rules\": []\n}\n", version); err != nil {
			return stats, err
		}
		return stats, bw.Flush()
	}

	if _, err := fmt.Fprintf(bw, "{\n  \"version\": %d,\n  \"rules\": [\n    {\n", version); err != nil {
		return stats, err
	}
	firstKey := true
	for _, key := range singBoxBuckets {
		vals := buckets[key]
		if len(vals) == 0 {
			continue
		}
		if !firstKey {
			if _, err := bw.WriteString(",\n"); err != nil {
				return stats, err
			}
		}
		firstKey = false
		if _, err := fmt.Fprintf(bw, "      %q: [\n", key); err != nil {
			return stats, err
		}
		for i, v := range vals {
			if i > 0 {
				if _, err := bw.WriteString(",\n"); err != nil {
					return stats, err
				}
			}
			encVal, err := marshalJSONString(v)
			if err != nil {
				return stats, err
			}
			if _, err := bw.WriteString("        "); err != nil {
				return stats, err
			}
			if _, err := bw.Write(encVal); err != nil {
				return stats, err
			}
		}
		if _, err := bw.WriteString("\n      ]"); err != nil {
			return stats, err
		}
	}
	if _, err := bw.WriteString("\n    }\n  ]\n}\n"); err != nil {
		return stats, err
	}
	return stats, bw.Flush()
}

// EncodeSingBoxJSONStream encodes canonical plain text from r into a
// sing-box source rule-set JSON document with O(1) memory by staging
// each rule array in a temporary bucket file inside wsDir (sandbox.Tmp).
func EncodeSingBoxJSONStream(
	sb *sandbox.Sandbox,
	wsDir string,
	r io.Reader,
	w io.Writer,
	version int,
) (canonical.Stats, error) {
	if sb == nil || wsDir == "" {
		return EncodeSingBoxJSON(r, w, version)
	}
	if version == 0 {
		version = DefaultSingBoxVersion
	}
	if version < 1 || version > 3 {
		return canonical.Stats{}, fmt.Errorf("singbox json: unsupported version %d (want 1..3)", version)
	}

	type bucketWriter struct {
		path   string
		pw     *io.PipeWriter
		pr     *io.PipeReader
		bw     *bufio.Writer
		done   chan error
		count  int
		closed bool
	}

	writers := make(map[string]*bucketWriter, len(singBoxBuckets))
	closeAll := func(closeErr error) {
		for _, b := range writers {
			if !b.closed {
				b.closed = true
				if closeErr == nil {
					closeErr = b.bw.Flush()
				}
				_ = b.pw.CloseWithError(closeErr)
				<-b.done
				_ = b.pr.Close()
			}
		}
	}
	defer func() {
		closeAll(nil)
		for _, b := range writers {
			_ = sb.Remove(sandbox.Tmp, b.path)
		}
	}()

	getBucket := func(key string) *bucketWriter {
		if b, ok := writers[key]; ok {
			return b
		}
		path := filepath.Join(wsDir, "sb-"+key+".bucket")
		pr, pw := io.Pipe()
		done := make(chan error, 1)
		go func() {
			err := sb.WriteStream(sandbox.Tmp, path, pr)
			_ = pr.CloseWithError(err)
			done <- err
		}()
		b := &bucketWriter{
			path: path,
			pw:   pw,
			pr:   pr,
			bw:   bufio.NewWriterSize(pw, 16*1024),
			done: done,
		}
		writers[key] = b
		return b
	}

	var stats canonical.Stats
	err := canonical.ScanLines(r, func(lineNum int, line string) error {
		cr, ok, err := canonical.ParseLine(line)
		if err != nil {
			return fmt.Errorf("singbox json line %d: %w", lineNum, err)
		}
		if !ok {
			return nil
		}
		key, val := canonicalToSingBoxBucket(cr)
		if key == "" {
			return nil
		}
		b := getBucket(key)
		if _, err := b.bw.WriteString(val); err != nil {
			return err
		}
		if err := b.bw.WriteByte('\n'); err != nil {
			return err
		}
		b.count++
		stats.Total++
		if cr.Kind == canonical.KindCIDR {
			stats.CIDRs++
		} else {
			stats.Domains++
		}
		return nil
	})
	if err != nil {
		closeAll(err)
		return stats, err
	}

	// Flush and verify all bucket writes succeeded.
	for _, key := range singBoxBuckets {
		b, ok := writers[key]
		if !ok {
			continue
		}
		b.closed = true
		ferr := b.bw.Flush()
		_ = b.pw.CloseWithError(ferr)
		werr := <-b.done
		_ = b.pr.Close()
		if ferr != nil {
			return stats, ferr
		}
		if werr != nil {
			return stats, werr
		}
	}

	bw := bufio.NewWriterSize(w, 32*1024)
	if stats.Total == 0 {
		if _, err := fmt.Fprintf(bw, "{\n  \"version\": %d,\n  \"rules\": []\n}\n", version); err != nil {
			return stats, err
		}
		return stats, bw.Flush()
	}

	if _, err := fmt.Fprintf(bw, "{\n  \"version\": %d,\n  \"rules\": [\n    {\n", version); err != nil {
		return stats, err
	}

	firstKey := true
	for _, key := range singBoxBuckets {
		b, ok := writers[key]
		if !ok || b.count == 0 {
			continue
		}
		if !firstKey {
			if _, err := bw.WriteString(",\n"); err != nil {
				return stats, err
			}
		}
		firstKey = false
		if _, err := fmt.Fprintf(bw, "      %q: [\n", key); err != nil {
			return stats, err
		}

		rc, err := sb.Open(sandbox.Tmp, b.path)
		if err != nil {
			return stats, err
		}
		firstVal := true
		serr := canonical.ScanLines(rc, func(_ int, line string) error {
			if !firstVal {
				if _, err := bw.WriteString(",\n"); err != nil {
					return err
				}
			}
			firstVal = false
			encVal, err := marshalJSONString(line)
			if err != nil {
				return err
			}
			if _, err := bw.WriteString("        "); err != nil {
				return err
			}
			_, err = bw.Write(encVal)
			return err
		})
		_ = rc.Close()
		if serr != nil {
			return stats, serr
		}
		if _, err := bw.WriteString("\n      ]"); err != nil {
			return stats, err
		}
	}

	if _, err := bw.WriteString("\n    }\n  ]\n}\n"); err != nil {
		return stats, err
	}
	return stats, bw.Flush()
}

func canonicalToSingBoxBucket(cr canonical.Rule) (string, string) {
	switch cr.Kind {
	case canonical.KindFull:
		return "domain", cr.Value
	case canonical.KindDomain:
		return "domain_suffix", cr.Value
	case canonical.KindKeyword:
		return "domain_keyword", cr.Value
	case canonical.KindRegexp:
		return "domain_regex", cr.Value
	case canonical.KindCIDR:
		return "ip_cidr", cr.Prefix.Masked().String()
	default:
		return "", ""
	}
}

func marshalJSONString(s string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// DecodeSingBoxJSON streams a sing-box source rule-set JSON document
// (v1-v3) into canonical plain-text rules using json.Decoder.Token() so
// arbitrarily large rule arrays are never buffered in RAM.
func DecodeSingBoxJSON(r io.Reader, w io.Writer) (canonical.Stats, error) {
	dec := json.NewDecoder(r)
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

	tok, err := dec.Token()
	if err != nil {
		return stats, fmt.Errorf("singbox json decode: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return stats, fmt.Errorf("singbox json decode: expected root object")
	}

	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return stats, fmt.Errorf("singbox json decode key: %w", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return stats, fmt.Errorf("singbox json decode: expected string key")
		}
		switch key {
		case "version":
			var ver int
			if err := dec.Decode(&ver); err != nil {
				return stats, fmt.Errorf("singbox json decode version: %w", err)
			}
			if ver < 0 || ver > 4 {
				return stats, fmt.Errorf("singbox json: unsupported version %d", ver)
			}
		case "rules":
			if err := decodeSingBoxRulesArray(dec, writeRule); err != nil {
				return stats, err
			}
		default:
			if err := skipJSONValue(dec); err != nil {
				return stats, err
			}
		}
	}
	// Consume closing '}'.
	if _, err := dec.Token(); err != nil {
		return stats, fmt.Errorf("singbox json decode end: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return stats, fmt.Errorf("singbox json decode: unexpected trailing token")
		}
		return stats, fmt.Errorf("singbox json decode trailing: %w", err)
	}
	if err := bw.Flush(); err != nil {
		return stats, err
	}
	return stats, nil
}

func decodeSingBoxRulesArray(dec *json.Decoder, writeRule func(string) error) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("singbox json decode rules: %w", err)
	}
	if tok == nil {
		return nil
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return fmt.Errorf("singbox json decode: rules must be an array")
	}
	for dec.More() {
		rtok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("singbox json decode rule: %w", err)
		}
		rd, ok := rtok.(json.Delim)
		if !ok || rd != '{' {
			return fmt.Errorf("singbox json decode: rule must be an object")
		}
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return fmt.Errorf("singbox json decode rule key: %w", err)
			}
			k, ok := kTok.(string)
			if !ok {
				return fmt.Errorf("singbox json decode: expected rule string key")
			}
			var prefix string
			switch k {
			case "domain":
				prefix = "full:"
			case "domain_suffix":
				prefix = "domain:"
			case "domain_keyword":
				prefix = "keyword:"
			case "domain_regex":
				prefix = "regexp:"
			case "ip_cidr":
				prefix = "cidr:"
			default:
				if err := skipJSONValue(dec); err != nil {
					return err
				}
				continue
			}
			if err := decodeSingBoxStringField(dec, prefix, writeRule); err != nil {
				return err
			}
		}
		// Consume closing '}'.
		if _, err := dec.Token(); err != nil {
			return fmt.Errorf("singbox json decode rule end: %w", err)
		}
	}
	// Consume closing ']'.
	if _, err := dec.Token(); err != nil {
		return fmt.Errorf("singbox json decode rules end: %w", err)
	}
	return nil
}

func decodeSingBoxStringField(dec *json.Decoder, prefix string, writeRule func(string) error) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("singbox json decode field: %w", err)
	}
	if tok == nil {
		return nil
	}
	switch v := tok.(type) {
	case string:
		val := strings.TrimSpace(v)
		if prefix == "domain:" {
			val = strings.TrimPrefix(val, ".")
		}
		return writeRule(prefix + val)
	case json.Delim:
		if v != '[' {
			return fmt.Errorf("singbox json decode: expected array or string")
		}
		for dec.More() {
			etok, err := dec.Token()
			if err != nil {
				return fmt.Errorf("singbox json decode element: %w", err)
			}
			s, ok := etok.(string)
			if !ok {
				return fmt.Errorf("singbox json decode: expected string element")
			}
			val := strings.TrimSpace(s)
			if prefix == "domain:" {
				val = strings.TrimPrefix(val, ".")
			}
			if err := writeRule(prefix + val); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return fmt.Errorf("singbox json decode field end: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("singbox json decode: unexpected field token %T", tok)
	}
}

func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	if d == '{' || d == '[' {
		for dec.More() {
			if d == '{' {
				if _, err := dec.Token(); err != nil {
					return err
				}
			}
			if err := skipJSONValue(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token()
		return err
	}
	return nil
}
