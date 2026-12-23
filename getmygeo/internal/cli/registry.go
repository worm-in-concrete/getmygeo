// Package cli implements the command-line front-end for the daemon.
//
// The CLI is built dynamically from a wireframe panel: every tag
// registered in the panel becomes a command-line subcommand, with
// its arguments derived from the command's payload description.
// Adding a command to a module on the server side makes it
// available on the client side without any code change here.
//
// Two pieces live in this package:
//
//   - the low-level socket client (client.go), which speaks the
//     wireframe protocol over a unix socket;
//
//   - the registry (this file and its siblings), which turns argv
//     into a wireframe request and dispatches it through the
//     client.
//
// Neither piece knows what any specific command does. Both operate
// purely on the metadata that the panel exposes.
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"getmygeo/internal/protocol/wireframe"
)

// CallFunc is the transport-level call the registry uses to reach
// the daemon. Decoupling the registry from the concrete client
// lets tests substitute a fake, and would let a future HTTP
// transport reuse the same command-parsing and dispatch code.
type CallFunc func(ctx context.Context, req wireframe.Request) (wireframe.Response, error)

// Command is one CLI-visible command.
//
// The parser and the usage string are built once, at registry
// construction, from the command's Payload description. After
// that, invocation is a matter of calling parse and marshalling
// the result — no reflection, no per-invocation rebuilding.
type Command struct {
	Info  wireframe.CommandInfo
	parse func([]string) (json.RawMessage, error)
	usage string
}

// Registry is a CLI-side view of a panel.
//
// The map is built once from pnl.Commands() and never mutates.
// Aspect fallback, matching the server's Lookup, is applied at
// dispatch time so that "list.discord.help" resolves to
// "list.help" exactly as it does on the server.
type Registry struct {
	commands map[string]*Command
	aspects  map[string]struct{}
}

// Build constructs a Registry from a panel.
//
// The panel is typically assembled in the CLI process from the
// same modules the daemon uses. Handlers are never invoked here —
// they run on the daemon side — so the App dependencies that
// modules capture during registration are irrelevant in this
// process. What matters is the metadata: tags, help strings,
// payload fields, aspect declarations.
func Build(pnl *wireframe.Panel) *Registry {
	r := &Registry{
		commands: make(map[string]*Command),
		aspects:  make(map[string]struct{}),
	}
	for _, ci := range pnl.Commands() {
		r.commands[ci.Tag] = &Command{
			Info:  ci,
			parse: buildParser(ci),
			usage: buildUsage(ci),
		}
	}
	for _, a := range pnl.Aspects() {
		r.aspects[a] = struct{}{}
	}
	return r
}

// Lookup resolves a tag to its command, applying aspect fallback
// when an exact match does not exist.
//
// The fallback rule mirrors the one in wireframe.Panel.Lookup:
// exact match wins; otherwise the last segment of the tag is
// checked against the registered aspect set, and the namespace is
// walked upward until a matching command is found.
//
// The two implementations must stay in sync — a tag that resolves
// on the server but not in the client, or vice versa, would give
// confusing behaviour where the CLI rejects a command the daemon
// would have accepted.
func (r *Registry) Lookup(tag string) (*Command, bool) {
	if cmd, ok := r.commands[tag]; ok {
		return cmd, true
	}
	dot := strings.LastIndex(tag, ".")
	if dot < 0 {
		return nil, false
	}
	aspect := tag[dot+1:]
	if _, ok := r.aspects[aspect]; !ok {
		return nil, false
	}
	base := tag[:dot]
	for {
		candidate := base + "." + aspect
		if cmd, ok := r.commands[candidate]; ok {
			return cmd, true
		}
		dot = strings.LastIndex(base, ".")
		if dot < 0 {
			return nil, false
		}
		base = base[:dot]
	}
}

// Tags returns the sorted list of registered command tags.
//
// Intended for tooling that wants to enumerate the CLI surface,
// not for the normal dispatch path.
func (r *Registry) Tags() []string {
	out := make([]string, 0, len(r.commands))
	for tag := range r.commands {
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}

// Run executes one CLI invocation and returns an exit code.
//
// The tag is argv[0]. Everything after it is parsed by the
// command's own parser, which was built from the command's payload
// description at registry time. The parsed bytes go into a
// wireframe.Request, which is handed to call. The response is
// printed as indented JSON.
//
// Exit codes:
//
//	0  success, or --help was requested
//	1  usage error (unknown command, bad arguments, missing required field)
//	2  transport error (could not reach the daemon)
//	3  protocol error (daemon replied OK: false)
func (r *Registry) Run(ctx context.Context, args []string, call CallFunc, out, errOut io.Writer) int {
	if len(args) == 0 {
		r.PrintUsage(errOut)
		return 1
	}
	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		r.PrintUsage(out)
		return 0
	}

	tag := args[0]
	cmd, ok := r.Lookup(tag)
	if !ok {
		fmt.Fprintf(errOut, "unknown command: %s\n\n", tag)
		r.PrintUsage(errOut)
		return 1
	}

	payload, err := cmd.parse(args[1:])
	if err != nil {
		if err == errHelpRequested {
			fmt.Fprint(out, cmd.usage)
			return 0
		}
		fmt.Fprintf(errOut, "%s: %v\n", tag, err)
		return 1
	}

	// The tag sent to the server is the one the user typed, not
	// the resolved one. This preserves the user's intent for the
	// daemon's own lookup — the daemon applies the same aspect
	// fallback as the CLI does here.
	req := wireframe.Request{Tag: tag, Payload: payload}
	resp, err := call(ctx, req)
	if err != nil {
		fmt.Fprintf(errOut, "%s: %v\n", tag, err)
		return 2
	}

	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(resp); err != nil {
		fmt.Fprintf(errOut, "%s: encode response: %v\n", tag, err)
		return 2
	}
	if !resp.OK {
		return 3
	}
	return 0
}