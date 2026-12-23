//go:build !linux

// Package socket implements the transport layer for a wireframe panel
// over a unix domain socket.
//
// peercred_other.go provides the fallback implementation of peerCred
// for platforms without SO_PEERCRED. It returns an empty PeerInfo,
// which the policy layer interprets as "no credentials available"
// and reacts to with the most restrictive rules.
//
// This file exists so the project compiles and runs on development
// hosts running Windows or macOS. On such platforms the socket
// transport is useful for local testing of the panel, the codec, and
// the request flow, but the policy layer cannot rely on peer
// credentials — every caller looks identical and unauthenticated.
//
// The daemon is not expected to run in production on these platforms.
// If it ever does, policy must be redesigned: on Windows there is no
// kernel-provided peer identity for unix sockets, and on macOS the
// equivalent (LOCAL_PEERCRED) carries no PID and caches credentials
// at connect time in a way that makes them weaker than Linux's
// SO_PEERCRED.
package socket

import (
	"net"

	"getmygeo/internal/protocol/wireframe"
)

// peerCred returns an empty PeerInfo on platforms without
// SO_PEERCRED.
//
// The returned value has Available=false, which is the contract
// with the policy layer: "no credentials were obtained; do not
// infer anything from the numeric fields." Policy code that
// requires a verified UID or PID must refuse calls without peer
// credentials, and that is exactly what this implementation
// produces.
//
// The conn parameter is accepted for signature compatibility and
// intentionally unused.
func peerCred(conn net.Conn) wireframe.PeerInfo {
	_ = conn
	return wireframe.PeerInfo{}
}