package uci

import (
	"bufio"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"getmygeo/internal/logging"
)

// parseFile walks a UCI file and applies every recognized option
// to cfg according to the schema.
//
// Unknown section types, unknown option keys, and unknown
// directives are logged at Warn and skipped. Bad values — a
// handler returning an error — are also logged at Warn, and the
// parse continues. A single typo in one line should never hide
// the rest of the file from the operator.
func parseFile(path string, sections []SectionSpec, cfg *Config) error {
	// Validate each section against the struct it actually targets.
	//
	// SectionGlobal writes into Config; SectionList appends a List
	// and writes into it. Validating everything against *Config works
	// only while no list section exists, which is not the case.
	var globalSpecs, listSpecs, groupSpecs, hookSpecs []SectionSpec
	for _, sec := range sections {
		switch sec.Kind {
		case SectionGlobal:
			globalSpecs = append(globalSpecs, sec)
		case SectionList:
			listSpecs = append(listSpecs, sec)
		case SectionGroup:
			groupSpecs = append(groupSpecs, sec)
		case SectionHook:
			hookSpecs = append(hookSpecs, sec)
		}
	}
	if len(globalSpecs) > 0 {
		if err := validateSchema(globalSpecs, cfg); err != nil {
			return err
		}
	}
	if len(listSpecs) > 0 {
		if err := validateSchema(listSpecs, &List{}); err != nil {
			return err
		}
	}
	if len(groupSpecs) > 0 {
		if err := validateSchema(groupSpecs, &Group{}); err != nil {
			return err
		}
	}
	if len(hookSpecs) > 0 {
		if err := validateSchema(hookSpecs, &Hook{}); err != nil {
			return err
		}
	}

	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	byType := make(map[string]SectionSpec, len(sections))
	for _, sec := range sections {
		byType[sec.Type] = sec
	}

	var (
		current      *SectionSpec
		currentValue reflect.Value
		anonCounters = make(map[string]int)
	)

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	lineNum := 0

	for sc.Scan() {
		lineNum++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		directive, rest, _ := strings.Cut(line, " ")
		rest = strings.TrimSpace(rest)

		switch directive {
		case "config":
			parts := splitArgs(rest)
			if len(parts) == 0 {
				logging.L.Warn("uci: config without type",
					"path", path, "line", lineNum)
				current = nil
				continue
			}
			secType := parts[0]
			secName := ""
			if len(parts) >= 2 {
				secName = parts[1]
			}

			spec, ok := byType[secType]
			if !ok {
				logging.L.Warn("uci: unknown section",
					"path", path, "line", lineNum,
					"type", secType)
				current = nil
				continue
			}
			current = &spec

			switch spec.Kind {
			case SectionGlobal:
				currentValue = reflect.ValueOf(cfg).Elem()

			case SectionList:
				idx := anonCounters[secType]
				anonCounters[secType]++

				label := secName
				if label == "" {
					label = fmt.Sprintf("@%s[%d]", secType, idx)
				}

				cfg.Lists = append(cfg.Lists, List{
					Section: label,
					Enabled: true,
					OutType: "dat",
					Type:    "ip",
				})
				currentValue = reflect.ValueOf(&cfg.Lists[len(cfg.Lists)-1]).Elem()

			case SectionGroup:
				idx := anonCounters[secType]
				anonCounters[secType]++

				label := secName
				if label == "" {
					label = fmt.Sprintf("@%s[%d]", secType, idx)
				}

				// For a named section the label doubles as the group
				// name. For an anonymous one the group exists but is not
				// addressable from the UI — a valid edge case that
				// surfaces as "Ungrouped" in the client, because the
				// name mismatch filters it out.
				name := secName

				cfg.Groups = append(cfg.Groups, Group{
					Section: label,
					Name:    name,
				})
				currentValue = reflect.ValueOf(&cfg.Groups[len(cfg.Groups)-1]).Elem()

			case SectionHook:
				idx := anonCounters[secType]
				anonCounters[secType]++

				label := secName
				if label == "" {
					label = fmt.Sprintf("@%s[%d]", secType, idx)
				}

				cfg.Hooks = append(cfg.Hooks, Hook{
					Section: label,
					Name:    secName,
					Enabled: true,
					Action:  "reload",
				})
				currentValue = reflect.ValueOf(&cfg.Hooks[len(cfg.Hooks)-1]).Elem()
			}

		case "option", "list":
			if current == nil {
				logging.L.Warn("uci: option outside any known section",
					"path", path, "line", lineNum)
				continue
			}
			parts := splitArgs(rest)
			if len(parts) < 2 {
				logging.L.Warn("uci: malformed option",
					"path", path, "line", lineNum)
				continue
			}
			key, value := parts[0], parts[1]

			field, ok := findField(current, key)
			if !ok {
				logging.L.Warn("uci: unknown option",
					"path", path, "line", lineNum,
					"section", current.Type,
					"key", key,
					"value", value)
				continue
			}

			if err := applyField(currentValue, field, value, directive); err != nil {
				logging.L.Warn("uci: option rejected",
					"path", path, "line", lineNum,
					"section", current.Type,
					"key", key,
					"value", value,
					"err", err)
			}

		default:
			logging.L.Warn("uci: unknown directive",
				"path", path, "line", lineNum,
				"directive", directive)
		}
	}
	return sc.Err()
}

