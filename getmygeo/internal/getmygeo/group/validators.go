package group

import (
    "context"
    "fmt"

    "getmygeo/internal/getmygeo/app"
    "getmygeo/internal/protocol/wireframe"
    "getmygeo/internal/uci"
)

// RequireName rejects empty or malformed group names.
//
// Uses uci.ValidGroupName, the same rule the UCI section
// writer enforces: no dots, letters/digits/dash/underscore,
// length 1–64. The dot ban is not a style choice — a dot in a
// section name breaks uci get path addressing.
func RequireName[P any](extract func(P) string) wireframe.Validator[P] {
    return func(_ context.Context, _ wireframe.Caller, p P) error {
        name := extract(p)
        if name == "" {
            return fmt.Errorf("group name is required")
        }
        if !uci.ValidGroupName(name) {
            return fmt.Errorf("invalid group name %q", name)
        }
        return nil
    }
}

// RequireUnique rejects create when the name is already taken.
func RequireUnique(a *app.App) wireframe.Validator[CreatePayload] {
    return func(_ context.Context, _ wireframe.Caller, p CreatePayload) error {
        if a.HasGroup(p.Name) {
            return fmt.Errorf("group %q already exists", p.Name)
        }
        return nil
    }
}

// RequireExists rejects set and delete when the group is not
// in the configuration.
func RequireExists[P any](extract func(P) string, a *app.App) wireframe.Validator[P] {
    return func(_ context.Context, _ wireframe.Caller, p P) error {
        name := extract(p)
        if !a.HasGroup(name) {
            return fmt.Errorf("group %q not found", name)
        }
        return nil
    }
}

// RequireNewNameValid checks the rename target.
func RequireNewNameValid(_ context.Context, _ wireframe.Caller, p SetPayload) error {
    if p.NewName == "" {
        return fmt.Errorf("new_name is required")
    }
    if !uci.ValidGroupName(p.NewName) {
        return fmt.Errorf("invalid group name %q", p.NewName)
    }
    return nil
}

// RequireNewNameFree rejects a rename when the target name is
// already used by a different group.
func RequireNewNameFree(a *app.App) wireframe.Validator[SetPayload] {
    return func(_ context.Context, _ wireframe.Caller, p SetPayload) error {
        if p.NewName == p.Name {
            return nil
        }
        if a.HasGroup(p.NewName) {
            return fmt.Errorf("group %q already exists", p.NewName)
        }
        return nil
    }
}