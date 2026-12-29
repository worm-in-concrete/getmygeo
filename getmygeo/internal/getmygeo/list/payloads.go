// Package list implements the list.* namespace: enumeration of
// configured lists, per-list inspection, aggregated status, and
// CRUD operations.
//
// Read commands (all, get, status, inspect) do not modify state.
// Write commands (update, update_all, set, create, delete) go
// through the orchestrator or through the UCI writer.
//
// The module reads the current configuration through app.App and,
// when a response benefits from on-disk metadata, augments it
// through the same App. Nothing in this package touches the
// filesystem directly.
package list

import (
	"getmygeo/internal/converters/search"
	"getmygeo/internal/getmygeo/app"
)

// ─── list.all ────────────────────────────────────────────────────────────

// ListAllPayload selects which lists appear in the response.
//
// All fields are optional. An empty payload returns every
// configured list with its on-disk metadata attached where the
// target file exists.
type ListAllPayload struct {
	// Filter narrows the result to a subset of the configured
	// lists. Empty or "all" returns everything.
	//
	//	"enabled"   — enabled only
	//	"disabled"  — disabled only
	//	"active"    — target file exists
	//	"inactive"  — target file missing
	Filter string `json:"filter,omitempty" cli:"--filter" help:"enabled|disabled|active|inactive"`

	// Name restricts the result to one list, by exact name. When
	// set, Filter is still applied on top: an enabled-only filter
	// and a specific name return that list only if it is enabled.
	Name string `json:"name,omitempty" cli:"--name" help:"Only this list"`
}

// ListAllResponse is the reply for list.all.
type ListAllResponse struct {
	Lists []app.ListInfo `json:"lists"`
}

// ─── list.get ────────────────────────────────────────────────────────────

// ListGetPayload asks for one list by name.
//
// Unlike list.all with --name, a missing list here is an error
// rather than an empty result. The two commands serve different
// purposes: list.all is a query ("show me what matches"), list.get
// is a lookup ("show me this one").
type ListGetPayload struct {
	Name string `json:"name" cli:"positional,required" help:"List name"`
}

// ListGetResponse is the reply for list.get.
type ListGetResponse struct {
	List app.ListInfo `json:"list"`
}

// ─── list.status ─────────────────────────────────────────────────────────

// ListStatusPayload is empty.
type ListStatusPayload struct{}

// ListStatusResponse summarises the state of the configuration as
// a whole.
type ListStatusResponse struct {
	Total    int `json:"total"`
	Enabled  int `json:"enabled"`
	Disabled int `json:"disabled"`

	// FilesPresent counts lists whose target file exists on disk.
	FilesPresent int `json:"files_present"`
	FilesMissing int `json:"files_missing"`

	// LatestMtime is the timestamp of the most recently modified
	// target file on disk, or zero if none exist. Reported in Unix
	// seconds, matching the rest of the protocol.
	LatestMtime int64 `json:"latest_mtime,omitempty"`

	// LatestUpdated is the latest last_updated timestamp recorded in
	// state.json across configured lists (Unix seconds), or zero.
	LatestUpdated int64 `json:"latest_updated,omitempty"`
}

// ─── list.inspect ────────────────────────────────────────────────────────

// InspectPayload asks to decode a compiled file and enumerate the
// tags it contains.
type InspectPayload struct {
	Name string `json:"name" cli:"positional,required" help:"List name"`
}

// InspectSection summarizes one unique section tag in a compiled .dat file.
type InspectSection struct {
	Tag    string `json:"tag"`
	Count  int    `json:"count"`
	Length int64  `json:"length"`
}

// InspectResponse is the reply for list.inspect.
type InspectResponse struct {
	Name       string           `json:"name"`
	Format     string           `json:"format,omitempty"`
	SourceSize int64            `json:"source_size,omitempty"`
	Sections   []InspectSection `json:"sections,omitempty"`
	Tags       []string         `json:"tags"`
}

// InspectTagPayload requests a bounded rule preview for one tag inside a .dat list.
type InspectTagPayload struct {
	Name  string `json:"name" cli:"positional,required" help:"List name"`
	Tag   string `json:"tag" cli:"positional,required" help:"Section tag name"`
	Limit int    `json:"limit,omitempty" cli:"--limit" help:"Maximum rule lines to return (default 200, max 500)"`
}

// InspectTagResponse returns a bounded preview of rules inside one .dat section.
type InspectTagResponse struct {
	Name      string   `json:"name"`
	Tag       string   `json:"tag"`
	Total     int      `json:"total"`
	Lines     []string `json:"lines"`
	Truncated bool     `json:"truncated"`
}

// SearchPayload searches rules across one list or all compiled lists on disk.
type SearchPayload struct {
	Query string `json:"query" cli:"positional,required" help:"Domain, IP, CIDR, substring, or regex to find"`
	Name  string `json:"name,omitempty" cli:"--name" help:"Restrict search to a single list (empty searches all)"`
	Mode  string `json:"mode,omitempty" cli:"--mode" help:"Match mode: auto | substring | exact | regex"`
	Limit int    `json:"limit,omitempty" cli:"--limit" help:"Maximum matches to return (default 100, max 500)"`
}

