package dat

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
)

// Rule types, matching routercommon.Domain.Type from v2fly.
//
// The naming is a small historical trap: the source syntax of
// domain-list-community calls type 0 "keyword", but the protobuf
// enum calls it "Plain". This package uses the protobuf names
// internally; the parser recognizes both.
const (
	TypePlain  = 0 // keyword: substring match
	TypeRegex  = 1 // regexp: Go-syntax regular expression
	TypeDomain = 2 // domain: subdomain match (leading dot implied)
	TypeFull   = 3 // full: exact match
)

// Rule is one domain rule.
//
// Attrs is the attribute set that can appear on a source line, for
// example {"ads": true, "cn": true}. The parser records it and the
// encoder writes it back out; the include mechanism uses it to
// filter rules selectively.
type Rule struct {
	Type  int
	Value string
	Attrs map[string]bool
}

// GeositeSections maps an uppercase tag to the rules under it.
type GeositeSections map[string][]Rule

// ParseGeositeText reads one source file in domain-list-community
// syntax and returns the resulting sections.
//
// Reading goes through the sandbox: the top-level file, every
// include: directive it pulls in, and every include's own includes
// are read through the same sandbox in the same category. A file
// that lies outside the sandbox roots is rejected before it can be
// opened, no matter how deeply the include chain nests it.
//
// The file may pull in other files through include: directives and
// may push individual rules into additional sections through
// affiliation markers (&list). Both are handled recursively.
//
// The returned map always contains at least the uppercased tag; if
// the source references other lists through affiliations, those
// sections appear too.
func ParseGeositeText(
	sb *sandbox.Sandbox,
	cat sandbox.Category,
	path, tag string,
) (GeositeSections, error) {
	logging.L.Debug("dat: parsing geosite text",
		"path", path, "tag", tag, "category", cat.String())

	sections := GeositeSections{}
	visited := map[string]bool{}

	if err := parseGeositeFile(sb, cat, path, strings.ToUpper(tag), nil, sections, visited); err != nil {
		return nil, err
	}
	for code := range sections {
		sections[code] = normalizeRules(sections[code])
	}

	total := 0
	for _, rules := range sections {
		total += len(rules)
	}
	logging.L.Info("dat: geosite text parsed",
		"path", path, "tag", tag,
		"sections", len(sections), "rules", total)

	return sections, nil
}

