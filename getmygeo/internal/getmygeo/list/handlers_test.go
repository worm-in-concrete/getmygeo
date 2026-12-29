package list

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/orch"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/state"
	"getmygeo/internal/uci"
)

type fakeConfig struct {
	cfg *uci.Config
}

func (f *fakeConfig) Lists() []app.ListInfo {
	out := make([]app.ListInfo, 0, len(f.cfg.Lists))
	for i := range f.cfg.Lists {
		l := &f.cfg.Lists[i]
		out = append(out, app.ListInfoFromUCI(f.cfg, l, ""))
	}
	return out
}

func (f *fakeConfig) DefaultPollTimeout() time.Duration { return time.Second }
func (f *fakeConfig) MaxPollTimeout() time.Duration     { return time.Second }
func (f *fakeConfig) Path() string                      { return "" }

func (f *fakeConfig) SandboxRoots(outType string) []string {
	if outType == "srs" {
		return f.cfg.ConfigDirs
	}
	return f.cfg.OutputDirs
}

func (f *fakeConfig) ApplyMutation(mut uci.ConfigMutation) (*uci.Config, error) {
	if err := uci.ApplyMutation(f.cfg, mut); err != nil {
		return nil, err
	}
	return f.cfg, nil
}

func (f *fakeConfig) GroupNames() []string    { return nil }
func (f *fakeConfig) Groups() []app.GroupInfo { return nil }

type fakeFiles struct {
	cfg *uci.Config
}

func (f *fakeFiles) FileFor(name string) (app.FileInfo, bool) {
	l := f.cfg.FindList(name)
	if l == nil {
		return app.FileInfo{}, false
	}
	p := l.TargetPath(f.cfg)
	info, err := os.Stat(p)
	if err != nil {
		return app.FileInfo{}, false
	}
	return app.FileInfo{
		Path:  p,
		Mtime: info.ModTime().Unix(),
		Size:  info.Size(),
	}, true
}

func setupListTest(t *testing.T, initial []uci.List) (*Handlers, *uci.Config, *state.Store, string, string) {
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
	cfg := &uci.Config{
		TmpDirs:    []string{tmpDir},
		OutputDirs: []string{outDir},
		ConfigDirs: []string{cfgDir},
		StateDirs:  []string{stateDir},
		Lists:      initial,
	}

	rootCtx, cancel := context.WithCancel(context.Background())
	orcCfg := *cfg
	orcCfg.Lists = append([]uci.List(nil), cfg.Lists...)
	env := orch.NewEnvironment(&orcCfg, sb, nil)
	o := orch.New(rootCtx, nil, env, 1)
	ms := state.New(filepath.Join(stateDir, state.FileName))
	o.SetMetaStore(ms)
	t.Cleanup(func() {
		cancel()
		o.Wait()
	})

	a := &app.App{
		Orch:   o,
		Config: &fakeConfig{cfg: cfg},
		Files:  &fakeFiles{cfg: cfg},
	}
	return &Handlers{app: a}, cfg, ms, outDir, cfgDir
}

func TestSet_RemovesStaleArtifactOnFormatChange(t *testing.T) {
	h, _, ms, outDir, cfgDir := setupListTest(t, []uci.List{
		{
			Name:    "test",
			URL:     "https://example.com/list.txt",
			Enabled: true,
			Type:    "ip",
			OutType: "dat",
		},
	})

	oldFile := filepath.Join(outDir, "test.dat")
	if err := os.WriteFile(oldFile, []byte("old-dat"), 0644); err != nil {
		t.Fatalf("seed old dat: %v", err)
	}
	ms.Update("test", func(e *state.Entry) {
		e.ETag = `"v1"`
		e.SHA256 = "abc"
		e.NotModified = true
	})

	resp := h.set(context.Background(), wireframe.Caller{}, SetPayload{
		Name:    "test",
		URL:     "https://example.com/list.txt",
		Enabled: true,
		Type:    "ip",
		OutType: "srs",
	})
	if !resp.OK {
		t.Fatalf("list.set failed: %s", resp.Error)
	}

	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected stale artifact %s to be removed, err=%v", oldFile, err)
	}
	if e, ok := ms.Get("test"); ok && (e.ETag != "" || e.SHA256 != "" || e.NotModified) {
		t.Fatalf("expected stale cached validators to be cleared after format change, got %+v", e)
	}

	newFile := filepath.Join(cfgDir, "test.srs")
	var data SetResponse
	if err := resp.DecodeData(&data); err != nil {
		t.Fatalf("DecodeData: %v", err)
	}
	if data.List.Target != newFile || data.List.Exists {
		t.Fatalf("unexpected ListInfo after format change: %+v", data.List)
	}
	if data.UpdateStatus != "started" {
		t.Fatalf("expected UpdateStatus=started after format change, got %q", data.UpdateStatus)
	}
}

