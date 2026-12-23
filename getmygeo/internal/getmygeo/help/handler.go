package help

import (
	"context"
	"strings"

	"getmygeo/internal/logging"
	"getmygeo/internal/protocol/wireframe"
)

// Handler returns a wireframe handler that lists every command
// whose tag begins with prefix.
//
// A prefix of "" lists every command in the panel, which is what
// the top-level meta.help uses. A prefix of "list." lists only
// the list namespace, which is what list.help uses.
//
// If the payload carries a non-empty Tag, the handler narrows the
// result to that single command, ignoring the prefix. This lets a
// caller ask for help on one specific tag without having to know
// which namespace module owns it.
//
// The handler is safe for concurrent use: it only reads from the
// panel, which takes its own read lock.
func Handler(pnl *wireframe.Panel, prefix string) wireframe.Handler[Payload] {
	return func(ctx context.Context, caller wireframe.Caller, p Payload) wireframe.Response {
		all := pnl.Commands()

		var entries []Entry
		for _, cmd := range all {
			// A specific tag was requested: match on exact
			// equality, bypass the prefix filter. This covers
			// the case where a caller obtained a tag from
			// meta.methods and wants just its help line.
			if p.Tag != "" {
				if cmd.Tag != p.Tag {
					continue
				}
			} else if prefix != "" && !strings.HasPrefix(cmd.Tag, prefix) {
				continue
			}

			entries = append(entries, Entry{
				Tag:  cmd.Tag,
				Help: cmd.Help,
				Kind: kindName(cmd.Kind),
			})
		}

		logging.L.DebugContext(ctx, "help: listing",
			"namespace", prefix,
			"requested_tag", p.Tag,
			"count", len(entries),
		)

		return wireframe.NewData(Response{
			Namespace: prefix,
			Entries:   entries,
		})
	}
}

// kindName renders a wireframe.Kind as a short lowercase string
// for the response. The wireframe package's own String method
// produces the same names, but this indirection means a future
// change to Kind's representation does not ripple into every
// help response.
func kindName(k wireframe.Kind) string {
	switch k {
	case wireframe.KindAspect:
		return "aspect"
	case wireframe.KindAction:
		return "action"
	default:
		return ""
	}
}