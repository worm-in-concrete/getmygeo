// Command getmygeo is the daemon, CLI, and rpcd shim in one binary.
//
// The binary has several modes of operation, selected by the first
// positional argument after flags:
//
//	daemon   run the long-lived daemon
//	call     send one command to a running daemon
//	rpcd     speak the rpcd JSON-RPC protocol on stdin/stdout
//	check    diagnose configuration and environment
//	version  print build information
//
// Flag precedence for paths: -c / -s on the command line, then the
// environment variables GETMYGEO_CONFIG / GETMYGEO_SOCK, then the
// compiled-in defaults. The same precedence applies to the logging
// format override.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/syslog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"getmygeo/internal/audit"
	"getmygeo/internal/broker"
	"getmygeo/internal/cli"
	"getmygeo/internal/converters/pipeline"
	"getmygeo/internal/getmygeo/access"
	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/getmygeo/daemon"
	"getmygeo/internal/getmygeo/event"
	"getmygeo/internal/getmygeo/group"
	"getmygeo/internal/getmygeo/list"
	"getmygeo/internal/getmygeo/meta"
	"getmygeo/internal/logging"
	"getmygeo/internal/orch"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/state"
	"getmygeo/internal/store"
	"getmygeo/internal/transports/rpcd"
	"getmygeo/internal/transports/socket"
	"getmygeo/internal/uci"
	"getmygeo/internal/version"
)

// Build information. Filled at link time via -ldflags.
var (
	buildVersion = "dev"
	buildCommit  = "none"
	buildDate    = "unknown"
)

// Command-line flags. Parsed once in main before any mode runs.
var (
	flagConfig = flag.String("c", "",
		"config path (default /etc/config/getmygeo or $GETMYGEO_CONFIG)")
	flagSocket = flag.String("s", "",
		"admin socket path (default /var/run/getmygeo.sock or $GETMYGEO_SOCK)")
	flagRpcdSocket = flag.String("rpcd-socket", "",
		"rpcd socket path (default /var/run/getmygeo-rpcd.sock or $GETMYGEO_RPCD_SOCK)")
	flagDebug = flag.Bool("debug", false,
		"force debug logging (overrides config)")
	flagFormat = flag.String("format", "",
		"log format: text|json (overrides config)")
	flagLogFile = flag.String("logfile", defaultLogPath,
		"log file path; '-' for syslog, 'stderr' for stderr")
	flagLogClear = flag.Bool("clear", true,
		"rotate existing .log into .old and start fresh at startup")
	flagLogMaxKB = flag.Int("log-max-kb", logging.DefaultLogMaxKB,
		"max .log size in KiB before rotating into .old (0 disables rotation)")
	flagLogOldMaxKB = flag.Int("log-old-max-kb", logging.DefaultLogOldMaxKB,
		"max .old size in KiB; oldest data is discarded (0 disables .old)")
	flagNoDropPrivs = flag.Bool("no-drop-privs", false,
		"run daemon in-process without dropping privileges to daemon_user")
	flagUser = flag.String("user", "",
		"unprivileged user for child daemon (overrides UCI daemon_user)")
	flagBrokerChild = flag.Bool("broker-child", false,
		"internal: run as unprivileged child process spawned by broker")
)

var flagClearExplicit bool

const (
	defaultConfigPath     = "/etc/config/getmygeo"
	defaultSocketPath     = "/var/run/getmygeo.sock"
	defaultRpcdSocketPath = "/var/run/getmygeo-rpcd.sock"
	defaultLogPath        = "/var/log/getmygeo.log"
)

func main() {
	// Close the inherited read-only executable descriptor immediately in
	// --broker-child before flag parsing, logging init, or any other work.
	closeInheritedExeFD()

	flag.Usage = usage
	flag.Parse()
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "clear" {
			flagClearExplicit = true
		}
	})

	// Apply a fallback timezone from the OpenWRT configuration
	// before any code touches time.Now. Go reads TZ from the
	// environment; on OpenWRT, TZ is usually not exported to
	// service processes, so the daemon would otherwise run in UTC
	// even though the interactive shell shows local time.
	applyTimezone()

	// Initial logger for the CLI path. Debug is controlled by
	// -debug so that a clean invocation prints only errors and
	// warnings. The daemon path re-initialises later, after the
	// config is loaded, and takes Debug from either the flag or
	// the UCI setting — whichever is on.
	//
	// This logger stays on stderr, never on stdout: the CLI prints
	// its JSON response to stdout, and mixing log lines into that
	// stream would break `getmygeo meta.version | jq`.
	logging.Init(logging.Options{
		Sink:   logging.NewStderrSink(),
		Debug:  *flagDebug,
		Format: logging.FormatText,
	})
	defer logging.Recover(context.Background())

	if flag.NArg() == 0 {
		usage()
		os.Exit(1)
	}

	cmd := flag.Arg(0)
	args := flag.Args()[1:]

	switch cmd {
	case "daemon":
		runDaemon()
	case "call":
		runCall(args)
	case "rpcd":
		runRPCd()
	case "check":
		runCheck()
	case "check-update":
		runCheckUpdate()
	case "version":
		runVersion()
	default:
		// Everything else is treated as a tag: "meta.help",
		// "list.all", and so on. The registry built
		// from the panel decides whether the tag exists; if it
		// does not, the user sees the usage listing instead of a
		// bare error.
		//
		// This also routes the bare word "help" through the
		// registry, which recognises it and prints the full
		// command list.
		runCall(append([]string{cmd}, args...))
	}
}

