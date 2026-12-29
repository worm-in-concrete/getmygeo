package orch

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"getmygeo/internal/audit"
	"getmygeo/internal/converters/pipeline"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/state"
	"getmygeo/internal/store"
	"getmygeo/internal/uci"
)

type recordingHooks struct {
	mu      sync.Mutex
	calls   []hookCall
	syncs   [][]ActiveRun
	trigger chan struct{}
}

type hookCall struct {
	list    string
	group   string
	changed bool
}

func (r *recordingHooks) TriggerHook(_ context.Context, listName, groupName string, changed bool) error {
	r.mu.Lock()
	r.calls = append(r.calls, hookCall{list: listName, group: groupName, changed: changed})
	ch := r.trigger
	r.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return nil
}

func (r *recordingHooks) SyncActiveRuns(_ context.Context, runs []ActiveRun) error {
	cp := make([]ActiveRun, len(runs))
	copy(cp, runs)
	r.mu.Lock()
	r.syncs = append(r.syncs, cp)
	r.mu.Unlock()
	return nil
}

func (r *recordingHooks) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func newTestEnv(t *testing.T, cfg *uci.Config) (*sandbox.Sandbox, *Environment, string) {
	t.Helper()
	base := t.TempDir()
	tmpDir := filepath.Join(base, "tmp")
	outDir := filepath.Join(base, "out")
	cfgDir := filepath.Join(base, "cfg")
	stateDir := filepath.Join(base, "state")

	sb, err := sandbox.New(sandbox.Roots{
		Tmp:     []string{tmpDir},
		Output:  []string{outDir},
		Configs: []string{cfgDir},
		State:   []string{stateDir},
	})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	sc, err := pipeline.NewFirstRootScratch(tmpDir)
	if err != nil {
		_ = sb.Close()
		t.Fatalf("NewFirstRootScratch: %v", err)
	}

	c := *cfg
	c.TmpDirs = []string{tmpDir}
	c.OutputDirs = []string{outDir}
	c.ConfigDirs = []string{cfgDir}
	c.StateDirs = []string{stateDir}
	c.Lists = append([]uci.List(nil), cfg.Lists...)
	c.Groups = append([]uci.Group(nil), cfg.Groups...)

	return sb, NewEnvironment(&c, sb, sc), stateDir
}

func TestAuditState(t *testing.T) {
	if got := auditState(pipeline.StateRunning); got != audit.StateRunning {
		t.Errorf("running = %q", got)
	}
	if got := auditState(pipeline.StateSuccess); got != audit.StateSuccess {
		t.Errorf("success = %q", got)
	}
	if got := auditState(pipeline.StateError); got != audit.StateFailure {
		t.Errorf("error = %q, want %q", got, audit.StateFailure)
	}
	if got := auditState("custom"); got != audit.State("custom") {
		t.Errorf("custom = %q", got)
	}
}

func TestNextRunTime(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)

	// Per-list interval takes precedence over global interval.
	cfg := &uci.Config{UpdateInterval: 60}
	got := nextRunTime(&uci.List{Name: "a", Interval: 15}, cfg, now)
	if !got.Equal(now.Add(15 * time.Minute)) {
		t.Errorf("list interval = %v, want %v", got, now.Add(15*time.Minute))
	}

	// Falls back to global UpdateInterval.
	got = nextRunTime(&uci.List{Name: "a"}, cfg, now)
	if !got.Equal(now.Add(60 * time.Minute)) {
		t.Errorf("global interval = %v, want %v", got, now.Add(60*time.Minute))
	}

	// Falls back to 1440m when neither is set.
	got = nextRunTime(&uci.List{Name: "a"}, &uci.Config{}, now)
	if !got.Equal(now.Add(1440 * time.Minute)) {
		t.Errorf("default interval = %v, want %v", got, now.Add(1440*time.Minute))
	}

	// Future At today stays on the same day.
	got = nextRunTime(&uci.List{Name: "a", At: "12:30", Timezone: "UTC"}, cfg, now)
	wantToday := time.Date(2026, 6, 15, 12, 30, 0, 0, time.UTC)
	if !got.Equal(wantToday) {
		t.Errorf("At future = %v, want %v", got, wantToday)
	}

	// Past At rolls over to tomorrow.
	got = nextRunTime(&uci.List{Name: "a", At: "08:00", Timezone: "UTC"}, cfg, now)
	wantTomorrow := time.Date(2026, 6, 16, 8, 0, 0, 0, time.UTC)
	if !got.Equal(wantTomorrow) {
		t.Errorf("At past = %v, want %v", got, wantTomorrow)
	}

	// Invalid timezone falls back to UTC; invalid At falls back to interval.
	got = nextRunTime(&uci.List{Name: "a", At: "12:00", Timezone: "Invalid/Zone"}, cfg, now)
	wantUTC := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	if !got.Equal(wantUTC) {
		t.Errorf("bad tz = %v, want %v", got, wantUTC)
	}
	got = nextRunTime(&uci.List{Name: "a", At: "99:99", Interval: 20}, cfg, now)
	if !got.Equal(now.Add(20 * time.Minute)) {
		t.Errorf("bad At = %v, want %v", got, now.Add(20*time.Minute))
	}
}

