// Package wireframe defines a transport-agnostic request-response
// protocol for CLI-like daemons.
//
// This file implements the Panel — the dispatcher that routes an
// incoming Request to a registered Command. The Panel owns the
// command table, the aspect table, and the panel-level policy; it
// does not know what any command does, and does not know what any
// policy checks.
//
// DEPENDENCY NOTE: imports getmygeo/internal/logging. When copying
// wireframe into another project, carry or replace the logging
// package alongside.
package wireframe

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"

	"getmygeo/internal/logging"
)

// ─────────────────────────────────────────────────────────────────────────
//  Policy
// ─────────────────────────────────────────────────────────────────────────

// Policy decides whether a given caller may invoke a given command.
//
// Interface, not implementation. wireframe does not define what
// "allowed" means — that is entirely up to the application. A policy
// may be a static table, an ACL file loader, an external service
// call, or nothing at all (see AllowAllPolicy).
//
// # Two levels of policy
//
// A Panel carries one policy, set at construction. Each Command may
// carry its own, set through Spec.Policy at registration. Both are
// consulted on every call, in this order:
//
//  1. Command policy, when set. It has the most specific knowledge
//     of what its own tag needs.
//
//  2. Panel policy, always. It expresses global rules that apply
//     regardless of command — "this transport may not write",
//     "unauthenticated callers get read-only access" — and acts
//     as the last line of defence.
//
// A command policy that returns nil does not exempt its tag from
// the panel policy; both must allow the call for it to proceed.
//
// # The tag argument
//
// Allow is called after the tag has been resolved to a registered
// Command and before the validator chain runs. The tag passed to
// Allow is the tag the client sent, not the tag of the command that
// will actually run: an aspect fallback from "list.discord.help" to
// "list.help" still presents itself to the policy as
// "list.discord.help", because that is what the client asked for.
// A policy that wants to reason about the resolved command must
// consult the Caller and the requested tag together; the resolved
// tag is available in the command's own Info, which the policy can
// fetch through Panel.Command.
//
// # Concurrency
//
// Allow must be safe for concurrent use: multiple goroutines may
// invoke Execute simultaneously, and each will call Allow once
// per applicable policy.
type Policy interface {
	Allow(ctx context.Context, caller Caller, cmd CommandInfo) error
}

// AllowAllPolicy permits every request.
//
// Usable as both the panel policy and a command policy. When
// installed as the panel policy, every command-level policy still
// runs first; AllowAllPolicy at the panel level means only that the
// panel itself adds no additional rule.
type AllowAllPolicy struct{}

func (AllowAllPolicy) Allow(context.Context, Caller, CommandInfo) error { return nil }

// ─────────────────────────────────────────────────────────────────────────
//  Panel
// ─────────────────────────────────────────────────────────────────────────

// Panel is the dispatcher.
//
// The Panel is created empty and filled via Register[P]. Registration
// is expected to happen at daemon startup, before any transport
// begins serving; the write lock makes runtime registration legal
// but the intended pattern is one-shot initialisation.
//
// Panel is safe for concurrent use. Execute takes a read lock only
// to look up the command and its aspect fallback; the lock is
// released before the policies, validators, and handler run, so a
// slow handler never blocks other requests.
type Panel struct {
	mu       sync.RWMutex
	commands map[string]Command
	aspects  map[string]struct{}
	policy   Policy
}

