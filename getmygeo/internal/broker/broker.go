package broker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/uci"
)

// Broker runs as root, owns privileged socket paths and trusted UCI hook
// definitions, spawns the unprivileged child daemon with inherited FDs, and
// serves bounded hook-trigger requests over a socketpair.
type Broker struct {
	configPath string
	user       string
	runner     *HookRunner
	reloadFn   func() error

	mu    sync.Mutex
	cfgMu sync.Mutex
}

// Options configures a Broker.
type Options struct {
	ConfigPath string
	User       string
	Runner     *HookRunner
}

// New creates a Broker bound to configPath.
func New(opts Options) *Broker {
	runner := opts.Runner
	if runner == nil {
		runner = NewHookRunner(HookRunnerOptions{})
	}
	userName := opts.User
	if userName == "" {
		userName = uci.DefaultDaemonUser
	}
	b := &Broker{
		configPath: opts.ConfigPath,
		user:       userName,
		runner:     runner,
	}
	b.reloadFn = b.ReloadConfig
	return b
}

// Runner returns the underlying debounced HookRunner.
func (b *Broker) Runner() *HookRunner {
	return b.runner
}

// ReloadConfig re-reads trusted hook definitions from configPath.
func (b *Broker) ReloadConfig() error {
	b.cfgMu.Lock()
	defer b.cfgMu.Unlock()

	if err := EnsureConfigReadable(b.configPath, b.user); err != nil {
		return fmt.Errorf("broker: ensure config access: %w", err)
	}
	cfg, err := uci.Load(b.configPath)
	if err != nil {
		return fmt.Errorf("broker: load config: %w", err)
	}
	count := b.runner.SetHooks(cfg.Hooks)
	logging.L.Info("broker: trusted hooks loaded",
		"path", b.configPath,
		"hooks", count,
	)
	return nil
}

// ServeIPC processes requests from the child daemon over conn until EOF,
// context cancellation, or fatal read error.
func (b *Broker) ServeIPC(ctx context.Context, conn io.ReadWriter) error {
	if closer, ok := conn.(io.Closer); ok {
		done := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				_ = closer.Close()
			case <-done:
			}
		}()
		defer close(done)
	}

	br := bufio.NewReaderSize(conn, 8192)
	for {
		var req Request
		if err := readJSONLine(br, &req); err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}
			if errors.Is(err, ErrFrameTooLarge) {
				_ = b.writeResp(conn, Response{OK: false, Error: "frame too large"})
				return err
			}
			_ = b.writeResp(conn, Response{OK: false, Error: "bad request"})
			return err
		}

		resp, fd := b.handleRequestWithFD(req)
		if fd != nil {
			f, ok := conn.(*os.File)
			if !ok {
				_ = fd.Close()
				resp = Response{OK: false, Error: "ipc transport does not support fd passing"}
			} else {
				sendErr := b.writeRespWithFD(f, resp, int(fd.Fd()))
				_ = fd.Close()
				if sendErr != nil {
					if ctx.Err() != nil || errors.Is(sendErr, io.EOF) || errors.Is(sendErr, net.ErrClosed) {
						return nil
					}
					return sendErr
				}
				continue
			}
		}
		if err := b.writeResp(conn, resp); err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
	}
}

func (b *Broker) writeResp(w io.Writer, resp Response) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return writeJSONLine(w, resp)
}

func (b *Broker) writeRespWithFD(w *os.File, resp Response, fd int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return SendJSONWithFD(w, resp, fd)
}

func (b *Broker) handleRequestWithFD(req Request) (Response, *os.File) {
	if req.Op == OpOpenRoot {
		return b.handleOpenRoot(req)
	}
	return b.handleRequest(req), nil
}

