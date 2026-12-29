package broker

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"getmygeo/internal/uci"
)

func TestHookRunner_DebounceCoalescesBatch(t *testing.T) {
	var (
		mu    sync.Mutex
		calls []CommandSpec
	)
	r := NewHookRunner(HookRunnerOptions{
		DefaultDebounce: 60 * time.Millisecond,
		FileExists: func(p string) bool {
			return p == "/etc/init.d/dae"
		},
		Exec: func(_ context.Context, spec CommandSpec) error {
			mu.Lock()
			calls = append(calls, spec)
			mu.Unlock()
			return nil
		},
	})
	defer r.Close(context.Background())

	n := r.SetHooks([]uci.Hook{
		{
			Name:    "reload_dae",
			Enabled: true,
			Type:    "dae",
			Action:  "reload",
			Groups:  []string{"vpn"},
		},
		{
			Name:    "unbound",
			Enabled: true,
			Type:    "service",
			Target:  "dnsmasq",
			Action:  "reload",
		},
	})
	if n != 2 {
		t.Fatalf("SetHooks = %d, want 2", n)
	}

	// Unchanged updates must never trigger hooks.
	if trig, err := r.Trigger("ru-ip", "vpn", false); err != nil || trig != 0 {
		t.Fatalf("unchanged trigger = (%d, %v), want (0, nil)", trig, err)
	}

	for _, list := range []string{"ru-ip", "discord", "youtube", "ru-ip"} {
		trig, err := r.Trigger(list, "vpn", true)
		if err != nil {
			t.Fatalf("trigger %s: %v", list, err)
		}
		if trig != 1 {
			t.Fatalf("trigger %s matched %d hooks, want 1", list, trig)
		}
		time.Sleep(15 * time.Millisecond)
	}

	if err := r.Flush(context.Background()); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("got %d hook invocations, want 1 (debounced)", len(calls))
	}
	if calls[0].Path != "/etc/init.d/dae" || len(calls[0].Args) != 1 || calls[0].Args[0] != "reload" {
		t.Fatalf("unexpected command: %+v", calls[0])
	}
	env := strings.Join(calls[0].Env, "\n")
	if !strings.Contains(env, "GETMYGEO_LISTS=discord,ru-ip,youtube") {
		t.Errorf("expected merged GETMYGEO_LISTS, got:\n%s", env)
	}
	if !strings.Contains(env, "GETMYGEO_GROUPS=vpn") {
		t.Errorf("expected GETMYGEO_GROUPS=vpn, got:\n%s", env)
	}
}