func TestSet_KeepsArtifactOnScheduleOnlyEditAndRejectsOverlap(t *testing.T) {
	h, _, _, outDir, _ := setupListTest(t, []uci.List{
		{
			Name:    "alpha",
			URL:     "https://example.com/a.txt",
			Enabled: true,
			Type:    "ip",
			OutType: "dat",
		},
	})

	alphaFile := filepath.Join(outDir, "alpha.dat")
	if err := os.WriteFile(alphaFile, []byte("keep-me"), 0644); err != nil {
		t.Fatalf("seed alpha.dat: %v", err)
	}

	// Schedule-only edit keeps the existing artifact and skips rebuild.
	resp := h.set(context.Background(), wireframe.Caller{}, SetPayload{
		Name:     "alpha",
		URL:      "https://example.com/a.txt",
		Enabled:  true,
		Type:     "ip",
		OutType:  "dat",
		Interval: 60,
	})
	if !resp.OK {
		t.Fatalf("list.set unchanged failed: %s", resp.Error)
	}
	var data SetResponse
	if err := resp.DecodeData(&data); err != nil {
		t.Fatalf("DecodeData: %v", err)
	}
	if data.UpdateStatus != "" {
		t.Fatalf("expected empty UpdateStatus on schedule-only edit, got %q", data.UpdateStatus)
	}
	if _, err := os.Stat(alphaFile); err != nil {
		t.Fatalf("expected artifact %s to remain: %v", alphaFile, err)
	}

	// Validator & mutation both reject creating an overlapping list ("alpha.dat").
	vErr := RequireUniqueTarget(h.app, true)(context.Background(), wireframe.Caller{}, SetPayload{
		Name:    "alpha.dat",
		URL:     "https://example.com/c.txt",
		Enabled: true,
		Type:    "ip",
		OutType: "dat",
	})
	if vErr == nil || !strings.Contains(vErr.Error(), "overlaps") {
		t.Fatalf("expected RequireUniqueTarget overlap error, got %v", vErr)
	}
	resp = h.create(context.Background(), wireframe.Caller{}, SetPayload{
		Name:    "alpha.dat",
		URL:     "https://example.com/c.txt",
		Enabled: true,
		Type:    "ip",
		OutType: "dat",
	})
	if resp.OK || !strings.Contains(resp.Error, "overlaps") {
		t.Fatalf("expected create overlap rejection, got OK=%v err=%q", resp.OK, resp.Error)
	}
}

