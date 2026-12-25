package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"getmygeo/internal/broker"
	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/logging"
	"getmygeo/internal/orch"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/uci"
)

// appState is the application's view of the configuration, exposed
// to handler modules through the app.ConfigProvider and
// app.FilesProvider interfaces.
//
// The state is a single pointer, replaced atomically on reload.
// Readers take a snapshot with Config() and work with it for the
// duration of one operation; a concurrent reload installs a new
// pointer without disturbing them. No locks are needed because the
// pointer itself is the only mutable datum.
//
// This is deliberately narrower than the orchestrator's Environment:
// handlers never touch the sandbox or scratch allocator directly,
// so this view does not carry them. A handler that needs bytes
// from a file goes through app.App.ReadSandboxFile, which takes
// its own reference on the current environment.
type appState struct {
	path         string
	cfg          atomic.Pointer[uci.Config]
	orch         atomic.Pointer[orch.Orch]
	brokerClient atomic.Pointer[broker.ChildClient]
	cfgMu        sync.Mutex
}

// newAppState builds a provider around an already-parsed
// configuration. The path is remembered so that future reloads can
// re-read the same file.
func newAppState(path string, cfg *uci.Config) *appState {
	s := &appState{path: path}
	s.cfg.Store(cfg)
	return s
}

// SetOrch attaches the orchestrator so FileFor routes stat calls
// through the active sandbox rather than raw os.Stat.
func (s *appState) SetOrch(o *orch.Orch) {
	s.orch.Store(o)
}

// SetBrokerClient attaches the root-broker IPC client so config mutations
// are performed by the privileged parent instead of the child process.
func (s *appState) SetBrokerClient(c *broker.ChildClient) {
	s.brokerClient.Store(c)
}

// Config returns the current configuration. Callers must not
// mutate the returned struct: it may be shared with concurrent
// readers, and a later reload will replace it with a fresh one
// rather than modify the existing pointer.
func (s *appState) Config() *uci.Config {
	return s.cfg.Load()
}

// Store installs a new configuration.
//
// Called from the reload path. The old pointer remains valid until
// the last reader drops it — atomic.Pointer.Store does not free
// anything, it only redirects future Load calls.
func (s *appState) Store(cfg *uci.Config) {
	s.cfg.Store(cfg)
}

// Path returns the configuration file path this provider was
// created for. Used by daemon.check and by the reload machinery
// to re-read the same file.
func (s *appState) Path() string {
	return s.path
}

// ─────────────────────────────────────────────────────────────────────────
//  app.ConfigProvider
// ─────────────────────────────────────────────────────────────────────────

// Lists returns a snapshot of the configured lists, with target
// paths resolved against the current configuration and group
// membership attached from the group table.
//
// The slice is freshly allocated on every call, so the caller may
// keep it, mutate it, or discard it without affecting the
// provider. This is more expensive than returning a cached slice,
// but the call happens at human pace (once per UI refresh), and
// the alternative — caching derived data and invalidating it on
// reload — introduces a whole class of bugs for no measurable
// gain.
//
// Group membership lives in Group.Members, not on the List itself.
// The reverse index built below flips the relation once per call:
// one pass over groups, one pass over lists. For a handful of
// groups and dozens of lists this is microseconds.
func (s *appState) Lists() []app.ListInfo {
	cfg := s.cfg.Load()

	groupOf := make(map[string]string, len(cfg.Lists))
	for i := range cfg.Groups {
		g := &cfg.Groups[i]
		// Анонимная группа недоступна по имени — её member'ы
		// попадают в Ungrouped. Такие группы могут появиться
		// только из ручной правки файла, в UI их нет.
		if g.Name == "" {
			continue
		}
		for _, m := range g.Members {
			groupOf[m] = g.Name
		}
	}

	out := make([]app.ListInfo, 0, len(cfg.Lists))
	for i := range cfg.Lists {
		l := &cfg.Lists[i]
		out = append(out, app.ListInfo{
			Name:     l.Name,
			Type:     l.Type,
			Enabled:  l.Enabled,
			URL:      l.URL,
			Group:    groupOf[l.Name],
			Path:     l.Path,
			Tag:      l.Tag,
			Interval: l.Interval,
			Timezone: l.Timezone,
			At:       l.At,
			Target:   l.TargetPath(cfg),
			OutType:  l.OutType,
		})
	}
	return out
}

// SandboxRoots returns the sandbox roots relevant to the given
// output format.
//
// For "srs" the relevant roots are ConfigDirs — .srs files live
// in the core's config tree. For everything else — OutputDirs.
// An empty outType is treated as "dat" (the default format):
// this matches how TargetPath resolves an unset OutType and
// keeps the validator's behaviour predictable when the client
// omits the field.
func (s *appState) SandboxRoots(outType string) []string {
	cfg := s.cfg.Load()
	if outType == "srs" {
		return cfg.ConfigDirs
	}
	return cfg.OutputDirs
}