func usage() {
	fmt.Fprintln(os.Stderr,
		"Usage: getmygeo [-c config] [-s socket] [--rpcd-socket path] [-debug] [-format text|json]")
	fmt.Fprintln(os.Stderr,
		"                 [-logfile path|-|stderr] [-clear=true|false] [-log-max-kb N] [-log-old-max-kb N]")
	fmt.Fprintln(os.Stderr,
		"                 [--no-drop-privs] [--user name] <command> [args]")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Daemon:")
	fmt.Fprintln(os.Stderr, "  daemon              run the daemon in the foreground")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Client:")
	fmt.Fprintln(os.Stderr, "  call <tag> [json]   send one command to a running daemon")
	fmt.Fprintln(os.Stderr, "  help [command]      list registered RPC commands and flags")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "rpcd:")
	fmt.Fprintln(os.Stderr, "  rpcd                speak the rpcd protocol on stdin/stdout")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Diagnostics:")
	fmt.Fprintln(os.Stderr, "  check               diagnose configuration and environment")
	fmt.Fprintln(os.Stderr, "  check-update        check GitHub Releases for a newer version")
	fmt.Fprintln(os.Stderr, "  version             print build information")
}

// ─────────────────────────────────────────────────────────────────────────
//  Path resolution
// ─────────────────────────────────────────────────────────────────────────

// configPath returns the effective config path.
// Precedence: flag, environment, default.
func configPath() string {
	if *flagConfig != "" {
		return *flagConfig
	}
	if p := os.Getenv("GETMYGEO_CONFIG"); p != "" {
		return p
	}
	return defaultConfigPath
}

// socketPath returns the effective socket path.
// Precedence: flag, environment, default.
func socketPath() string {
	if *flagSocket != "" {
		return *flagSocket
	}
	if p := os.Getenv("GETMYGEO_SOCK"); p != "" {
		return p
	}
	return defaultSocketPath
}

// rpcdSocketPath returns the effective rpcd socket path.
// Precedence: --rpcd-socket, $GETMYGEO_RPCD_SOCK, explicit -s (for legacy
// callers), default.
func rpcdSocketPath(forClient bool) string {
	if *flagRpcdSocket != "" {
		return *flagRpcdSocket
	}
	if p := os.Getenv("GETMYGEO_RPCD_SOCK"); p != "" {
		return p
	}
	if forClient && *flagSocket != "" {
		return *flagSocket
	}
	return defaultRpcdSocketPath
}

// ─────────────────────────────────────────────────────────────────────────
//  Timezone
// ─────────────────────────────────────────────────────────────────────────

// applyTimezone sets time.Local from the OpenWRT zonename if the
// environment did not already provide a timezone.
//
// Go's runtime looks only at the TZ environment variable. On
// OpenWRT, TZ is not exported to service processes; the timezone is
// stored in /etc/config/system as `option zonename`. Reading it
// here makes the daemon's logs and scheduling match the operator's
// wall clock instead of UTC.
//
// This runs before any goroutine starts, so writing to the package
// level time.Local is safe. If the file is absent or unreadable —
// for example on a development host — the process stays on UTC,
// which is the same behaviour as before.
func applyTimezone() {
	if os.Getenv("TZ") != "" {
		return
	}

	if name := readSystemZonename(); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			time.Local = loc
			return
		}
	}

	if data, err := os.ReadFile("/etc/TZ"); err == nil {
		name := trimLine(data)
		if loc, err := time.LoadLocation(name); err == nil {
			time.Local = loc
		}
	}
}

// readSystemZonename scans /etc/config/system for the zonename
// option. Returns an empty string if the file is missing, empty, or
// lacks the option.
func readSystemZonename() string {
	data, err := os.ReadFile("/etc/config/system")
	if err != nil {
		return ""
	}
	for _, line := range splitLines(data) {
		fields := splitFields(line)
		if len(fields) >= 3 &&
			fields[0] == "option" &&
			fields[1] == "zonename" {
			return fields[2]
		}
	}
	return ""
}

// trimLine returns the first line of data with whitespace removed.
func trimLine(data []byte) string {
	for i, b := range data {
		if b == '\n' || b == '\r' {
			data = data[:i]
			break
		}
	}
	return trimSpace(string(data))
}

// splitLines is a minimal line splitter for config files.
func splitLines(data []byte) []string {
	var lines []string
	start := 0
	for i, b := range data {
		if b == '\n' {
			lines = append(lines, string(data[start:i]))
			start = i + 1
		}
	}
	if start < len(data) {
		lines = append(lines, string(data[start:]))
	}
	return lines
}

// splitFields splits a line on runs of spaces and tabs, dropping
// the surrounding quotes from quoted values.
func splitFields(line string) []string {
	var out []string
	var sb []byte
	quote := byte(0)

	flush := func() {
		if len(sb) > 0 {
			out = append(out, string(sb))
			sb = sb[:0]
		}
	}

	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				sb = append(sb, c)
			}
		case c == '\'' || c == '"':
			quote = c
		case c == ' ' || c == '\t' || c == '\r':
			flush()
		case c == '#':
			i = len(line)
		default:
			sb = append(sb, c)
		}
	}
	flush()
	return out
}

func trimSpace(s string) string {
	start := 0
	for start < len(s) && (s[start] == ' ' || s[start] == '\t' ||
		s[start] == '\r' || s[start] == '\n') {
		start++
	}
	end := len(s)
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' ||
		s[end-1] == '\r' || s[end-1] == '\n') {
		end--
	}
	return s[start:end]
}

// ─────────────────────────────────────────────────────────────────────────
//  daemon
// ─────────────────────────────────────────────────────────────────────────