func TestSet_PreservesAndUpdatesPhase6Fields(t *testing.T) {
	proxyOld := "socks5://127.0.0.1:1080"
	proxyNew := "http://127.0.0.1:8080"
	proxyEmpty := ""
	ua := "custom-ua/1.0"
	headers := []string{"Authorization: Bearer tok"}
	emptySlice := []string{}
	agg := true
	split := "ip"
	fver := 2
	ftarget := "geo_set"

	h, _, _, _, _ := setupListTest(t, []uci.List{
		{
			Name:          "adv",
			URL:           "https://example.com/a.txt",
			Enabled:       true,
			Type:          "ip",
			OutType:       "nftables",
			Proxy:         proxyOld,
			UserAgent:     ua,
			Headers:       headers,
			Aggregate:     true,
			SplitMode:     split,
			FormatVersion: fver,
			FormatTarget:  ftarget,
		},
	})

	// Legacy payload (all Phase 2-4 pointers nil) preserves existing values.
	resp := h.set(context.Background(), wireframe.Caller{}, SetPayload{
		Name:    "adv",
		URL:     "https://example.com/a2.txt",
		Enabled: true,
		Type:    "ip",
		OutType: "nftables",
	})
	if !resp.OK {
		t.Fatalf("legacy list.set failed: %s", resp.Error)
	}
	var data SetResponse
	if err := resp.DecodeData(&data); err != nil {
		t.Fatalf("DecodeData: %v", err)
	}
	if data.List.Proxy != proxyOld || data.List.UserAgent != ua || !data.List.Aggregate ||
		len(data.List.Headers) != 1 || data.List.FormatVersion != fver || data.List.FormatTarget != ftarget {
		t.Fatalf("legacy list.set did not preserve advanced fields: %+v", data.List)
	}

	// Explicit pointers overwrite or clear fields.
	aggOff := false
	resp = h.set(context.Background(), wireframe.Caller{}, SetPayload{
		Name:      "adv",
		URL:       "https://example.com/a2.txt",
		Enabled:   true,
		Type:      "ip",
		OutType:   "nftables",
		Proxy:     &proxyNew,
		Headers:   &emptySlice,
		Aggregate: &aggOff,
	})
	if !resp.OK {
		t.Fatalf("explicit list.set failed: %s", resp.Error)
	}
	data = SetResponse{}
	if err := resp.DecodeData(&data); err != nil {
		t.Fatalf("DecodeData: %v", err)
	}
	if data.List.Proxy != proxyNew || len(data.List.Headers) != 0 || data.List.Aggregate || data.List.UserAgent != ua {
		t.Fatalf("explicit list.set mismatch: %+v", data.List)
	}

	// Clearing proxy explicitly with empty string pointer works.
	resp = h.set(context.Background(), wireframe.Caller{}, SetPayload{
		Name:      "adv",
		URL:       "https://example.com/a2.txt",
		Enabled:   true,
		Type:      "ip",
		OutType:   "nftables",
		Proxy:     &proxyEmpty,
		Aggregate: &agg,
	})
	if !resp.OK {
		t.Fatalf("clear proxy list.set failed: %s", resp.Error)
	}
	data = SetResponse{}
	if err := resp.DecodeData(&data); err != nil {
		t.Fatalf("DecodeData: %v", err)
	}
	if data.List.Proxy != "" || !data.List.Aggregate {
		t.Fatalf("expected cleared proxy and aggregate=true, got %+v", data.List)
	}

	// Validator rejects invalid Phase 2-4 values.
	badVer := 9
	if err := ValidateListPayload(context.Background(), wireframe.Caller{}, SetPayload{
		Name:          "adv",
		URL:           "https://example.com/a2.txt",
		Type:          "ip",
		OutType:       "nftables",
		FormatVersion: &badVer,
	}); err == nil {
		t.Fatalf("expected ValidateListPayload to reject invalid format_version")
	}
}

func TestGetAndStatus_AttachStateMetadata(t *testing.T) {
	h, _, ms, outDir, _ := setupListTest(t, []uci.List{
		{
			Name:    "meta",
			URL:     "https://example.com/m.txt",
			Enabled: true,
			Type:    "domain",
			OutType: "plain",
		},
	})

	fp := filepath.Join(outDir, "meta.txt")
	if err := os.WriteFile(fp, []byte("example.com\n"), 0644); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	ms.Update("meta", func(e *state.Entry) {
		e.ETag = `"e1"`
		e.LastModified = "Wed, 21 Oct 2026 07:28:00 GMT"
		e.SHA256 = "deadbeef"
		e.SourceFormat = "geosite"
		e.LastChecked = 1700000100
		e.LastUpdated = 1700000050
		e.RecordCount = 42
		e.BaselineCount = 40
		e.NotModified = true
	})

	resp := h.get(context.Background(), wireframe.Caller{}, ListGetPayload{Name: "meta"})
	if !resp.OK {
		t.Fatalf("list.get failed: %s", resp.Error)
	}
	var got ListGetResponse
	if err := resp.DecodeData(&got); err != nil {
		t.Fatalf("DecodeData: %v", err)
	}
	if got.List.LastModified != "Wed, 21 Oct 2026 07:28:00 GMT" ||
		got.List.SourceFormat != "geosite" ||
		got.List.RecordCount != 42 ||
		got.List.BaselineCount != 40 ||
		!got.List.NotModified ||
		got.List.LastUpdated != 1700000050 {
		t.Fatalf("unexpected metadata on list.get: %+v", got.List)
	}

	sresp := h.status(context.Background(), wireframe.Caller{}, ListStatusPayload{})
	if !sresp.OK {
		t.Fatalf("list.status failed: %s", sresp.Error)
	}
	var st ListStatusResponse
	if err := sresp.DecodeData(&st); err != nil {
		t.Fatalf("DecodeData status: %v", err)
	}
	if st.LatestUpdated != 1700000050 {
		t.Fatalf("LatestUpdated = %d, want 1700000050", st.LatestUpdated)
	}
}

