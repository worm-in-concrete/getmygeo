//go:build linux

// Package socket implements the transport layer for a wireframe panel
// over a unix domain socket.
//
// peercred_linux.go provides the Linux implementation of peerCred,
// extracting kernel-provided credentials of the process on the other
// end of a unix socket connection.
//
// This is the security-critical part of the transport. Everything
// the policy layer knows about a caller's identity — whether it can
// be trusted, whether it is root, whether it is this process itself
// — ultimately comes from here. If peerCred returns wrong data,
// policy makes wrong decisions. If it returns nothing when it should
// return something, policy becomes more restrictive, which is safe.
// If it returned forged data, policy could be bypassed — but
// SO_PEERCRED cannot be forged, which is why we use it.
package socket

import (
	"net"
	"syscall"

	"getmygeo/internal/logging"
	"getmygeo/internal/protocol/wireframe"
)

// peerCred extracts the credentials of the process on the other end
// of a unix socket connection.
//
// # Mechanism
//
// On Linux, a unix socket carries SO_PEERCRED — a kernel-maintained
// snapshot of the peer's credentials. The snapshot is taken by the
// kernel when the peer calls connect(), and it cannot be changed or
// spoofed by the peer afterwards. Retrieving it via getsockopt is a
// read-only operation that returns exactly what the kernel recorded.
//
// This is the only peer-identification mechanism in the transport
// that is immune to client-side forgery. Anything that travels in
// the request body — the CallerMeta fields, any tag, any payload —
// is a claim, not an identity. SO_PEERCRED is the difference between
// "the client says it is root" and "the kernel testifies that the
// process holding this file descriptor was root at connect time."
//
// # What it gives
//
//   - UID, GID: real (not effective) ids of the peer process at
//     connect time. UID=0 is root on a standard Linux system.
//   - PID: process id of the peer at connect time.
//
// # What it does not give
//
//   - Authentication. Knowing that the peer runs as uid=1000 does
//     not say which human is behind it. That is the policy layer's
//     problem, and outside the transport's reach.
//
//   - Session. rpcd runs our shim as a child process with a fixed
//     uid (usually root). Every rpcd-originated call arrives with
//     the same credentials, no matter which LuCI user triggered it.
//     This is why Caller.Identity is always empty in the transport:
//     there is no transport-level signal for user identity.
//
//   - Stability across PID reuse. The snapshot is fixed at connect
//     time. If the peer process exits and its PID is reused by an
//     unrelated process, our snapshot still refers to the original
//     peer. This is what we want: we identify the process that
//     connected, not whatever currently holds the same number.
//
// # UID=0 ambiguity
//
// A zero UID in the returned PeerInfo means one of two things:
//
//   - PeerInfo.Available is true and UID is zero: the peer really
//     is root.
//   - PeerInfo.Available is false: no credentials were obtained,
//     and every field must be treated as meaningless. On Linux this
//     happens if the connection is not actually a unix socket, or
//     if the kernel refuses the getsockopt call.
//
// The Available flag exists precisely to keep these two cases apart.
// A policy that treats "UID == 0" as root must check Available
// first, or it will grant root privileges to callers it knows
// nothing about.
//
// # Failure handling
//
// Every failure path returns PeerInfo{Available: false} — the zero
// value — after logging at Warn level. Returning an empty PeerInfo
// is the safe default: the policy sees a caller with no credentials
// and can refuse accordingly. We never synthesise credentials; if
// the kernel did not testify, we do not invent a testimony.
//
// The only case that is not logged is a non-unix connection. That
// would only arise from a bug in the transport layer — passing a
// TCP or pipe conn to a function documented for unix sockets — and
// the Debug entry is enough to notice it during development.
func peerCred(conn net.Conn) wireframe.PeerInfo {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		logging.L.Debug("socket: peercred on non-unix connection",
			"type", typeName(conn),
		)
		return wireframe.PeerInfo{}
	}

	// SyscallConn exposes the underlying file descriptor. The
	// returned RawConn guarantees that any fd passed to Control
	// remains valid for the duration of the callback, and only for
	// that duration. This is the sanctioned way to reach the fd
	// without racing with the runtime's netpoller.
	raw, err := unixConn.SyscallConn()
	if err != nil {
		logging.L.Warn("socket: cannot access raw connection",
			"err", err,
		)
		return wireframe.PeerInfo{}
	}

	var (
		cred    *syscall.Ucred
		sockErr error
	)
	ctrlErr := raw.Control(func(fd uintptr) {
		cred, sockErr = syscall.GetsockoptUcred(
			int(fd),
			syscall.SOL_SOCKET,
			syscall.SO_PEERCRED,
		)
	})
	if ctrlErr != nil {
		logging.L.Warn("socket: raw.Control failed",
			"err", ctrlErr,
		)
		return wireframe.PeerInfo{}
	}
	if sockErr != nil {
		logging.L.Warn("socket: getsockopt SO_PEERCRED failed",
			"err", sockErr,
		)
		return wireframe.PeerInfo{}
	}
	if cred == nil {
		// Cannot happen on a successful getsockopt, but defending
		// against it costs nothing and turns a nil-pointer crash
		// into a quiet "no credentials".
		logging.L.Warn("socket: SO_PEERCRED returned nil credentials")
		return wireframe.PeerInfo{}
	}

	// Ucred fields are int32. UID, GID, and PID are non-negative on
	// any sane Linux system; the cast to uint32 is safe. If the
	// kernel ever returned a negative value here, the cast would
	// produce a huge number, which would fail every policy check —
	// the safe direction.
	return wireframe.PeerInfo{
		Available: true,
		UID:       uint32(cred.Uid),
		GID:       uint32(cred.Gid),
		PID:       uint32(cred.Pid),
	}
}

// typeName returns a short string describing the concrete type of
// a net.Conn, for use in Debug logs.
//
// The reflect package would give a more precise name, but pulling
// it in for one debug line is not worth the binary size. The Go
// type switch covers every concrete net.Conn we expect to see in
// practice, and everything else falls through to "other".
func typeName(conn net.Conn) string {
	switch conn.(type) {
	case *net.TCPConn:
		return "tcp"
	case *net.UnixConn:
		return "unix"
	case *net.IPConn:
		return "ip"
	default:
		return "other"
	}
}