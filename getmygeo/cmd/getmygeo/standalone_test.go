package main

import (
	"testing"
	"time"

	"getmygeo/internal/uci"
)

func TestApplyStandaloneFlags(t *testing.T) {
	origStandalone := *flagStandalone
	origDrop := *flagNoDropPrivs
	origSock := *flagNoSockets
	origSched := *flagNoScheduler
	origHooks := *flagNoHooks
	origState := *flagNoState
	defer func() {
		*flagStandalone = origStandalone
		*flagNoDropPrivs = origDrop
		*flagNoSockets = origSock
		*flagNoScheduler = origSched
		*flagNoHooks = origHooks
		*flagNoState = origState
	}()

	*flagNoDropPrivs = false
	*flagNoSockets = false
	*flagNoScheduler = false
	*flagNoHooks = false
	*flagNoState = false
	*flagStandalone = true

	applyStandaloneFlags()

	if !*flagNoDropPrivs || !*flagNoSockets || !*flagNoScheduler || !*flagNoHooks || !*flagNoState {
		t.Fatalf("expected all standalone flags enabled, got drop=%v sock=%v sched=%v hooks=%v state=%v",
			*flagNoDropPrivs, *flagNoSockets, *flagNoScheduler, *flagNoHooks, *flagNoState)
	}
}

func TestStandaloneTimeout(t *testing.T) {
	if got := standaloneTimeout(nil); got != 5*time.Minute {
		t.Fatalf("nil cfg timeout = %v, want 5m", got)
	}
	if got := standaloneTimeout(&uci.Config{TimeoutSec: 600}); got != 630*time.Second {
		t.Fatalf("600s cfg timeout = %v, want 630s", got)
	}
	if got := standaloneTimeout(&uci.Config{TimeoutSec: 9999}); got != 15*time.Minute {
		t.Fatalf("9999s cfg timeout = %v, want capped 15m", got)
	}
}
