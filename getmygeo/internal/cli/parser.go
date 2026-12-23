package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"getmygeo/internal/protocol/wireframe"
)

// errHelpRequested signals that the user typed --help or -h. The
// registry catches it and prints the command's usage block instead
// of sending a request. A sentinel error rather than a boolean
// return keeps the parser's signature uniform across the success
// and help paths.
var errHelpRequested = errors.New("help requested")

// buildParser returns a function that turns argv into the JSON
// payload the wireframe command expects.
//
// The parser is constructed once, at registry build time, from
// the Payload description the panel exposes. All fields are
// classified up front — flags go into flagToField, positionals
// into positionals — so invocation is a straight walk over argv
// with no per-call setup.
//
// The payload is accumulated as map[string]any and marshalled at
// the end. This produces the same wire format as a typed struct
// would, and avoids the reflection that would be needed to build
// a struct of the right type at runtime.
func buildParser(ci wireframe.CommandInfo) func([]string) (json.RawMessage, error) {
	flagToField := make(map[string]wireframe.FieldSpec)
	var positionals []wireframe.FieldSpec

	for _, f := range ci.Payload {
		if f.Skip {
			continue
		}
		if f.Positional {
			positionals = append(positionals, f)
		}
		if f.CLIName != "" {
			for _, name := range strings.Split(f.CLIName, ",") {
				name = strings.TrimSpace(name)
				if name != "" {
					flagToField[name] = f
				}
			}
		}
	}

	return func(args []string) (json.RawMessage, error) {
		values := make(map[string]any)
		posIdx := 0

		for i := 0; i < len(args); i++ {
			arg := args[i]

			// --help is checked before any other interpretation:
			// it should print the usage block even if the rest of
			// the line is malformed.
			if arg == "--help" || arg == "-h" {
				return nil, errHelpRequested
			}

			// Positional argument. A bare "-" is treated as a
			// positional value, not a flag, because the flag
			// grammar here does not define it.
			if !strings.HasPrefix(arg, "-") || arg == "-" {
				if posIdx >= len(positionals) {
					return nil, fmt.Errorf("unexpected argument %q", arg)
				}
				f := positionals[posIdx]
				posIdx++
				v, err := parseValue(f.Type, arg)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", f.JSON, err)
				}
				values[f.JSON] = v
				continue
			}

			// Flag with optional =value.
			flagName := arg
			flagValue := ""
			hasValue := false
			if eq := strings.Index(arg, "="); eq >= 0 {
				flagName = arg[:eq]
				flagValue = arg[eq+1:]
				hasValue = true
			}

			f, ok := flagToField[flagName]
			if !ok {
				return nil, fmt.Errorf("unknown flag %q", flagName)
			}

			if !hasValue {
				if f.Type == "bool" {
					// Boolean flags do not consume the next
					// argument; presence alone means true.
					// "--flag=false" is the only way to set
					// false explicitly.
					flagValue = "true"
				} else {
					i++
					if i >= len(args) {
						return nil, fmt.Errorf("flag %q requires a value", flagName)
					}
					flagValue = args[i]
				}
			}

			v, err := parseValue(f.Type, flagValue)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", f.JSON, err)
			}
			values[f.JSON] = v
		}

		// Required-field check runs after the whole line is
		// parsed, so that a missing field is reported once rather
		// than as soon as its flag is missed. This gives a stable
		// error regardless of argv order.
		for _, f := range ci.Payload {
			if f.Skip || !f.Required {
				continue
			}
			if _, ok := values[f.JSON]; !ok {
				return nil, fmt.Errorf("%s is required", f.JSON)
			}
		}

		if len(values) == 0 {
			// An empty payload is legal for commands with no
			// arguments; a nil RawMessage travels as "no payload"
			// and leaves the target struct at its zero value.
			return nil, nil
		}
		return json.Marshal(values)
	}
}

// parseValue converts a single argv token into a Go value that
// json.Marshal will render in the shape the server expects.
//
// The type labels come from FieldSpec.Type, which was derived
// once from the payload struct's Go types by describeFields. A
// label we do not recognize falls through to string, which is the
// safe default: it preserves the token unchanged and lets the
// server's typed decoder reject it if it does not fit.
func parseValue(typ, s string) (any, error) {
	switch typ {
	case "", "string":
		return s, nil

	case "bool":
		switch strings.ToLower(s) {
		case "true", "1", "yes", "on":
			return true, nil
		case "false", "0", "no", "off":
			return false, nil
		}
		return nil, fmt.Errorf("expected boolean, got %q", s)

	case "int":
		n, err := strconv.Atoi(s)
		if err != nil {
			return nil, fmt.Errorf("expected integer, got %q", s)
		}
		return n, nil

	case "uint":
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("expected unsigned integer, got %q", s)
		}
		return n, nil

	case "string_list":
		parts := strings.Split(s, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
		return out, nil

	default:
		return s, nil
	}
}