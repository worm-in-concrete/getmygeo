package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"getmygeo/internal/audit"
	"getmygeo/internal/cli"
	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/getmygeo/daemon"
	"getmygeo/internal/getmygeo/event"
	"getmygeo/internal/getmygeo/group"
	"getmygeo/internal/getmygeo/list"
	"getmygeo/internal/getmygeo/meta"
	"getmygeo/internal/logging"
	"getmygeo/internal/orch"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/state"
	"getmygeo/internal/store"
	"getmygeo/internal/uci"
)

// applyStandaloneFlags expands the umbrella --standalone flag into the
// individual headless/CLI flags so callers can either pick flags one by one
// or pass a single argument for pure one-shot CLI usage.
func applyStandaloneFlags() {
	if !*flagStandalone {
		return
	}
	*flagNoDropPrivs = true
	*flagNoSockets = true
	*flagNoScheduler = true
	*flagNoHooks = true
	*flagNoState = true
}

func standaloneTimeout(cfg *uci.Config) time.Duration {
	t := 5 * time.Minute
	if cfg != nil && cfg.TimeoutSec > 0 {
		cand := time.Duration(cfg.TimeoutSec)*time.Second + 30*time.Second
		if cand > t {
			t = cand
		}
	}
	if t > 15*time.Minute {
		t = 15 * time.Minute
	}
	return t
}

// runStandaloneCall executes a single command directly in-process without a
// running daemon, broker child, UNIX sockets, scheduler, or hooks. Any
// background update jobs queued by list.update / list.update_all are waited
// on before exiting so one-shot fetches finish cleanly.
func runStandaloneCall(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		reg := buildCLIRegistry()
		return reg.Run(context.Background(), args, nil, os.Stdout, os.Stderr)
	}

	cfgPath := configPath()
	cfg, err := uci.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "standalone: load config %s: %v\n", cfgPath, err)
		return 1
	}
	if *flagNoScheduler {
		cfg.AutoUpdate = false
		cfg.UpdateOnBoot = false
	}
	if *flagNoHooks {
		cfg.Hooks = nil
	}

	logging.SetDebug(*flagDebug || cfg.Debug)
	logging.SetFormat(pickFormat(cfg))

	ctx, cancel := context.WithTimeout(context.Background(), standaloneTimeout(cfg))
	defer cancel()

	env, err := buildEnvironment(cfg, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "standalone: init environment: %v\n", err)
		return 1
	}

	ring := store.New[audit.Entry]()
	var metaStore *state.Store
	if !*flagNoState {
		metaStore = state.New(stateFilePath(cfg))
		if lerr := metaStore.Load(env.Sandbox); lerr != nil {
			logging.L.Warn("state: load failed, starting empty",
				"path", metaStore.Path(), "err", lerr)
		}
	}

	orchestrator := orch.New(ctx, ring, env, 2)
	if metaStore != nil {
		orchestrator.SetMetaStore(metaStore)
	}

	appSt := newAppState(cfgPath, cfg)
	appSt.SetOrch(orchestrator)

	a := &app.App{
		Store:  ring,
		Orch:   orchestrator,
		Config: appSt,
		Files:  appSt,
		Build: app.BuildInfo{
			Version: buildVersion,
			Commit:  buildCommit,
			Date:    buildDate,
		},
		StartedAt: time.Now(),
	}

	pnl := wireframe.NewPanel(wireframe.AllowAllPolicy{})
	meta.Register(pnl, a)
	daemon.Register(pnl, a)
	list.Register(pnl, a)
	group.Register(pnl, a)
	event.Register(pnl, a)

	registry := cli.Build(pnl)
	caller := wireframe.Caller{
		Transport: wireframe.Transport("cli"),
	}
	callInProc := func(c context.Context, req wireframe.Request) (wireframe.Response, error) {
		return pnl.Execute(c, caller, req), nil
	}

	code := registry.Run(ctx, args, callInProc, os.Stdout, os.Stderr)
	orchestrator.Wait()

	res := ring.Poll(0)
	jobFailed := false
	for _, entry := range res.Entries {
		if entry.State == audit.StateFailure {
			jobFailed = true
			fmt.Fprintf(os.Stderr, "standalone: %s failed: %s\n", entry.Task, string(entry.Payload))
		}
	}
	if code == 0 && jobFailed {
		return 1
	}
	return code
}