func TestHookRunner_TypesAndStub(t *testing.T) {
	var (
		mu    sync.Mutex
		calls []CommandSpec
	)
	r := NewHookRunner(HookRunnerOptions{
		DefaultDebounce: 10 * time.Millisecond,
		FileExists: func(p string) bool {
			return p == "/etc/init.d/dnsmasq"
		},
		LookPath: func(name string) (string, error) {
			if name == "dae" {
				return "/usr/bin/dae", nil
			}
			return "", errors.New("not found")
		},
		Exec: func(_ context.Context, spec CommandSpec) error {
			mu.Lock()
			calls = append(calls, spec)
			mu.Unlock()
			return nil
		},
	})
	defer r.Close(context.Background())

	// Invalid service name (path traversal) is dropped at SetHooks.
	loaded := r.SetHooks([]uci.Hook{
		{Name: "bad_svc", Enabled: true, Type: "service", Target: "../bin/sh", Action: "reload", Lists: []string{"*"}},
		{Name: "svc_dns", Enabled: true, Type: "service", Target: "dnsmasq", Action: "restart", Lists: []string{"ads"}},
		{Name: "dae_bin", Enabled: true, Type: "dae", Action: "reload", Lists: []string{"ads"}},
		{Name: "sh_echo", Enabled: true, Type: "shell", Command: "echo ok", Lists: []string{"ads"}},
		{Name: "ext_scr", Enabled: true, Type: "script", Target: "/etc/getmygeo/hooks/post.sh", Lists: []string{"ads"}},
	})
	if loaded != 4 {
		t.Fatalf("SetHooks loaded %d hooks, want 4", loaded)
	}

	if trig, err := r.Trigger("ads", "", true); err != nil || trig != 4 {
		t.Fatalf("Trigger = (%d, %v), want (4, nil)", trig, err)
	}
	if err := r.Flush(context.Background()); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	// Verify script stub returns explicit error.
	if err := runScriptStub(context.Background(), HookEvent{}, nil); !errors.Is(err, ErrScriptNotImplemented) {
		t.Fatalf("script stub err = %v, want ErrScriptNotImplemented", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 3 {
		t.Fatalf("got %d exec calls, want 3 (service, dae, shell; script is stub): %+v", len(calls), calls)
	}
	seen := make(map[string]CommandSpec)
	for _, c := range calls {
		seen[c.Path] = c
	}
	if c, ok := seen["/etc/init.d/dnsmasq"]; !ok || c.Args[0] != "restart" {
		t.Errorf("missing expected dnsmasq restart call: %+v", seen)
	}
	if c, ok := seen["/usr/bin/dae"]; !ok || c.Args[0] != "reload" {
		t.Errorf("missing expected dae fallback call: %+v", seen)
	}
	if c, ok := seen["/bin/sh"]; !ok || len(c.Args) != 2 || c.Args[0] != "-c" || c.Args[1] != "echo ok" {
		t.Errorf("missing expected shell hook call: %+v", seen)
	}
}

func TestBroker_IPCRoundTripAndReload(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "getmygeo")
	cfg1 := "config global 'main'\n\toption auto_update '0'\n\n" +
		"config hook 'h1'\n\toption type 'service'\n\toption target 'dnsmasq'\n\tlist list 'ru'\n"
	if err := os.WriteFile(cfgPath, []byte(cfg1), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	var (
		mu    sync.Mutex
		calls []CommandSpec
	)
	runner := NewHookRunner(HookRunnerOptions{
		DefaultDebounce: 20 * time.Millisecond,
		FileExists:      func(p string) bool { return p == "/etc/init.d/dnsmasq" },
		Exec: func(_ context.Context, spec CommandSpec) error {
			mu.Lock()
			calls = append(calls, spec)
			mu.Unlock()
			return nil
		},
	})
	defer runner.Close(context.Background())

	b := New(Options{ConfigPath: cfgPath, Runner: runner})
	if err := b.ReloadConfig(); err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}

	cEnd, sEnd := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- b.ServeIPC(ctx, sEnd)
	}()

	client := NewChildClient(cEnd)
	defer client.Close()

	pingResp, err := client.Ping(ctx)
	if err != nil || !pingResp.OK || pingResp.Hooks != 1 {
		t.Fatalf("Ping = (%+v, %v), want OK=true Hooks=1", pingResp, err)
	}

	if err := client.TriggerHook(ctx, "ru", "", true); err != nil {
		t.Fatalf("TriggerHook: %v", err)
	}

	// Control characters in list name are rejected.
	if err := client.TriggerHook(ctx, "ru\nrm", "", true); err == nil {
		t.Fatalf("expected error for control character in list name")
	}

	// Reload picks up a second hook from disk.
	cfg2 := cfg1 + "\nconfig hook 'h2'\n\toption type 'dae'\n\tlist list 'vpn'\n"
	if err := os.WriteFile(cfgPath, []byte(cfg2), 0644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	if err := client.Reload(ctx); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	pingResp, err = client.Ping(ctx)
	if err != nil || pingResp.Hooks != 2 {
		t.Fatalf("Ping after reload = (%+v, %v), want Hooks=2", pingResp, err)
	}

	if err := runner.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	mu.Lock()
	if len(calls) != 1 || calls[0].Path != "/etc/init.d/dnsmasq" {
		t.Fatalf("unexpected calls: %+v", calls)
	}
	mu.Unlock()

	cancel()
	_ = client.Close()
	if err := <-done; err != nil {
		t.Fatalf("ServeIPC err = %v", err)
	}
}

func TestHookRunner_CloseFlushesPending(t *testing.T) {
	var (
		mu    sync.Mutex
		calls []CommandSpec
	)
	r := NewHookRunner(HookRunnerOptions{
		DefaultDebounce: 5 * time.Second,
		FileExists:      func(p string) bool { return p == "/etc/init.d/dae" },
		Exec: func(_ context.Context, spec CommandSpec) error {
			mu.Lock()
			calls = append(calls, spec)
			mu.Unlock()
			return nil
		},
	})
	r.SetHooks([]uci.Hook{
		{Name: "reload_dae", Enabled: true, Type: "dae", Action: "reload", Lists: []string{"ru"}},
	})

	if trig, err := r.Trigger("ru", "", true); err != nil || trig != 1 {
		t.Fatalf("Trigger = (%d, %v), want (1, nil)", trig, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := r.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if trig, err := r.Trigger("ru", "", true); err != nil || trig != 0 {
		t.Fatalf("Trigger after Close = (%d, %v), want (0, nil)", trig, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 || calls[0].Path != "/etc/init.d/dae" {
		t.Fatalf("expected Close to flush 1 dae hook, got %+v", calls)
	}
}

func TestBroker_ConfigMutateIPC(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "getmygeo")
	initial := strings.Join([]string{
		"config global 'main'",
		"\toption daemon_user 'getmygeo'",
		"\toption chunk_mem_mb '8'",
		"\toption max_tmp_mb '32'",
		"",
		"config sandbox 'limits'",
		"\toption path_tmp_dir '/tmp/getmygeo'",
		"\toption path_output_dir '/usr/share/v2ray'",
		"\toption path_configs_dir '/etc/sing-box'",
		"",
		"config hook 'reload_dns'",
		"\toption type 'service'",
		"\toption target 'dnsmasq'",
		"\tlist list 'ru'",
		"",
	}, "\n")
	if err := os.WriteFile(cfgPath, []byte(initial), 0640); err != nil {
		t.Fatalf("write initial config: %v", err)
	}
	if err := os.Chmod(cfgPath, 0640); err != nil {
		t.Fatalf("chmod initial config: %v", err)
	}

	runner := NewHookRunner(HookRunnerOptions{
		DefaultDebounce: 20 * time.Millisecond,
		FileExists:      func(p string) bool { return p == "/etc/init.d/dnsmasq" },
	})
	defer runner.Close(context.Background())

	b := New(Options{ConfigPath: cfgPath, Runner: runner})
	if err := b.ReloadConfig(); err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}

	cEnd, sEnd := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- b.ServeIPC(ctx, sEnd)
	}()

	client := NewChildClient(cEnd)
	defer client.Close()

	// Create group and list over IPC.
	if err := client.MutateConfig(ctx, uci.ConfigMutation{
		Kind: uci.MutateGroupCreate,
		Name: "vpn",
	}); err != nil {
		t.Fatalf("group.create: %v", err)
	}
	if err := client.MutateConfig(ctx, uci.ConfigMutation{
		Kind:  uci.MutateListCreate,
		Group: "vpn",
		List: &uci.ListFields{
			Name:    "ru",
			URL:     "https://example.com/ru.txt",
			Enabled: true,
			Type:    "ip",
			OutType: "dat",
			Path:    "/usr/share/v2ray",
		},
	}); err != nil {
		t.Fatalf("list.create: %v", err)
	}

	// Reject path traversal outside sandbox roots.
	if err := client.MutateConfig(ctx, uci.ConfigMutation{
		Kind: uci.MutateListCreate,
		List: &uci.ListFields{
			Name:    "escape",
			URL:     "https://example.com/escape.txt",
			Enabled: true,
			Type:    "ip",
			OutType: "dat",
			Path:    "/usr/share/v2ray/../../etc",
		},
	}); err == nil {
		t.Fatalf("expected error for sandbox traversal path")
	}

	// Reject unknown mutation kind.
	if err := client.MutateConfig(ctx, uci.ConfigMutation{
		Kind: "hook.create",
		Name: "pwn",
	}); err == nil {
		t.Fatalf("expected error for unsupported mutation kind")
	}

	// Verify file mode, hooks, daemon_user, and chunk/tmp limits survived.
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0640 {
		t.Errorf("config mode = %04o, want 0640", perm)
	}
	got, err := uci.Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if got.ChunkMemMB != 8 || got.MaxTmpMB != 32 {
		t.Errorf("limits lost: chunk_mem_mb=%d max_tmp_mb=%d", got.ChunkMemMB, got.MaxTmpMB)
	}
	if len(got.Hooks) != 1 || got.Hooks[0].Name != "reload_dns" {
		t.Errorf("trusted hook unexpectedly altered: %+v", got.Hooks)
	}
	if got.GroupOfList("ru") != "vpn" {
		t.Errorf("group of ru = %q, want vpn", got.GroupOfList("ru"))
	}

	// Delete list and group cleanly.
	if err := client.MutateConfig(ctx, uci.ConfigMutation{
		Kind: uci.MutateListDelete,
		Name: "ru",
	}); err != nil {
		t.Fatalf("list.delete: %v", err)
	}
	if err := client.MutateConfig(ctx, uci.ConfigMutation{
		Kind: uci.MutateGroupDelete,
		Name: "vpn",
	}); err != nil {
		t.Fatalf("group.delete: %v", err)
	}

	cancel()
	_ = client.Close()
	if err := <-done; err != nil {
		t.Fatalf("ServeIPC err = %v", err)
	}
}

func TestBroker_CheckFileInUse(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux proc holder detection")
	}
	tmp := t.TempDir()
	outDir := filepath.Join(tmp, "output")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(tmp, "getmygeo")
	if err := os.WriteFile(cfgPath, []byte("config sandbox 'limits'\n\toption path_output_dir '"+outDir+"'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(outDir, "sample.dat")
	if err := os.WriteFile(target, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}

	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	brk := New(Options{ConfigPath: cfgPath, User: "nobody"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- brk.ServeIPC(ctx, a) }()

	client := NewChildClient(b)
	f, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	holder, inUse, err := client.CheckFileInUse(ctx, "output", target)
	if err != nil {
		_ = f.Close()
		t.Fatalf("CheckFileInUse: %v", err)
	}
	if !inUse || holder == "" {
		_ = f.Close()
		t.Fatalf("expected inUse=true with holder, got inUse=%v holder=%q", inUse, holder)
	}
	_ = f.Close()

	holder, inUse, err = client.CheckFileInUse(ctx, "output", target)
	if err != nil {
		t.Fatalf("CheckFileInUse after close: %v", err)
	}
	if inUse {
		t.Fatalf("expected inUse=false after close, got holder=%q", holder)
	}

	// Reject unconfigured directory outside sandbox output/configs.
	if _, _, err := client.CheckFileInUse(ctx, "output", "/etc/passwd"); err == nil {
		t.Fatalf("expected CheckFileInUse outside output root to fail")
	}

	cancel()
	_ = client.Close()
	if err := <-done; err != nil {
		t.Fatalf("ServeIPC err = %v", err)
	}
}
