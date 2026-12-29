// Package app carries the shared context that getmygeo handler
// modules need at registration time, plus the idempotency guard
// that makes module installation safe to invoke from multiple
// places.
//
// The package sits between main (which assembles concrete
// implementations) and the handler modules (list, job, daemon,
// ...). It is not a generic dependency container: every field is
// a concrete getmygeo concept, and modules read only what they
// use.
//
// # Idempotent installation
//
// Composition modules pull in other modules they depend on — the
// scheduler references list.* in its rule expressions, the daemon
// references event.* in its reload path. Without coordination,
// two independent pulls of the same module would double-register
// tags and panic on the duplicate.
//
// The Module method centralises the guard. Every module wraps its
// registration body in a.Module("name", func() { ... }); the
// second invocation is a no-op. Module authors cannot forget the
// check because it is not their responsibility.
//
// # Sandbox access
//
// Handlers never see a sandbox, an environment, or a reference
// count. When a handler needs bytes from a file — inspecting a
// compiled .dat, reading a config fragment — it calls one of the
// Read*File methods. Those methods run the whole dance internally:
// take a reference on the current environment, read through its
// sandbox, release. The handler gets bytes or an error, nothing
// else.
//
// The indirection exists because the sandbox changes on reload.
// A handler that held a bare *sandbox.Sandbox pointer would race
// with the reload path and could read through a closed file
// descriptor. Going through App removes that class of bug from
// every handler at once.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"getmygeo/internal/audit"
	"getmygeo/internal/converters/dat"
	"getmygeo/internal/logging"
	"getmygeo/internal/orch"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/store"
	"getmygeo/internal/uci"
)

// ─────────────────────────────────────────────────────────────────────────
//  App
// ─────────────────────────────────────────────────────────────────────────

// App is the context passed to every module's Register.
//
// Fields are populated once by main before any module is
// installed. Modules read them; nothing writes to the fields
// afterwards, so no locking is needed on the values themselves.
//
// The mu and installed fields are the exception: they implement
// Module and are mutated during installation.
type App struct {
	// Store is the shared audit ring. Modules that append or
	// read events use it directly.
	Store *store.Store[audit.Entry]

	// Orch is the update orchestrator. Modules that trigger
	// pipeline runs, or that need sandbox access through
	// ReadSandboxFile, use it.
	Orch *orch.Orch

	// Config exposes the current parsed configuration in the
	// narrow shape that handlers consume. The concrete type is
	// owned by main; modules see only the interface.
	Config ConfigProvider

	// Files exposes target-file metadata on disk.
	Files FilesProvider

	// ReloadFn re-reads the configuration and swaps in a fresh
	// environment. Supplied by main; daemon.reload calls it.
	ReloadFn func() error

	// CheckFileInUseFn optionally delegates open-holder detection to the
	// privileged broker parent so root-owned processes are visible.
	CheckFileInUseFn func(ctx context.Context, cat sandbox.Category, path string) (holder string, inUse bool, err error)

	// ShutdownFn requests a graceful stop of the daemon. Supplied
	// by main; it is the cancel function of the signal-bound root
	// context. Calling it unblocks Serve, which then drains the
	// orchestrator and returns.
	//
	// Returns nothing: cancellation is best effort and the
	// process exits when Serve returns, so there is nothing the
	// caller could do with an error.
	ShutdownFn func()

	// Build carries values injected at link time via -ldflags.
	// The meta and daemon modules expose them through
	// meta.version and daemon.check.
	Build BuildInfo

	// StartedAt is the process start time, used by daemon.stats
	// to report uptime.
	StartedAt time.Time

	// mu guards installed. Held only during installation.
	mu sync.Mutex

	// installed tracks which modules have already been installed
	// on this App. Populated by Module, read by ModuleInstalled
	// and Modules.
	installed map[string]bool
}

// ─────────────────────────────────────────────────────────────────────────
//  Module lifecycle
// ─────────────────────────────────────────────────────────────────────────

