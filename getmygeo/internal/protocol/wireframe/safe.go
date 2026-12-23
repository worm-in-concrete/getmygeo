// Package wireframe defines a transport-agnostic request-response
// protocol for CLI-like daemons.
//
// This file provides SafeGo, the sanctioned way to start a
// background goroutine from within a handler, validator, or any
// other code path that runs on behalf of a request.
package wireframe

import (
	"context"

	"getmygeo/internal/logging"
)

// SafeGo launches fn in a new goroutine with panic containment.
//
// A panic in a goroutine spawned with bare `go func()` crashes the
// whole process: recover() only works in the goroutine where the
// panic occurred, and the Go runtime terminates the program on any
// unrecovered panic anywhere. SafeGo is the only sanctioned way to
// start a background goroutine from within a handler, validator,
// or any other code path that runs on behalf of a request.
//
// # Composition with author's own recover
//
// Authors may install their own recover inside fn — for example,
// to log with domain-specific context, to emit a metric, or to
// convert the panic into a structured result before returning.
// SafeGo is tolerant of this:
//
//   - If fn recovers the panic and returns normally, SafeGo sees
//     no pending panic (recover() returns nil) and logs nothing.
//     No duplicate entries, no complaints.
//
//   - If fn recovers, logs, and re-panics deliberately, SafeGo
//     catches the second panic and logs it. Two panics, two log
//     entries — which is correct: the author explicitly re-raised,
//     signalling that the failure should not be swallowed.
//
//   - If fn does not recover, SafeGo catches the panic, logs it
//     with the goroutine stack, and returns.
//
// The rule is simple: SafeGo logs exactly when a panic reaches it.
// Whoever catches the panic first owns the log entry. There is no
// "should have used Recover" warning, no double logging, no state
// to coordinate.
//
// # Context
//
// ctx is used only for its values — trace IDs, request IDs, debug
// flags placed by logging.With. It is NOT used for cancellation:
// SafeGo deliberately ignores ctx.Done() so that a background task
// started by a handler is not silently killed when the original
// request completes. Authors who want cancellation must check
// ctx.Err() inside fn themselves.
//
// # Naming convention
//
// Callers that want the goroutine to appear in panic logs with a
// meaningful label should pass it via logging.With before calling
// SafeGo:
//
//	ctx = logging.With(ctx, slog.String("task", "core-reload"))
//	SafeGo(ctx, func() { ... })
//
// The label will appear on the same log line as the stack trace,
// because logging.Recover uses the same context values.
func SafeGo(ctx context.Context, fn func()) {
	go func() {
		defer logging.Recover(ctx)
		fn()
	}()
}