// runDaemon starts the long-lived server.
//
// Sequence:
//
//  1. Load the configuration. A failure here is fatal: without
//     config there is nothing to serve.
//  2. Rebuild the logging chain around what the config asked for.
//  3. Build the initial Environment: config, sandbox, scratch.
//  4. Construct the store, orchestrator, and the App context.
//  5. Install every handler module through its Register.
//  6. Open the socket, start the accept loop.
//  7. On signal, cancel the context, drain pipelines, close sinks.
func runDaemon() {
	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := uci.Load(configPath())
	if err != nil {
		logging.L.Error("fatal: cannot load config",
			"path", configPath(),
			"err", err,
		)
		os.Exit(1)
	}

	// Rebuild the logging chain around the loaded config. The old
	// sink from main is a stderr WriterSink with a no-op Close, so
	// dropping the reference to it leaks nothing.
	sink := pickSink()
	defer sink.Close()

	logging.Init(logging.Options{
		Sink:   sink,
		Debug:  *flagDebug || cfg.Debug,
		Format: pickFormat(cfg),
	})

	logging.L.Info("daemon starting",
		"config", configPath(),
		"admin_socket", socketPath(),
		"rpcd_socket", rpcdSocketPath(false),
		"no_drop_privs", *flagNoDropPrivs,
		"broker_child", *flagBrokerChild,
		"version", buildVersion,
		"commit", buildCommit,
		"go", runtime.Version(),
	)
	logging.L.Info("config loaded",
		"path", configPath(),
		"lists", len(cfg.Lists),
		"hooks", len(cfg.Hooks),
		"debug", cfg.Debug,
		"auto_update", cfg.AutoUpdate,
		"update_interval_min", cfg.UpdateInterval,
		"timezone", cfg.Timezone,
		"tmp_dirs", cfg.TmpDirs,
		"output_dirs", cfg.OutputDirs,
		"config_dirs", cfg.ConfigDirs,
		"state_dirs", cfg.StateDirs,
		"input_dirs", cfg.InputDirs,
	)

	// Default mode: root broker opens dual sockets, keeps trusted hook config,
	// and spawns this binary with --broker-child as the unprivileged user.
	if !*flagBrokerChild && !*flagNoDropPrivs {
		runBrokerParent(ctx, cfg, sink)
		return
	}

	var (
		adminLn      *socket.Listener
		rpcdLn       *socket.Listener
		hookTrigger  orch.HookTrigger
		reloadHooks  func(c *uci.Config)
		closeHooks   func(ctx context.Context)
		brokerClient *broker.ChildClient
	)

	if *flagBrokerChild {
		var err error
		brokerFD := parseInheritedFD("GETMYGEO_BROKER_FD", 3)
		adminFD := parseInheritedFD("GETMYGEO_ADMIN_FD", 4)
		rpcdFD := parseInheritedFD("GETMYGEO_RPCD_FD", 5)

		brokerClient = broker.OpenChildClientFromFD(brokerFD)
		if brokerClient == nil {
			logging.L.Error("fatal: missing broker ipc descriptor", "fd", brokerFD)
			os.Exit(1)
		}
		defer brokerClient.Close()
		hookTrigger = brokerHookBridge{client: brokerClient}
		reloadHooks = func(_ *uci.Config) {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := brokerClient.Reload(rctx); err != nil {
				logging.L.Warn("broker: reload notification failed", "err", err)
			}
		}

		adminLn, err = socket.NewListenerFromFile(os.NewFile(adminFD, "admin-sock"), socketPath())
		if err != nil {
			logging.L.Error("fatal: cannot wrap admin socket fd", "fd", adminFD, "err", err)
			os.Exit(1)
		}
		defer adminLn.Close()

		rpcdLn, err = socket.NewListenerFromFile(os.NewFile(rpcdFD, "rpcd-sock"), rpcdSocketPath(false))
		if err != nil {
			logging.L.Error("fatal: cannot wrap rpcd socket fd", "fd", rpcdFD, "err", err)
			os.Exit(1)
		}
		defer rpcdLn.Close()
	} else {
		logging.L.Warn("daemon running without privilege separation (--no-drop-privs)")
		runner := broker.NewHookRunner(broker.HookRunnerOptions{})
		runner.SetHooks(cfg.Hooks)
		hookTrigger = localHookBridge{runner: runner}
		reloadHooks = func(c *uci.Config) {
			runner.SetHooks(c.Hooks)
		}
		closeHooks = func(c context.Context) {
			if err := runner.Close(c); err != nil {
				logging.L.Warn("hooks: drain failed", "err", err)
			}
		}

		var err error
		adminLn, rpcdLn, err = openDualListeners(false)
		if err != nil {
			logging.L.Error("fatal: cannot open sockets", "err", err)
			os.Exit(1)
		}
		defer adminLn.Close()
		defer rpcdLn.Close()
	}

	// Build the initial environment before anything else touches
	// the sandbox. If this fails, no partial state is created.
	if removed := uci.CleanTempFiles(configPath()); removed > 0 {
		logging.L.Info("uci: removed orphaned temp config files", "count", removed)
	}

	env, err := buildEnvironment(cfg, brokerClient)
	if err != nil {
		logging.L.Error("fatal: cannot build environment", "err", err)
		os.Exit(1)
	}

	validSidecars := make(map[string]bool, len(cfg.Lists))
	for i := range cfg.Lists {
		l := &cfg.Lists[i]
		if l.OutType == "" || l.OutType == "dat" {
			validSidecars[app.InspectSidecarFileName(l.Name)] = true
		}
	}
	env.Sandbox.CleanOrphans(validSidecars)

	ring := store.New[audit.Entry]()

	metaStore := state.New(stateFilePath(cfg))
	if err := metaStore.Load(env.Sandbox); err != nil {
		logging.L.Warn("state: initial load failed, starting empty",
			"path", metaStore.Path(), "err", err)
	}

	orchestrator := orch.New(ctx, ring, env, 2)
	orchestrator.SetMetaStore(metaStore)
	orchestrator.SetHookTrigger(hookTrigger)
	orchestrator.StartScheduler()

	state := newAppState(configPath(), cfg)
	state.SetOrch(orchestrator)
	if brokerClient != nil {
		state.SetBrokerClient(brokerClient)
	}

	// The App is the single dependency container every handler
	// module reads from. Fields are populated once, before any
	// module is installed; after this point, modules only read.
	a := &app.App{
		Store:  ring,
		Orch:   orchestrator,
		Config: state,
		Files:  state,

		ReloadFn: func() error {
			return reloadAll(configPath(), state, orchestrator, brokerClient, reloadHooks)
		},
		CheckFileInUseFn: func() func(context.Context, sandbox.Category, string) (string, bool, error) {
			if brokerClient == nil {
				return nil
			}
			return func(c context.Context, cat sandbox.Category, targetPath string) (string, bool, error) {
				return brokerClient.CheckFileInUse(c, cat.String(), targetPath)
			}
		}(),
		ShutdownFn: stop,

		Build: app.BuildInfo{
			Version: buildVersion,
			Commit:  buildCommit,
			Date:    buildDate,
		},
		StartedAt: time.Now(),
	}

	// Enforce declared per-command Access levels via access.Policy.
	pnl := wireframe.NewPanel(access.New())

	// Install modules. Order does not matter for correctness:
	// each Register is idempotent through a.Module, and module
	// dependencies (when they exist) pull each other in
	// transitively. The list below is the complete set of
	// top-level namespaces.
	meta.Register(pnl, a)
	daemon.Register(pnl, a)
	list.Register(pnl, a)
	group.Register(pnl, a)
	event.Register(pnl, a)

	logging.L.Info("modules installed",
		"modules", a.Modules(),
	)

	adminSrv := socket.NewServer(adminLn, socket.ServerOptions{
		Transport: wireframe.Transport("socket"),
	})
	rpcdSrv := socket.NewServer(rpcdLn, socket.ServerOptions{
		Transport: wireframe.Transport("rpcd"),
	})

	errCh := make(chan error, 2)
	go func() {
		errCh <- adminSrv.Serve(ctx, pnl)
	}()
	go func() {
		errCh <- rpcdSrv.Serve(ctx, pnl)
	}()

	var serveErr error
	for i := 0; i < 2; i++ {
		if err := <-errCh; err != nil && serveErr == nil {
			serveErr = err
			stop()
		}
	}
	if serveErr != nil {
		logging.L.Error("serve failed", "err", serveErr)
		os.Exit(1)
	}

	// Drain in-flight pipeline runs before closing hooks and sinks.
	logging.L.Info("daemon draining orchestrator")
	orchestrator.Wait()
	if closeHooks != nil {
		drainCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		closeHooks(drainCtx)
		cancel()
	}
	logging.L.Info("daemon stopped")
}