// Module runs install exactly once per module name.
//
// The contract: every handler module calls
//
//	a.Module("list", func() {
//	    // actual registration of list.* tags
//	})
//
// at the top of its Register. If the same name has already been
// passed to Module, install is silently skipped and a Debug log
// entry records the repeat.
//
// The name is a developer-facing label used only for logs and the
// idempotency check. It is not visible on the wire, not part of
// any command, and carries no security weight. The convention is
// the module's package name: "list", "job", "daemon", "meta",
// "scheduler".
func (a *App) Module(name string, install func()) {
	a.mu.Lock()
	if a.installed == nil {
		a.installed = make(map[string]bool)
	}
	if a.installed[name] {
		a.mu.Unlock()
		logging.L.Debug("app: module already installed", "module", name)
		return
	}
	a.installed[name] = true
	a.mu.Unlock()

	logging.L.Debug("app: installing module", "module", name)
	install()
}

// ModuleInstalled reports whether a module has already been
// installed on this App.
//
// Most modules do not need this — Module handles the check
// internally. It exists for the rare case where a composition
// module wants to conditionally include an optional dependency.
func (a *App) ModuleInstalled(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.installed[name]
}

// Modules returns the sorted list of installed module names.
//
// Used by daemon.check and by tests that want to assert a
// particular set of modules was installed.
func (a *App) Modules() []string {
	a.mu.Lock()
	defer a.mu.Unlock()

	out := make([]string, 0, len(a.installed))
	for name := range a.installed {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// ─────────────────────────────────────────────────────────────────────────
//  Domain helpers
// ─────────────────────────────────────────────────────────────────────────

// HasList reports whether a list with the given name exists in
// the current configuration.
//
// This is the concrete implementation behind the ListRegistry
// interface that list and job validators expect. It is a small
// method on App rather than a free function so that a validator
// can accept the interface and tests can substitute a fake
// without touching the configuration layer.
//
// Deliberately not logged: this is called on every list.get,
// job.start, list.set. Verbose logging here would drown the
// journal during normal operation.
func (a *App) HasList(name string) bool {
	if a.Config == nil {
		return false
	}
	for _, l := range a.Config.Lists() {
		if l.Name == name {
			return true
		}
	}
	return false
}

// HasGroup reports whether a group with the given name exists
// in the current configuration.
//
// Membership is stored in uci.Config.Groups, one entry per
// group. The check walks the group list, not the member lists:
// an empty group is a valid state and has no lists to
// enumerate.
func (a *App) HasGroup(name string) bool {
	if a.Config == nil || name == "" {
		return false
	}
	for _, gname := range a.Config.GroupNames() {
		if gname == name {
			return true
		}
	}
	return false
}

// ─────────────────────────────────────────────────────────────────────────
//  Sandbox access
// ─────────────────────────────────────────────────────────────────────────

// ReadSandboxFile reads a file through the currently active
// sandbox, in the given category.
//
// The reference to the environment is held only for the duration
// of the read. Reload may swap the environment at any moment; the
// reference ensures the sandbox this call is using stays open
// until the read returns.
//
// Intended for short, bounded reads. A long operation that also
// writes should go through a pipeline run, which holds its own
// environment reference for the whole run.
func (a *App) ReadSandboxFile(cat sandbox.Category, path string) ([]byte, error) {
	if a.Orch == nil {
		return nil, fmt.Errorf("app: no orchestrator configured")
	}

	var data []byte
	err := a.Orch.WithEnvironment(func(env *orch.Environment) error {
		b, err := env.Sandbox.ReadFile(cat, path)
		if err != nil {
			return err
		}
		data = b
		return nil
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}

// ReadOutputFile reads a file from the Output category: compiled
// geodata consumed by VPN cores.
func (a *App) ReadOutputFile(path string) ([]byte, error) {
	return a.ReadSandboxFile(sandbox.Output, path)
}

// ReadConfigFile reads a file from the Configs category: core
// configuration directories.
func (a *App) ReadConfigFile(path string) ([]byte, error) {
	return a.ReadSandboxFile(sandbox.Configs, path)
}

// ReadTmpFile reads a file from the Tmp category: working files
// that the pipeline writes.
func (a *App) ReadTmpFile(path string) ([]byte, error) {
	return a.ReadSandboxFile(sandbox.Tmp, path)
}

const maxPreviewLineBytes = 64 * 1024

var errPreviewLimit = errors.New("preview limit reached")

type previewLineWriter struct {
	limit int
	lines []string
	rem   []byte
}

func (w *previewLineWriter) Write(p []byte) (int, error) {
	if len(w.lines) >= w.limit {
		return 0, errPreviewLimit
	}
	for _, b := range p {
		if b == '\n' {
			w.emitLine()
			if len(w.lines) >= w.limit {
				return len(p), errPreviewLimit
			}
			continue
		}
		if b != '\r' && len(w.rem) < maxPreviewLineBytes {
			w.rem = append(w.rem, b)
		}
	}
	return len(p), nil
}

func (w *previewLineWriter) emitLine() {
	if len(w.rem) == 0 || len(w.lines) >= w.limit {
		w.rem = w.rem[:0]
		return
	}
	line := strings.TrimSpace(string(w.rem))
	w.rem = w.rem[:0]
	if line != "" {
		w.lines = append(w.lines, line)
	}
}

func (w *previewLineWriter) Flush() {
	w.emitLine()
}

func loadOrBuildDatIndex(env *orch.Environment, listName, targetPath, format string) (*dat.Index, error) {
	info, err := env.Sandbox.Stat(sandbox.Output, targetPath)
	if err != nil {
		return nil, err
	}
	size := info.Size()
	mtime := info.ModTime().UnixNano()

	sidecarPath, hasSidecar := inspectSidecarPath(env.Sandbox, listName)
	if hasSidecar {
		if cached, ok := dat.LoadIndex(env.Sandbox, sandbox.State, sidecarPath, format, size, mtime, ""); ok {
			return cached, nil
		}
	}

	rs, err := env.Sandbox.OpenReadSeek(sandbox.Output, targetPath)
	if err != nil {
		return nil, err
	}
	defer rs.Close()

	idx, err := dat.BuildIndex(rs, format, size, mtime, "")
	if err != nil {
		return nil, err
	}
	if hasSidecar {
		if serr := dat.SaveIndex(env.Sandbox, sandbox.State, sidecarPath, idx); serr != nil {
			logging.L.Debug("app: inspect sidecar save skipped",
				"list", listName, "path", sidecarPath, "err", serr)
		}
	}
	return idx, nil
}

// InspectDat returns the cached or freshly built section index for a compiled
// .dat file in sandbox.Output using streaming indexing (O(number of tags) RAM).
//
// A persistent .idx sidecar is maintained under sandbox.State strictly
// for this user-facing inspect operation so VPN core output directories
// stay clean and intermediate pipeline runs never leave sidecars behind.
func (a *App) InspectDat(listName, targetPath, typ string) (*dat.Index, error) {
	if a.Orch == nil {
		return nil, fmt.Errorf("app: no orchestrator configured")
	}

	format := "geosite"
	if typ == "ip" {
		format = "geoip"
	}

	var idx *dat.Index
	err := a.Orch.WithEnvironment(func(env *orch.Environment) error {
		built, err := loadOrBuildDatIndex(env, listName, targetPath, format)
		if err != nil {
			return err
		}
		idx = built
		return nil
	})
	if err != nil {
		return nil, err
	}
	return idx, nil
}

// InspectDatTags returns sorted section tags for a compiled .dat file.
func (a *App) InspectDatTags(listName, targetPath, typ string) ([]string, error) {
	idx, err := a.InspectDat(listName, targetPath, typ)
	if err != nil {
		return nil, err
	}
	return idx.Tags(), nil
}

// PreviewDatTag streams up to limit formatted rule lines for a single section
// tag from a compiled .dat file using the cached .idx offset map.
func (a *App) PreviewDatTag(listName, targetPath, typ, tag string, limit int) (lines []string, total int, truncated bool, err error) {
	if a.Orch == nil {
		return nil, 0, false, fmt.Errorf("app: no orchestrator configured")
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	format := "geosite"
	if typ == "ip" {
		format = "geoip"
	}
	wantTag := strings.ToUpper(strings.TrimSpace(tag))
	if wantTag == "" {
		return nil, 0, false, fmt.Errorf("tag is empty")
	}

	err = a.Orch.WithEnvironment(func(env *orch.Environment) error {
		idx, ierr := loadOrBuildDatIndex(env, listName, targetPath, format)
		if ierr != nil {
			return ierr
		}
		secs := idx.FindSections(wantTag)
		if len(secs) == 0 {
			return fmt.Errorf("tag %q not found in .dat", wantTag)
		}
		for _, sec := range secs {
			total += sec.Count
		}

		rs, oerr := env.Sandbox.OpenReadSeek(sandbox.Output, targetPath)
		if oerr != nil {
			return oerr
		}
		defer rs.Close()

		pw := &previewLineWriter{
			limit: limit,
			lines: make([]string, 0, min(limit, 64)),
		}
		var xerr error
		if format == "geoip" {
			_, xerr = dat.ExtractGeoIPPlainStream(rs, idx, wantTag, pw)
		} else {
			_, xerr = dat.ExtractGeositeStream(rs, idx, wantTag, pw, true)
		}
		if xerr != nil && !errors.Is(xerr, errPreviewLimit) {
			return xerr
		}
		pw.Flush()
		lines = pw.lines
		truncated = errors.Is(xerr, errPreviewLimit) || total > len(lines)
		return nil
	})
	if err != nil {
		return nil, 0, false, err
	}
	return lines, total, truncated, nil
}

// RemoveInspectIndex deletes the cached list.inspect .idx sidecar for
// listName if present. Missing files and unconfigured State roots are
// ignored.
func (a *App) RemoveInspectIndex(listName string) {
	if a.Orch == nil || listName == "" {
		return
	}
	_ = a.Orch.WithEnvironment(func(env *orch.Environment) error {
		sidecarPath, ok := inspectSidecarPath(env.Sandbox, listName)
		if !ok {
			return nil
		}
		if err := env.Sandbox.Remove(sandbox.State, sidecarPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			logging.L.Debug("app: inspect sidecar remove skipped",
				"list", listName, "path", sidecarPath, "err", err)
		}
		return nil
	})
}

// CheckTargetNotInUse verifies that targetPath is not held open by any
// running process (via open file descriptor or memory mapping). Missing files
// return nil.
func (a *App) CheckTargetNotInUse(ctx context.Context, outType, targetPath string) error {
	if targetPath == "" {
		return nil
	}
	cat := sandbox.Output
	if outType == "srs" {
		cat = sandbox.Configs
	}
	if a.CheckFileInUseFn != nil {
		holder, inUse, err := a.CheckFileInUseFn(ctx, cat, targetPath)
		if err != nil {
			return fmt.Errorf("check file in use %s: %w", targetPath, err)
		}
		if inUse {
			if holder != "" {
				return fmt.Errorf("target file %s is held open (%s)", targetPath, holder)
			}
			return fmt.Errorf("target file %s is held open by another process", targetPath)
		}
		return nil
	}
	if a.Orch == nil {
		return nil
	}
	return a.Orch.WithEnvironment(func(env *orch.Environment) error {
		holder, err := env.Sandbox.CheckInUse(cat, targetPath)
		if err != nil {
			return fmt.Errorf("check file in use %s: %w", targetPath, err)
		}
		if holder != nil {
			return fmt.Errorf("target file %s is held open (%s)", targetPath, holder.String())
		}
		return nil
	})
}

// RemoveTargetFileSoft removes targetPath only when no accessible process
// holds it open via FD or mmap. Missing files return nil.
func (a *App) RemoveTargetFileSoft(ctx context.Context, outType, targetPath string) error {
	if a.Orch == nil || targetPath == "" {
		return nil
	}
	if err := a.CheckTargetNotInUse(ctx, outType, targetPath); err != nil {
		return err
	}
	return a.RemoveTargetFile(outType, targetPath)
}

// RemoveTargetFile removes a compiled target artifact through the active
// sandbox (Configs for "srs", Output for all other formats). Missing files
// and an unconfigured orchestrator are ignored.
func (a *App) RemoveTargetFile(outType, targetPath string) error {
	if a.Orch == nil || targetPath == "" {
		return nil
	}
	cat := sandbox.Output
	if outType == "srs" {
		cat = sandbox.Configs
	}
	return a.Orch.WithEnvironment(func(env *orch.Environment) error {
		err := env.Sandbox.Remove(cat, targetPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
}

// InspectSidecarFileName returns the cached .idx sidecar filename for listName.
func InspectSidecarFileName(listName string) string {
	sum := sha256.Sum256([]byte(listName))
	return hex.EncodeToString(sum[:8]) + ".idx"
}

func inspectSidecarPath(sb *sandbox.Sandbox, listName string) (string, bool) {
	if sb == nil || listName == "" {
		return "", false
	}
	stateRoot := sb.Root(sandbox.State)
	if stateRoot == "" {
		return "", false
	}
	return filepath.Join(stateRoot, "inspect", InspectSidecarFileName(listName)), true
}

// SandboxRoots — прокси к Config.SandboxRoots. Возвращает
// nil, если Config не задан: это ошибка компоновки, но
// валидатор не должен падать из-за неё.
func (a *App) SandboxRoots(outType string) []string {
	if a.Config == nil {
		return nil
	}
	return a.Config.SandboxRoots(outType)
}

// ─────────────────────────────────────────────────────────────────────────
//  Provider interfaces
// ─────────────────────────────────────────────────────────────────────────

// ConfigProvider is the read-only view of the configuration that
// handler modules consume. The concrete implementation lives in
// main; tests can fake it with a few lines.
type ConfigProvider interface {
	// Lists returns a snapshot of the configured lists. The
	// result is a fresh slice; the caller may hold it as long as
	// it needs.
	Lists() []ListInfo

	// DefaultPollTimeout is used by event.wait when the client
	// did not specify a timeout.
	DefaultPollTimeout() time.Duration

	// MaxPollTimeout is the upper bound for event.wait, set below
	// the transport's own exec timeout.
	MaxPollTimeout() time.Duration

	// Path returns the filesystem path of the loaded configuration
	// file. Used by diagnostic commands that report where the
	// daemon is reading its settings from.
	Path() string

	// SandboxRoots возвращает корни песочницы, релевантные
	// для output_type. Для "srs" — ConfigDirs, иначе
	// OutputDirs. Используется валидаторами для проверки
	// пользовательского path до записи в конфиг.
	SandboxRoots(outType string) []string

	// ApplyMutation validates and applies a narrow, typed list or group
	// mutation. Under privilege separation this is executed by the root
	// broker over IPC so the unprivileged daemon never writes the config
	// file directly. Returns the post-mutation *uci.Config snapshot.
	//
	// Does not trigger reload — handlers call App.ReloadFn after success.
	ApplyMutation(mut uci.ConfigMutation) (*uci.Config, error)

	// GroupNames возвращает имена всех групп из текущего
	// конфига, в порядке секций. Пустой список означает,
	// что групп нет.
	GroupNames() []string

	// Groups возвращает снимок всех именованных групп с их составом
	// в порядке секций конфига.
	Groups() []GroupInfo
}

// FilesProvider reports metadata for target files on disk.
type FilesProvider interface {
	// FileFor returns metadata for a list's compiled file. The
	// second return value is false when no file exists.
	FileFor(name string) (FileInfo, bool)
}

// ─────────────────────────────────────────────────────────────────────────
//  Info structs
// ─────────────────────────────────────────────────────────────────────────

// ListInfo describes one configured list as seen by handlers.
//
// The fields come from the UCI section plus on-disk metadata. A
// handler that needs only the configuration leaves the disk fields
// zero; a handler that wants files fills them in.
type ListInfo struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // "ip" | "domain"
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`

	// Group is the name of the group this list belongs to, or
	// empty when it is not in any group. Clients that show a
	// grouped view put empty-group lists under an "Ungrouped"
	// heading at the end.
	Group string `json:"group,omitempty"`

	// Path — опциональный override целевого пути (пусто = дефолт).
	Path string `json:"path,omitempty"`

	// Tag — ключ внутри .dat (пусто = использовать Name).
	Tag string `json:"tag,omitempty"`

	// Interval — свой интервал в минутах (0 = глобальный).
	Interval int `json:"interval,omitempty"`

	// Timezone — часовой пояс списка (IANA).
	Timezone string `json:"timezone,omitempty"`

	// At — фиксированное время запуска (HH:MM).
	At string `json:"at,omitempty"`

	// Target is the absolute path where the compiled file lives
	// (or would live). Computed from the configuration; does not
	// require the file to exist.
	Target string `json:"target"`

	// Exists is true when the target file is present on disk.
	Exists bool  `json:"exists"`
	Mtime  int64 `json:"mtime,omitempty"`
	Size   int64 `json:"size,omitempty"`

	// OutType is the compiled format (plain, dat, srs, mrs, json,
	// dnsmasq, nftables, adblock, mihomo). Handlers that need to pick
	// a sandbox category for the target use this to decide between
	// Output and Configs.
	OutType string `json:"output_type,omitempty"`

	// Phase 2-4 per-list options from UCI.
	Proxy         string   `json:"proxy,omitempty"`
	UserAgent     string   `json:"user_agent,omitempty"`
	Headers       []string `json:"headers,omitempty"`
	Sources       []string `json:"sources,omitempty"`
	SelectTag     string   `json:"select_tag,omitempty"`
	AttrFilter    []string `json:"attr_filter,omitempty"`
	Include       []string `json:"include,omitempty"`
	Exclude       []string `json:"exclude,omitempty"`
	Aggregate     bool     `json:"aggregate,omitempty"`
	SplitMode     string   `json:"split_mode,omitempty"`
	FormatVersion int      `json:"format_version,omitempty"`
	FormatTarget  string   `json:"format_target,omitempty"`

	// Metadata from state.json (populated when available).
	ETag          string `json:"etag,omitempty"`
	LastModified  string `json:"last_modified,omitempty"`
	SHA256        string `json:"sha256,omitempty"`
	SourceFormat  string `json:"source_format,omitempty"`
	LastChecked   int64  `json:"last_checked,omitempty"`
	LastUpdated   int64  `json:"last_updated,omitempty"`
	LastError     string `json:"last_error,omitempty"`
	RecordCount   int    `json:"record_count,omitempty"`
	BaselineCount int    `json:"baseline_count,omitempty"`
	NotModified   bool   `json:"not_modified,omitempty"`
}

// ListInfoFromUCI builds a ListInfo snapshot from a UCI List entry so
// provider.Lists and list.buildListInfo stay in sync.
func ListInfoFromUCI(cfg *uci.Config, l *uci.List, group string) ListInfo {
	if l == nil {
		return ListInfo{}
	}
	clone := func(in []string) []string {
		if len(in) == 0 {
			return nil
		}
		return append([]string(nil), in...)
	}
	return ListInfo{
		Name:          l.Name,
		Type:          l.Type,
		Enabled:       l.Enabled,
		URL:           l.URL,
		Group:         group,
		Path:          l.Path,
		Tag:           l.Tag,
		Interval:      l.Interval,
		Timezone:      l.Timezone,
		At:            l.At,
		Target:        l.TargetPath(cfg),
		OutType:       l.OutType,
		Proxy:         l.Proxy,
		UserAgent:     l.UserAgent,
		Headers:       clone(l.Headers),
		Sources:       clone(l.Sources),
		SelectTag:     l.SelectTag,
		AttrFilter:    clone(l.AttrFilter),
		Include:       clone(l.Include),
		Exclude:       clone(l.Exclude),
		Aggregate:     l.Aggregate,
		SplitMode:     l.SplitMode,
		FormatVersion: l.FormatVersion,
		FormatTarget:  l.FormatTarget,
	}
}

// GroupInfo describes one configured group and its members.
type GroupInfo struct {
	Name    string   `json:"name"`
	Members []string `json:"members"`
}

// FileInfo describes a compiled file on disk.
type FileInfo struct {
	Path  string
	Mtime int64
	Size  int64
}

// BuildInfo carries values injected at link time.
type BuildInfo struct {
	Version string
	Commit  string
	Date    string
}
