// Package help implements the .help aspect: a single handler that
// every namespace can register to expose a help page for its own
// commands.
//
// The package is not a module. It does not register a namespace,
// does not wrap itself in app.Module, and does not appear in the
// module list. It is a library that other modules import when they
// want to expose help for their tags.
//
// A module declares support for help by registering a tag named
// "<namespace>.help" with Kind KindAspect and Aspects
// []string{"help"}. Once any module does this, the "help" suffix
// becomes available as a fallback for Lookup across the whole
// panel: a client that asks for "list.discord.help" is resolved
// to "list.help" without the intermediate namespace having to
// register its own handler.
package help

// Payload selects which entries to include in the response.
type Payload struct {
	// Tag limits the output to a single command. Empty returns
	// every command within the namespace the handler was
	// registered for.
	Tag string `json:"tag,omitempty"`
}

// Response is the reply from a .help handler.
type Response struct {
	// Namespace is the tag prefix the handler was bound to, or
	// empty for a panel-wide help handler.
	Namespace string `json:"namespace,omitempty"`

	// Entries is the list of commands with their help text,
	// sorted by tag.
	Entries []Entry `json:"entries"`
}

// Entry describes one command for help output.
type Entry struct {
	Tag  string `json:"tag"`
	Help string `json:"help"`

	// Kind is "action" or "aspect", so that a help renderer can
	// distinguish user-facing commands from namespace aspects
	// without a second lookup.
	Kind string `json:"kind,omitempty"`
}