// SearchResponse returns matching rules from list.search.
type SearchResponse struct {
	Query     string         `json:"query"`
	Mode      string         `json:"mode"`
	Searched  int            `json:"searched"`
	Skipped   int            `json:"skipped"`
	Truncated bool           `json:"truncated"`
	Matches   []search.Match `json:"matches"`
}

// ─── list.update ─────────────────────────────────────────────────────────

// UpdatePayload requests an update of one list.
//
// The list name is accepted both positionally and as a flag:
//
//	list.update discord
//	list.update --name discord
//
// The positional form is convenient at a terminal and in shell
// scripts; the flag form is what a generated client or a form
// sends. Both spellings write the same JSON field, so a line that
// provides both has the last one win.
type UpdatePayload struct {
	Name  string `json:"name" cli:"--name,positional,required" help:"List name"`
	Force bool   `json:"force,omitempty" cli:"--force" help:"Bypass HTTP cache and conditional checks (never bypasses sandbox)"`
}

// UpdateResponse reports whether the request was queued.
//
// Status is "started" when the orchestrator accepted the request,
// or "already_running" when the same list was already being
// updated. Both values are successful responses; a UI may treat
// them differently, but the operation succeeded either way.
type UpdateResponse struct {
	Status string `json:"status"`
}

// ─── list.update_all ─────────────────────────────────────────────────────

// UpdateAllPayload holds optional flags for bulk updates.
type UpdateAllPayload struct {
	Force bool `json:"force,omitempty" cli:"--force" help:"Bypass HTTP cache and conditional checks (never bypasses sandbox)"`
}

// UpdateAllResponse reports how many updates were queued and how
// many were skipped because they were already running.
type UpdateAllResponse struct {
	Started int `json:"started"`
	Skipped int `json:"skipped"`
}

// ─── list.set / list.create ──────────────────────────────────────────────

// SetPayload is the full description of a list.
//
// The same type serves list.set and list.create. The only
// difference between them is the tag: create requires the name to
// be free, set requires it to be taken. Every other field, every
// validator, and the whole write path are shared, because the
// form the client fills in is identical.
//
// The client always sends every field. An empty value means
// "not set / clear" — the server interprets it that way, and this
// is why the type has no pointer fields and no tri-state logic.
// A boolean enabled is always either true or false; the form
// sends what the toggle shows.
//
// Group is a special case. An empty string means "not in any
// group", a non-empty one means membership in the named group.
// The membership itself lives in Group.Members, not in the
// database section — but the client does not need to know that.
type SetPayload struct {
	Name string `json:"name" cli:"positional,required" help:"List name"`

	Enabled  bool   `json:"enabled"`
	Type     string `json:"type"`
	URL      string `json:"url"`
	Path     string `json:"path,omitempty"`
	Tag      string `json:"tag,omitempty"`
	Interval int    `json:"interval,omitempty"`
	OutType  string `json:"output_type"`
	Timezone string `json:"timezone,omitempty"`
	At       string `json:"at,omitempty"`
	Group    string `json:"group,omitempty"`

	// Optional Phase 2-4 fields. When omitted (nil), list.set preserves
	// the existing values in UCI for backward compatibility with older
	// clients. Non-nil values explicitly set or clear the option.
	Proxy         *string   `json:"proxy,omitempty"`
	UserAgent     *string   `json:"user_agent,omitempty"`
	Headers       *[]string `json:"headers,omitempty"`
	Sources       *[]string `json:"sources,omitempty"`
	SelectTag     *string   `json:"select_tag,omitempty"`
	AttrFilter    *[]string `json:"attr_filter,omitempty"`
	Include       *[]string `json:"include,omitempty"`
	Exclude       *[]string `json:"exclude,omitempty"`
	Aggregate     *bool     `json:"aggregate,omitempty"`
	SplitMode     *string   `json:"split_mode,omitempty"`
	FormatVersion *int      `json:"format_version,omitempty"`
	FormatTarget  *string   `json:"format_target,omitempty"`
}

// SetResponse returns the state of the list after the operation.
//
// The same shape list.all uses for a single entry, so a client
// that already renders ListInfo can update a tile in place
// without a second request.
type SetResponse struct {
	List         app.ListInfo `json:"list"`
	UpdateStatus string       `json:"update_status,omitempty"`
}

// ─── list.delete ─────────────────────────────────────────────────────────

// DeletePayload names the list to delete.
type DeletePayload struct {
	Name string `json:"name" cli:"positional,required" help:"List name"`
}

// DeleteResponse confirms the deletion.
//
// Deleted echoes the name so a client that dispatched several
// delete requests can match responses back without relying on
// ordering.
type DeleteResponse struct {
	Deleted string `json:"deleted"`
}
