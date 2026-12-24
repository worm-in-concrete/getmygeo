// Package wireframe defines a transport-agnostic request-response
// protocol for CLI-like daemons.
//
// This file implements the generic registration of commands, and
// the reflection pass that turns a payload type P into a
// description of its fields. The description is stored alongside
// the command and consumed by every front-end that needs to
// build its own interface from the panel: CLI arg parsers, rpcd
// shims, generated docs, and so on.
//
// Registration is the ONLY place wireframe touches reflection. Once
// Register returns, the panel works with concrete values and no
// reflect.Type lookups occur on the hot path.
//
// DEPENDENCY NOTE: imports getmygeo/internal/logging. When copying
// wireframe into another project, carry or replace the logging
// package alongside.
package wireframe

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"

	"getmygeo/internal/logging"
)

// ─────────────────────────────────────────────────────────────────────────
//  Kind
// ─────────────────────────────────────────────────────────────────────────

// Kind classifies a command so that front-ends can treat aspects
// differently from actions.
//
// The distinction matters to tools like CLI generators: a command of
// KindAction is something a user can invoke directly; a command of
// KindAspect provides a suffix that other namespaces can inherit
// through Lookup fallback. Both are registerable, both have
// handlers, but only actions appear as top-level CLI verbs.
type Kind int

const (
	// KindAction is a normal command: it does work when invoked.
	// Most tags are actions.
	KindAction Kind = iota

	// KindAspect is a command that declares one or more aspect
	// suffixes. Registering "list.help" with Aspects=["help"]
	// makes the suffix "help" available for fallback resolution
	// in every namespace that has a registered parent chain.
	//
	// A command may be both an action and an aspect declaration,
	// though in practice most aspects are pure — a `.help` handler
	// only shows help, it does not also do something else.
	KindAspect
)

func (k Kind) String() string {
	switch k {
	case KindAction:
		return "action"
	case KindAspect:
		return "aspect"
	default:
		return fmt.Sprintf("kind(%d)", int(k))
	}
}

// AccessLevel classifies the minimum privilege tier required to invoke a command.
// Zero value (AccessUnset) fails closed in access policies.
type AccessLevel int

const (
	AccessUnset AccessLevel = iota
	AccessRead
	AccessWrite
	AccessAdmin
	AccessInternal
)