// ApplyMutation validates and applies a narrow, typed list or group mutation.
// Under privilege separation it forwards the request to the root broker over
// IPC and reloads the resulting read-only config from disk; in --no-drop-privs
// mode it applies and writes atomically in-process under cfgMu.
func (s *appState) ApplyMutation(mut uci.ConfigMutation) (*uci.Config, error) {
	if client := s.brokerClient.Load(); client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := client.MutateConfig(ctx, mut); err != nil {
			return nil, err
		}
		cfg, err := uci.Load(s.path)
		if err != nil {
			return nil, fmt.Errorf("reload config after mutation: %w", err)
		}
		return cfg, nil
	}

	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()

	cfg, err := uci.Load(s.path)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	if err := uci.ApplyMutation(cfg, mut); err != nil {
		return nil, err
	}
	if err := uci.WriteAtomic(s.path, uci.Encode(cfg)); err != nil {
		return nil, err
	}
	return cfg, nil
}

// DefaultPollTimeout is used when event.wait's payload does not
// carry a timeout.
//
// Ten seconds matches the cadence LuCI uses for its own polling
// and is well below the rpcd exec timeout, so a long-poll that
// times out naturally still reaches the client before rpcd kills
// the shim.
func (s *appState) DefaultPollTimeout() time.Duration {
	return 10 * time.Second
}

// MaxPollTimeout is the upper bound applied to event.wait's
// timeout.
//
// rpcd is configured with a 30-second exec timeout by default on
// OpenWRT. A long-poll that outlives that would be killed before
// its response reached LuCI, producing a broken connection
// instead of a clean timeout. Twenty-five seconds leaves margin
// for transport overhead on a slow router.
func (s *appState) MaxPollTimeout() time.Duration {
	return 25 * time.Second
}

// ─────────────────────────────────────────────────────────────────────────
//  app.FilesProvider
// ─────────────────────────────────────────────────────────────────────────

// FileFor reports the metadata of a list's target file.
//
// The stat is performed on every call, not cached. On a router
// with a handful of lists this is microseconds; caching would
// require invalidation on every update, which is precisely the
// kind of coupling the FilesProvider interface exists to avoid.
//
// The second return value is false when the list does not exist
// in the configuration, or when its target file is not present
// on disk. Distinguishing these two cases is left to the caller:
// for a "files" view, either answer means "nothing to show here".
func (s *appState) FileFor(name string) (app.FileInfo, bool) {
	cfg := s.cfg.Load()

	list := cfg.FindList(name)
	if list == nil {
		logging.L.Debug("provider: file lookup for unknown list",
			"list", name)
		return app.FileInfo{}, false
	}

	path := list.TargetPath(cfg)
	cat := sandbox.Output
	if list.OutType == "srs" {
		cat = sandbox.Configs
	}

	var (
		info os.FileInfo
		err  error
	)
	if o := s.orch.Load(); o != nil {
		err = o.WithEnvironment(func(env *orch.Environment) error {
			var serr error
			info, serr = env.Sandbox.Stat(cat, path)
			return serr
		})
	} else {
		info, err = os.Stat(path)
	}
	if err != nil {
		logging.L.Debug("provider: file not present",
			"list", name, "path", path, "err", err)
		return app.FileInfo{}, false
	}

	return app.FileInfo{
		Path:  path,
		Mtime: info.ModTime().Unix(),
		Size:  info.Size(),
	}, true
}

func (s *appState) GroupNames() []string {
	cfg := s.cfg.Load()
	if len(cfg.Groups) == 0 {
		return nil
	}
	out := make([]string, 0, len(cfg.Groups))
	for i := range cfg.Groups {
		if cfg.Groups[i].Name != "" {
			out = append(out, cfg.Groups[i].Name)
		}
	}
	return out
}

func (s *appState) Groups() []app.GroupInfo {
	cfg := s.cfg.Load()
	out := make([]app.GroupInfo, 0, len(cfg.Groups))
	for i := range cfg.Groups {
		g := &cfg.Groups[i]
		if g.Name == "" {
			continue
		}
		members := make([]string, len(g.Members))
		copy(members, g.Members)
		out = append(out, app.GroupInfo{
			Name:    g.Name,
			Members: members,
		})
	}
	return out
}

// ─────────────────────────────────────────────────────────────────────────
//  Compile-time interface checks
// ─────────────────────────────────────────────────────────────────────────

// The compiler verifies that appState satisfies the interfaces its
// modules declare. A method signature drifting out of sync becomes
// a build error here, rather than a runtime type assertion failure
// somewhere inside a handler.
//
// Both interfaces are declared in app; appState is defined here in
// package main and nothing else checks its shape at compile time.
var (
	_ app.ConfigProvider = (*appState)(nil)
	_ app.FilesProvider  = (*appState)(nil)
)
