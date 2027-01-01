// Package meta implements the meta.* namespace: commands that
// describe the daemon itself and the command set it exposes.
//
// Every command in this package is read-only. Nothing here
// changes state, and nothing here touches the filesystem. The
// module is the natural place to look first when inspecting a
// running daemon, and the natural place to look last when
// debugging why a command is not working — meta.methods answers
// exactly that question.
package meta

// ─── meta.version ────────────────────────────────────────────────────────

// VersionPayload is empty.
type VersionPayload struct{}

// VersionResponse reports build and platform information.
type VersionResponse struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	Date      string `json:"date"`
	Go        string `json:"go"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	RepoURL   string `json:"repo_url,omitempty"`
	IssuesURL string `json:"issues_url,omitempty"`
}

// ─── meta.check_update ───────────────────────────────────────────────────

// CheckUpdatePayload configures the GitHub Releases check.
type CheckUpdatePayload struct {
	Force bool `json:"force,omitempty" help:"Bypass the 10-minute in-memory cache"`
}

// CheckUpdateResponse reports whether a newer release is available.
type CheckUpdateResponse struct {
	Current         string `json:"current"`
	Latest          string `json:"latest,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	IsPrerelease    bool   `json:"is_prerelease,omitempty"`
	IsDev           bool   `json:"is_dev,omitempty"`
	NoReleases      bool   `json:"no_releases,omitempty"`
	ReleaseURL      string `json:"release_url,omitempty"`
	PublishedAt     string `json:"published_at,omitempty"`
	RepoURL         string `json:"repo_url"`
	IssuesURL       string `json:"issues_url"`
	CheckedAt       int64  `json:"checked_at"`
	Cached          bool   `json:"cached,omitempty"`
}

// ─── meta.methods ────────────────────────────────────────────────────────

// MethodsPayload is empty.
type MethodsPayload struct{}

// MethodsResponse lists every registered command.
type MethodsResponse struct {
	Methods []MethodInfo `json:"methods"`
}

// MethodInfo describes one command.
type MethodInfo struct {
	Tag     string   `json:"tag"`
	Help    string   `json:"help"`
	Kind    string   `json:"kind"`
	Aspects []string `json:"aspects,omitempty"`
}

// ─── meta.help ───────────────────────────────────────────────────────────

// HelpPayload is empty. The response carries the full catalogue.
type HelpPayload struct{}

// ─── meta.schema ─────────────────────────────────────────────────────────

// SchemaPayload names the command whose payload description is
// requested.
//
// Tag is required. There is no "list all tags" mode: meta.methods
// already answers that question, and duplicating the tag list here
// would give two sources for the same fact. A client that wants to
// know what the panel offers calls meta.methods; a client that
// wants to know how to fill a payload for one of those tags calls
// meta.schema.
type SchemaPayload struct {
	// Tag is the full command tag: "list.update", "meta.version",
	// "event.wait". It must match a registered command exactly —
	// aspect fallback is not applied here. Asking for the schema
	// of "list.discord.help" when only "list.help" exists would be
	// a client mistake, not a request to resolve.
	Tag string `json:"tag" cli:"--tag,required" help:"Command tag"`
}

// SchemaResponse describes the payload of one command.
//
// The response never mixes modes: Tag is always the tag that was
// asked about, Payload is always the (possibly empty) list of its
// fields. A caller that got ok:true can rely on both being present.
type SchemaResponse struct {
	// Tag is the command tag the schema describes. It echoes the
	// request so that a client which dispatched several schema
	// requests can match responses back without relying on
	// ordering.
	Tag string `json:"tag"`

	// Payload is the command's payload fields, in declaration
	// order. An empty slice means the command takes no arguments —
	// this is not an error, and it is distinct from an unknown
	// tag, which produces ok:false instead.
	Payload []SchemaField `json:"payload"`
}

// SchemaField is one field of a command's payload, as seen by a
// client that wants to build a form, a validator, or a wire codec.
//
// This is a stripped-down view of wireframe.FieldSpec. Fields that
// exist only to drive the CLI — the flag spelling (CLIName), the
// positional marker, the skip-from-CLI flag — are omitted: they
// describe how a human types the argument, not what the argument
// is. A wire-level client needs the latter.
type SchemaField struct {
	// Name is the Go field name. Present for debugging and for
	// matching errors back to the source; a wire client that does
	// not care about internals can ignore it.
	Name string `json:"name"`

	// JSON is the key used on the wire. This is what a client must
	// put into the payload object.
	JSON string `json:"json"`

	// Type is a coarse label: "string", "int", "bool", "uint",
	// "float", "string_list", "slice", "map", "object". It is not
	// a full Go type — it is a hint for picking a parser or a form
	// widget. A custom type whose underlying kind is string
	// reports "string".
	Type string `json:"type"`

	// Required marks fields that must be present in the payload.
	// This is the same requirement the server enforces with its
	// validators; a client can use it to refuse obviously
	// incomplete requests before sending them.
	Required bool `json:"required"`

	// Help is the one-line description from the `help` struct tag.
	// Empty when the author did not provide one.
	Help string `json:"help,omitempty"`
}

// ─── meta.manifest ───────────────────────────────────────────────────────

// ManifestPayload is empty.
//
// The manifest is unconditional: it describes every command the
// panel carries. There is no filter argument, because filtering
// is a policy decision, and policy belongs to the caller. The
// rpcd layer applies ACL; the CLI applies its own rules; this
// method reports what exists.
type ManifestPayload struct{}

// ManifestResponse is the complete machine-readable description
// of the panel.
//
// meta.methods answers "what commands are there" for a human
// reading a terminal. meta.schema answers "what does this one
// payload look like" for a client that already knows which tag it
// wants. meta.manifest answers both at once, for a client that
// needs the full picture in a single request — an rpcd layer that
// has to publish every method before any call arrives.
//
// The three overlap deliberately. Each has one consumer and one
// mode; merging them would force every caller to parse a shape
// built for someone else.
type ManifestResponse struct {
	// Commands is every registered command, sorted by tag.
	//
	// Aspect commands (Kind == "aspect") are included: they are
	// callable and have payloads, and a client that wants to hide
	// them can filter on Kind. Hiding them here would make the
	// manifest a lie about what the panel exposes.
	Commands []ManifestCommand `json:"commands"`
}

// ManifestCommand is one command's full description.
//
// It carries everything meta.schema returns for a single tag,
// plus the tag's own metadata. A consumer that only needs payload
// fields reads Payload and ignores the rest; a consumer that
// generates documentation reads everything.
type ManifestCommand struct {
	// Tag is the full command tag: "list.update", "meta.version".
	Tag string `json:"tag"`

	// Help is the one-line description. Empty when the author
	// did not provide one.
	Help string `json:"help,omitempty"`

	// Kind is "action" or "aspect". Matches the strings used by
	// meta.methods and help responses, so a client that already
	// parses those does not need a second mapping.
	Kind string `json:"kind"`

	// Aspects lists the suffix names this command declares. Only
	// meaningful for Kind == "aspect"; empty otherwise.
	Aspects []string `json:"aspects,omitempty"`

	// Payload is the command's payload fields, in declaration
	// order. An empty slice means the command takes no arguments.
	Payload []SchemaField `json:"payload"`
}