func (b *Broker) handleRequest(req Request) Response {
	switch req.Op {
	case OpPing:
		return Response{OK: true, Hooks: b.runner.HookCount()}

	case OpHookTrigger:
		n, err := b.runner.Trigger(req.List, req.Group, req.Changed)
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true, Triggered: n}

	case OpHookSync:
		if err := b.runner.SyncActive(req.Active); err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true}

	case OpReload:
		if err := b.reloadFn(); err != nil {
			logging.L.Warn("broker: config reload failed", "err", err)
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true, Hooks: b.runner.HookCount()}

	case OpConfigMutate:
		if req.Mutation == nil {
			return Response{OK: false, Error: "missing mutation"}
		}
		if err := b.handleConfigMutate(*req.Mutation); err != nil {
			logging.L.Warn("broker: config mutation rejected", "kind", req.Mutation.Kind, "err", err)
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true, Hooks: b.runner.HookCount()}

	case OpCheckFileInUse:
		return b.handleCheckFileInUse(req)

	case OpEnsureConfigAccess:
		b.cfgMu.Lock()
		err := EnsureConfigReadable(b.configPath, b.user)
		b.cfgMu.Unlock()
		if err != nil {
			logging.L.Warn("broker: ensure config access failed", "err", err)
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true}

	default:
		return Response{OK: false, Error: "unknown operation"}
	}
}

func (b *Broker) handleOpenRoot(req Request) (Response, *os.File) {
	if err := validatePathField("path", req.Path); err != nil {
		return Response{OK: false, Error: err.Error()}, nil
	}
	cleaned := filepath.Clean(req.Path)

	b.cfgMu.Lock()
	cfg, err := uci.Load(b.configPath)
	b.cfgMu.Unlock()
	if err != nil {
		return Response{OK: false, Error: fmt.Sprintf("load config: %v", err)}, nil
	}

	allowed, ok := allowedRootsForCategory(cfg, req.Category)
	if !ok {
		return Response{OK: false, Error: fmt.Sprintf("unknown category %q", req.Category)}, nil
	}
	if !containsCleanPath(allowed, cleaned) {
		logging.L.Warn("broker: rejected unconfigured root request",
			"category", req.Category, "path", cleaned)
		return Response{OK: false, Error: fmt.Sprintf("path %s not configured in %s roots", cleaned, req.Category)}, nil
	}

	need := AccessWrite | AccessExec
	if req.Category == "input" {
		need = AccessRead | AccessExec
	}

	uid, gid, groups, err := LookupUser(b.user)
	if err != nil {
		return Response{OK: false, Error: err.Error()}, nil
	}

	dirFile, err := OpenDirForUser(cleaned, uid, gid, groups, need)
	if err != nil {
		return Response{OK: false, Error: err.Error()}, nil
	}
	return Response{OK: true}, dirFile
}

func (b *Broker) handleCheckFileInUse(req Request) Response {
	if req.Category != "output" && req.Category != "configs" {
		return Response{OK: false, Error: fmt.Sprintf("unsupported category %q", req.Category)}
	}
	if err := validatePathField("path", req.Path); err != nil {
		return Response{OK: false, Error: err.Error()}
	}
	cleaned := filepath.Clean(req.Path)

	b.cfgMu.Lock()
	cfg, err := uci.Load(b.configPath)
	b.cfgMu.Unlock()
	if err != nil {
		return Response{OK: false, Error: fmt.Sprintf("load config: %v", err)}
	}

	allowed, ok := allowedRootsForCategory(cfg, req.Category)
	if !ok {
		return Response{OK: false, Error: fmt.Sprintf("unknown category %q", req.Category)}
	}
	rootDir, rel, matched := matchSandboxRelativePath(allowed, cleaned)
	if !matched {
		return Response{OK: false, Error: fmt.Sprintf("path %s not configured in %s roots", cleaned, req.Category)}
	}

	root, err := os.OpenRoot(rootDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Response{OK: true, InUse: false}
		}
		return Response{OK: false, Error: fmt.Sprintf("open root %s: %v", rootDir, err)}
	}
	defer root.Close()

	holder, err := sandbox.CheckRootFileInUse(root, filepath.ToSlash(rel))
	if err != nil {
		return Response{OK: false, Error: err.Error()}
	}
	if holder != nil {
		return Response{OK: true, InUse: true, Holder: holder.String()}
	}
	return Response{OK: true, InUse: false}
}

func matchSandboxRelativePath(roots []string, cleaned string) (rootDir, rel string, ok bool) {
	for _, r := range roots {
		if r == "" {
			continue
		}
		cr := filepath.Clean(r)
		rrel, err := filepath.Rel(cr, cleaned)
		if err != nil || rrel == "." || rrel == ".." || strings.HasPrefix(rrel, ".."+string(os.PathSeparator)) {
			continue
		}
		return cr, rrel, true
	}
	return "", "", false
}