func runBrokerParent(ctx context.Context, cfg *uci.Config, logSink logging.Sink) {
	userName := *flagUser
	if userName == "" {
		userName = cfg.DaemonUser
	}
	if userName == "" {
		userName = uci.DefaultDaemonUser
	}

	adminLn, rpcdLn, err := openDualListeners(true)
	if err != nil {
		logging.L.Error("fatal: cannot open broker sockets", "err", err)
		os.Exit(1)
	}
	defer adminLn.Close()
	defer rpcdLn.Close()

	adminFile, err := adminLn.File()
	if err != nil {
		logging.L.Error("fatal: cannot dup admin socket", "err", err)
		os.Exit(1)
	}
	rpcdFile, err := rpcdLn.File()
	if err != nil {
		adminFile.Close()
		logging.L.Error("fatal: cannot dup rpcd socket", "err", err)
		os.Exit(1)
	}

	childLogArg := *flagLogFile
	var (
		childLogFile *os.File
		logDone      chan struct{}
	)
	if rs, ok := logSink.(*logging.RotatingFileSink); ok {
		logR, logW, perr := os.Pipe()
		if perr != nil {
			logging.L.Warn("broker: cannot open log pipe for child, falling back to stderr", "err", perr)
			childLogArg = "stderr"
		} else {
			childLogFile = logW
			childLogArg = "fd"
			logDone = make(chan struct{})
			go func() {
				defer close(logDone)
				drainLogPipe(logR, rs)
			}()
		}
	}

	if removed := uci.CleanTempFiles(configPath()); removed > 0 {
		logging.L.Info("broker: removed orphaned temp config files", "count", removed)
	}
	if err := broker.EnsureConfigReadable(configPath(), userName); err != nil {
		logging.L.Warn("broker: ensure config access failed", "path", configPath(), "err", err)
	}

	b := broker.New(broker.Options{
		ConfigPath: configPath(),
		User:       userName,
	})
	b.Runner().SetHooks(cfg.Hooks)

	childArgs := []string{
		"-c", configPath(),
		"-s", socketPath(),
		"--rpcd-socket", rpcdSocketPath(false),
		"-logfile", childLogArg,
		"--broker-child",
	}
	if *flagDebug {
		childArgs = append(childArgs, "-debug")
	}
	if *flagFormat != "" {
		childArgs = append(childArgs, "-format", *flagFormat)
	}
	childArgs = append(childArgs, "daemon")

	runErr := b.RunChild(ctx, broker.SpawnConfig{
		ChildArgs:     childArgs,
		AdminListener: adminFile,
		RpcdListener:  rpcdFile,
		LogFile:       childLogFile,
	})
	if logDone != nil {
		<-logDone
	}
	if runErr != nil && ctx.Err() == nil {
		logging.L.Error("broker: child exited with error", "err", runErr)
		os.Exit(1)
	}
	logging.L.Info("broker stopped")
}

