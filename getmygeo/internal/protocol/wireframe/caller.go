// Package wireframe defines a transport-agnostic request-response
// protocol for CLI-like daemons.
//
// The package knows nothing about sockets, filesystems, or the
// specific commands of any application. Its job is to provide a
// shape that can be filled by anything: unix sockets, HTTP, pipes,
// in-process tests. Everything application-specific (command list,
// payload types, validators) lives in separate packages.
//
// The core principle: wireframe provides FORM, not POLICY. It
// describes what a message looks like and how a panel routes it,
// but every decision about what is allowed, who is trusted, and
// what a transport means is made outside this package.
package wireframe

import "fmt"

// ─────────────────────────────────────────────────────────────────────────
//  Transport
// ─────────────────────────────────────────────────────────────────────────

// Transport identifies the kind of channel through which a call arrived.
//
// A plain string, not an enum. wireframe does not enumerate the
// transports that exist in the world — that is the application's
// business. A transport named "socket" is registered by the socket
// package, "cli" by the CLI package, "internal" by the daemon itself.
// Adding a new transport never requires editing wireframe.
//
// Conventions (not enforced here):
//   - "socket"   — unix domain socket (or named pipe on Windows)
//   - "cli"      — direct invocation of the binary by a human
//   - "internal" — call from within the process (scheduler, hooks)
//   - "http"     — HTTP transport, if the application adds one
//
// Policies match against these strings to decide what a caller may
// do. The set of valid transports is a runtime concern, not a
// compile-time one.
type Transport string

// ─────────────────────────────────────────────────────────────────────────
//  PeerInfo — kernel-provided identity
// ─────────────────────────────────────────────────────────────────────────

// PeerInfo carries credentials obtained from the kernel about the
// process that initiated the call. On Linux this is filled from
// SO_PEERCRED, on BSD/macOS from LOCAL_PEERCRED. On platforms that
// do not provide such a mechanism (Windows, or in-process calls),
// Available stays false and the numeric fields carry no meaning.
//
// The Available flag exists to disambiguate a subtle case: UID=0
// with Available=true means the caller is root — the most trusted
// identity on Unix. UID=0 with Available=false means simply that no
// credentials were obtained — Windows, internal call, or zero-value
// struct. Without the flag, these two cases would be indistinguishable,
// and a policy that treats "UID=0" as root would silently grant
// privileges to callers it knows nothing about.
//
// PeerInfo is set by the transport layer. It is never taken from the
// request body: the kernel testifies to these values, the client does
// not.
type PeerInfo struct {
	// Available reports whether the fields below were actually
	// populated. False for internal calls, Windows, and any transport
	// that does not have a kernel-provided peer identity.
	Available bool

	// UID, GID, PID of the peer process. Meaningful only when
	// Available is true. UID=0 with Available=true is root.
	UID uint32
	GID uint32
	PID uint32
}

// ─────────────────────────────────────────────────────────────────────────
//  Identity — authenticated caller
// ─────────────────────────────────────────────────────────────────────────

// Identity carries the result of authentication performed by the
// transport. It answers two separate questions:
//
//   - CredKind: HOW was the caller authenticated? ("session",
//     "api_key", "cert", "internal", ...). A plain string — the set
//     of credential kinds is not known to wireframe.
//
//   - PrincipalKind and PrincipalID: WHO did they turn out to be?
//     PrincipalKind distinguishes a human user from a service account,
//     a bot, a group. PrincipalID is the actual identifier.
//
// The two are independent. A session and an API key can both
// authenticate the same user; the same credential kind can produce
// different principals. Keeping them separate lets a policy write
// rules like "only users may modify config" or "API keys cannot
// shut down the daemon" without parsing strings.
//
// Identity is set by the transport AFTER it has verified the
// credential. The credential itself (session token, API key bytes,
// TLS cert) is never stored here — it has already been validated
// and discarded. Storing it would risk leaking it into logs and
// audit records, which travel through this struct.
type Identity struct {
	// CredKind is the method of authentication: "session", "api_key",
	// "cert", "internal", or any other label the transport defines.
	// Empty when no authentication took place (raw socket, internal
	// call without a named principal).
	CredKind string

	// PrincipalKind is the type of principal: "user", "service",
	// "bot", "group". Empty when no principal was established.
	PrincipalKind string

	// PrincipalID is the identifier: "alice", "backup-bot", "deploy".
	// Empty when no principal was established. The presence of this
	// field is the canonical signal that authentication succeeded —
	// see Caller.HasIdentity.
	PrincipalID string

	// SessionID ties multiple calls to one session (ubus session,
	// web session, ...). Optional, for tracing.
	SessionID string

	// RemoteIP is the client address for network transports. Empty
	// for local calls.
	RemoteIP string
}