func allowedRootsForCategory(cfg *uci.Config, category string) ([]string, bool) {
	switch category {
	case "tmp":
		return cfg.TmpDirs, true
	case "output":
		return cfg.OutputDirs, true
	case "configs":
		return cfg.ConfigDirs, true
	case "state":
		return cfg.StateDirs, true
	case "input":
		return cfg.InputDirs, true
	default:
		return nil, false
	}
}

func containsCleanPath(roots []string, target string) bool {
	for _, r := range roots {
		if r == "" {
			continue
		}
		if filepath.Clean(r) == target {
			return true
		}
	}
	return false
}

func (b *Broker) handleConfigMutate(mut uci.ConfigMutation) error {
	b.cfgMu.Lock()
	defer b.cfgMu.Unlock()

	cfg, err := uci.Load(b.configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if err := uci.ApplyMutation(cfg, mut); err != nil {
		return err
	}
	if err := uci.WriteAtomic(b.configPath, uci.Encode(cfg)); err != nil {
		return err
	}
	if err := EnsureConfigReadable(b.configPath, b.user); err != nil {
		logging.L.Warn("broker: ensure config access failed", "path", b.configPath, "err", err)
	}
	b.runner.SetHooks(cfg.Hooks)
	return nil
}

// SpawnConfig carries the arguments and inherited files for launching the
// unprivileged child daemon.
type SpawnConfig struct {
	ExePath       string
	ChildArgs     []string
	AdminListener *os.File
	RpcdListener  *os.File
	LogFile       *os.File
}

// RunChild creates a socketpair, spawns the unprivileged child daemon with
// ExtraFiles=[ipc(fd3), adminListener(fd4), rpcdListener(fd5)], serves IPC
// until the child exits or ctx is cancelled, and drains pending hooks.
func (b *Broker) RunChild(ctx context.Context, sc SpawnConfig) error {
	uid, gid, groups, err := LookupUser(b.user)
	if err != nil {
		return fmt.Errorf("%w (create user %q or pass --no-drop-privs)", err, b.user)
	}
	if !isRoot() {
		return fmt.Errorf("broker: must run as root to drop privileges to %q (or pass --no-drop-privs)", b.user)
	}

	parentSock, childSock, err := SocketPair()
	if err != nil {
		return err
	}
	defer parentSock.Close()

	exe := sc.ExePath
	if exe == "" {
		exe, err = os.Executable()
		if err != nil {
			childSock.Close()
			return fmt.Errorf("broker: resolve executable: %w", err)
		}
	}

	extraFiles := []*os.File{childSock, sc.AdminListener, sc.RpcdListener}
	brokerEnv := []string{
		"GETMYGEO_BROKER_FD=3",
		"GETMYGEO_ADMIN_FD=4",
		"GETMYGEO_RPCD_FD=5",
	}
	if sc.LogFile != nil {
		extraFiles = append(extraFiles, sc.LogFile)
		brokerEnv = append(brokerEnv, "GETMYGEO_LOG_FD=6")
	}

	var exeFile *os.File
	execPath := exe
	if shouldUseExeFD() {
		f, oerr := openExecutableRO(exe)
		if oerr != nil {
			childSock.Close()
			if sc.AdminListener != nil {
				sc.AdminListener.Close()
			}
			if sc.RpcdListener != nil {
				sc.RpcdListener.Close()
			}
			if sc.LogFile != nil {
				sc.LogFile.Close()
			}
			return fmt.Errorf("broker: open executable: %w", oerr)
		}
		exeFile = f
		exeFD := 3 + len(extraFiles)
		extraFiles = append(extraFiles, exeFile)
		execPath = fmt.Sprintf("/proc/self/fd/%d", exeFD)
		brokerEnv = append(brokerEnv, fmt.Sprintf("GETMYGEO_EXE_FD=%d", exeFD))
	}

	cmd := exec.Command(execPath, sc.ChildArgs...)
	if exeFile != nil && len(cmd.Args) > 0 {
		cmd.Args[0] = exe
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = filterChildEnv(os.Environ(), brokerEnv)
	cmd.ExtraFiles = extraFiles
	setChildCredentials(cmd, uid, gid, groups)

	if err := cmd.Start(); err != nil {
		childSock.Close()
		if sc.AdminListener != nil {
			sc.AdminListener.Close()
		}
		if sc.RpcdListener != nil {
			sc.RpcdListener.Close()
		}
		if sc.LogFile != nil {
			sc.LogFile.Close()
		}
		if exeFile != nil {
			exeFile.Close()
		}
		return fmt.Errorf("broker: start child: %w", err)
	}
	// Child owns its copies of the inherited descriptors now.
	childSock.Close()
	if sc.AdminListener != nil {
		sc.AdminListener.Close()
	}
	if sc.RpcdListener != nil {
		sc.RpcdListener.Close()
	}
	if sc.LogFile != nil {
		sc.LogFile.Close()
	}
	if exeFile != nil {
		exeFile.Close()
	}

	logging.L.Info("broker: child started",
		"pid", cmd.Process.Pid,
		"user", b.user,
		"uid", uid,
		"gid", gid,
	)

	ipcDone := make(chan error, 1)
	go func() {
		ipcDone <- b.ServeIPC(ctx, parentSock)
	}()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	var childErr error
	select {
	case <-ctx.Done():
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case childErr = <-waitDone:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			childErr = <-waitDone
		}
	case childErr = <-waitDone:
	}

	_ = parentSock.Close()
	<-ipcDone

	flushCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := b.runner.Close(flushCtx); err != nil {
		logging.L.Warn("broker: hook drain timed out", "err", err)
	}

	return childErr
}

// ChildClient sends bounded requests from the unprivileged child daemon to
// the root broker over a socketpair or net.Pipe.
type ChildClient struct {
	mu   sync.Mutex
	rw   io.ReadWriteCloser
	br   *bufio.Reader
	dead bool
}

// NewChildClient wraps an open IPC stream (typically fd 3 from ExtraFiles).
func NewChildClient(rw io.ReadWriteCloser) *ChildClient {
	return &ChildClient{
		rw: rw,
		br: bufio.NewReaderSize(rw, 8192),
	}
}

// OpenChildClientFromFD wraps an inherited file descriptor number (default 3).
func OpenChildClientFromFD(fd uintptr) *ChildClient {
	f := os.NewFile(fd, "broker-ipc")
	if f == nil {
		return nil
	}
	return NewChildClient(f)
}

// Close closes the IPC channel.
func (c *ChildClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return nil
	}
	c.dead = true
	return c.rw.Close()
}