func openDualListeners(applyChown bool) (adminLn, rpcdLn *socket.Listener, err error) {
	adminCfg := socket.ListenerConfig{
		Path: socketPath(),
		Mode: 0660,
	}
	rpcdCfg := socket.ListenerConfig{
		Path: rpcdSocketPath(false),
		Mode: 0660,
	}
	if applyChown {
		adminCfg.Chown = true
		adminCfg.OwnerUID = 0
		adminCfg.OwnerGID = 0

		rpcdCfg.Chown = true
		rpcdCfg.OwnerUID = 0
		if gid, gerr := broker.LookupGroup("rpcd"); gerr == nil {
			rpcdCfg.OwnerGID = gid
		} else {
			logging.L.Warn("broker: group rpcd not found, keeping root:root on rpcd socket",
				"err", gerr)
			rpcdCfg.OwnerGID = 0
		}
	}

	adminLn = socket.NewListener(adminCfg)
	if err := adminLn.Open(); err != nil {
		return nil, nil, fmt.Errorf("admin socket %s: %w", adminCfg.Path, err)
	}

	rpcdLn = socket.NewListener(rpcdCfg)
	if err := rpcdLn.Open(); err != nil {
		adminLn.Close()
		return nil, nil, fmt.Errorf("rpcd socket %s: %w", rpcdCfg.Path, err)
	}
	return adminLn, rpcdLn, nil
}

// buildEnvironment assembles a fresh Environment from a config.
//
// On any failure the partially built resources are released and
// the original error is returned. This is the only place sandbox
// and scratch are constructed, so the reload path and the initial
// startup produce identical environments from identical configs.
func stateFilePath(cfg *uci.Config) string {
	dir := uci.DefaultStateDir
	if len(cfg.StateDirs) > 0 && cfg.StateDirs[0] != "" {
		dir = cfg.StateDirs[0]
	}
	return filepath.Join(dir, state.FileName)
}

func buildEnvironment(cfg *uci.Config, bc *broker.ChildClient) (*orch.Environment, error) {
	roots := sandbox.Roots{
		Tmp:     cfg.TmpDirs,
		Output:  cfg.OutputDirs,
		Configs: cfg.ConfigDirs,
		State:   cfg.StateDirs,
		Input:   cfg.InputDirs,
	}
	var opener sandbox.RootOpener
	if bc != nil {
		opener = func(cat sandbox.Category, path string) (*os.Root, error) {
			octx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			dirFile, err := bc.OpenRoot(octx, cat.String(), path)
			if err != nil {
				return nil, err
			}
			defer dirFile.Close()
			return broker.OpenRootFromFD(dirFile)
		}
	}
	sb, err := sandbox.NewWithOpener(roots, opener)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}

	if len(cfg.TmpDirs) == 0 {
		sb.Close()
		return nil, fmt.Errorf("no tmp directories configured")
	}

	scratch, err := pipeline.NewFirstRootScratch(cfg.TmpDirs[0])
	if err != nil {
		sb.Close()
		return nil, fmt.Errorf("scratch: %w", err)
	}

	return orch.NewEnvironment(cfg, sb, scratch), nil
}

// reloadAll re-reads the configuration, builds a fresh Environment,
// and swaps it into both the orchestrator and the panel's view.
//
// On any error, the previous state is preserved: the daemon
// continues running with the configuration it had before. The
// sandbox built here is closed by the orchestrator once the last
// pipeline run that acquired the previous environment has finished.
func reloadAll(path string, state *appState, o *orch.Orch, bc *broker.ChildClient, reloadHooks func(*uci.Config)) error {
	cfg, err := uci.Load(path)
	if err != nil && bc != nil && errors.Is(err, os.ErrPermission) {
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		fixErr := bc.EnsureConfigAccess(rctx)
		cancel()
		if fixErr == nil {
			cfg, err = uci.Load(path)
		} else {
			logging.L.Warn("broker: ensure config access failed", "path", path, "err", fixErr)
		}
	}
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if overlaps := cfg.FindTargetOverlaps(); len(overlaps) > 0 {
		ov := overlaps[0]
		return fmt.Errorf("target path %q overlaps between lists %q and %q", ov.Target, ov.First, ov.Second)
	}

	env, err := buildEnvironment(cfg, bc)
	if err != nil {
		return err
	}

	state.Store(cfg)
	if ms := o.MetaStore(); ms != nil {
		nextPath := stateFilePath(cfg)
		if ms.Path() != nextPath {
			ms.SetPath(nextPath)
			if err := ms.Load(env.Sandbox); err != nil {
				logging.L.Warn("state: reload failed",
					"path", nextPath, "err", err)
			}
		}
	}
	o.SetEnvironment(env)
	if reloadHooks != nil {
		reloadHooks(cfg)
	}
	logging.SetDebug(*flagDebug || cfg.Debug)
	logging.SetFormat(pickFormat(cfg))

	return nil
}

func parseInheritedFD(envName string, fallback uintptr) uintptr {
	raw := os.Getenv(envName)
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 3 {
		return fallback
	}
	return uintptr(n)
}

// pickSink selects the logging destination. Regular file paths use a
// RotatingFileSink (.log -> .old with independent size limits); the root
// broker feeds child logs into it through a pipe so rotation stays atomic
// and the child never needs write access to /var/log.
func pickSink() logging.Sink {
	switch *flagLogFile {
	case "-":
		if flagClearExplicit && *flagLogClear {
			logging.L.Warn("--clear ignored with --logfile=-")
		}
		sink, err := logging.NewSyslogSink("getmygeo", syslog.LOG_DAEMON)
		if err != nil {
			fmt.Fprintf(os.Stderr,
				"syslog unavailable: %v. Falling back to stderr.\n", err)
			return logging.NewStderrSink()
		}
		return sink

	case "stderr":
		if flagClearExplicit && *flagLogClear {
			logging.L.Warn("--clear ignored with --logfile=stderr")
		}
		return logging.NewStderrSink()

	case "fd":
		if !*flagBrokerChild {
			fmt.Fprintln(os.Stderr,
				"-logfile fd is only valid with --broker-child. Falling back to stderr.")
			return logging.NewStderrSink()
		}
		fd := parseInheritedFD("GETMYGEO_LOG_FD", 6)
		f := os.NewFile(fd, "broker-log")
		if f == nil {
			fmt.Fprintf(os.Stderr,
				"invalid inherited log fd %d. Falling back to stderr.\n", fd)
			return logging.NewStderrSink()
		}
		return logging.NewOwnedWriterSink(f)
	}

	maxKB := *flagLogMaxKB
	if maxKB < 0 {
		maxKB = 0
	}
	oldMaxKB := *flagLogOldMaxKB
	if oldMaxKB < 0 {
		oldMaxKB = 0
	}

	sink, err := logging.OpenRotatingFileSink(logging.RotatingOptions{
		Path:         *flagLogFile,
		MaxBytes:     int64(maxKB) * 1024,
		OldMaxBytes:  int64(oldMaxKB) * 1024,
		RotateOnOpen: *flagLogClear,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr,
			"cannot open %s: %v. Falling back to stderr.\n",
			*flagLogFile, err)
		return logging.NewStderrSink()
	}
	return sink
}