func TestDelete_RemovesTargetFileAndRejectsOpenHolder(t *testing.T) {
	h, cfg, _, outDir, _ := setupListTest(t, []uci.List{
		{
			Name:    "todel",
			URL:     "https://example.com/d.txt",
			Enabled: false,
			Type:    "ip",
			OutType: "dat",
		},
	})

	fp := filepath.Join(outDir, "todel.dat")
	if err := os.WriteFile(fp, []byte("compiled"), 0644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	if runtime.GOOS == "linux" {
		f, err := os.Open(fp)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		resp := h.remove(context.Background(), wireframe.Caller{}, DeletePayload{Name: "todel"})
		if resp.OK {
			_ = f.Close()
			t.Fatalf("expected delete to refuse while file is held open")
		}
		_ = f.Close()

		// List and file must both survive the refused delete.
		if cfg.FindList("todel") == nil {
			t.Fatalf("list config removed despite open holder")
		}
		if _, err := os.Stat(fp); err != nil {
			t.Fatalf("target file missing after refused delete: %v", err)
		}
	}

	resp := h.remove(context.Background(), wireframe.Caller{}, DeletePayload{Name: "todel"})
	if !resp.OK {
		t.Fatalf("delete after release failed: %s", resp.Error)
	}
	if _, err := os.Stat(fp); !os.IsNotExist(err) {
		t.Fatalf("expected deleted target file %s to be removed, err=%v", fp, err)
	}
}

func TestSet_RejectsMoveWhenOldTargetHeldOpen(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux proc holder detection")
	}
	h, cfg, _, outDir, _ := setupListTest(t, []uci.List{
		{
			Name:    "busy",
			URL:     "https://example.com/b.txt",
			Enabled: false,
			Type:    "ip",
			OutType: "dat",
		},
	})

	fp := filepath.Join(outDir, "busy.dat")
	if err := os.WriteFile(fp, []byte("compiled"), 0644); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	f, err := os.Open(fp)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()

	resp := h.set(context.Background(), wireframe.Caller{}, SetPayload{
		Name:    "busy",
		URL:     "https://example.com/b.txt",
		Enabled: false,
		Type:    "ip",
		OutType: "srs",
	})
	if resp.OK {
		t.Fatalf("expected set changing output format to fail while old target held open")
	}
	if l := cfg.FindList("busy"); l == nil || l.OutType != "dat" {
		t.Fatalf("expected config to stay dat after refused move, got %+v", l)
	}
}

func TestSet_AutoRebuildsOnFilterChange(t *testing.T) {
	h, _, _, outDir, _ := setupListTest(t, []uci.List{
		{
			Name:    "flt",
			URL:     "https://example.com/f.txt",
			Enabled: true,
			Type:    "domain",
			OutType: "plain",
		},
	})
	fp := filepath.Join(outDir, "flt.txt")
	if err := os.WriteFile(fp, []byte("example.com\n"), 0644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	sel := "youtube"
	resp := h.set(context.Background(), wireframe.Caller{}, SetPayload{
		Name:      "flt",
		URL:       "https://example.com/f.txt",
		Enabled:   true,
		Type:      "domain",
		OutType:   "plain",
		SelectTag: &sel,
	})
	if !resp.OK {
		t.Fatalf("list.set filter change failed: %s", resp.Error)
	}
	var data SetResponse
	if err := resp.DecodeData(&data); err != nil {
		t.Fatalf("DecodeData: %v", err)
	}
	if data.UpdateStatus != "started" {
		t.Fatalf("expected UpdateStatus=started on select_tag edit, got %q", data.UpdateStatus)
	}
}

func TestDelete_OverlappingTargetAllowedWhileHeldOpen(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux proc holder detection")
	}
	h, cfg, _, outDir, _ := setupListTest(t, []uci.List{
		{
			Name:    "shared",
			URL:     "https://example.com/a.txt",
			Enabled: false,
			Type:    "ip",
			OutType: "dat",
		},
		{
			Name:    "shared.dat",
			URL:     "https://example.com/b.txt",
			Enabled: false,
			Type:    "ip",
			OutType: "dat",
		},
	})

	fp := filepath.Join(outDir, "shared.dat")
	if err := os.WriteFile(fp, []byte("shared"), 0644); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	f, err := os.Open(fp)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()

	resp := h.remove(context.Background(), wireframe.Caller{}, DeletePayload{Name: "shared"})
	if !resp.OK {
		t.Fatalf("expected delete of overlapping list to succeed without removing shared file: %s", resp.Error)
	}
	if cfg.FindList("shared") != nil {
		t.Fatalf("expected list shared to be removed from config")
	}
	if _, err := os.Stat(fp); err != nil {
		t.Fatalf("expected shared artifact to remain on disk: %v", err)
	}
}