// NewPanel constructs a Panel with the given policy.
//
// policy must not be nil. A Panel without a policy would have to
// invent a default — allow everything or deny everything — and both
// choices are wrong without knowing the application. Forcing the
// caller to pass AllowAllPolicy{} explicitly makes the decision
// visible in the source.
//
// Panics on nil policy: this is a programmer error at daemon
// startup, detected before any transport begins accepting
// connections.
func NewPanel(policy Policy) *Panel {
	if policy == nil {
		logging.L.Error("wireframe: NewPanel called with nil policy")
		panic("wireframe: NewPanel: nil policy")
	}
	return &Panel{
		commands: make(map[string]Command),
		aspects:  make(map[string]struct{}),
		policy:   policy,
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  Lookup
// ─────────────────────────────────────────────────────────────────────────

// Lookup resolves a tag to its registered Command, applying aspect
// fallback when an exact match does not exist.
//
// Exact match wins. If none, the function checks whether the last
// segment of the tag is a registered aspect suffix; if it is, it
// walks up the namespace until a command with that aspect exists.
//
// For example, with "list.help" registered and "help" declared as
// an aspect:
//
//	"list.help"           → direct hit on "list.help"
//	"list.discord.help"   → fallback to "list.help"
//	"list.discord.foo"    → no fallback: "foo" is not an aspect
//
// The fallback rule exists so that a front-end can address a
// command within any namespace that inherits an aspect, without
// the namespace having to register the aspect at every level.
func (p *Panel) Lookup(tag string) (Command, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	cmd, ok, _ := p.lookupLocked(tag)
	return cmd, ok
}

// lookupLocked is the shared implementation. The third return
// value reports whether the resolution used aspect fallback, which
// the caller may use for logging.
//
// Called under p.mu (read lock is sufficient; this only reads).
func (p *Panel) lookupLocked(tag string) (Command, bool, bool) {
	if cmd, ok := p.commands[tag]; ok {
		return cmd, true, false
	}

	// Fallback: split off the last segment, verify it is a known
	// aspect, then walk up the base until a match is found or the
	// base runs out of dots.
	dot := strings.LastIndex(tag, ".")
	if dot < 0 {
		return Command{}, false, false
	}
	aspect := tag[dot+1:]
	if _, ok := p.aspects[aspect]; !ok {
		return Command{}, false, false
	}

	base := tag[:dot]
	for {
		candidate := base + "." + aspect
		if cmd, ok := p.commands[candidate]; ok {
			return cmd, true, true
		}
		dot = strings.LastIndex(base, ".")
		if dot < 0 {
			return Command{}, false, false
		}
		base = base[:dot]
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  Execute
// ─────────────────────────────────────────────────────────────────────────

// Execute dispatches one request through the panel.
//
// The pipeline is:
//
//  1. Look up the tag, with aspect fallback. Unknown tags are
//     rejected with "unknown command".
//
//  2. Ask the command policy, if the command declares one. A
//     non-nil error rejects the request.
//
//  3. Ask the panel policy. A non-nil error rejects the request.
//     The panel policy is always consulted, even when a command
//     policy already allowed the call: the two answer different
//     questions and both must agree.
//
//  4. Invoke the command's handle closure, which decodes the
//     payload, runs validators, and calls the handler.
//
// Every rejection produces a failed Response. Every panic —
// including one raised inside either policy, or inside the lookup,
// or inside a handler that somehow escaped the inner recover in
// Register — is caught by the deferred recover below and
// converted into a generic "internal error" response.
//
// Execute is safe for concurrent use.
func (p *Panel) Execute(ctx context.Context, caller Caller, req Request) (resp Response) {
	// Last line of defence. The inner recover in Register catches
	// panics from validators and handlers; this one catches a
	// panic in either policy or in Execute itself, so that a
	// single broken call cannot tear down the goroutine serving
	// the client.
	defer func() {
		panicCtx := logging.With(ctx,
			slog.String("tag", req.Tag),
			slog.String("caller", caller.String()),
		)
		if r := logging.Recover(panicCtx); r != nil {
			resp = Response{OK: false, Error: "internal error"}
		}
	}()

	p.mu.RLock()
	cmd, ok, fallback := p.lookupLocked(req.Tag)
	p.mu.RUnlock()

	if !ok {
		logging.L.Debug("wireframe: unknown command",
			"tag", req.Tag,
			"caller", caller.String(),
		)
		return Response{
			OK:    false,
			Error: fmt.Sprintf("unknown command: %q", req.Tag),
		}
	}

	if fallback {
		// The client asked for one tag and got a different command
		// underneath. This is not an error, but it is worth
		// recording: a policy author triaging a rejection, or an
		// operator wondering why a help page looks generic, both
		// benefit from seeing the resolution in the log.
		logging.L.Debug("wireframe: aspect fallback",
			"requested", req.Tag,
			"resolved", cmd.Tag,
			"caller", caller.String(),
		)
	}

	// Command-level policy first. It has the most specific
	// knowledge of what its own tag needs. A nil policy means
	// "no additional rule at this level" and falls through to
	// the panel policy.
	info := cmd.Info()
	if cmd.Policy != nil {
		if err := cmd.Policy.Allow(ctx, caller, info); err != nil {
			logging.L.Debug("wireframe: command policy rejected",
				"tag", req.Tag,
				"caller", caller.String(),
				"err", err,
			)
			return Response{OK: false, Error: err.Error()}
		}
	}

	// Panel policy second. It is always consulted, even when the
	// command policy allowed the call: the two answer different
	// questions and both must agree. This makes the panel the
	// last line of defence — a command that declares itself
	// wide-open is still subject to whatever the panel enforces.
	if err := p.policy.Allow(ctx, caller, info); err != nil {
		logging.L.Debug("wireframe: panel policy rejected",
			"tag", req.Tag,
			"caller", caller.String(),
			"err", err,
		)
		return Response{OK: false, Error: err.Error()}
	}

	// Debug: only tag and caller, never the payload. Payloads may
	// contain secrets; the wireframe log line is not the place to
	// leak them.
	logging.L.Debug("wireframe: dispatch",
		"tag", req.Tag,
		"caller", caller.String(),
	)

	return cmd.handle(ctx, caller, req.Payload)
}

// ─────────────────────────────────────────────────────────────────────────
//  Introspection
// ─────────────────────────────────────────────────────────────────────────

// Commands returns a sorted copy of every registered command's
// public metadata.
//
// Used by CLI generators, rpcd shims, and documentation builders.
// The result is a fresh slice; mutating it does not affect the
// panel. Individual CommandInfo values are also copies, including
// their slice fields.
//
// Commands of KindAspect are included: the CLI generator may
// choose to render them differently, but it is up to the caller to
// decide. Filtering here would hide information the caller might
// need.
func (p *Panel) Commands() []CommandInfo {
	p.mu.RLock()
	defer p.mu.RUnlock()

	out := make([]CommandInfo, 0, len(p.commands))
	for _, cmd := range p.commands {
		out = append(out, cmd.Info())
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Tag < out[j].Tag
	})
	return out
}

// Command returns the public metadata for a single tag.
//
// The second return value reports whether the tag exists.
func (p *Panel) Command(tag string) (CommandInfo, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()

	cmd, ok := p.commands[tag]
	if !ok {
		return CommandInfo{}, false
	}
	return cmd.Info(), true
}

// Aspects returns the sorted list of registered aspect suffixes.
//
// The set is built from the Aspects field of every registered
// command; it is not configured separately. Registering a command
// with Aspects=["help"] is what makes "help" usable as a fallback
// suffix for the whole panel.
func (p *Panel) Aspects() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()

	out := make([]string, 0, len(p.aspects))
	for a := range p.aspects {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// Tags returns the sorted list of registered command tags.
//
// Kept for backward compatibility with the earlier Panel API. New
// callers should prefer Commands, which carries more metadata.
func (p *Panel) Tags() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()

	out := make([]string, 0, len(p.commands))
	for tag := range p.commands {
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}

// Help returns the help string registered for tag.
//
// Deprecated in spirit: prefer Panel.Command, which returns the
// whole CommandInfo. Retained so that existing call sites do not
// have to change at the same time as the Register signature.
func (p *Panel) Help(tag string) (string, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()

	cmd, ok := p.commands[tag]
	if !ok {
		return "", false
	}
	return cmd.Help, true
}