func drainLogPipe(r *os.File, sink logging.Sink) {
	defer r.Close()
	br := bufio.NewReaderSize(r, 8192)
	for {
		line, err := br.ReadSlice('\n')
		if len(line) > 0 {
			_, _ = sink.Write(line)
		}
		if err != nil {
			if err == bufio.ErrBufferFull {
				continue
			}
			return
		}
	}
}

func closeInheritedExeFD() {
	isChild := false
	for _, arg := range os.Args[1:] {
		if arg == "--broker-child" || arg == "-broker-child" {
			isChild = true
			break
		}
	}
	if !isChild {
		return
	}
	raw := os.Getenv("GETMYGEO_EXE_FD")
	if raw == "" {
		return
	}
	_ = os.Unsetenv("GETMYGEO_EXE_FD")
	n, err := strconv.Atoi(raw)
	if err != nil || n < 3 {
		return
	}
	broker.CloseFD(n)
}

// pickFormat selects the log format.
// Precedence: flag, then "text in debug, json otherwise".
func pickFormat(cfg *uci.Config) logging.Format {
	switch *flagFormat {
	case "text":
		return logging.FormatText
	case "json":
		return logging.FormatJSON
	}
	if cfg.Debug {
		return logging.FormatText
	}
	return logging.FormatJSON
}

// ─────────────────────────────────────────────────────────────────────────
//  call
// ─────────────────────────────────────────────────────────────────────────

// runCall sends one command to a running daemon.
//
// The command name is the first argument. Everything after it is
// parsed according to the command's payload description, which is
// derived from the same panel that the daemon uses. The CLI does
// not know what any command does — it knows only the metadata the
// panel exposes.
//
// Exit codes come from the registry; see Registry.Run for the
// full list.
func runCall(args []string) {
	registry := buildCLIRegistry()

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	client := cli.New(socketPath(), nil)

	code := registry.Run(ctx, args, client.Call, os.Stdout, os.Stderr)
	os.Exit(code)
}

// buildCLIRegistry assembles a local panel with every module and
// turns it into a CLI registry.
//
// The App passed to Register is empty: modules read its fields
// only when their handlers run, and handlers do not run in the
// CLI process — the request is sent to the daemon over the
// socket. What the CLI needs from the modules is their metadata:
// tags, help strings, payload descriptions, aspect declarations.
// Those are captured during registration and do not depend on App
// being populated.
//
// The module list here must match the one in runDaemon. If a
// module is added to the daemon but not here, the CLI simply will
// not know about its tags; the daemon still accepts them when the
// tag is typed explicitly.
func buildCLIRegistry() *cli.Registry {
	pnl := wireframe.NewPanel(wireframe.AllowAllPolicy{})
	a := &app.App{}

	meta.Register(pnl, a)
	daemon.Register(pnl, a)
	list.Register(pnl, a)
	group.Register(pnl, a)
	event.Register(pnl, a)

	return cli.Build(pnl)
}

// ─────────────────────────────────────────────────────────────────────────
//  rpcd
// ─────────────────────────────────────────────────────────────────────────

// runRPCd speaks the rpcd executable-plugin protocol on
// stdin/stdout, proxying each call to the running daemon over its
// unix socket.
//
// The process exits with the code Serve returns: zero when a
// well-formed answer was produced, non-zero when the daemon could
// not be reached or the request could not be formed. See the rpcd
// package for the full contract.
func runRPCd() {
	args := flag.Args()[1:]
	os.Exit(rpcd.Serve(rpcdSocketPath(true), args))
}

// ─────────────────────────────────────────────────────────────────────────
//  check
// ─────────────────────────────────────────────────────────────────────────

