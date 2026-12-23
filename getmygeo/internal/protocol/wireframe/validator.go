// Package wireframe defines a transport-agnostic request-response
// protocol for CLI-like daemons.
//
// This file defines the Validator type and the generic factories
// that operate on any payload type. Concrete validators that know
// about application-specific state (list registries, core adapters,
// config files) live in the application's own protocol package.
//
// DEPENDENCY NOTE: this file imports getmygeo/internal/logging.
// When copying wireframe into another project, replace or carry
// the logging package alongside.
package wireframe

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"getmygeo/internal/logging"
)

// ─────────────────────────────────────────────────────────────────────────
//  Validator
// ─────────────────────────────────────────────────────────────────────────

// Validator checks one condition on a decoded payload before the
// handler runs.
//
// A validator is a pure predicate: it returns nil when the request
// may proceed, or a non-nil error describing why it may not. It
// never mutates the payload, never performs side effects, and never
// panics on bad input — panic is reserved for programmer errors
// detected at registration time (see MustRegexp).
//
// Wireframe does not distinguish "validation failure" from "business
// rejection" at the type level: both are errors, both produce a
// failed Response. The distinction is made by the policy and handler
// layers, which can format errors differently if needed.
type Validator[P any] func(ctx context.Context, caller Caller, payload P) error

// Handler processes a validated request and produces a Response.
//
// Runs only after every validator in the chain returned nil. May
// perform side effects (I/O, subprocess calls, state mutation); may
// return any Response, success or failure.
type Handler[P any] func(ctx context.Context, caller Caller, payload P) Response

// ─────────────────────────────────────────────────────────────────────────
//  Named — wrap a validator with a name for logging
// ─────────────────────────────────────────────────────────────────────────