func (a AccessLevel) String() string {
	switch a {
	case AccessRead:
		return "read"
	case AccessWrite:
		return "write"
	case AccessAdmin:
		return "admin"
	case AccessInternal:
		return "internal"
	default:
		return "unset"
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  Spec
// ─────────────────────────────────────────────────────────────────────────

// Spec carries the non-generic metadata for a command. Validators
// and the handler stay as separate arguments to Register because
// they are typed on the payload P; Spec is the part that does not
// depend on P.
type Spec struct {
	// Help is a one-line human-readable description.
	Help string

	// Kind classifies the command. Zero value is KindAction.
	Kind Kind

	// Aspects lists the suffix names this command declares. Only
	// meaningful for KindAspect, but harmless for actions.
	//
	// Every name added here becomes available as a fallback suffix
	// for Lookup across the whole panel. Two commands declaring
	// the same suffix is not an error — the set is idempotent.
	Aspects []string

	// Access declares the privilege tier enforced by the panel policy.
	Access AccessLevel

	// Policy is an optional command-level policy. When set, it
	// runs before the panel's own policy: both must allow the
	// call for it to proceed. When nil, only the panel policy
	// decides.
	//
	// The split exists because the two policies answer different
	// questions. The panel policy expresses global rules that
	// apply to every command — "this transport may not write",
	// "unauthenticated callers get read-only access". A
	// command-level policy expresses rules only the module knows
	// — "editing a list requires root", "this command is safe for
	// anyone", "shutdown requires an authenticated principal".
	//
	// A command policy that returns nil does not override the
	// panel policy; both are consulted. This makes the panel the
	// last line of defence: even a command that declares itself
	// wide-open is still subject to whatever the panel enforces.
	//
	// The tag passed to Allow is the tag the client sent, not the
	// resolved one — matching the contract documented on Policy.
	Policy Policy
}

// ─────────────────────────────────────────────────────────────────────────
//  FieldSpec — reflection output
// ─────────────────────────────────────────────────────────────────────────

// FieldSpec describes one field of a payload struct as seen by a
// front-end that wants to build its own parser.
//
// The fields mirror the Go struct tags:
//
//	json:"name,omitempty"
//	cli:"--name" or cli:"-n,--name" or cli:"positional"
//	help:"text shown in --help output"
//
// The reflection happens once, at Register time. Everything else
// downstream reads this struct as plain data.
type FieldSpec struct {
	// Name is the Go field name. Useful for debugging and for
	// matching errors back to the source.
	Name string

	// JSON is the key used on the wire. Falls back to Name when
	// the struct has no json tag.
	JSON string

	// Type is a coarse type label: "string", "int", "bool",
	// "string_list", "duration". Front-ends use it to pick a
	// default parser; it is not a full Go type.
	Type string

	// CLIName is the flag spelling, if any: "--name" or
	// "-n,--name". Empty for positional arguments.
	CLIName string

	// Positional marks a field that consumes the next positional
	// argument rather than a flag.
	Positional bool

	// Required marks a field that must be set.
	Required bool

	// Help is the one-line description from the `help` struct tag.
	Help string

	// Skip marks fields the author chose to hide from CLI parsers
	// with `cli:"-"`. They still travel on the wire; only the
	// generated interface ignores them.
	Skip bool
}

// ─────────────────────────────────────────────────────────────────────────
//  CommandInfo — public view
// ─────────────────────────────────────────────────────────────────────────

// CommandInfo is the read-only view of a registered command.
//
// The internal Command carries an unexported handle closure and an
// optional Policy; neither can leak out of the package. CommandInfo
// exposes the metadata a front-end needs — tag, help, kind, aspects,
// payload description — and nothing that would let a caller invoke
// the command out of band or inspect the policy implementation.
type CommandInfo struct {
	Tag     string
	Help    string
	Kind    Kind
	Access  AccessLevel
	Aspects []string
	Payload []FieldSpec
}

// Command is the internal representation.
//
// handle is unexported on purpose. The only way to build a Command
// is through Register[P], which guarantees that the closure matches
// the validators and handler supplied together. A Command built by
// hand could silently drift out of sync with its validator chain.
type Command struct {
	Tag     string
	Help    string
	Kind    Kind
	Access  AccessLevel
	Aspects []string
	Payload []FieldSpec

	// Policy is the command-level policy, or nil when the command
	// has no additional rules. The panel policy is consulted
	// regardless; this field is additive, not an override.
	Policy Policy

	handle func(ctx context.Context, c Caller, raw json.RawMessage) Response
}

// Info returns the public view of a Command.
//
// The slices are copied so that a caller cannot mutate the panel's
// internal state by modifying what it received. Policy and handle
// are deliberately omitted: neither has a place in introspection
// output.
func (c Command) Info() CommandInfo {
	return CommandInfo{
		Tag:     c.Tag,
		Help:    c.Help,
		Kind:    c.Kind,
		Access:  c.Access,
		Aspects: append([]string(nil), c.Aspects...),
		Payload: append([]FieldSpec(nil), c.Payload...),
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  Register
// ─────────────────────────────────────────────────────────────────────────

// Register binds a tag to a validator chain and a handler, and
// declares its metadata through spec.
//
// P is inferred from validators and handler: passing Validator[UpdatePayload]
// and Handler[UpdatePayload] makes P = UpdatePayload. The compiler
// enforces that the extractors inside the validators and the handler
// all agree on the same payload type — a mismatch surfaces as a type
// error at the call site, not as a runtime failure on the wire.
//
// # Reflection
//
// Register calls describeFields[P] once, to turn the payload struct
// into a slice of FieldSpec. That slice is stored on the Command and
// is visible to every front-end through Panel.Commands. P is not
// otherwise reflected on: after Register returns, the panel treats
// the payload as opaque bytes and delegates decoding to the typed
// closure.
//
// # Panics
//
// Register panics on programmer errors, all detected at daemon
// startup before any transport begins serving:
//
//   - empty tag
//   - tag with invalid characters or dot placement
//   - KindAspect with no declared aspects
//   - duplicate tag
//
// Failing fast is correct: a daemon running with an ambiguous or
// malformed command table is worse than one that refuses to start.
// The panic message names the offending tag so the failure is
// obvious in syslog even without a console, and an Error-level log
// entry is emitted first so the cause appears in the log even if
// the process is terminated immediately afterwards.
//
// # Execution order inside the wrapped handler
//
// When the panel later invokes this command, handle() performs:
//
//  1. Decode raw JSON into P. An empty payload is allowed and leaves
//     P at its zero value — commands with no arguments do not need
//     to send "{}".
//
//  2. Run validators in order, stopping at the first failure.
//
//  3. Invoke the handler.
//
// Any panic raised inside steps 1–3 is caught by a deferred
// logging.Recover. The panic is logged at Error level with the
// full goroutine stack, the command tag, and the caller identity
// (attached through the context, so they appear on the same line
// as the stack). The client receives a generic "internal error"
// response — the panic value never crosses the wire, because it
// may contain internal paths, type names, or fragments of payload
// data that must not leak.
func Register[P any](
	p *Panel,
	tag string,
	spec Spec,
	validators []Validator[P],
	handler Handler[P],
) {
	if err := validateTag(tag); err != nil {
		logging.L.Error("wireframe: invalid tag", "tag", tag, "err", err)
		panic("wireframe: Register: " + err.Error())
	}
	if spec.Kind == KindAspect && len(spec.Aspects) == 0 {
		logging.L.Error("wireframe: aspect command declares no aspects", "tag", tag)
		panic("wireframe: Register: aspect without aspects: " + tag)
	}

	payloadFields := describeFields[P]()
	aspectsCopy := append([]string(nil), spec.Aspects...)

	cmd := Command{
		Tag:     tag,
		Help:    spec.Help,
		Kind:    spec.Kind,
		Access:  spec.Access,
		Aspects: aspectsCopy,
		Payload: payloadFields,
		Policy:  spec.Policy,

		handle: func(ctx context.Context, c Caller, raw json.RawMessage) (resp Response) {
			// Recover is the primary safety net for command
			// execution. A panicking validator or handler must not
			// tear down the goroutine serving the client: in a
			// pooled or long-lived transport, that goroutine may
			// later serve unrelated requests, and a leaked panic
			// would corrupt subsequent responses.
			//
			// Tag and caller are attached to the context before
			// calling Recover, so the ctxAttrsHandler installed in
			// the logging chain injects them into the panic log
			// entry. The result is a single line carrying
			// msg="panic recovered", the panic value, the stack,
			// the tag, and the caller.
			defer func() {
				panicCtx := logging.With(ctx,
					slog.String("tag", tag),
					slog.String("caller", c.String()),
				)
				if r := logging.Recover(panicCtx); r != nil {
					resp = Response{OK: false, Error: "internal error"}
				}
			}()

			var pl P
			if len(raw) > 0 {
				if err := json.Unmarshal(raw, &pl); err != nil {
					logging.L.Debug("wireframe: payload decode failed",
						"tag", tag,
						"caller", c.String(),
						"err", err,
					)
					return Response{
						OK:    false,
						Error: fmt.Sprintf("invalid payload for %q", tag),
					}
				}
			}

			for _, v := range validators {
				if err := v(ctx, c, pl); err != nil {
					return Response{OK: false, Error: err.Error()}
				}
			}

			return handler(ctx, c, pl)
		},
	}

	// Write lock covers both the duplicate check and the aspects
	// set update, so that two concurrent registrations of the same
	// tag cannot both succeed and two concurrent registrations of
	// the same aspect cannot race on the map.
	p.mu.Lock()
	if _, exists := p.commands[tag]; exists {
		p.mu.Unlock()
		logging.L.Error("wireframe: duplicate command", "tag", tag)
		panic("wireframe: duplicate command: " + tag)
	}
	p.commands[tag] = cmd
	for _, a := range aspectsCopy {
		p.aspects[a] = struct{}{}
	}
	p.mu.Unlock()

	logging.L.Debug("wireframe: command registered",
		"tag", tag,
		"kind", spec.Kind.String(),
		"aspects", aspectsCopy,
		"validators", len(validators),
		"payload_fields", len(payloadFields),
		"has_policy", spec.Policy != nil,
	)
}

// ─────────────────────────────────────────────────────────────────────────
//  Tag validation
// ─────────────────────────────────────────────────────────────────────────

// validateTag rejects tags that would confuse lookups, log readers,
// or front-end parsers.
//
// The accepted grammar is a dot-separated sequence of identifiers:
// each segment starts with a letter, and the rest may be letters,
// digits, underscores, and hyphens. Dots are separators, not part of
// any segment.
func validateTag(tag string) error {
	if tag == "" {
		return fmt.Errorf("empty tag")
	}
	if strings.HasPrefix(tag, ".") || strings.HasSuffix(tag, ".") {
		return fmt.Errorf("tag must not start or end with a dot")
	}
	if strings.Contains(tag, "..") {
		return fmt.Errorf("tag must not contain consecutive dots")
	}

	for _, seg := range strings.Split(tag, ".") {
		if seg == "" {
			return fmt.Errorf("empty segment")
		}
		c := seg[0]
		if !isLetter(c) {
			return fmt.Errorf("segment %q must start with a letter", seg)
		}
		for i := 1; i < len(seg); i++ {
			c := seg[i]
			if !isLetter(c) && !isDigit(c) && c != '_' && c != '-' {
				return fmt.Errorf("segment %q contains invalid character %q", seg, c)
			}
		}
	}
	return nil
}

func isLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// ─────────────────────────────────────────────────────────────────────────
//  Reflection — one-time, at registration
// ─────────────────────────────────────────────────────────────────────────

// describeFields turns a payload type into a slice of FieldSpec.
//
// The function is called exactly once per Register, from the
// generic instantiation that knows P. After it returns, nothing in
// the hot path touches reflection again.
//
// Non-struct payload types — including the empty struct{} used for
// commands with no arguments — yield a nil slice. Front-ends treat
// nil and empty as equivalent: no fields, no arguments.
//
// Unexported fields are skipped. A field with `cli:"-"` is recorded
// with Skip set rather than dropped entirely, so that code which
// cares about the full payload shape can still see it.
func describeFields[P any]() []FieldSpec {
	var zero P
	t := reflect.TypeOf(zero)
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t.NumField() == 0 {
		return nil
	}

	out := make([]FieldSpec, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}

		fs := FieldSpec{
			Name: f.Name,
			Type: reflectTypeName(f.Type),
		}

		// json tag: "name,omitempty" — the key is the part
		// before the comma.
		if raw, ok := f.Tag.Lookup("json"); ok {
			name, _, _ := strings.Cut(raw, ",")
			fs.JSON = name
		}
		if fs.JSON == "" {
			fs.JSON = f.Name
		}

		// cli tag: comma-separated modifiers. A dash means
		// "hide from CLI parsers".
		if raw, ok := f.Tag.Lookup("cli"); ok {
			parseCLITag(raw, &fs)
		}

		// help tag: plain string.
		if h, ok := f.Tag.Lookup("help"); ok {
			fs.Help = h
		}

		out = append(out, fs)
	}
	return out
}

// parseCLITag splits a `cli` struct tag into FieldSpec modifiers.
//
// Grammar:
//
//	cli:"-"                        hide from CLI
//	cli:"--name"                   a single long flag
//	cli:"-n,--name"                short and long spellings
//	cli:"positional"               consume the next argument
//	cli:"positional,required"      and require it
//	cli:"--name,required"          required flag
//
// Unknown tokens are ignored. A malformed tag is a bug in the
// struct definition, but failing hard here would mean a compile-
// time-valid program crashes at startup, which is worse than
// silently ignoring a piece of metadata.
func parseCLITag(raw string, fs *FieldSpec) {
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		switch {
		case p == "":
			// empty segment, ignore
		case p == "-":
			fs.Skip = true
		case p == "positional":
			fs.Positional = true
		case p == "required":
			fs.Required = true
		case strings.HasPrefix(p, "-"):
			if fs.CLIName == "" {
				fs.CLIName = p
			} else {
				fs.CLIName = fs.CLIName + "," + p
			}
		default:
			// Unknown modifier; leave it for a future extension
			// rather than panic.
		}
	}
}

// reflectTypeName reduces a reflect.Type to a coarse label that a
// front-end can use to pick a parser.
//
// The names are deliberately not Go type names: they describe what
// kind of value the field holds, not its exact representation. A
// custom type whose underlying kind is string reports "string", and
// that is what the CLI parser needs to know.
func reflectTypeName(t reflect.Type) string {
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "bool"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return "int"
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "uint"
	case reflect.Float32, reflect.Float64:
		return "float"
	case reflect.Slice:
		if t.Elem().Kind() == reflect.String {
			return "string_list"
		}
		return "slice"
	case reflect.Map:
		return "map"
	case reflect.Struct:
		return "object"
	default:
		return t.Kind().String()
	}
}