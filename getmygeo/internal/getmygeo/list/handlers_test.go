package list

import (
	"context"
	"os"
	"path/filepath"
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
		out = append(out, app.ListInfo{
			Name:    l.Name,
			Type:    l.Type,
			Enabled: l.Enabled,
			URL:     l.URL,
			Path:    l.Path,
			Target:  l.TargetPath(f.cfg),
			OutType: l.OutType,
		})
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
	t.Cleanup(func() { _ = sb.Close() })

	cfg := &uci.Config{
		TmpDirs:    []string{tmpDir},
		OutputDirs: []string{outDir},
		ConfigDirs: []string{cfgDir},
		StateDirs:  []string{stateDir},
		Lists:      initial,
	}

	env := orch.NewEnvironment(cfg, sb, nil)
	o := orch.New(context.Background(), nil, env, 1)
	ms := state.New(filepath.Join(stateDir, state.FileName))
	o.SetMetaStore(ms)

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
	if _, ok := ms.Get("test"); ok {
		t.Fatalf("expected stale state entry to be cleared after format change")
	}

	newFile := filepath.Join(cfgDir, "test.srs")
	var data SetResponse
	if err := resp.DecodeData(&data); err != nil {
		t.Fatalf("DecodeData: %v", err)
	}
	if data.List.Target != newFile || data.List.Exists {
		t.Fatalf("unexpected ListInfo after format change: %+v", data.List)
	}
}

func TestSet_KeepsArtifactWhenTargetUnchangedOrShared(t *testing.T) {
	h, _, _, outDir, _ := setupListTest(t, []uci.List{
		{
			Name:    "alpha",
			URL:     "https://example.com/a.txt",
			Enabled: true,
			Type:    "ip",
			OutType: "dat",
		},
		{
			Name:    "shared",
			URL:     "https://example.com/b.txt",
			Enabled: true,
			Type:    "ip",
			OutType: "dat",
			Path:    filepath.Join(outDir, "other"),
		},
		{
			Name:    "alpha.dat",
			URL:     "https://example.com/c.txt",
			Enabled: true,
			Type:    "ip",
			OutType: "dat",
		},
	})

	alphaFile := filepath.Join(outDir, "alpha.dat")
	if err := os.WriteFile(alphaFile, []byte("keep-me"), 0644); err != nil {
		t.Fatalf("seed alpha.dat: %v", err)
	}

	// Unchanged target path/format keeps the existing artifact.
	resp := h.set(context.Background(), wireframe.Caller{}, SetPayload{
		Name:     "alpha",
		URL:      "https://example.com/a2.txt",
		Enabled:  true,
		Type:     "ip",
		OutType:  "dat",
		Interval: 60,
	})
	if !resp.OK {
		t.Fatalf("list.set unchanged failed: %s", resp.Error)
	}
	if _, err := os.Stat(alphaFile); err != nil {
		t.Fatalf("expected artifact %s to remain: %v", alphaFile, err)
	}

	// Switching "alpha" to "srs" keeps alpha.dat because "alpha.dat" list still targets it.
	resp = h.set(context.Background(), wireframe.Caller{}, SetPayload{
		Name:    "alpha",
		URL:     "https://example.com/a2.txt",
		Enabled: true,
		Type:    "ip",
		OutType: "srs",
	})
	if !resp.OK {
		t.Fatalf("list.set shared failed: %s", resp.Error)
	}
	if _, err := os.Stat(alphaFile); err != nil {
		t.Fatalf("expected shared artifact %s to remain: %v", alphaFile, err)
	}
}
