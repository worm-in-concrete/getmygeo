// Package redact turns sensitive values into short, deterministic
// hashes before they reach the log.
//
// The package lives next to logging but not inside it: logging owns
// format and transport, redact owns privacy policy. Mixing them
// would be wrong, because logging is universal (portable between
// projects) while the hashing policy is application-specific.
//
// The goal is to let session tokens, request payloads, and user
// identifiers appear in the log as stable short hashes that allow
// correlation across a single process run, without permitting the
// original value to be recovered.
//
// The salt is generated at process start and never persisted:
//
//   - hashes of the same session match within one daemon run,
//     so several calls can be correlated;
//   - after a restart, old hashes no longer match new ones — a
//     session cannot be recovered from an older log;
//   - an attacker reading the log cannot brute-force a token
//     without knowing the salt.
package redact

import (
    "crypto/rand"
    "crypto/sha256"
    "encoding/hex"
    "sync"
)

// hashLen is the length of the hex-encoded hash in characters.
// 16 hex characters = 64 bits, enough for correlation and small
// enough to keep the log compact. Collision probability over a few
// million records is on the order of 10^-9.
const hashLen = 16

var (
    saltMu sync.RWMutex
    salt   []byte
)

func init() {
    s := make([]byte, 32)
    if _, err := rand.Read(s); err != nil {
        // crypto/rand.Read does not fail in practice on Linux or
        // BSD. If it does, refusing to start is the right call:
        // silently hashing without salt would make every hash of
        // a known value (empty session, empty payload) predictable.
        panic("redact: cannot read random salt: " + err.Error())
    }
    salt = s
}

// SetSalt replaces the process salt. Intended for tests, where
// predictable hashes are more useful than random ones; production
// code does not need to call it — init installs the salt.
//
// The new slice is copied into a fresh allocation rather than
// reusing the existing array. In-place reuse (salt = append(salt[:0],
// s...)) would mutate the array that an in-flight hashBytes call may
// be holding through a slice header copied under the read lock. The
// race is invisible today because SetSalt is test-only, but it is
// exactly the bug a future runtime salt rotation would trigger
// under load.
func SetSalt(s []byte) {
    if len(s) == 0 {
        panic("redact: SetSalt with empty salt")
    }
    saltMu.Lock()
    defer saltMu.Unlock()
    salt = append([]byte(nil), s...)
}

// Session returns a short hash of a session identifier.
//
// An empty input yields an empty output. This matters for the log:
// the absence of a session (CLI invocation, internal call) must not
// look like "a session with a strange hash".
func Session(id string) string {
    return hashString(id)
}

// Digest returns a short cryptographic fingerprint of arbitrary
// data: a request body, a response, a file's contents.
//
// The name describes the output, not the input: the caller sees a
// hash, not the original data. This permits
// payload_digest=redact.Digest(req.Payload) without the word
// "payload" appearing twice in the same line.
//
// An empty slice yields an empty string. Absent data and
// zero-length data are different, and the log should show the
// difference.
//
// Accepts []byte rather than string because a wireframe payload is
// a json.RawMessage; converting to string only for the hash would
// add an allocation on every call.
func Digest(data []byte) string {
    if len(data) == 0 {
        return ""
    }
    return hashBytes(data)
}

// User returns a short hash of a user identifier.
//
// Separate from Session and Digest so that a future policy change —
// for example, a stronger hash for user names — is visible in one
// place and only one.
func User(name string) string {
    return hashString(name)
}

// ─────────────────────────────────────────────────────────────────────────
//  Internal helpers
// ─────────────────────────────────────────────────────────────────────────

func hashString(s string) string {
    if s == "" {
        return ""
    }
    return hashBytes([]byte(s))
}

func hashBytes(data []byte) string {
    saltMu.RLock()
    s := salt
    saltMu.RUnlock()

    h := sha256.New()
    h.Write(s)
    h.Write(data)

    var buf [hashLen / 2]byte
    hex.Encode(buf[:], h.Sum(nil)[:hashLen/2])
    return string(buf[:])
}