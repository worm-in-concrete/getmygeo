// Package group implements the group.* namespace: management
// of user-defined list groupings.
//
// A group is a named container of lists. It has no behaviour
// of its own — its only purpose is to let a UI put lists in
// different visual buckets. A list belongs to at most one
// group; a list that belongs to none appears under
// "Ungrouped" in any client that renders the grouping.
//
// The package operates on the same uci.Config the list module
// does. Both share the Mutate path: load, apply, encode,
// atomic-write, reload. The split is purely organizational:
// namespaces stay separate in the panel, code lives where
// the concepts do.
package group

// ─── group.all ──────────────────────────────────────────────────────────

type AllPayload struct{}

// ─── group.create ───────────────────────────────────────────────────────

type CreatePayload struct {
    Name string `json:"name" cli:"positional,required" help:"Group name"`
}

// ─── group.set ──────────────────────────────────────────────────────────

// SetPayload renames a group.
//
// Rename is the only mutating operation here. Membership is
// modified through list.set {group} — moving a list into or
// out of a group is a property of the list, not of the group.
// Keeping membership edits on the list side means the list
// module owns "which group am I in", and the group module only
// owns "what is my name".
type SetPayload struct {
    Name    string `json:"name" cli:"positional,required" help:"Current name"`
    NewName string `json:"new_name" cli:"--name,required" help:"New name"`
}

// ─── group.delete ───────────────────────────────────────────────────────

type DeletePayload struct {
    Name string `json:"name" cli:"positional,required" help:"Group name"`
}

// ─── responses ──────────────────────────────────────────────────────────

type AllResponse struct {
    Groups []GroupInfo `json:"groups"`
}

type CreateResponse struct {
    Group GroupInfo `json:"group"`
}

type SetResponse struct {
    Group GroupInfo `json:"group"`
}

type DeleteResponse struct {
    Deleted string `json:"deleted"`
}

// GroupInfo describes one group as seen by a handler.
type GroupInfo struct {
    Name string `json:"name"`

    // Members are the list names currently in this group, in
    // the order they were added. A client that renders a group
    // uses this to know which lists belong to it without
    // cross-referencing every ListInfo.
    Members []string `json:"members"`
}