func TestOrch_RunConfigFailures(t *testing.T) {
	_, env, _ := newTestEnv(t, &uci.Config{
		Lists: []uci.List{
			{Name: "disabled", Enabled: false, URL: "http://127.0.0.1:1/x", Type: "ip", OutType: "plain"},
			{Name: "dup1", Enabled: true, URL: "http://127.0.0.1:1/a", Type: "ip", OutType: "plain"},
			{Name: "dup2", Enabled: true, URL: "http://127.0.0.1:1/b", Type: "ip", OutType: "plain", Path: "dup1.txt"},
		},
	})
	st := store.New[audit.Entry]()
	o := New(context.Background(), st, env, 2)

	for _, name := range []string{"missing", "disabled", "dup1"} {
		if status := o.Update(wireframe.Caller{}, name); status != "started" {
			t.Fatalf("Update(%s) = %q, want started", name, status)
		}
	}
	o.Wait()

	for _, name := range []string{"missing", "disabled", "dup1"} {
		if o.IsListActive(name) {
			t.Errorf("list %s should not remain active after Wait", name)
		}
	}

	res := st.Poll(0)
	failures := 0
	for _, e := range res.Entries {
		if e.State == audit.StateFailure {
			failures++
		}
	}
	if failures < 3 {
		t.Fatalf("expected at least 3 failure audit entries, got %d (%+v)", failures, res.Entries)
	}
}

func TestOrch_UpdateAllAndDeduplication(t *testing.T) {
	startedCh := make(chan struct{}, 1)
	releaseCh := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case startedCh <- struct{}{}:
		default:
		}
		<-releaseCh
		_, _ = io.WriteString(w, "10.0.0.1/32\n")
	}))
	defer srv.Close()

	_, env, _ := newTestEnv(t, &uci.Config{
		Lists: []uci.List{
			{Name: "slow", Enabled: true, URL: srv.URL + "/slow.txt", Type: "ip", OutType: "plain"},
			{Name: "off", Enabled: false, URL: srv.URL + "/off.txt", Type: "ip", OutType: "plain"},
			{Name: "", Enabled: true, URL: srv.URL + "/empty.txt", Type: "ip", OutType: "plain"},
		},
	})
	o := New(context.Background(), store.New[audit.Entry](), env, 1)

	if status := o.Update(wireframe.Caller{}, "slow"); status != "started" {
		t.Fatalf("first Update = %q, want started", status)
	}
	<-startedCh
	if !o.IsListActive("slow") {
		t.Fatal("expected slow to be active while handler blocks")
	}
	if status := o.Update(wireframe.Caller{}, "slow"); status != "already_running" {
		t.Fatalf("duplicate Update = %q, want already_running", status)
	}

	started, skipped := o.UpdateAll(wireframe.Caller{})
	if started != 0 || skipped != 1 {
		t.Fatalf("UpdateAll = (%d, %d), want (0, 1)", started, skipped)
	}

	close(releaseCh)
	o.Wait()
	if o.IsListActive("slow") {
		t.Fatal("expected slow inactive after Wait")
	}
}