// ─────────────────────────────────────────────────────────────────────────
//  Caller
// ─────────────────────────────────────────────────────────────────────────

// Caller describes who is invoking a command.
//
// It combines two independent sources of trust:
//
//   - Peer is what the kernel knows about the calling process. It
//     cannot be forged, but it is coarse: it identifies a process,
//     not a user, and is only available on Unix-like systems for
//     socket connections.
//
//   - Identity is what the transport learned through authentication.
//     It is precise (real usernames, real sessions), but it depends
//     on the transport being trustworthy: rpcd running as root can
//     safely pass the LuCI username, but a random process pretending
//     to be rpcd cannot.
//
// A policy combines both. For example: "allow config writes when
// Peer.UID is 0 and Identity.PrincipalKind is 'user'". This grants
// the operation only when the transport was trusted (root peer) AND
// the user was actually authenticated.
//
// There is no IsRoot, IsTrusted, or IsAnonymous here. Those are
// policy decisions, not properties of the caller. wireframe
// describes; the application decides.
type Caller struct {
	// Transport is the name of the transport that received the call.
	Transport Transport

	// Peer holds kernel-provided credentials of the calling process.
	Peer PeerInfo

	// Identity holds the result of transport-level authentication.
	Identity Identity
}

// ─────────────────────────────────────────────────────────────────────────
//  Helpers
// ─────────────────────────────────────────────────────────────────────────

// HasPeer reports whether kernel-provided credentials are available
// for this caller. False for internal calls, Windows, and any
// transport without peer support.
//
// Sugar for c.Peer.Available — reads better in policy code.
func (c Caller) HasPeer() bool {
	return c.Peer.Available
}

// HasIdentity reports whether the caller was authenticated and a
// principal was established. False for raw socket calls without
// auth, internal calls without a named principal, and any transport
// that did not authenticate.
//
// Note: a caller may have a CredKind set without having a PrincipalID
// (e.g. an internal call tagged with a credential kind but no specific
// principal). In that case HasIdentity is still false — the credential
// label alone does not identify anyone.
func (c Caller) HasIdentity() bool {
	return c.Identity.PrincipalID != ""
}

// String returns a short, human-readable representation for logs
// and audit records.
//
// Format, in order of preference:
//
//	socket(alice)        — authenticated principal (most informative)
//	socket(root)         — no identity, but peer creds say root
//	socket(uid:1000)     — no identity, non-root peer
//	socket               — neither identity nor peer (Windows, unknown)
//	internal(scheduler)  — internal call with a named principal
//	http(backup)         — HTTP with API-key principal
//
// The result is NOT unique and must not be used for comparison or
// authorization. It exists for readability only. Two distinct callers
// may render identically if one has a peer and the other does not but
// carries the same principal — use the fields directly when precision
// matters.
func (c Caller) String() string {
	switch {
	case c.Identity.PrincipalID != "":
		return string(c.Transport) + "(" + c.Identity.PrincipalID + ")"

	case c.Peer.Available && c.Peer.UID == 0:
		return string(c.Transport) + "(root)"

	case c.Peer.Available:
		return fmt.Sprintf("%s(uid:%d)", c.Transport, c.Peer.UID)

	default:
		return string(c.Transport)
	}
}