package pipeline

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"getmygeo/internal/converters/dat"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/state"
	"getmygeo/internal/uci"
)

func TestProcess_MergeAggregateAndOverrides(t *testing.T) {
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "10.0.0.0/24\n10.0.3.0/24\n")
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "10.0.1.0/24\n10.0.2.0/24\n192.0.2.1/32\n")
	}))
	defer srv2.Close()

	sb, sc, cfg := setupPipelineTest(t)
	list := &uci.List{
		Name:      "merged-ip",
		Enabled:   true,
		URL:       srv1.URL + "/a.txt",
		Sources:   []string{srv2.URL + "/b.txt"},
		Include:   []string{"cidr:198.51.100.0/24"},
		Exclude:   []string{"192.0.2.1/32"},
		Aggregate: true,
		Type:      "ip",
		OutType:   "plain",
	}

	res, err := Process(context.Background(), Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("Process merge: %v", err)
	}
	if res.RecordCount != 2 {
		t.Fatalf("RecordCount = %d, want 2", res.RecordCount)
	}
	raw, err := sb.ReadFile(sandbox.Output, res.TargetPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "cidr:10.0.0.0/22\ncidr:198.51.100.0/24\n"
	if string(raw) != want {
		t.Fatalf("deployed output = %q, want %q", string(raw), want)
	}
}

func TestProcess_DatSelectTagAndAttrFilter(t *testing.T) {
	sb, sc, cfg := setupPipelineTest(t)
	srcPath := filepath.Join(cfg.TmpDirs[0], "geosite-input.dat")

	sections := dat.GeositeSections{
		"CATEGORY-RU": {
			{Type: dat.TypeDomain, Value: "clean.ru", Attrs: map[string]bool{"cn": true}},
			{Type: dat.TypeDomain, Value: "ad.ru", Attrs: map[string]bool{"cn": true, "ads": true}},
			{Type: dat.TypeFull, Value: "exact.ru", Attrs: map[string]bool{"cn": true}},
		},
		"OTHER": {
			{Type: dat.TypeDomain, Value: "ignored.example"},
		},
	}
	if err := dat.EncodeGeositeFile(sections, srcPath, sb); err != nil {
		t.Fatalf("EncodeGeositeFile: %v", err)
	}

	list := &uci.List{
		Name:       "ru-clean",
		Enabled:    true,
		URL:        "file://" + srcPath,
		SelectTag:  "category-ru",
		AttrFilter: []string{"@cn", "@-ads"},
		Type:       "domain",
		OutType:    "plain",
	}

	res, err := Process(context.Background(), Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("Process dat extract: %v", err)
	}
	if res.RecordCount != 2 {
		t.Fatalf("RecordCount = %d, want 2", res.RecordCount)
	}
	raw, err := sb.ReadFile(sandbox.Output, res.TargetPath)
	if err != nil {
		t.Fatal(err)
	}
	out := string(raw)
	if !strings.Contains(out, "domain:clean.ru @cn") || !strings.Contains(out, "full:exact.ru @cn") {
		t.Fatalf("missing expected rules in %q", out)
	}
	if strings.Contains(out, "ad.ru") || strings.Contains(out, "ignored.example") {
		t.Fatalf("unexpected filtered rule in %q", out)
	}
}

