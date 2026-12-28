// Package wireframe defines a transport-agnostic request-response
// protocol for CLI-like daemons.
//
// This file defines the Validator and Handler function types. Concrete
// validators that know about application-specific state (list registries,
// config files) live in the application's own packages.
package wireframe

import "context"

// Validator checks one condition on a decoded payload before the
// handler runs.
//
// A validator is a pure predicate: it returns nil when the request
// may proceed, or a non-nil error describing why it may not. It
// never mutates the payload and never performs side effects.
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