// Ping checks connectivity to the broker.
func (c *ChildClient) Ping(ctx context.Context) (Response, error) {
	return c.call(ctx, Request{Op: OpPing})
}

// Reload asks the broker to re-read trusted hook configuration from disk.
func (c *ChildClient) Reload(ctx context.Context) error {
	resp, err := c.call(ctx, Request{Op: OpReload})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("broker reload: %s", resp.Error)
	}
	return nil
}

// EnsureConfigAccess asks the root broker to restore read-only group access
// (0640 root:<daemon_user-gid>) on the UCI config file if an external tool
// such as OpenWrt libuci replaced it with stricter permissions.
func (c *ChildClient) EnsureConfigAccess(ctx context.Context) error {
	resp, err := c.call(ctx, Request{Op: OpEnsureConfigAccess})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("broker ensure config access: %s", resp.Error)
	}
	return nil
}

// TriggerHook notifies the broker that listName in groupName changed.
// Implements orch.HookTrigger.
func (c *ChildClient) TriggerHook(ctx context.Context, listName, groupName string, changed bool) error {
	if !changed {
		return nil
	}
	resp, err := c.call(ctx, Request{
		Op:      OpHookTrigger,
		List:    listName,
		Group:   groupName,
		Changed: true,
	})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("broker hook.trigger: %s", resp.Error)
	}
	return nil
}

// SyncActive sends the current snapshot of in-flight list updates to the
// broker so debounced hooks wait for matching batch runs to finish.
func (c *ChildClient) SyncActive(ctx context.Context, active []ActiveRun) error {
	if len(active) > MaxActiveRuns {
		active = active[:MaxActiveRuns]
	}
	resp, err := c.call(ctx, Request{
		Op:     OpHookSync,
		Active: active,
	})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("broker hook.sync: %s", resp.Error)
	}
	return nil
}