func TestProcess_SplitModeMixedList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "example.com\n1.1.1.1/32\nfull:api.example.org\n2.2.2.0/24\n")
	}))
	defer srv.Close()

	sb, sc, cfg := setupPipelineTest(t)
	domList := &uci.List{
		Name:      "mixed-dom",
		Enabled:   true,
		URL:       srv.URL + "/mixed.txt",
		SplitMode: "domain",
		Type:      "domain",
		OutType:   "plain",
	}
	resDom, err := Process(context.Background(), Request{
		List:    domList,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("domain split: %v", err)
	}
	if resDom.RecordCount != 2 {
		t.Fatalf("dom RecordCount = %d, want 2", resDom.RecordCount)
	}

	ipList := &uci.List{
		Name:      "mixed-ip",
		Enabled:   true,
		URL:       srv.URL + "/mixed.txt",
		SplitMode: "ip",
		Type:      "ip",
		OutType:   "dat",
	}
	resIP, err := Process(context.Background(), Request{
		List:    ipList,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("ip split->dat: %v", err)
	}
	if resIP.RecordCount != 2 {
		t.Fatalf("ip RecordCount = %d, want 2", resIP.RecordCount)
	}
}

func TestProcess_SanityDropPreservesOldAndForceBypasses(t *testing.T) {
	body := "a.example\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	sb, sc, cfg := setupPipelineTest(t)
	cfg.MaxDropPct = 80
	list := &uci.List{
		Name:    "guarded",
		Enabled: true,
		URL:     srv.URL + "/list.txt",
		Type:    "domain",
		OutType: "plain",
	}

	// Seed an existing live file.
	target := list.TargetPath(cfg)
	const oldContent = "existing-live-data\n"
	if err := sb.WriteFile(sandbox.Output, target, []byte(oldContent)); err != nil {
		t.Fatal(err)
	}

	// Baseline 100 -> 1 record (99% drop) must fail before deploy.
	_, err := Process(context.Background(), Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
		Meta:    &state.Entry{BaselineCount: 100},
	})
	if err == nil || !strings.Contains(err.Error(), "sanity check failed") {
		t.Fatalf("expected sanity check error, got %v", err)
	}
	after, err := sb.ReadFile(sandbox.Output, target)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != oldContent {
		t.Fatalf("live file was overwritten on sanity failure: %q", string(after))
	}

	// Force bypasses sanity check and deploys.
	res, err := Process(context.Background(), Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
		Force:   true,
		Meta:    &state.Entry{BaselineCount: 100},
	})
	if err != nil {
		t.Fatalf("force run failed: %v", err)
	}
	if res.RecordCount != 1 {
		t.Fatalf("RecordCount = %d, want 1", res.RecordCount)
	}
	afterForce, err := sb.ReadFile(sandbox.Output, target)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterForce) != body {
		t.Fatalf("deployed after force = %q, want %q", string(afterForce), body)
	}
}

func TestProcess_MultiSelectTagFromDat(t *testing.T) {
	dir := t.TempDir()
	srcSB, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer func() { _ = srcSB.Close() }()

	datPath := filepath.Join(dir, "multi.dat")
	if err := dat.EncodeGeositeFile(dat.GeositeSections{
		"YOUTUBE": {{Type: dat.TypeDomain, Value: "youtube.com"}},
		"OPENAI":  {{Type: dat.TypeFull, Value: "chatgpt.com"}},
		"IGNORE":  {{Type: dat.TypeDomain, Value: "noise.example"}},
	}, datPath, srcSB); err != nil {
		t.Fatalf("EncodeGeositeFile: %v", err)
	}
	rawDat, err := srcSB.ReadFile(sandbox.Tmp, datPath)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(rawDat)
	}))
	defer srv.Close()

	sb, sc, cfg := setupPipelineTest(t)
	list := &uci.List{
		Name:      "multi-tag-plain",
		Enabled:   true,
		URL:       srv.URL + "/geosite.dat",
		Type:      "domain",
		OutType:   "plain",
		SelectTag: "youtube, openai",
	}
	res, err := Process(context.Background(), Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("Process multi select_tag: %v", err)
	}
	if res.RecordCount != 2 {
		t.Fatalf("RecordCount = %d, want 2", res.RecordCount)
	}
	outBytes, err := sb.ReadFile(sandbox.Output, res.TargetPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(outBytes)
	if !strings.Contains(got, "domain:youtube.com\n") || !strings.Contains(got, "full:chatgpt.com\n") || strings.Contains(got, "noise.example") {
		t.Fatalf("unexpected multi select_tag output: %q", got)
	}
}