func TestOrch_FullPipelineSuccessMetaAndHooks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"etag-1"`)
		_, _ = io.WriteString(w, "192.0.2.1/32\n198.51.100.0/24\n")
	}))
	defer srv.Close()

	_, env, stateDir := newTestEnv(t, &uci.Config{
		AutoUpdate:     true,
		UpdateInterval: 30,
		Lists: []uci.List{
			{Name: "sample", Enabled: true, URL: srv.URL + "/ips.txt", Type: "ip", OutType: "plain"},
		},
		Groups: []uci.Group{
			{Name: "vpn", Members: []string{"sample"}},
		},
	})

	st := store.New[audit.Entry]()
	ms := state.New(filepath.Join(stateDir, state.FileName))
	hooks := &recordingHooks{}

	o := New(context.Background(), st, env, 1)
	o.SetMetaStore(ms)
	o.SetHookTrigger(hooks)

	if o.MetaStore() != ms {
		t.Fatal("MetaStore getter mismatch")
	}
	if o.HookTrigger() != hooks {
		t.Fatal("HookTrigger getter mismatch")
	}

	if got := o.Update(wireframe.Caller{}, "sample"); got != "started" {
		t.Fatalf("Update = %q, want started", got)
	}
	o.Wait()

	e, ok := ms.Get("sample")
	if !ok {
		t.Fatal("expected persisted state entry for sample")
	}
	if e.LastError != "" || e.LastUpdated == 0 || e.Size == 0 {
		t.Fatalf("unexpected state entry: %+v", e)
	}
	if e.ETag != `"etag-1"` {
		t.Errorf("ETag = %q, want %q", e.ETag, `"etag-1"`)
	}

	hooks.mu.Lock()
	calls := append([]hookCall(nil), hooks.calls...)
	syncsLen := len(hooks.syncs)
	hooks.mu.Unlock()
	if len(calls) != 1 || calls[0] != (hookCall{list: "sample", group: "vpn", changed: true}) {
		t.Fatalf("unexpected hook calls: %+v", calls)
	}
	if syncsLen < 2 {
		t.Fatalf("expected at least 2 SyncActiveRuns calls (start+end), got %d", syncsLen)
	}

	o.muNext.Lock()
	_, scheduled := o.next["sample"]
	o.muNext.Unlock()
	if !scheduled {
		t.Fatal("expected next schedule deadline to be set after successful run")
	}

	// Verify terminal success audit record was emitted.
	sawSuccess := false
	for _, ev := range st.Poll(0).Entries {
		if ev.State == audit.StateSuccess {
			sawSuccess = true
			break
		}
	}
	if !sawSuccess {
		t.Fatal("expected audit.StateSuccess entry")
	}
}

func TestOrch_FailureUpdatesMetaStateAndSkipsHooks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	_, env, stateDir := newTestEnv(t, &uci.Config{
		Lists: []uci.List{
			{Name: "bad", Enabled: true, URL: srv.URL + "/bad.txt", Type: "ip", OutType: "plain"},
		},
	})

	ms := state.New(filepath.Join(stateDir, state.FileName))
	hooks := &recordingHooks{}
	st := store.New[audit.Entry]()

	o := New(context.Background(), st, env, 1)
	o.SetMetaStore(ms)
	o.SetHookTrigger(hooks)

	o.Update(wireframe.Caller{}, "bad")
	o.Wait()

	e, ok := ms.Get("bad")
	if !ok || e.LastError == "" || e.LastChecked == 0 {
		t.Fatalf("expected error state recorded, got ok=%v entry=%+v", ok, e)
	}
	if hooks.callCount() != 0 {
		t.Fatalf("hooks must not trigger on failed run, got %d", hooks.callCount())
	}
}

func TestOrch_SetEnvironmentWithEnvironmentAndScheduler(t *testing.T) {
	sb1, env1, _ := newTestEnv(t, &uci.Config{
		AutoUpdate:     true,
		UpdateInterval: 60,
		Lists: []uci.List{
			{Name: "a", Enabled: true, URL: "http://127.0.0.1:1/a"},
		},
	})
	o := New(context.Background(), store.New[audit.Entry](), env1, 1)

	if delay := o.nextDelay(); delay >= 0 {
		t.Fatalf("expected negative delay for empty schedule, got %v", delay)
	}

	// Verify WithEnvironment holds env1 across SetEnvironment until fn returns.
	entered := make(chan struct{})
	release := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		errCh <- o.WithEnvironment(func(env *Environment) error {
			close(entered)
			<-release
			return env.Sandbox.WriteFile(sandbox.Output, filepath.Join(env.Sandbox.Root(sandbox.Output), "alive.txt"), []byte("ok"))
		})
	}()
	<-entered

	_, env2, _ := newTestEnv(t, &uci.Config{
		AutoUpdate:     true,
		UpdateInterval: 60,
		Lists: []uci.List{
			{Name: "b", Enabled: true, URL: "http://127.0.0.1:1/b"},
		},
	})
	o.SetEnvironment(env2)

	// Releasing WithEnvironment allows old sandbox to drain and close cleanly.
	close(release)
	if err := <-errCh; err != nil {
		t.Fatalf("WithEnvironment failed during reload: %v", err)
	}

	// Verify replan scheduled b and dropped a.
	o.muNext.Lock()
	_, hasA := o.next["a"]
	_, hasB := o.next["b"]
	o.muNext.Unlock()
	if hasA || !hasB {
		t.Fatalf("expected schedule to have only b; hasA=%v hasB=%v", hasA, hasB)
	}
	if delay := o.nextDelay(); delay <= 0 {
		t.Fatalf("expected positive delay for future deadline, got %v", delay)
	}

	// Mark b overdue and confirm nextDelay returns 0.
	o.setNext("b", time.Now().Add(-time.Minute), "k")
	if delay := o.nextDelay(); delay != 0 {
		t.Fatalf("expected zero delay for overdue deadline, got %v", delay)
	}

	// fireDue queues b and moves deadline forward.
	o.fireDue(time.Now())
	o.Wait()
	if delay := o.nextDelay(); delay <= 0 {
		t.Fatalf("expected deadline pushed forward after fireDue, got %v", delay)
	}

	// Old sandbox should already be closed (WriteFile returns an error).
	if err := sb1.WriteFile(sandbox.Output, filepath.Join(sb1.Root(sandbox.Output), "after.txt"), []byte("x")); err == nil {
		t.Error("expected old sandbox to be closed after drain")
	}
}