// MutateConfig sends a narrow, typed list/group mutation to the root broker
// so the unprivileged child never needs write permission on the UCI config.
func (c *ChildClient) MutateConfig(ctx context.Context, mut uci.ConfigMutation) error {
	resp, err := c.call(ctx, Request{
		Op:       OpConfigMutate,
		Mutation: &mut,
	})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("broker config.mutate: %s", resp.Error)
	}
	return nil
}

// CheckFileInUse asks the root broker to inspect open file descriptors and
// memory mappings across all accessible processes (including root-owned VPN
// cores) for the given output/configs file path.
func (c *ChildClient) CheckFileInUse(ctx context.Context, category, path string) (holder string, inUse bool, err error) {
	resp, err := c.call(ctx, Request{
		Op:       OpCheckFileInUse,
		Category: category,
		Path:     path,
	})
	if err != nil {
		return "", false, err
	}
	if !resp.OK {
		return "", false, fmt.Errorf("broker sandbox.check_in_use: %s", resp.Error)
	}
	return resp.Holder, resp.InUse, nil
}

// OpenRoot asks the root broker to open a configured sandbox directory and
// return its directory descriptor over SCM_RIGHTS. The broker validates that
// path is listed under category in its own trusted UCI config.
func (c *ChildClient) OpenRoot(ctx context.Context, category, path string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return nil, errors.New("broker: ipc channel closed")
	}
	f, ok := c.rw.(*os.File)
	if !ok {
		return nil, errors.New("broker: ipc transport does not support fd passing")
	}
	if c.br.Buffered() != 0 {
		return nil, errors.New("broker: unexpected buffered bytes before sandbox.open_root")
	}

	if d, ok := ctx.Deadline(); ok {
		_ = f.SetDeadline(d)
		defer func() { _ = f.SetDeadline(time.Time{}) }()
	}

	req := Request{Op: OpOpenRoot, Category: category, Path: path}
	if err := writeJSONLine(f, req); err != nil {
		return nil, fmt.Errorf("broker: send %s: %w", req.Op, err)
	}
	var resp Response
	dirFile, err := RecvJSONWithFD(f, &resp)
	if err != nil {
		if dirFile != nil {
			_ = dirFile.Close()
		}
		return nil, fmt.Errorf("broker: read %s: %w", req.Op, err)
	}
	if !resp.OK {
		if dirFile != nil {
			_ = dirFile.Close()
		}
		return nil, fmt.Errorf("broker sandbox.open_root: %s", resp.Error)
	}
	if dirFile == nil {
		return nil, errors.New("broker sandbox.open_root: missing directory descriptor")
	}
	return dirFile, nil
}

func (c *ChildClient) call(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return Response{}, errors.New("broker: ipc channel closed")
	}

	if d, ok := ctx.Deadline(); ok {
		if dl, ok := c.rw.(interface{ SetDeadline(time.Time) error }); ok {
			_ = dl.SetDeadline(d)
			defer func() { _ = dl.SetDeadline(time.Time{}) }()
		}
	}

	if err := writeJSONLine(c.rw, req); err != nil {
		return Response{}, fmt.Errorf("broker: send %s: %w", req.Op, err)
	}
	var resp Response
	if err := readJSONLine(c.br, &resp); err != nil {
		return Response{}, fmt.Errorf("broker: read %s: %w", req.Op, err)
	}
	return resp, nil
}

// allowedChildEnvKeys restricts variables inherited from the root broker
// environment so secrets, tokens, LD_PRELOAD, GODEBUG, and spoofed
// GETMYGEO_* descriptors are never passed to the unprivileged child.
var allowedChildEnvKeys = map[string]bool{
	"PATH":          true,
	"HOME":          true,
	"TZ":            true,
	"LANG":          true,
	"LC_ALL":        true,
	"GOMEMLIMIT":    true,
	"GOGC":          true,
	"SSL_CERT_FILE": true,
	"SSL_CERT_DIR":  true,
	"HTTP_PROXY":    true,
	"HTTPS_PROXY":   true,
	"NO_PROXY":      true,
	"ALL_PROXY":     true,
	"http_proxy":    true,
	"https_proxy":   true,
	"no_proxy":      true,
	"all_proxy":     true,
}

func filterChildEnv(environ, extra []string) []string {
	out := make([]string, 0, len(extra)+8)
	for _, entry := range environ {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if allowedChildEnvKeys[k] {
			out = append(out, entry)
		}
	}
	return append(out, extra...)
}