// Named wraps a validator so that rejections are logged at Debug
// level with the validator's name, the caller, and the error.
//
// Without a name, a rejection is invisible in logs until the panel
// logs the overall result — which is enough for production but not
// enough when debugging "why did this call fail?". Naming each
// validator in the chain makes the debug log self-explanatory:
//
//	socket(alice) validator "list-exists" rejected: list "foo" not found
//
// The name is a developer-facing label, not a wire-visible value.
// It never reaches the client and never participates in
// authorization decisions.
func Named[P any](name string, v Validator[P]) Validator[P] {
	return func(ctx context.Context, caller Caller, payload P) error {
		if err := v(ctx, caller, payload); err != nil {
			logging.L.Debug("wireframe: validator rejected",
				"validator", name,
				"caller", caller.String(),
				"err", err,
			)
			return err
		}
		return nil
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  Field extractors — the pattern that keeps validators generic
// ─────────────────────────────────────────────────────────────────────────

// All factories below take an `extract func(P) T` parameter. The
// extractor is the only part of the validator that knows about the
// concrete payload type. The logic — "not empty", "matches regex",
// "fits in N bytes" — stays generic.
//
// This is the same pattern used across the standard library: sort.Slice
// takes a less func, http.ServeMux takes a handler func. Passing
// behavior as a value lets a single function serve many types without
// type switches or reflection.

// ─────────────────────────────────────────────────────────────────────────
//  RequireNonEmpty
// ─────────────────────────────────────────────────────────────────────────

// RequireNonEmpty rejects requests where extract(p) is empty or
// whitespace-only.
//
// field is used in the error message and in debug logs. It should
// name the payload field as the client sees it ("name", "url"),
// not the Go field name.
func RequireNonEmpty[P any](field string, extract func(P) string) Validator[P] {
	return func(_ context.Context, _ Caller, p P) error {
		if strings.TrimSpace(extract(p)) == "" {
			return fmt.Errorf("field %q is required", field)
		}
		return nil
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  RequireRegexp
// ─────────────────────────────────────────────────────────────────────────

// RequireRegexp rejects requests where extract(p) does not match re.
//
// The error message intentionally does not echo the regexp pattern
// or the offending value: patterns can be long, values can be huge,
// and on a router both end up in syslog buffers that are measured in
// kilobytes. The field name is enough for the client to know what to
// fix; the pattern is visible in the source.
func RequireRegexp[P any](field string, re *regexp.Regexp, extract func(P) string) Validator[P] {
	return func(_ context.Context, _ Caller, p P) error {
		if !re.MatchString(extract(p)) {
			return fmt.Errorf("field %q does not match the required pattern", field)
		}
		return nil
	}
}

// MustRegexp compiles pattern or panics.
//
// Intended for use at package init time with a literal pattern. A
// broken literal regexp is a programmer error and should fail fast,
// at startup, rather than silently reject every request at runtime.
// The panic is logged at Error level before it propagates so that
// the pattern appears in the log even when the binary crashes on
// the router without a console.
func MustRegexp(pattern string) *regexp.Regexp {
	re, err := regexp.Compile(pattern)
	if err != nil {
		logging.L.Error("wireframe: invalid regexp at init",
			"pattern", pattern, "err", err)
		panic("wireframe: invalid regexp: " + pattern)
	}
	return re
}

// ─────────────────────────────────────────────────────────────────────────
//  RequireMaxLen
// ─────────────────────────────────────────────────────────────────────────

// RequireMaxLen rejects requests where extract(p) is longer than
// maxLen bytes.
//
// Length is measured in bytes, not runes — payloads that travel
// through JSON are byte-oriented, and a router's memory budget is
// byte-oriented too. A Cyrillic or CJK identifier of N runes may be
// up to 4N bytes, which is what actually occupies memory and what
// eventually appears in log lines.
func RequireMaxLen[P any](field string, maxLen int, extract func(P) string) Validator[P] {
	return func(_ context.Context, _ Caller, p P) error {
		if n := len(extract(p)); n > maxLen {
			return fmt.Errorf("field %q exceeds %d bytes", field, maxLen)
		}
		return nil
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  RequireOneOf
// ─────────────────────────────────────────────────────────────────────────

// RequireOneOf rejects requests where extract(p) is not in allowed.
//
// The comparison is exact — no trimming, no case folding. Callers
// that want lenient matching should normalise the value in the
// extractor before returning it. Keeping this strict makes the
// validator predictable: "value is in the list" means exactly that.
//
// The error message lists the allowed values so the client can
// correct the request without consulting the source. The rejected
// value itself is not echoed — for the same reason as in
// RequireRegexp.
func RequireOneOf[P any](field string, allowed []string, extract func(P) string) Validator[P] {
	// Copy the slice at construction time. A caller who later mutates
	// the slice they passed in must not be able to change what the
	// validator accepts.
	allowedCopy := make([]string, len(allowed))
	copy(allowedCopy, allowed)

	set := make(map[string]struct{}, len(allowedCopy))
	for _, v := range allowedCopy {
		set[v] = struct{}{}
	}

	msg := fmt.Sprintf("field %q must be one of: %s",
		field, strings.Join(allowedCopy, ", "))

	return func(_ context.Context, _ Caller, p P) error {
		if _, ok := set[extract(p)]; !ok {
			return errors.New(msg)
		}
		return nil
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  Caller-based validators — no payload, only the caller
// ─────────────────────────────────────────────────────────────────────────

// RequireIdentity rejects requests where the caller was not
// authenticated — that is, Caller.HasIdentity() is false.
//
// The check is technical, not political: it verifies that the
// transport established a principal, not that the principal is
// authorized. Authorization is the policy's job. RequireIdentity is
// for commands that simply cannot proceed anonymously — "who is
// asking?" must have an answer before the handler runs.
//
// Callers without identity (raw socket root, internal scheduler
// without a named principal) are rejected. If a command should
// accept such callers, do not attach this validator — and let the
// policy decide explicitly.
func RequireIdentity[P any]() Validator[P] {
	return func(_ context.Context, c Caller, _ P) error {
		if !c.HasIdentity() {
			return errors.New("authentication required")
		}
		return nil
	}
}

// RequirePeer rejects requests without kernel-provided peer
// credentials.
//
// On Linux this means the caller must have connected through a unix
// socket with SO_PEERCRED available. Internal calls, Windows
// transports, and zero-value Callers are rejected. Use this when
// you need the kernel's word on who the calling process is, not a
// claim from the client.
func RequirePeer[P any]() Validator[P] {
	return func(_ context.Context, c Caller, _ P) error {
		if !c.HasPeer() {
			return errors.New("peer credentials required")
		}
		return nil
	}
}

// RequireTransport rejects requests whose transport is not in
// allowed.
//
// The set of allowed transports is a runtime string list, not an
// enum: wireframe does not know which transports exist in the
// application. Names must match exactly what the transport set in
// Caller.Transport — no trimming, no case folding.
func RequireTransport[P any](allowed ...string) Validator[P] {
	allowedCopy := make([]string, len(allowed))
	copy(allowedCopy, allowed)

	set := make(map[Transport]struct{}, len(allowedCopy))
	for _, v := range allowedCopy {
		set[Transport(v)] = struct{}{}
	}

	msg := fmt.Sprintf("transport must be one of: %s",
		strings.Join(allowedCopy, ", "))

	return func(_ context.Context, c Caller, _ P) error {
		if _, ok := set[c.Transport]; !ok {
			return errors.New(msg)
		}
		return nil
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  Chain
// ─────────────────────────────────────────────────────────────────────────

// Chain runs validators in order, stopping at the first failure.
//
// Returns the first non-nil error, or nil if every validator passed.
// An empty chain always returns nil — a command with no validators
// is valid syntactically, and policy still applies at the panel
// level before validators run.
//
// Short-circuiting on the first failure is intentional: validators
// often depend on each other's preconditions (checking that a field
// exists before checking what it contains). Running all of them and
// collecting every error would require each validator to be
// independent, which they are not.
func Chain[P any](validators []Validator[P]) Validator[P] {
	return func(ctx context.Context, caller Caller, payload P) error {
		for _, v := range validators {
			if err := v(ctx, caller, payload); err != nil {
				return err
			}
		}
		return nil
	}
}