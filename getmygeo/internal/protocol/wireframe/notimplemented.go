// Package wireframe defines a transport-agnostic request-response
// protocol for CLI-like daemons.
//
// This file provides NotImplemented, a small helper for declaring
// commands whose tags are registered before their implementations
// exist.
package wireframe

import "context"

// NotImplemented returns a handler that always fails with a
// "not implemented yet" error naming the tag.
//
// The pattern exists so that a daemon can publish its full command
// table before every command is functional. Tools built on top of
// the panel — meta.methods, the CLI generator, the rpcd shim, help
// pages — see the command, its help text, and its payload shape,
// while the actual work remains a TODO. Clients get a clear,
// stable error instead of "unknown command".
//
// When the real implementation lands, the call to NotImplemented
// is deleted and the actual handler is passed to Register. The tag
// does not change, so nothing outside the module needs to know.
//
// Returned errors are safe to expose: they contain only the tag
// and the fixed phrase, no internal state, no stack traces. They
// are logged by the panel at Debug level, which is where an
// operator who is debugging a stub will look.
func NotImplemented[P any](tag string) Handler[P] {
	return func(ctx context.Context, c Caller, _ P) Response {
		return NewErrorf("%s: not implemented yet", tag)
	}
}