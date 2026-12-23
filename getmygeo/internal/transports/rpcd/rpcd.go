// Package rpcd implements the executable-plugin protocol used by
// OpenWrt's rpcd to expose ubus methods backed by an external
// process.
//
// rpcd invokes a plugin twice over its lifetime:
//
//   - with the argument "list", to learn which methods it offers;
//   - with the arguments "call <method>", once per invocation,
//     with the arguments as JSON on stdin.
//
// The plugin prints its answer as JSON on stdout and exits. rpcd
// reads that JSON and returns it to the ubus caller.
//
// This package is a pure courier. It knows the rpcd wire shape,
// and it knows how to reach the daemon's unix socket. It does not
// know what any tag does, does not filter, and does not consult
// ACL — access control is rpcd's business and is expressed in
// /usr/share/rpcd/acl.d/, not here.
//
// # Exit codes
//
// The exit code tells rpcd whether a valid answer was produced.
// It is not a channel for reporting the daemon's opinion:
//
//	0  a well-formed JSON answer was written to stdout, whether
//	   it says {"ok": true} or {"ok": false};
//	1  the plugin was invoked incorrectly (bad argv, malformed
//	   stdin) — a bug in rpcd's own invocation or in the caller;
//	2  the daemon could not be reached on its socket;
//	3  the answer could not be produced (manifest decode failed,
//	   response encode failed) — an internal error.
//
// Codes 2 and 3 mean rpcd returns a ubus error to the client.
// Code 0 means rpcd returns whatever JSON the plugin wrote,
// including an error response from the daemon.
package rpcd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"
	"strings"

	"getmygeo/internal/cli"
	"getmygeo/internal/logging"
	"getmygeo/internal/protocol/wireframe"
)

const (
	// listTimeout bounds the meta.manifest round trip. It is short
	// because the daemon answers from memory: the manifest is
	// built from the panel's command table, no I/O involved. A
	// generous timeout would only delay the error report when the
	// daemon is down.
	listTimeout = 5 * time.Second

	// callTimeout bounds one call. It must stay below rpcd's own
	// exec timeout (30 seconds by default) so that the plugin
	// returns a proper JSON error before rpcd kills it. A killed
	// process produces a broken ubus answer, which is worse than
	// a slow one.
	//
	// The largest legitimate call is event.wait, whose maximum
	// poll duration is 25 seconds (app.MaxPollTimeout). Two
	// seconds of margin covers the rest of the round trip.
	callTimeout = 27 * time.Second
)

// Serve handles one rpcd invocation and returns the process exit
// code.
//
// args is what followed "getmygeo rpcd" on the command line: the
// subcommand and, for a call, the method name. The caller (main)
// has already resolved the socket path; this function does not
// parse flags.
func Serve(socketPath string, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "rpcd: usage: getmygeo rpcd list|call <method>")
		return 1
	}

	switch args[0] {
	case "list":
		return listMethods(socketPath)
	case "call":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "rpcd: call requires a method name")
			return 1
		}
		return callMethod(socketPath, args[1])
	default:
		fmt.Fprintf(os.Stderr, "rpcd: unknown subcommand %q\n", args[0])
		return 1
	}
}

