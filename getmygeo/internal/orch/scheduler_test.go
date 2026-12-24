package orch

import (
	"context"
	"testing"

	"getmygeo/internal/audit"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/store"
	"getmygeo/internal/uci"
)

func TestScheduler_IncludesSourcesOnlyLists(t *testing.T) {
	dir := t.TempDir()
	sb1, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New 1: %v", err)
	}
	sb2, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		sb1.Close()
		t.Fatalf("sandbox.New 2: %v", err)
	}

	cfg := &uci.Config{
		AutoUpdate:     true,
		UpdateInterval: 60,
		Lists: []uci.List{
			{
				Name:    "multi",
				Enabled: true,
				Sources: []string{"https://example.com/a.txt", "https://example.com/b.txt"},
			},
			{
				Name:    "url_only",
				Enabled: true,
				URL:     "https://example.com/c.txt",
			},
			{
				Name:    "empty",
				Enabled: true,
			},
			{
				Name:    "disabled_multi",
				Enabled: false,
				Sources: []string{"https://example.com/d.txt"},
			},
		},
	}

	o := New(context.Background(), store.New[audit.Entry](), NewEnvironment(cfg, sb1, nil), 1)
	defer o.Wait()
	o.planInitial()

	if _, ok := o.next["multi"]; !ok {
		t.Error("expected Sources-only list to be scheduled in planInitial")
	}
	if _, ok := o.next["url_only"]; !ok {
		t.Error("expected URL list to be scheduled in planInitial")
	}
	if _, ok := o.next["empty"]; ok {
		t.Error("did not expect empty list to be scheduled")
	}
	if _, ok := o.next["disabled_multi"]; ok {
		t.Error("did not expect disabled list to be scheduled")
	}

	// Verify replan preserves the Sources-only list and adds a newly enabled one.
	cfg2 := *cfg
	cfg2.Lists = append([]uci.List(nil), cfg.Lists...)
	cfg2.Lists[3].Enabled = true
	o.SetEnvironment(NewEnvironment(&cfg2, sb2, nil))

	if _, ok := o.next["multi"]; !ok {
		t.Error("expected Sources-only list to stay scheduled after replan")
	}
	if _, ok := o.next["disabled_multi"]; !ok {
		t.Error("expected newly enabled Sources-only list to be scheduled after replan")
	}
}
