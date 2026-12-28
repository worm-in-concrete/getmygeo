package broker

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"getmygeo/internal/uci"
)

func TestHookDebounceWaitsForMatchingBatch(t *testing.T) {
	var (
		mu    sync.Mutex
		calls []string
	)
	fired := make(chan struct{}, 4)

	r := NewHookRunner(HookRunnerOptions{
		DefaultDebounce: 60 * time.Millisecond,
		MaxWait:         2 * time.Second,
		Exec: func(_ context.Context, spec CommandSpec) error {
			mu.Lock()
			for _, kv := range spec.Env {
				if strings.HasPrefix(kv, "GETMYGEO_LISTS=") {
					calls = append(calls, strings.TrimPrefix(kv, "GETMYGEO_LISTS="))
				}
			}
			mu.Unlock()
			fired <- struct{}{}
			return nil
		},
	})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = r.Close(ctx)
	}()

	r.SetHooks([]uci.Hook{
		{
			Name:    "reload_dnsmasq",
			Enabled: true,
			Type:    "shell",
			Command: "echo ok",
			Groups:  []string{"vpn"},
		},
	})

	if err := r.SyncActive([]ActiveRun{
		{List: "a", Group: "vpn"},
		{List: "b", Group: "vpn"},
	}); err != nil {
		t.Fatalf("SyncActive: %v", err)
	}
	if _, err := r.Trigger("a", "vpn", true); err != nil {
		t.Fatalf("Trigger(a): %v", err)
	}
	// List "b" is still running in the same group: hook must stay paused past debounce.
	select {
	case <-fired:
		t.Fatalf("hook fired while matching list 'b' was still active")
	case <-time.After(140 * time.Millisecond):
	}

	// List "b" finishes with changes, then batch clears.
	if _, err := r.Trigger("b", "vpn", true); err != nil {
		t.Fatalf("Trigger(b): %v", err)
	}
	if err := r.SyncActive(nil); err != nil {
		t.Fatalf("SyncActive(nil): %v", err)
	}

	select {
	case <-fired:
	case <-time.After(1 * time.Second):
		t.Fatalf("hook did not fire after batch went idle")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 || calls[0] != "a,b" {
		t.Fatalf("calls = %v, want [a,b]", calls)
	}
}

func TestHookDebounceIgnoresUnrelatedActiveRun(t *testing.T) {
	fired := make(chan struct{}, 2)
	r := NewHookRunner(HookRunnerOptions{
		DefaultDebounce: 50 * time.Millisecond,
		MaxWait:         2 * time.Second,
		Exec: func(_ context.Context, _ CommandSpec) error {
			fired <- struct{}{}
			return nil
		},
	})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = r.Close(ctx)
	}()

	r.SetHooks([]uci.Hook{
		{
			Name:    "reload_vpn",
			Enabled: true,
			Type:    "shell",
			Command: "echo ok",
			Groups:  []string{"vpn"},
		},
	})

	if err := r.SyncActive([]ActiveRun{{List: "ads", Group: "adblock"}}); err != nil {
		t.Fatalf("SyncActive: %v", err)
	}
	if _, err := r.Trigger("discord", "vpn", true); err != nil {
		t.Fatalf("Trigger: %v", err)
	}

	select {
	case <-fired:
	case <-time.After(400 * time.Millisecond):
		t.Fatalf("hook waited on unrelated active run")
	}
}

func TestHookDebounceRespectsMaxWait(t *testing.T) {
	fired := make(chan struct{}, 2)
	r := NewHookRunner(HookRunnerOptions{
		DefaultDebounce: 40 * time.Millisecond,
		MaxWait:         120 * time.Millisecond,
		Exec: func(_ context.Context, _ CommandSpec) error {
			fired <- struct{}{}
			return nil
		},
	})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = r.Close(ctx)
	}()

	r.SetHooks([]uci.Hook{
		{
			Name:    "reload_all",
			Enabled: true,
			Type:    "shell",
			Command: "echo ok",
			Lists:   []string{"*"},
		},
	})

	if err := r.SyncActive([]ActiveRun{{List: "slow", Group: "vpn"}}); err != nil {
		t.Fatalf("SyncActive: %v", err)
	}
	if _, err := r.Trigger("fast", "vpn", true); err != nil {
		t.Fatalf("Trigger: %v", err)
	}

	select {
	case <-fired:
	case <-time.After(800 * time.Millisecond):
		t.Fatalf("hook did not fire after MaxWait elapsed")
	}
}

func TestHookSyncValidation(t *testing.T) {
	r := NewHookRunner(HookRunnerOptions{})
	tooMany := make([]ActiveRun, MaxActiveRuns+1)
	for i := range tooMany {
		tooMany[i] = ActiveRun{List: "a"}
	}
	if err := r.SyncActive(tooMany); err == nil {
		t.Fatalf("expected error for oversized active run list")
	}
	if err := r.SyncActive([]ActiveRun{{List: "bad\nname"}}); err == nil {
		t.Fatalf("expected error for control character in list name")
	}
}