// listMethods asks the daemon for its manifest and prints the rpcd
// method table on stdout.
//
// The daemon is asked, not the local panel, because the manifest
// must reflect what is actually running. A locally-built panel
// would answer for whatever version this binary was compiled with,
// which may differ from the daemon's if the two were deployed
// apart — a real possibility during upgrades.
//
// When the daemon is unreachable, rpcd gets no methods and its
// ubus object is empty. That is the correct behaviour: if the
// service is down, its methods should not appear to exist.
func listMethods(socketPath string) int {
	ctx, cancel := context.WithTimeout(context.Background(), listTimeout)
	defer cancel()

	resp, err := cli.New(socketPath, nil).Call(ctx, wireframe.Request{
		Tag: "meta.manifest",
	})
	if err != nil {
		logging.L.Error("rpcd: cannot reach daemon",
			"socket", socketPath,
			"err", err,
		)
		return 2
	}
	if !resp.OK {
		logging.L.Error("rpcd: manifest rejected",
			"error", resp.Error,
		)
		return 3
	}

	// The manifest shape mirrors meta.ManifestResponse. It is
	// redeclared here rather than imported from the meta package
	// because the transport must not depend on a handler module:
	// the daemon is the only authority on what a manifest looks
	// like, and the transport only reads the fields it needs.
	var manifest struct {
		Commands []struct {
			Tag     string `json:"tag"`
			Payload []struct {
				JSON string `json:"json"`
				Type string `json:"type"`
			} `json:"payload"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(resp.Data, &manifest); err != nil {
		logging.L.Error("rpcd: manifest decode failed", "err", err)
		return 3
	}

	// rpcd's list format: a JSON object whose keys are method
	// names and whose values are objects of argument-name →
	// argument-type. Commands with no arguments get an empty
	// object, not a missing key.
	out := make(map[string]map[string]string, len(manifest.Commands))
	for _, cmd := range manifest.Commands {
		args := make(map[string]string, len(cmd.Payload))
		for _, f := range cmd.Payload {
			args[f.JSON] = toRpcdType(f.Type)
		}
		out[cmd.Tag] = args
	}

	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		logging.L.Error("rpcd: encode failed", "err", err)
		return 3
	}

	logging.L.Debug("rpcd: listed methods", "count", len(out))
	return 0
}

// callMethod performs one ubus call.
//
// The arguments arrive on stdin as a JSON object — rpcd does not
// wrap them, does not add a tag, and does not pass anything else.
// This function prepends the tag, hands the whole thing to the
// daemon over the socket, and prints the daemon's response
// verbatim.
//
// The daemon's own verdict — OK or not — is part of the response
// body. It is printed as-is and does not affect the exit code: a
// business rejection is a successful call from rpcd's point of
// view. Only a failure to produce an answer at all justifies a
// non-zero exit.
func callMethod(socketPath, method string) int {
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		logging.L.Error("rpcd: read stdin failed", "err", err)
		return 1
	}

	// An empty stdin is legal: rpcd sends nothing for a call with
	// no arguments. A caller that wants to be explicit may send
	// "{}"; both are normalised to an empty payload here.
	var args map[string]any
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, &args); err != nil {
			logging.L.Error("rpcd: stdin parse failed",
				"method", method, "err", err)
			return 1
		}
	}
	if args == nil {
		args = make(map[string]any)
	}

	// LuCI passes its session identifier as ubus_rpc_session in
	// the JSON-RPC call. The daemon knows nothing of ubus, and
	// wants a uint64 to key its poll cursor. Translate here, at
	// the transport boundary, so the daemon sees only the shape
	// it already understands.
	//
	// A non-string value is passed through unchanged: the client
	// may already have sent a number, and it is not this layer's
	// place to second-guess.
	if v, ok := args["session_id"]; ok {
		if s, isString := v.(string); isString {
			args["session_id"] = hashSessionID(s)
		}
	}

	payload, err := json.Marshal(args)
	if err != nil {
		logging.L.Error("rpcd: payload marshal failed",
			"method", method, "err", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()

	resp, err := cli.New(socketPath, nil).Call(ctx, wireframe.Request{
		Tag:     method,
		Payload: payload,
	})
	if err != nil {
		logging.L.Error("rpcd: transport failed",
			"method", method, "err", err)
		return 2
	}

	if err := json.NewEncoder(os.Stdout).Encode(resp); err != nil {
		logging.L.Error("rpcd: encode failed",
			"method", method, "err", err)
		return 3
	}

	logging.L.Debug("rpcd: call done",
		"method", method,
		"ok", resp.OK,
	)
	return 0
}

// hashSessionID maps a LuCI session identifier — a 32-character
// hex string, as returned by ubus_rpc_session — to the uint64 the
// daemon's store uses to track a poll cursor.
//
// FNV-1a, the same function the logging sampler uses. The choice
// is not cryptographic and does not need to be: the number's only
// job is to keep different clients' cursors apart in the ring.
// Two distinct sessions colliding on the same number would share
// a cursor, which is wrong but harmless — both would see the same
// stream of events.
//
// The mapping must be stable across process restarts, because
// rpcd spawns a fresh plugin for every call: the same session must
// reach the same number each time. FNV-1a has no seed and no
// per-process state, so this holds by construction.
func hashSessionID(s string) uint64 {
	const (
		offset uint64 = 14695981039346656037
		prime  uint64 = 1099511628211
	)
	h := offset
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime
	}
	return h
}

// toRpcdType maps a wireframe FieldSpec type label to the type
// name rpcd expects in a method signature.
//
// rpcd publishes a small set: string, integer, boolean, array,
// object, table. The mapping is not one-to-one — wireframe
// distinguishes int from uint, float from int, slice from list —
// because the CLI parser cares about those differences and rpcd
// does not. Anything not obviously mappable falls through to
// "table", the least committed of rpcd's types: it promises a
// JSON value and no shape.
func toRpcdType(wireframeType string) string {
	switch strings.ToLower(wireframeType) {
	case "string":
		return "String"
	case "int", "uint", "int64", "uint64":
		return "Integer"
	case "bool", "boolean":
		return "Boolean"
	case "string_list", "int_list", "array":
		return "Array"
	case "object", "map":
		return "Object"
	default:
		return "Table"
	}
}