package group

import (
    "context"

    "getmygeo/internal/getmygeo/app"
    "getmygeo/internal/logging"
    "getmygeo/internal/protocol/wireframe"
    "getmygeo/internal/uci"
)

type Handlers struct {
    app *app.App
}

// all returns all configured groups with their member lists.
func (h *Handlers) all(
    ctx context.Context,
    _ wireframe.Caller,
    _ AllPayload,
) wireframe.Response {
    if err := ctx.Err(); err != nil {
        return wireframe.NewError(err)
    }

    src := h.app.Config.Groups()
    out := make([]GroupInfo, 0, len(src))
    for _, g := range src {
        members := g.Members
        if members == nil {
            members = []string{}
        }
        out = append(out, GroupInfo{Name: g.Name, Members: members})
    }

    return wireframe.NewData(AllResponse{Groups: out})
}

// create adds an empty group.
//
// Empty means no members. The client populates it by moving
// lists into it — one list.set {name, group} per list.
// Alternatively the client creates the group and immediately
// calls list.set for the lists that should go into it; both
// orders are valid and converge to the same configuration.
func (h *Handlers) create(
    ctx context.Context,
    caller wireframe.Caller,
    p CreatePayload,
) wireframe.Response {
    cfg, err := h.app.Config.Mutate(func(cfg *uci.Config) error {
        return cfg.AddGroup(&uci.Group{Name: p.Name})
    })
    if err != nil {
        logging.L.WarnContext(ctx, "group: create failed",
            "name", p.Name, "err", err)
        return wireframe.NewError(err)
    }

    h.reload(ctx, "create", p.Name)

    logging.L.InfoContext(ctx, "group: created",
        "name", p.Name, "caller", caller.String())

    return wireframe.NewData(CreateResponse{
        Group: groupInfo(cfg, p.Name),
    })
}

// set renames a group. The membership stays untouched: after
// rename, the group still contains the same lists it did
// before, under a new name. The list side does not need any
// change — uci.ReplaceGroup only touches the group's name,
// not the member array.
func (h *Handlers) set(
    ctx context.Context,
    caller wireframe.Caller,
    p SetPayload,
) wireframe.Response {
    cfg, err := h.app.Config.Mutate(func(cfg *uci.Config) error {
        return cfg.ReplaceGroup(p.Name, p.NewName)
    })
    if err != nil {
        logging.L.WarnContext(ctx, "group: rename failed",
            "name", p.Name, "new_name", p.NewName, "err", err)
        return wireframe.NewError(err)
    }

    h.reload(ctx, "rename", p.Name)

    logging.L.InfoContext(ctx, "group: renamed",
        "name", p.Name, "new_name", p.NewName,
        "caller", caller.String())

    return wireframe.NewData(SetResponse{
        Group: groupInfo(cfg, p.NewName),
    })
}

// delete removes a group. Lists that were members stay in
// the configuration; they simply stop being mentioned by any
// group's member array, which the client renders as
// "Ungrouped". The lists themselves are not touched — a
// group is a bucket, not an owner.
func (h *Handlers) delete(
    ctx context.Context,
    caller wireframe.Caller,
    p DeletePayload,
) wireframe.Response {
    _, err := h.app.Config.Mutate(func(cfg *uci.Config) error {
        return cfg.RemoveGroup(p.Name)
    })
    if err != nil {
        logging.L.WarnContext(ctx, "group: delete failed",
            "name", p.Name, "err", err)
        return wireframe.NewError(err)
    }

    h.reload(ctx, "delete", p.Name)

    logging.L.InfoContext(ctx, "group: deleted",
        "name", p.Name, "caller", caller.String())

    return wireframe.NewData(DeleteResponse{Deleted: p.Name})
}

// ─── helpers ────────────────────────────────────────────────────────────

func (h *Handlers) reload(ctx context.Context, op, name string) {
    if h.app.ReloadFn == nil {
        return
    }
    if err := h.app.ReloadFn(); err != nil {
        logging.L.ErrorContext(ctx, "group: reload failed after "+op,
            "name", name, "err", err)
    }
}

func groupInfo(cfg *uci.Config, name string) GroupInfo {
    g := cfg.FindGroup(name)
    if g == nil {
        return GroupInfo{Name: name, Members: []string{}}
    }
    members := g.Members
    if members == nil {
        members = []string{}
    }
    return GroupInfo{Name: g.Name, Members: members}
}