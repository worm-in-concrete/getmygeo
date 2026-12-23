// Package access implements the default Policy for getmygeo.
//
// The policy is uniform: it makes its decision based on the access
// level each command declares in its Spec, plus the caller's
// verified identity. It does not hardcode any tag names, so adding
// a new command or renaming an existing one never requires a
// change here.
//
// Three tiers:
//
//   - Read commands are open to any caller. They query state and
//     do not mutate anything.
//
//   - Write commands require a privileged caller: either an
//     internal component of the daemon, or a process whose kernel-
//     reported UID is zero.
//
//   - Dangerous commands require the same privileged caller as
//     Write, and the policy is the natural place to add extra
//     constraints later (confirmations, time-of-day windows, a
//     separate "arm" command) without touching any module.
//
// The policy does not consult Identity. rpcd does not pass the
// authenticated LuCI user through to the daemon — the shim runs
// as root, and the daemon has no way to tell which user clicked.
// Distinguishing LuCI users is rpcd's job, enforced by the ubus
// ACL. Anything that reaches this policy has already passed that
// gate; the policy adds a second, coarser one for callers that
// bypass rpcd entirely.
package access

import (
	"context"
	"errors"

	"getmygeo/internal/protocol/wireframe"
)

// Policy is the default access policy.
type Policy struct{}

// New returns a Policy value.
func New() Policy { return Policy{} }

// Allow implements wireframe.Policy.
func (Policy) Allow(
	_ context.Context,
	caller wireframe.Caller,
	cmd wireframe.CommandInfo,
) error {
	switch cmd.Access {
	case wireframe.AccessRead:
		return nil

	case wireframe.AccessWrite, wireframe.AccessDangerous:
		return requirePrivileged(caller, cmd.Tag)

	default:
		// A command reached the panel without an access level.
		// Register should have rejected it at startup; if we are
		// here, something bypassed that check. Fail closed.
		return errors.New("permission denied")
	}
}

// requirePrivileged accepts internal callers and root.
//
// The two cases are distinct:
//
//   - Internal callers (scheduler, hooks) have no peer credentials
//     and identify themselves through the Transport field.
//
//   - External callers must have kernel-verified UID zero. A
//     caller that claims identity without peer credentials — for
//     example, a request body that says "user=root" — is not
//     accepted; only the kernel's word counts.
func requirePrivileged(c wireframe.Caller, tag string) error {
	if c.Transport == "internal" {
		return nil
	}
	if c.HasPeer() && c.Peer.UID == 0 {
		return nil
	}
	return errors.New("permission denied")
}