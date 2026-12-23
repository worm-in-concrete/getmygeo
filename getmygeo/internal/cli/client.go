// Package socket implements the client side of the wireframe
// protocol over a unix domain socket.
//
// The client is used by two callers:
//
//   - the "call" mode of the getmygeo binary, for one-shot
//     commands typed at a terminal or invoked from a script;
//   - the "rpcd" mode, which translates an rpcd JSON-RPC request
//     into a socket call and writes the response to stdout.
//
// The client does not know any tags, any payload shapes, or any
// panel internals. It speaks the wireframe protocol and nothing
// else.
//
// DEPENDENCY NOTE: this file imports only wireframe and stdlib.
// It does not import logging — the caller has the context needed
// to decide whether a failure deserves a log entry.
package cli

import (
	"context"
	"fmt"
	"net"
	"time"

	"getmygeo/internal/protocol/wireframe"
)

const (
	// dialTimeout bounds how long Dial waits for the socket to
	// accept the connection. A local unix socket either accepts
	// immediately or is not there at all; a generous timeout only
	// delays the error report.
	dialTimeout = 2 * time.Second

	// defaultCallTimeout is used when Call is invoked with a
	// zero deadline.
	defaultCallTimeout = 30 * time.Second
)

// Client is a connection factory for a specific socket path.
//
// A Client holds no connection state: Call opens a fresh
// connection, exchanges one request and one response, and closes
// it. This matches the server, which closes the connection after
// every response.
//
// The zero value is not usable; construct with New.
type Client struct {
	path  string
	codec *wireframe.Codec
}

// New returns a client bound to the given socket path.
//
// codec may be nil, in which case wireframe.DefaultCodec() is used.
// The codec's MaxSize applies to both the request being sent and
// the response being read.
func New(path string, codec *wireframe.Codec) *Client {
	if codec == nil {
		codec = wireframe.DefaultCodec()
	}
	return &Client{path: path, codec: codec}
}

// Call sends req to the server and returns the response.
//
// The context bounds the entire exchange: dial, write, read. A
// context deadline overrides the default timeout.
//
// A network-level failure (dial refused, connection reset,
// truncated response) is returned as an error. A protocol-level
// failure — the server replied with OK: false — is not an error at
// this layer; the caller decides how to present it.
func (c *Client) Call(ctx context.Context, req wireframe.Request) (wireframe.Response, error) {
	deadline := time.Now().Add(defaultCallTimeout)
	if d, ok := ctx.Deadline(); ok {
		deadline = d
	}

	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "unix", c.path)
	if err != nil {
		return wireframe.Response{}, fmt.Errorf("dial %s: %w", c.path, err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(deadline); err != nil {
		return wireframe.Response{}, fmt.Errorf("set deadline: %w", err)
	}

	if err := c.codec.EncodeRequest(conn, req); err != nil {
		return wireframe.Response{}, fmt.Errorf("send request: %w", err)
	}

	resp, err := c.codec.DecodeResponse(conn)
	if err != nil {
		return wireframe.Response{}, fmt.Errorf("read response: %w", err)
	}
	return resp, nil
}