// findField looks up an option key within a section's field table.
func findField(sec *SectionSpec, key string) (Field, bool) {
	for _, f := range sec.Fields {
		if f.Key == key {
			return f, true
		}
	}
	return Field{}, false
}

// applyField writes one option value into the target struct.
//
// target is a settable reflect.Value of *Config (for SectionGlobal)
// or *List (for SectionList), dereferenced to the struct itself.
// The field named by f.Path is looked up and assigned.
//
// Directive is "option" or "list"; it affects KindStringList
// semantics: "option" replaces the whole list with the
// comma-separated contents of value, "list" appends a single
// entry.
func applyField(target reflect.Value, f Field, value, directive string) error {
	field := target.FieldByName(f.Path)
	if !field.IsValid() || !field.CanSet() {
		return fmt.Errorf("internal: schema field %q not settable", f.Path)
	}

	switch f.Kind {
	case KindBool:
		field.SetBool(isTrue(value))

	case KindString:
		field.SetString(value)

	case KindInt:
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("expected integer, got %q", value)
		}
		if f.Min != 0 && n < f.Min {
			return fmt.Errorf("must be >= %d, got %d", f.Min, n)
		}
		if f.Key == "retries" && n < 0 {
			return fmt.Errorf("must be >= 0, got %d", n)
		}
		if f.Max != 0 && n > f.Max {
			return fmt.Errorf("must be <= %d, got %d", f.Max, n)
		}
		field.SetInt(int64(n))

	case KindStringList:
		if directive == "list" {
			current := field.Interface().([]string)
			field.Set(reflect.ValueOf(append(current, strings.TrimSpace(value))))
		} else {
			field.Set(reflect.ValueOf(splitComma(value)))
		}

	case KindRawStringList:
		v := strings.TrimSpace(value)
		if v == "" {
			return nil
		}
		if directive == "list" {
			current := field.Interface().([]string)
			field.Set(reflect.ValueOf(append(current, v)))
		} else {
			field.Set(reflect.ValueOf([]string{v}))
		}

	case KindTimezone:
		if _, err := time.LoadLocation(value); err != nil {
			return fmt.Errorf("invalid timezone %q", value)
		}
		field.SetString(value)

	case KindTimeOfDay:
		if _, err := time.Parse("15:04", value); err != nil {
			return fmt.Errorf("expected HH:MM, got %q", value)
		}
		field.SetString(value)

	case KindEnum:
		for _, allowed := range f.Enum {
			if value == allowed {
				field.SetString(value)
				return nil
			}
		}
		return fmt.Errorf("expected one of %v, got %q", f.Enum, value)

	default:
		return fmt.Errorf("internal: unknown field kind %d", int(f.Kind))
	}
	return nil
}

// splitArgs tokenizes one line with shell-like quoting and
// inline comments outside quotes.
//
// Grammar (same as libuci's CLI-level parser):
//
//	'text'          — single-quoted, everything literal
//	                  except that a single quote cannot
//	                  appear inside; the encoder escapes
//	                  it as '\'' (close, escaped, reopen)
//	"text"          — double-quoted, \" and \\ are escapes,
//	                  everything else literal
//	\c              — outside quotes, escapes the next
//	                  character (c → c literally)
//	# ...           — comment to end of line, only outside
//	                  quotes
//	whitespace      — separator between tokens
//
// The `\'` outside-quote escape is what makes '\” round-trip:
// the encoder writes `'\”` for a single quote inside a value,
// the parser reads it back as one `'`.
func splitArgs(s string) []string {
	var out []string
	var sb strings.Builder
	var quote byte

	flush := func() {
		if sb.Len() > 0 {
			out = append(out, sb.String())
			sb.Reset()
		}
	}

	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '"':
			// Inside double quotes: \ escapes the next
			// character, everything else is literal until
			// the closing ".
			if c == '\\' && i+1 < len(s) {
				i++
				sb.WriteByte(s[i])
			} else if c == '"' {
				quote = 0
			} else {
				sb.WriteByte(c)
			}

		case quote == '\'':
			// Inside single quotes: everything literal until
			// the closing '. No escape sequences — by design,
			// see the encoder for how a literal quote is
			// produced.
			if c == '\'' {
				quote = 0
			} else {
				sb.WriteByte(c)
			}

		case c == '\'' || c == '"':
			quote = c

		case c == '\\' && i+1 < len(s):
			// Outside quotes: backslash escapes the next
			// character. This is how '\'' in an encoded
			// value becomes a literal ' here.
			i++
			sb.WriteByte(s[i])

		case c == ' ' || c == '\t':
			flush()

		case c == '#':
			// Comment to end of line.
			i = len(s)

		default:
			sb.WriteByte(c)
		}
	}
	flush()
	return out
}
