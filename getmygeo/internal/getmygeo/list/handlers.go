package list

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/logging"
	"getmygeo/internal/orch"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/state"
	"getmygeo/internal/uci"
)

// Handlers holds the dependency the list namespace needs: a single
// reference to App.
//
// Every command in this package reads through App — the current
// configuration, disk metadata, sandboxed file reads. App is the
// facade that hides the orchestrator's environment refcount and
// the reload race from handlers.
//
// The struct is deliberately small. A test can build it with one
// fake App and exercise every command.
type Handlers struct {
	app *app.App
}

// ─────────────────────────────────────────────────────────────────────────
//  list.all
// ─────────────────────────────────────────────────────────────────────────

// all enumerates the configured lists, optionally filtered, with
// disk metadata attached.
//
// The disk lookup goes through App.Files rather than reading the
// filesystem directly. That keeps this package free of I/O and
// lets the application cache the directory scan if it ever
// becomes worth doing.
func (h *Handlers) all(
	ctx context.Context,
	caller wireframe.Caller,
	p ListAllPayload,
) wireframe.Response {
	if err := ctx.Err(); err != nil {
		return wireframe.NewError(err)
	}

	src := h.app.Config.Lists()
	out := make([]app.ListInfo, 0, len(src))

	for _, l := range src {
		if p.Name != "" && l.Name != p.Name {
			continue
		}

		if fi, ok := h.app.Files.FileFor(l.Name); ok {
			l.Exists = true
			l.Mtime = fi.Mtime
			l.Size = fi.Size
		}
		h.attachMeta(&l)

		if !matchesFilter(p.Filter, l) {
			continue
		}
		out = append(out, l)
	}

	logging.L.DebugContext(ctx, "list: enumerated",
		"filter", p.Filter,
		"name", p.Name,
		"count", len(out),
	)

	return wireframe.NewData(ListAllResponse{Lists: out})
}