// runCheck diagnoses configuration and environment.
//
// Deliberately does not touch the logging chain: check is an
// interactive command whose output goes to stdout for a human.
// Adding structured logs on top would add noise, not signal.
//
// The daemon.check RPC tag exposes a narrower version of the same
// information for programmatic callers; this command remains the
// right tool for deep diagnostics on a live system, because it can
// probe the filesystem without going through the sandbox.
func runCheck() {
	cfg, err := uci.Load(configPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: FAIL: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("config:    OK (%s)\n", configPath())
	fmt.Printf("lists:     %d\n", len(cfg.Lists))
	fmt.Printf("auto:      update=%v on_boot=%v interval=%dm\n",
		cfg.AutoUpdate, cfg.UpdateOnBoot, cfg.UpdateInterval)
	fmt.Printf("timezone:  %s\n", cfg.Timezone)

	fmt.Println()
	fmt.Println("sandbox roots:")
	for _, r := range cfg.TmpDirs {
		fmt.Printf("  [tmp]     %s\n", r)
	}
	for _, r := range cfg.OutputDirs {
		fmt.Printf("  [output]  %s\n", r)
	}
	for _, r := range cfg.ConfigDirs {
		fmt.Printf("  [configs] %s\n", r)
	}
	for _, r := range cfg.StateDirs {
		fmt.Printf("  [state]   %s\n", r)
	}
	for _, r := range cfg.InputDirs {
		fmt.Printf("  [input]   %s (read-only)\n", r)
	}

	checkFailed := false
	var (
		privUID     uint32
		privGID     uint32
		privGroups  []uint32
		hasPrivUser bool
		userErr     error
	)
	userName := *flagUser
	if userName == "" {
		userName = cfg.DaemonUser
	}
	if userName == "" {
		userName = uci.DefaultDaemonUser
	}
	if !*flagNoDropPrivs {
		privUID, privGID, privGroups, userErr = broker.LookupUser(userName)
		hasPrivUser = userErr == nil
	}

	fmt.Println()
	fmt.Println("sandbox write access:")
	for _, r := range cfg.AllowedRoots() {
		if err := probeWritable(r); err != nil {
			checkFailed = true
			fmt.Printf("  FAIL  %-30s %v\n", r, err)
			continue
		}
		if hasPrivUser {
			need := broker.AccessWrite | broker.AccessExec
			if err := broker.CheckNodeAccess(r, privUID, privGID, privGroups, need); err != nil {
				checkFailed = true
				fmt.Printf("  FAIL  %-30s %v\n", r, err)
				continue
			}
			if err := broker.CheckPathAccess(r, privUID, privGID, privGroups, need); err != nil {
				fmt.Printf("  INFO  %-30s via broker dirfd (%v)\n", r, err)
				continue
			}
		}
		fmt.Printf("  OK    %s\n", r)
	}

	if len(cfg.InputDirs) > 0 {
		fmt.Println()
		fmt.Println("sandbox read access:")
		for _, r := range cfg.InputDirs {
			if err := probeReadable(r); err != nil {
				checkFailed = true
				fmt.Printf("  FAIL  %-30s %v\n", r, err)
				continue
			}
			if hasPrivUser {
				need := broker.AccessRead | broker.AccessExec
				if err := broker.CheckNodeAccess(r, privUID, privGID, privGroups, need); err != nil {
					checkFailed = true
					fmt.Printf("  FAIL  %-30s %v\n", r, err)
					continue
				}
				if err := broker.CheckPathAccess(r, privUID, privGID, privGroups, need); err != nil {
					fmt.Printf("  INFO  %-30s via broker dirfd (%v)\n", r, err)
					continue
				}
			}
			fmt.Printf("  OK    %s\n", r)
		}
	}

	if hasPrivUser {
		seenLocal := make(map[string]bool)
		var localFail []string
		for i := range cfg.Lists {
			l := &cfg.Lists[i]
			allSrc := append([]string{l.URL}, l.Sources...)
			for _, raw := range allSrc {
				p := strings.TrimPrefix(raw, "file://")
				if !filepath.IsAbs(p) || seenLocal[p] {
					continue
				}
				seenLocal[p] = true
				var accessErr error
				if isUnderAnyRoot(p, cfg.InputDirs) || isUnderAnyRoot(p, cfg.AllowedRoots()) {
					accessErr = broker.CheckNodeAccess(p, privUID, privGID, privGroups, broker.AccessRead)
				} else {
					accessErr = broker.CheckPathAccess(p, privUID, privGID, privGroups, broker.AccessRead)
				}
				if accessErr != nil {
					localFail = append(localFail, fmt.Sprintf("  FAIL  %-30s %v", p, accessErr))
				}
			}
		}
		if len(localFail) > 0 {
			checkFailed = true
			fmt.Println()
			fmt.Println("local sources:")
			for _, line := range localFail {
				fmt.Println(line)
			}
		}
	}

	fmt.Println()
	fmt.Println("privilege separation:")
	if *flagNoDropPrivs {
		fmt.Println("  INFO  disabled (--no-drop-privs)")
	} else if userErr != nil {
		fmt.Printf("  WARN  daemon_user=%s (%v)\n", userName, userErr)
	} else {
		fmt.Printf("  OK    daemon_user=%s (uid=%d, gid=%d)\n", userName, privUID, privGID)
		if exe, err := os.Executable(); err == nil {
			if err := broker.CheckNodeAccess(exe, privUID, privGID, privGroups, broker.AccessExec); err != nil {
				checkFailed = true
				fmt.Printf("  FAIL  executable=%s %v\n", exe, err)
			} else if err := broker.CheckPathAccess(exe, privUID, privGID, privGroups, broker.AccessExec); err != nil {
				fmt.Printf("  INFO  executable=%s via broker exe fd (%v)\n", exe, err)
			} else {
				fmt.Printf("  OK    executable=%s\n", exe)
			}
		}
	}
	if gid, err := broker.LookupGroup("rpcd"); err != nil {
		fmt.Printf("  INFO  group=rpcd not found (%v); OK when rpcd runs as root\n", err)
	} else {
		fmt.Printf("  OK    group=rpcd (gid=%d)\n", gid)
	}

	fmt.Println()
	fmt.Println("hooks:")
	hookFailed := false
	if len(cfg.Hooks) == 0 {
		fmt.Println("  (none)")
	}
	for i := range cfg.Hooks {
		h := &cfg.Hooks[i]
		if err := uci.ValidateHook(h); err != nil {
			hookFailed = true
			fmt.Printf("  FAIL  %-16s %v\n", h.Name, err)
			continue
		}
		state := "on "
		if !h.Enabled {
			state = "off"
		}
		action := h.Action
		if action == "" {
			action = "reload"
		}
		fmt.Printf("  OK    [%s] %-14s type=%-8s action=%s\n", state, h.Name, h.Type, action)
	}

	fmt.Println()
	fmt.Println("lists:")
	type listRow struct {
		state  string
		name   string
		typ    string
		out    string
		when   string
		target string
	}
	rows := make([]listRow, len(cfg.Lists))
	nameW, typeW, outW, whenW := 0, 0, 0, 0
	for i := range cfg.Lists {
		l := &cfg.Lists[i]
		state := "on "
		if !l.Enabled {
			state = "off"
		}
		when := fmt.Sprintf("%dm", l.Interval)
		if l.Interval == 0 {
			when = "default"
		}
		if l.At != "" {
			when = "at " + l.At + " " + l.Timezone
		}
		rows[i] = listRow{
			state:  state,
			name:   l.Name,
			typ:    l.Type,
			out:    l.OutType,
			when:   when,
			target: l.TargetPath(cfg),
		}
		if len(l.Name) > nameW {
			nameW = len(l.Name)
		}
		if len(l.Type) > typeW {
			typeW = len(l.Type)
		}
		if len(l.OutType) > outW {
			outW = len(l.OutType)
		}
		if len(when) > whenW {
			whenW = len(when)
		}
	}
	for _, r := range rows {
		fmt.Printf("  [%s] %-*s type=%-*s out=%-*s every=%-*s -> %s\n",
			r.state, nameW, r.name, typeW, r.typ, outW, r.out, whenW, r.when, r.target)
	}
	if overlaps := cfg.FindTargetOverlaps(); len(overlaps) > 0 {
		checkFailed = true
		for _, ov := range overlaps {
			fmt.Printf("  FAIL  target overlap: %s (%s vs %s)\n", ov.Target, ov.First, ov.Second)
		}
	}

	if checkFailed || hookFailed {
		os.Exit(1)
	}
}

// probeWritable attempts to create and remove a file inside dir.
// Returns the error from the failed operation, or nil on success.
func probeWritable(dir string) error {
	probe := dir + "/.getmygeo_check"
	f, err := os.Create(probe)
	if err != nil {
		return err
	}
	f.Close()
	if err := os.Remove(probe); err != nil {
		return fmt.Errorf("cleanup: %w", err)
	}
	return nil
}

// probeReadable checks that dir exists and can be opened for reading.
func probeReadable(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	_ = entries
	return nil
}

// ─────────────────────────────────────────────────────────────────────────
//  version
// ─────────────────────────────────────────────────────────────────────────

type brokerHookBridge struct {
	client *broker.ChildClient
}

func (b brokerHookBridge) TriggerHook(ctx context.Context, listName, groupName string, changed bool) error {
	return b.client.TriggerHook(ctx, listName, groupName, changed)
}

func (b brokerHookBridge) SyncActiveRuns(ctx context.Context, runs []orch.ActiveRun) error {
	active := make([]broker.ActiveRun, len(runs))
	for i, r := range runs {
		active[i] = broker.ActiveRun{List: r.List, Group: r.Group}
	}
	return b.client.SyncActive(ctx, active)
}

type localHookBridge struct {
	runner *broker.HookRunner
}

func (l localHookBridge) TriggerHook(ctx context.Context, listName, groupName string, changed bool) error {
	return l.runner.TriggerHook(ctx, listName, groupName, changed)
}

func (l localHookBridge) SyncActiveRuns(_ context.Context, runs []orch.ActiveRun) error {
	active := make([]broker.ActiveRun, len(runs))
	for i, r := range runs {
		active[i] = broker.ActiveRun{List: r.List, Group: r.Group}
	}
	return l.runner.SyncActive(active)
}

// runVersion prints build information.
func runVersion() {
	fmt.Printf("getmygeo %s\n", buildVersion)
	fmt.Printf("commit:  %s\n", buildCommit)
	fmt.Printf("built:   %s\n", buildDate)
	fmt.Printf("go:      %s %s/%s\n",
		runtime.Version(), runtime.GOOS, runtime.GOARCH)
	fmt.Printf("repo:    %s\n", version.RepoURL)
	fmt.Printf("issues:  %s\n", version.IssuesURL)
}

func runCheckUpdate() {
	proxyURL := ""
	if cfg, err := uci.Load(configPath()); err == nil {
		proxyURL = strings.TrimSpace(cfg.Proxy)
	}
	var (
		client *http.Client
		err    error
	)
	if proxyURL != "" {
		client, err = pipeline.NewProxyHTTPClient(proxyURL, version.DefaultTimeout)
		if err != nil {
			fmt.Fprintf(os.Stderr, "getmygeo: proxy error: %v\n", err)
			os.Exit(1)
		}
	} else {
		client = &http.Client{Timeout: version.DefaultTimeout}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	info, err := version.CheckLatest(ctx, client, buildVersion)
	if err != nil {
		fmt.Fprintf(os.Stderr, "getmygeo: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("current: %s\n", info.Current)
	preTag := ""
	if info.IsPrerelease {
		preTag = " (pre-release)"
	}
	switch {
	case info.NoReleases:
		fmt.Printf("status:  no releases published yet\n")
	case info.IsDev:
		fmt.Printf("latest:  v%s%s\n", info.Latest, preTag)
		fmt.Printf("status:  dev build\n")
	case info.UpdateAvailable && info.IsPrerelease:
		fmt.Printf("latest:  v%s%s\n", info.Latest, preTag)
		fmt.Printf("status:  update available (warning: pre-release build)\n")
	case info.UpdateAvailable:
		fmt.Printf("latest:  v%s\n", info.Latest)
		fmt.Printf("status:  update available\n")
	default:
		fmt.Printf("latest:  v%s%s\n", info.Latest, preTag)
		fmt.Printf("status:  up to date\n")
	}
	if info.ReleaseURL != "" {
		fmt.Printf("release: %s\n", info.ReleaseURL)
	}
	fmt.Printf("issues:  %s\n", info.IssuesURL)
}

func isUnderAnyRoot(path string, roots []string) bool {
	cleanP := filepath.Clean(path)
	for _, r := range roots {
		if r == "" {
			continue
		}
		cleanR := filepath.Clean(r)
		if cleanP == cleanR || strings.HasPrefix(cleanP, cleanR+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}