// parseGeositeFile parses one file, following includes and
// affiliations.
//
// The function is the sandbox-aware replacement for the previous
// os.Open-based version: it never touches the filesystem directly,
// only through sb.ReadFile. This makes the include mechanism
// inherit the sandbox boundaries at every level of recursion — a
// malicious source cannot reach a file outside the allowed roots
// by embedding an include that walks upward.
//
// attrFilter, when non-nil, restricts the rules taken from this
// file and any files it includes: a rule is accepted only if its
// attribute set satisfies the filter. The empty filter accepts
// everything.
//
// visited detects include cycles. It is entered on function entry
// and removed via defer, so a panic unwinding through the stack
// still leaves the map clean.
func parseGeositeFile(
	sb *sandbox.Sandbox,
	cat sandbox.Category,
	path, code string,
	attrFilter map[string]bool,
	sections GeositeSections,
	visited map[string]bool,
) error {
	if visited[path] {
		return fmt.Errorf("include cycle at %s", path)
	}
	visited[path] = true
	defer delete(visited, path)

	f, err := sb.Open(cat, path)
	if err != nil {
		return err
	}
	defer f.Close()

	logging.L.Debug("dat: reading geosite file",
		"path", path, "code", code,
		"filtered", attrFilter != nil)

	dir := filepath.Dir(path)
	br := bufio.NewReaderSize(f, 32*1024)
	lineNum := 0

	for {
		raw, err := br.ReadString('\n')
		if len(raw) > 0 {
			lineNum++
			line := strings.TrimRight(raw, "\r\n")
			line = stripGeositeComment(strings.TrimSpace(line))
			line = strings.TrimSpace(line)
			if line != "" {
				fields := strings.Fields(line)
				head := fields[0]

				// include:file [@attr @-attr ...]
				if strings.HasPrefix(head, "include:") {
					inc := strings.TrimPrefix(head, "include:")
					incPath := filepath.Join(dir, inc)
					incFilter := parseIncludeFilter(fields[1:])
					logging.L.Debug("dat: include",
						"from", path, "to", incPath)
					if ierr := parseGeositeFile(sb, cat, incPath, code, incFilter, sections, visited); ierr != nil {
						return fmt.Errorf("line %d: %w", lineNum, ierr)
					}
				} else {
					rule, rerr := parseDomainRule(head, fields[1:])
					if rerr != nil {
						return fmt.Errorf("line %d: %w", lineNum, rerr)
					}
					if attrFilter == nil || matchAttrFilter(rule.Attrs, attrFilter) {
						// Affiliation markers (&list) fan one rule out into
						// several sections. The primary code is always included.
						targets := []string{code}
						for _, tok := range fields[1:] {
							if strings.HasPrefix(tok, "&") {
								targets = append(targets,
									strings.ToUpper(strings.TrimPrefix(tok, "&")))
							}
						}
						for _, t := range targets {
							sections[t] = append(sections[t], rule)
						}
					}
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read error: %w", err)
		}
	}
}

// stripGeositeComment removes inline '#' comments while preserving '#'
// inside regexp: patterns unless preceded by whitespace.
func stripGeositeComment(line string) string {
	if strings.HasPrefix(line, "#") {
		return ""
	}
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

// parseIncludeFilter turns the tail of an include: directive into a
// filter map.
//
//	"@ads"   → the rule must have attribute "ads"
//	"@-ads"  → the rule must NOT have attribute "ads"
//
// A directive with no "@" arguments produces a nil filter, which
// disables filtering.
func parseIncludeFilter(args []string) map[string]bool {
	if len(args) == 0 {
		return nil
	}
	f := make(map[string]bool, len(args))
	for _, a := range args {
		if !strings.HasPrefix(a, "@") {
			continue
		}
		a = strings.TrimPrefix(a, "@")
		if strings.HasPrefix(a, "-") {
			f[strings.TrimPrefix(a, "-")] = false
		} else {
			f[a] = true
		}
	}
	if len(f) == 0 {
		return nil
	}
	return f
}

// matchAttrFilter reports whether a rule's attribute set satisfies
// the filter. Every entry in the filter must agree with the rule:
// a filter that wants "ads=true" requires the attribute to be
// present, a filter that wants "ads=false" requires it to be
// absent.
func matchAttrFilter(ruleAttrs, filter map[string]bool) bool {
	for name, want := range filter {
		if ruleAttrs[name] != want {
			return false
		}
	}
	return true
}

// parseDomainRule parses one source line. head is the first token
// (which carries the rule type prefix, if any) and tail is the
// rest.
func parseDomainRule(head string, tail []string) (Rule, error) {
	r := Rule{Attrs: map[string]bool{}}

	switch {
	case strings.HasPrefix(head, "full:"):
		r.Type, r.Value = TypeFull, strings.TrimPrefix(head, "full:")
	case strings.HasPrefix(head, "keyword:"):
		r.Type, r.Value = TypePlain, strings.TrimPrefix(head, "keyword:")
	case strings.HasPrefix(head, "regexp:"):
		r.Type, r.Value = TypeRegex, strings.TrimPrefix(head, "regexp:")
	case strings.HasPrefix(head, "domain:"):
		r.Type, r.Value = TypeDomain, strings.TrimPrefix(head, "domain:")
	default:
		// A bare name is a subdomain rule.
		r.Type, r.Value = TypeDomain, head
	}
	if r.Value == "" {
		return Rule{}, fmt.Errorf("empty value in %q", head)
	}

	for _, t := range tail {
		switch {
		case strings.HasPrefix(t, "@"):
			r.Attrs[strings.TrimPrefix(t, "@")] = true
		case strings.HasPrefix(t, "&"):
			// Affiliations are handled by parseGeositeFile.
		default:
			return Rule{}, fmt.Errorf("unexpected token %q", t)
		}
	}
	return r, nil
}

// normalizeRules deduplicates and sorts a rule list. This mirrors
// what domain-list-community's build step does, and makes the
// encoded file stable across runs.
func normalizeRules(rules []Rule) []Rule {
	type key struct {
		t int
		v string
	}
	idx := make(map[key]int, len(rules))
	dedup := make([]Rule, 0, len(rules))
	for _, r := range rules {
		k := key{r.Type, r.Value}
		if pos, ok := idx[k]; ok {
			if len(r.Attrs) > 0 {
				if dedup[pos].Attrs == nil {
					dedup[pos].Attrs = make(map[string]bool, len(r.Attrs))
				}
				for ak, av := range r.Attrs {
					dedup[pos].Attrs[ak] = av
				}
			}
			continue
		}
		var attrsCopy map[string]bool
		if len(r.Attrs) > 0 {
			attrsCopy = make(map[string]bool, len(r.Attrs))
			for ak, av := range r.Attrs {
				attrsCopy[ak] = av
			}
		}
		r.Attrs = attrsCopy
		idx[k] = len(dedup)
		dedup = append(dedup, r)
	}
	sort.Slice(dedup, func(i, j int) bool {
		if dedup[i].Type != dedup[j].Type {
			return dedup[i].Type < dedup[j].Type
		}
		return dedup[i].Value < dedup[j].Value
	})
	return dedup
}

// EncodeGeositeFile writes sections in GeoSiteList wire format.
//
// Buffers are reused across rules to avoid an allocation per rule.
// The encoder does not touch the network or the daemon; its only
// side effect is one sandbox write.
func EncodeGeositeFile(sections GeositeSections, outPath string, sb *sandbox.Sandbox) error {
	codes := make([]string, 0, len(sections))
	total := 0
	for c, list := range sections {
		codes = append(codes, c)
		total += len(list)
	}
	sort.Strings(codes)

	pr, pw := io.Pipe()
	type encRes struct {
		bytes int64
		err   error
	}
	resCh := make(chan encRes, 1)

	go func() {
		bw := bufio.NewWriterSize(pw, streamBufSize)
		var (
			header   buf
			dom      buf
			attr     buf
			entry    buf
			attrKeys []string
			written  int64
		)
		writeChunk := func(p []byte) error {
			n, werr := bw.Write(p)
			written += int64(n)
			return werr
		}
		encodeDomain := func(r Rule) {
			dom.Reset()
			dom.enum(1, r.Type)
			dom.stringField(2, r.Value)

			// Attributes are repeated Attribute messages:
			// key (field 1, string) and bool_value (field 2, varint).
			// Sort keys so encoded bytes stay deterministic across runs.
			if len(r.Attrs) > 0 {
				attrKeys = attrKeys[:0]
				for key := range r.Attrs {
					attrKeys = append(attrKeys, key)
				}
				sort.Strings(attrKeys)
				for _, key := range attrKeys {
					attr.Reset()
					attr.stringField(1, key)
					if r.Attrs[key] {
						attr.varintField(2, 1)
					} else {
						attr.varintField(2, 0)
					}
					dom.message(3, attr)
				}
			}
		}

		for _, code := range codes {
			rules := sections[code]

			// Pass 1: compute exact encoded GeoSite section length.
			header.Reset()
			header.stringField(1, code)
			secLen := uint64(len(header))
			for _, r := range rules {
				encodeDomain(r)
				secLen += uint64(1 + varintLen(uint64(len(dom))) + len(dom))
			}

			// Write outer field 1 key + length + country_code.
			entry.Reset()
			entry.key(1, 2)
			entry.varint(secLen)
			entry = append(entry, header...)
			if werr := writeChunk(entry); werr != nil {
				_ = pw.CloseWithError(werr)
				resCh <- encRes{bytes: written, err: werr}
				return
			}

			// Pass 2: stream each Domain sub-message.
			for _, r := range rules {
				encodeDomain(r)
				entry.Reset()
				entry.message(2, dom)
				if werr := writeChunk(entry); werr != nil {
					_ = pw.CloseWithError(werr)
					resCh <- encRes{bytes: written, err: werr}
					return
				}
			}
		}

		err := bw.Flush()
		_ = pw.CloseWithError(err)
		resCh <- encRes{bytes: written, err: err}
	}()

	writeErr := sb.WriteStream(sandbox.Tmp, outPath, pr)
	_ = pr.Close()
	er := <-resCh
	if writeErr != nil {
		return writeErr
	}
	if er.err != nil {
		return er.err
	}

	logging.L.Info("dat: geosite encoded",
		"path", outPath,
		"sections", len(sections),
		"rules", total,
		"bytes", er.bytes)
	return nil
}

// DecodeGeositeFile parses a GeoSiteList wire file from a byte
// slice. Symmetric to DecodeGeoIPFile: no filesystem, no sandbox,
// no path — just bytes into a structure.
func DecodeGeositeFile(data []byte) (GeositeSections, error) {
	sections := GeositeSections{}
	r := &reader{data: data}

	for r.hasMore() {
		field, wireType, err := r.key()
		if err != nil {
			return nil, fmt.Errorf("key: %w", err)
		}
		if field != 1 || wireType != 2 {
			if err := r.skip(wireType); err != nil {
				return nil, fmt.Errorf("skip field %d: %w", field, err)
			}
			continue
		}

		siteBytes, err := r.bytes()
		if err != nil {
			return nil, fmt.Errorf("GeoSite bytes: %w", err)
		}

		var code string
		var rules []Rule
		sr := &reader{data: siteBytes}

		for sr.hasMore() {
			f, wt, err := sr.key()
			if err != nil {
				return nil, fmt.Errorf("GeoSite key: %w", err)
			}
			switch {
			case f == 1 && wt == 2:
				code, err = sr.string()
				if err != nil {
					return nil, err
				}
			case f == 2 && wt == 2:
				domBytes, err := sr.bytes()
				if err != nil {
					return nil, err
				}
				rule, err := decodeDomain(domBytes)
				if err != nil {
					return nil, fmt.Errorf("Domain: %w", err)
				}
				rules = append(rules, rule)
			default:
				if err := sr.skip(wt); err != nil {
					return nil, err
				}
			}
		}

		if code == "" {
			return nil, fmt.Errorf("GeoSite without country_code")
		}
		sections[code] = rules
	}

	logging.L.Debug("dat: geosite decoded",
		"bytes", len(data), "sections", len(sections))
	return sections, nil
}

// decodeDomain reads one Domain message body.
func decodeDomain(data []byte) (Rule, error) {
	r := Rule{Attrs: map[string]bool{}}
	rd := &reader{data: data}

	for rd.hasMore() {
		f, wt, err := rd.key()
		if err != nil {
			return Rule{}, err
		}
		switch {
		case f == 1 && wt == 0:
			v, err := rd.varint()
			if err != nil {
				return Rule{}, err
			}
			r.Type = int(v)
		case f == 2 && wt == 2:
			r.Value, err = rd.string()
			if err != nil {
				return Rule{}, err
			}
		case f == 3 && wt == 2:
			attrBytes, err := rd.bytes()
			if err != nil {
				return Rule{}, err
			}
			key, val, err := decodeAttribute(attrBytes)
			if err != nil {
				return Rule{}, err
			}
			r.Attrs[key] = val
		default:
			if err := rd.skip(wt); err != nil {
				return Rule{}, err
			}
		}
	}
	return r, nil
}

// decodeAttribute reads one Attribute message body:
// field 1 is the string key, field 2 is the varint bool_value.
func decodeAttribute(data []byte) (string, bool, error) {
	ra := &reader{data: data}
	var key string
	var val bool

	for ra.hasMore() {
		f, wt, err := ra.key()
		if err != nil {
			return "", false, err
		}
		switch {
		case f == 1 && wt == 2:
			key, err = ra.string()
			if err != nil {
				return "", false, err
			}
		case f == 2 && wt == 0:
			v, err := ra.varint()
			if err != nil {
				return "", false, err
			}
			val = v != 0
		default:
			if err := ra.skip(wt); err != nil {
				return "", false, err
			}
		}
	}
	return key, val, nil
}

// WriteGeositePlain writes one decoded section as plain text in
// domain-list-community syntax.
//
// Rule types are written back with their canonical prefix:
// "keyword:", "regexp:", "full:", and bare for "domain:". The bare
// form for domain rules matches what the upstream source files
// use — the explicit "domain:" prefix is also valid, but the
// convention in domain-list-community is to omit it.
//
// Attributes are not written: they are metadata used during
// selective include, not part of the rule itself. A round-trip
// through plain text loses them, which is acceptable because the
// plain form is meant to be human-readable, not a lossless
// intermediary.
func WriteGeositePlain(sections GeositeSections, outPath, tag string, sb *sandbox.Sandbox) error {
	rules, ok := sections[strings.ToUpper(tag)]
	if !ok {
		return fmt.Errorf("tag %q not found in .dat", tag)
	}

	var b bytes.Buffer
	b.Grow(len(rules) * 32)
	for _, r := range rules {
		switch r.Type {
		case TypePlain:
			fmt.Fprintf(&b, "keyword:%s\n", r.Value)
		case TypeRegex:
			fmt.Fprintf(&b, "regexp:%s\n", r.Value)
		case TypeDomain:
			fmt.Fprintf(&b, "%s\n", r.Value)
		case TypeFull:
			fmt.Fprintf(&b, "full:%s\n", r.Value)
		}
	}

	if err := sb.WriteFile(sandbox.Tmp, outPath, b.Bytes()); err != nil {
		return err
	}

	logging.L.Info("dat: geosite plain written",
		"path", outPath,
		"tag", tag,
		"rules", len(rules),
		"bytes", b.Len())
	return nil
}

// WriteGeositeCanonical streams one decoded section as canonical plain
// text ("keyword:", "regexp:", "domain:", "full:") preserving sorted
// true attributes ("@cn", "@ads") for downstream canonical filtering.
func WriteGeositeCanonical(sections GeositeSections, outPath, tag string, sb *sandbox.Sandbox) error {
	rules, ok := sections[strings.ToUpper(tag)]
	if !ok {
		return fmt.Errorf("tag %q not found in .dat", tag)
	}

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		bw := bufio.NewWriterSize(pw, 32*1024)
		var attrs []string
		for _, r := range rules {
			var prefix string
			switch r.Type {
			case TypePlain:
				prefix = "keyword:"
			case TypeRegex:
				prefix = "regexp:"
			case TypeDomain:
				prefix = "domain:"
			case TypeFull:
				prefix = "full:"
			default:
				continue
			}
			if _, err := bw.WriteString(prefix); err != nil {
				_ = pw.CloseWithError(err)
				errCh <- err
				return
			}
			if _, err := bw.WriteString(r.Value); err != nil {
				_ = pw.CloseWithError(err)
				errCh <- err
				return
			}
			if len(r.Attrs) > 0 {
				attrs = attrs[:0]
				for k, v := range r.Attrs {
					if v && k != "" {
						attrs = append(attrs, k)
					}
				}
				sort.Strings(attrs)
				for _, a := range attrs {
					if _, err := bw.WriteString(" @"); err != nil {
						_ = pw.CloseWithError(err)
						errCh <- err
						return
					}
					if _, err := bw.WriteString(a); err != nil {
						_ = pw.CloseWithError(err)
						errCh <- err
						return
					}
				}
			}
			if err := bw.WriteByte('\n'); err != nil {
				_ = pw.CloseWithError(err)
				errCh <- err
				return
			}
		}
		err := bw.Flush()
		_ = pw.CloseWithError(err)
		errCh <- err
	}()

	writeErr := sb.WriteStream(sandbox.Tmp, outPath, pr)
	_ = pr.Close()
	pipeErr := <-errCh
	if writeErr != nil {
		return writeErr
	}
	if pipeErr != nil {
		return pipeErr
	}

	logging.L.Info("dat: geosite canonical written",
		"path", outPath,
		"tag", tag,
		"rules", len(rules))
	return nil
}