// matchesFilter applies the payload's Filter selector.
//
// An empty filter and "all" accept everything. An unknown filter
// selects nothing: returning an error would force the caller to
// distinguish "typo" from "no results", which the empty list is
// unambiguous about.
func matchesFilter(filter string, l app.ListInfo) bool {
	switch filter {
	case "", "all":
		return true
	case "enabled":
		return l.Enabled
	case "disabled":
		return !l.Enabled
	case "active":
		return l.Exists
	case "inactive":
		return !l.Exists
	default:
		return false
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  list.get
// ─────────────────────────────────────────────────────────────────────────

// get returns a single list by name.
//
// Existence is enforced by the RequireExists validator before this
// handler runs, so the loop below always finds a match. The branch
// that returns "not found" exists only to keep the handler safe
// against a future change that removes or weakens the validator.
func (h *Handlers) get(
	ctx context.Context,
	caller wireframe.Caller,
	p ListGetPayload,
) wireframe.Response {
	for _, l := range h.app.Config.Lists() {
		if l.Name != p.Name {
			continue
		}
		if fi, ok := h.app.Files.FileFor(l.Name); ok {
			l.Exists = true
			l.Mtime = fi.Mtime
			l.Size = fi.Size
		}
		h.attachMeta(&l)
		return wireframe.NewData(ListGetResponse{List: l})
	}
	return wireframe.NewErrorf("list %q not found", p.Name)
}

// ─────────────────────────────────────────────────────────────────────────
//  list.status
// ─────────────────────────────────────────────────────────────────────────

// status summarises the configuration as a whole.
//
// Intended for a dashboard header — "12 enabled, 3 disabled, 10
// files present" — and for a quick "is anything broken?" check.
// The per-list detail lives in list.all; this is the aggregate.
func (h *Handlers) status(
	ctx context.Context,
	caller wireframe.Caller,
	_ ListStatusPayload,
) wireframe.Response {
	src := h.app.Config.Lists()
	resp := ListStatusResponse{Total: len(src)}

	for _, l := range src {
		if l.Enabled {
			resp.Enabled++
		} else {
			resp.Disabled++
		}
		if fi, ok := h.app.Files.FileFor(l.Name); ok {
			resp.FilesPresent++
			if fi.Mtime > resp.LatestMtime {
				resp.LatestMtime = fi.Mtime
			}
		} else {
			resp.FilesMissing++
		}
		if h.app.Orch != nil {
			if ms := h.app.Orch.MetaStore(); ms != nil {
				if e, ok := ms.Get(l.Name); ok && e.LastUpdated > resp.LatestUpdated {
					resp.LatestUpdated = e.LastUpdated
				}
			}
		}
	}

	logging.L.DebugContext(ctx, "list: status",
		"total", resp.Total,
		"enabled", resp.Enabled,
		"present", resp.FilesPresent,
	)

	return wireframe.NewData(resp)
}

// ─────────────────────────────────────────────────────────────────────────
//  list.inspect
// ─────────────────────────────────────────────────────────────────────────

// inspect decodes a compiled file and returns the list of tags it
// contains.
//
// The handler does not see a sandbox, an environment, or a
// reference count. It asks App for bytes at a path, passes those
// bytes to the decoder, and returns the resulting tag names.
// Sandboxing, category selection, and reload safety are all App's
// problem.
//
// The category is derived from the list's output format, mirroring
// the rule used by pipeline deploy: srs files live in the core's
// config tree, everything else in the output directory.
func (h *Handlers) inspect(
	ctx context.Context,
	caller wireframe.Caller,
	p InspectPayload,
) wireframe.Response {
	// Locate the list and remember the fields needed to pick a
	// reader and a decoder.
	var (
		target  string
		outType string
		typ     string
	)
	for _, l := range h.app.Config.Lists() {
		if l.Name != p.Name {
			continue
		}
		target = l.Target
		outType = l.OutType
		typ = l.Type
		break
	}
	if target == "" {
		return wireframe.NewErrorf("list %q not found", p.Name)
	}

	// Inspect currently decodes v2ray .dat files only. Check the format
	// before reading so non-.dat files are never buffered into memory.
	if outType != "" && outType != "dat" {
		return wireframe.NewErrorf("inspect: output_type %q is not a .dat file", outType)
	}

	idx, err := h.app.InspectDat(p.Name, target, typ)
	if err != nil {
		logging.L.WarnContext(ctx, "list: inspect failed",
			"list", p.Name, "path", target, "err", err)
		return wireframe.NewErrorf("inspect %s: %v", target, err)
	}

	merged := make(map[string]InspectSection, len(idx.Sections))
	for _, sec := range idx.Sections {
		tag := strings.ToUpper(sec.Tag)
		if tag == "" {
			continue
		}
		cur := merged[tag]
		cur.Tag = tag
		cur.Count += sec.Count
		cur.Length += sec.Length
		merged[tag] = cur
	}
	sections := make([]InspectSection, 0, len(merged))
	for _, sec := range merged {
		sections = append(sections, sec)
	}
	sort.Slice(sections, func(i, j int) bool {
		return sections[i].Tag < sections[j].Tag
	})
	tags := make([]string, len(sections))
	for i, sec := range sections {
		tags[i] = sec.Tag
	}

	logging.L.DebugContext(ctx, "list: inspected",
		"list", p.Name,
		"tags", len(tags),
		"format", idx.Format,
	)

	return wireframe.NewData(InspectResponse{
		Name:       p.Name,
		Format:     idx.Format,
		SourceSize: idx.SourceSize,
		Sections:   sections,
		Tags:       tags,
	})
}

func (h *Handlers) inspectTag(
	ctx context.Context,
	caller wireframe.Caller,
	p InspectTagPayload,
) wireframe.Response {
	var (
		target  string
		outType string
		typ     string
	)
	for _, l := range h.app.Config.Lists() {
		if l.Name != p.Name {
			continue
		}
		target = l.Target
		outType = l.OutType
		typ = l.Type
		break
	}
	if target == "" {
		return wireframe.NewErrorf("list %q not found", p.Name)
	}
	if outType != "" && outType != "dat" {
		return wireframe.NewErrorf("inspect: output_type %q is not a .dat file", outType)
	}

	lines, total, truncated, err := h.app.PreviewDatTag(p.Name, target, typ, p.Tag, p.Limit)
	if err != nil {
		logging.L.WarnContext(ctx, "list: inspect_tag failed",
			"list", p.Name, "tag", p.Tag, "err", err)
		return wireframe.NewErrorf("inspect tag %s: %v", p.Tag, err)
	}

	return wireframe.NewData(InspectTagResponse{
		Name:      p.Name,
		Tag:       strings.ToUpper(strings.TrimSpace(p.Tag)),
		Total:     total,
		Lines:     lines,
		Truncated: truncated,
	})
}

func (h *Handlers) searchRules(
	ctx context.Context,
	caller wireframe.Caller,
	p SearchPayload,
) wireframe.Response {
	res, err := h.app.SearchRules(ctx, p.Name, p.Query, p.Mode, p.Limit)
	if err != nil {
		logging.L.DebugContext(ctx, "list: search failed",
			"list", p.Name, "mode", p.Mode, "caller", caller.String(), "err", err)
		return wireframe.NewError(err)
	}

	logging.L.DebugContext(ctx, "list: search",
		"list", p.Name,
		"mode", res.Mode,
		"searched", res.Searched,
		"matches", len(res.Matches),
		"truncated", res.Truncated,
	)

	return wireframe.NewData(SearchResponse{
		Query:     res.Query,
		Mode:      res.Mode,
		Searched:  res.Searched,
		Skipped:   res.Skipped,
		Truncated: res.Truncated,
		Matches:   res.Matches,
	})
}

// ─────────────────────────────────────────────────────────────────────────
//  list.update / list.update_all
// ─────────────────────────────────────────────────────────────────────────

// update queues one list for update.
//
// The call returns immediately: the pipeline runs in the
// background, and the client learns about progress through the
// audit ring, polled via event.wait. This is intentional: an
// update can take minutes, and no transport in our stack — rpcd,
// ubus, LuCI — is happy holding a request open for that long.
//
// The status string distinguishes "started" from
// "already_running" so that a UI can tell a user their click was
// accepted versus merged into a run that was already in flight.
// Both are successes; the orchestrator has already logged the
// decision at the level appropriate for each case.
func (h *Handlers) update(
	ctx context.Context,
	caller wireframe.Caller,
	p UpdatePayload,
) wireframe.Response {
	status := h.app.Orch.UpdateWithOptions(caller, p.Name, orch.UpdateOptions{
		Force: p.Force,
	})

	logging.L.DebugContext(ctx, "list: update",
		"list", p.Name,
		"force", p.Force,
		"status", status,
		"caller", caller.String(),
	)

	return wireframe.NewData(UpdateResponse{Status: status})
}

// updateAll queues every enabled list for update.
//
// Same semantics as update, applied to the whole configuration.
// Lists already running are counted as skipped rather than
// rejected, so a bulk update is idempotent: calling it twice
// while a run is in progress does not duplicate work.
func (h *Handlers) updateAll(
	ctx context.Context,
	caller wireframe.Caller,
	p UpdateAllPayload,
) wireframe.Response {
	started, skipped := h.app.Orch.UpdateAllWithOptions(caller, orch.UpdateOptions{
		Force: p.Force,
	})

	logging.L.DebugContext(ctx, "list: update_all",
		"started", started,
		"skipped", skipped,
		"force", p.Force,
		"caller", caller.String(),
	)

	return wireframe.NewData(UpdateAllResponse{
		Started: started,
		Skipped: skipped,
	})
}

// ─────────────────────────────────────────────────────────────────────────
//  list.set / list.create
// ─────────────────────────────────────────────────────────────────────────

// set applies a full update to an existing list.
func (h *Handlers) set(
	ctx context.Context,
	caller wireframe.Caller,
	p SetPayload,
) wireframe.Response {
	return h.applyList(ctx, caller, p, false)
}

// create adds a new list.
func (h *Handlers) create(
	ctx context.Context,
	caller wireframe.Caller,
	p SetPayload,
) wireframe.Response {
	return h.applyList(ctx, caller, p, true)
}

// applyList is the shared implementation. isCreate selects
// between AddList and ReplaceList; everything else — writing,
// reload, response — is identical.
//
// Write path: Mutate loads fresh config from disk, applies the
// mutation, encodes and writes atomically. After success, the
// reload hook is invoked to pick up the new config in the
// running daemon.
//
// Reload failure is logged but not returned as an error. The
// file is already on disk; the daemon continuing with old
// in-memory state is a transient mismatch, resolved on the
// next reload or restart. Returning an error here would push
// the user to "retry" a write that already succeeded.
func (h *Handlers) applyList(
	ctx context.Context,
	caller wireframe.Caller,
	p SetPayload,
	isCreate bool,
) wireframe.Response {
	var (
		oldInfo  app.ListInfo
		haveOld  bool
		allLists []app.ListInfo
	)
	if !isCreate {
		allLists = h.app.Config.Lists()
		for _, l := range allLists {
			if l.Name == p.Name {
				oldInfo = l
				haveOld = true
				break
			}
		}
		if haveOld {
			if fi, ok := h.app.Files.FileFor(p.Name); ok {
				oldInfo.Exists = true
				oldInfo.Mtime = fi.Mtime
				oldInfo.Size = fi.Size
			}
		}
	}

	var outDirs, cfgDirs []string
	if p.OutType == "srs" {
		cfgDirs = h.app.SandboxRoots("srs")
	} else {
		outDirs = h.app.SandboxRoots(p.OutType)
	}
	plannedTarget := uci.ResolveTargetPath(p.Name, p.OutType, p.Path, outDirs, cfgDirs)
	targetMoved := haveOld && oldInfo.Target != "" &&
		(uci.CanonicalTargetPath(oldInfo.Target) != uci.CanonicalTargetPath(plannedTarget) ||
			(oldInfo.OutType == "srs") != (p.OutType == "srs"))

	if targetMoved {
		if h.app.Orch != nil && h.app.Orch.IsListActive(p.Name) {
			return wireframe.NewErrorf("list %q is currently updating; wait for it to finish before changing output target", p.Name)
		}
		if !listsReferenceTarget(allLists, p.Name, oldInfo.OutType, oldInfo.Target) {
			if err := h.app.CheckTargetNotInUse(ctx, oldInfo.OutType, oldInfo.Target); err != nil {
				return wireframe.NewError(err)
			}
		}
	}

	kind := uci.MutateListSet
	if isCreate {
		kind = uci.MutateListCreate
	}
	newCfg, err := h.app.Config.ApplyMutation(uci.ConfigMutation{
		Kind:  kind,
		Name:  p.Name,
		Group: p.Group,
		List: &uci.ListFields{
			Name:          p.Name,
			URL:           p.URL,
			Enabled:       p.Enabled,
			Type:          p.Type,
			OutType:       p.OutType,
			Path:          p.Path,
			Tag:           p.Tag,
			Interval:      p.Interval,
			Timezone:      p.Timezone,
			At:            p.At,
			Proxy:         p.Proxy,
			UserAgent:     p.UserAgent,
			Headers:       p.Headers,
			Sources:       p.Sources,
			SelectTag:     p.SelectTag,
			AttrFilter:    p.AttrFilter,
			Include:       p.Include,
			Exclude:       p.Exclude,
			Aggregate:     p.Aggregate,
			SplitMode:     p.SplitMode,
			FormatVersion: p.FormatVersion,
			FormatTarget:  p.FormatTarget,
		},
	})
	if err != nil {
		logging.L.WarnContext(ctx, "list: apply failed",
			"name", p.Name, "create", isCreate, "err", err)
		return wireframe.NewError(err)
	}

	var staleRemoveErr error
	if !isCreate {
		h.app.RemoveInspectIndex(p.Name)
		staleRemoveErr = h.cleanupStaleTarget(ctx, newCfg, p.Name, oldInfo.OutType, oldInfo.Target)
	}

	info := h.buildListInfo(newCfg, p.Name)
	shouldRebuild := info.Enabled && (isCreate || !haveOld || !oldInfo.Enabled || !oldInfo.Exists || buildSettingsChanged(oldInfo, info))

	if shouldRebuild {
		h.clearCachedValidators(ctx, p.Name)
		info = h.buildListInfo(newCfg, p.Name)
	}

	op := "set"
	if isCreate {
		op = "create"
	}
	h.reload(ctx, op, p.Name)

	var updateStatus string
	if shouldRebuild && h.app.Orch != nil {
		updateStatus = h.app.Orch.UpdateWithOptions(caller, p.Name, orch.UpdateOptions{Force: true})
	}

	if staleRemoveErr != nil {
		logging.L.WarnContext(ctx, "list: applied config but stale target removal failed",
			"name", p.Name, "rebuild", updateStatus, "err", staleRemoveErr)
		return wireframe.NewErrorf("config saved, but %v", staleRemoveErr)
	}

	logging.L.InfoContext(ctx, "list: applied",
		"name", p.Name,
		"create", isCreate,
		"group", p.Group,
		"rebuild", updateStatus,
		"caller", caller.String(),
	)

	return wireframe.NewData(SetResponse{
		List:         info,
		UpdateStatus: updateStatus,
	})
}

// ─────────────────────────────────────────────────────────────────────────
//  list.delete
// ─────────────────────────────────────────────────────────────────────────

// remove deletes a list configuration and performs a soft removal of its
// compiled target file on disk (refusing deletion if another process holds
// the file open).
func (h *Handlers) remove(
	ctx context.Context,
	caller wireframe.Caller,
	p DeletePayload,
) wireframe.Response {
	allLists := h.app.Config.Lists()
	var oldTarget, oldOutType string
	for _, l := range allLists {
		if l.Name == p.Name {
			oldTarget = l.Target
			oldOutType = l.OutType
			break
		}
	}

	if h.app.Orch != nil && h.app.Orch.IsListActive(p.Name) {
		return wireframe.NewErrorf("list %q is currently updating; wait for it to finish before deleting", p.Name)
	}
	if oldTarget != "" && !listsReferenceTarget(allLists, p.Name, oldOutType, oldTarget) {
		if err := h.app.CheckTargetNotInUse(ctx, oldOutType, oldTarget); err != nil {
			logging.L.WarnContext(ctx, "list: delete refused, target in use",
				"name", p.Name, "path", oldTarget, "err", err)
			return wireframe.NewError(err)
		}
	}

	newCfg, err := h.app.Config.ApplyMutation(uci.ConfigMutation{
		Kind: uci.MutateListDelete,
		Name: p.Name,
	})
	if err != nil {
		logging.L.WarnContext(ctx, "list: delete failed",
			"name", p.Name, "err", err)
		return wireframe.NewError(err)
	}

	var rmErr error
	if oldTarget != "" && !configReferencesTarget(newCfg, "", oldOutType, oldTarget) {
		rmErr = h.app.RemoveTargetFileSoft(ctx, oldOutType, oldTarget)
	}

	if h.app.Orch != nil {
		if ms := h.app.Orch.MetaStore(); ms != nil {
			ms.Delete(p.Name)
			_ = h.app.Orch.WithEnvironment(func(env *orch.Environment) error {
				if err := ms.Save(env.Sandbox); err != nil {
					logging.L.WarnContext(ctx, "list: state save failed after delete",
						"name", p.Name, "err", err)
				}
				return nil
			})
		}
	}

	h.app.RemoveInspectIndex(p.Name)
	h.reload(ctx, "delete", p.Name)

	if rmErr != nil {
		logging.L.WarnContext(ctx, "list: target removal failed during delete",
			"name", p.Name, "path", oldTarget, "err", rmErr)
		return wireframe.NewError(rmErr)
	}

	logging.L.InfoContext(ctx, "list: deleted",
		"name", p.Name,
		"path", oldTarget,
		"caller", caller.String(),
	)

	return wireframe.NewData(DeleteResponse{Deleted: p.Name})
}

// ─────────────────────────────────────────────────────────────────────────
//  Helpers
// ─────────────────────────────────────────────────────────────────────────

func listsReferenceTarget(lists []app.ListInfo, excludeName, outType, targetPath string) bool {
	if targetPath == "" {
		return false
	}
	wantCanon := uci.CanonicalTargetPath(targetPath)
	wantSRS := outType == "srs"
	for _, other := range lists {
		if excludeName != "" && other.Name == excludeName {
			continue
		}
		if (other.OutType == "srs") != wantSRS {
			continue
		}
		if uci.CanonicalTargetPath(other.Target) == wantCanon {
			return true
		}
	}
	return false
}

func configReferencesTarget(cfg *uci.Config, excludeName, outType, targetPath string) bool {
	if cfg == nil || targetPath == "" {
		return false
	}
	wantCanon := uci.CanonicalTargetPath(targetPath)
	wantSRS := outType == "srs"
	for i := range cfg.Lists {
		other := &cfg.Lists[i]
		if excludeName != "" && other.Name == excludeName {
			continue
		}
		if (other.OutType == "srs") != wantSRS {
			continue
		}
		if uci.CanonicalTargetPath(other.TargetPath(cfg)) == wantCanon {
			return true
		}
	}
	return false
}

func normalizeOutType(outType string) string {
	if outType == "" {
		return "dat"
	}
	return outType
}

func buildSettingsChanged(oldInfo, newInfo app.ListInfo) bool {
	return oldInfo.Type != newInfo.Type ||
		normalizeOutType(oldInfo.OutType) != normalizeOutType(newInfo.OutType) ||
		oldInfo.URL != newInfo.URL ||
		!slices.Equal(oldInfo.Sources, newInfo.Sources) ||
		oldInfo.Tag != newInfo.Tag ||
		oldInfo.SelectTag != newInfo.SelectTag ||
		!slices.Equal(oldInfo.AttrFilter, newInfo.AttrFilter) ||
		!slices.Equal(oldInfo.Include, newInfo.Include) ||
		!slices.Equal(oldInfo.Exclude, newInfo.Exclude) ||
		oldInfo.Aggregate != newInfo.Aggregate ||
		oldInfo.SplitMode != newInfo.SplitMode ||
		oldInfo.FormatVersion != newInfo.FormatVersion ||
		oldInfo.FormatTarget != newInfo.FormatTarget ||
		oldInfo.Proxy != newInfo.Proxy ||
		oldInfo.UserAgent != newInfo.UserAgent ||
		!slices.Equal(oldInfo.Headers, newInfo.Headers) ||
		uci.CanonicalTargetPath(oldInfo.Target) != uci.CanonicalTargetPath(newInfo.Target)
}

func (h *Handlers) clearCachedValidators(ctx context.Context, name string) {
	if h.app.Orch == nil || name == "" {
		return
	}
	ms := h.app.Orch.MetaStore()
	if ms == nil {
		return
	}
	if _, ok := ms.Get(name); !ok {
		return
	}
	ms.Update(name, func(e *state.Entry) {
		e.ETag = ""
		e.LastModified = ""
		e.SourceValidators = nil
		e.NotModified = false
	})
	_ = h.app.Orch.WithEnvironment(func(env *orch.Environment) error {
		if err := ms.Save(env.Sandbox); err != nil {
			logging.L.WarnContext(ctx, "list: state save failed after validator reset",
				"name", name, "err", err)
		}
		return nil
	})
}

// cleanupStaleTarget removes the previously compiled artifact softly when
// list.set moves a list to a different target path or sandbox category.
func (h *Handlers) cleanupStaleTarget(
	ctx context.Context,
	newCfg *uci.Config,
	name, oldOutType, oldTarget string,
) error {
	nl := newCfg.FindList(name)
	if nl == nil || oldTarget == "" {
		return nil
	}
	newTarget := nl.TargetPath(newCfg)
	oldIsSRS := oldOutType == "srs"
	newIsSRS := nl.OutType == "srs"
	if uci.CanonicalTargetPath(oldTarget) == uci.CanonicalTargetPath(newTarget) && oldIsSRS == newIsSRS {
		return nil
	}

	if configReferencesTarget(newCfg, name, oldOutType, oldTarget) {
		logging.L.DebugContext(ctx, "list: keeping old target still referenced by another list",
			"list", name, "path", oldTarget)
		return nil
	}

	if err := h.app.RemoveTargetFileSoft(ctx, oldOutType, oldTarget); err != nil {
		logging.L.WarnContext(ctx, "list: stale target remove failed",
			"list", name, "path", oldTarget, "err", err)
		return fmt.Errorf("remove old target %s: %w", oldTarget, err)
	}
	logging.L.InfoContext(ctx, "list: removed stale target",
		"list", name, "old_path", oldTarget, "new_path", newTarget)

	if h.app.Orch != nil {
		if ms := h.app.Orch.MetaStore(); ms != nil {
			ms.Delete(name)
			_ = h.app.Orch.WithEnvironment(func(env *orch.Environment) error {
				if err := ms.Save(env.Sandbox); err != nil {
					logging.L.WarnContext(ctx, "list: state save failed after target change",
						"name", name, "err", err)
				}
				return nil
			})
		}
	}
	return nil
}

// reload запускает перечитывание конфига демоном.
func (h *Handlers) reload(ctx context.Context, op, name string) {
	if h.app.ReloadFn == nil {
		return
	}
	if err := h.app.ReloadFn(); err != nil {
		logging.L.ErrorContext(ctx, "list: reload failed after "+op,
			"name", name, "err", err)
	}
}

// buildListInfo собирает ListInfo для одной записи из свежего
// конфига и данных о файле на диске.
func (h *Handlers) buildListInfo(cfg *uci.Config, name string) app.ListInfo {
	l := cfg.FindList(name)
	if l == nil {
		return app.ListInfo{}
	}

	var group string
	for i := range cfg.Groups {
		for _, m := range cfg.Groups[i].Members {
			if m == name {
				group = cfg.Groups[i].Name
				break
			}
		}
		if group != "" {
			break
		}
	}

	info := app.ListInfoFromUCI(cfg, l, group)
	if fi, ok := h.app.Files.FileFor(name); ok {
		info.Exists = true
		info.Mtime = fi.Mtime
		info.Size = fi.Size
	}
	h.attachMeta(&info)
	return info
}

func (h *Handlers) attachMeta(info *app.ListInfo) {
	if info == nil || h.app.Orch == nil {
		return
	}
	ms := h.app.Orch.MetaStore()
	if ms == nil {
		return
	}
	e, ok := ms.Get(info.Name)
	if !ok {
		return
	}
	info.ETag = e.ETag
	info.LastModified = e.LastModified
	info.SHA256 = e.SHA256
	info.SourceFormat = e.SourceFormat
	info.LastChecked = e.LastChecked
	info.LastUpdated = e.LastUpdated
	info.LastError = e.LastError
	info.RecordCount = e.RecordCount
	info.BaselineCount = e.BaselineCount
	info.NotModified = e.NotModified
}
