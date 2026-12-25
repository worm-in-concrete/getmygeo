package pipeline

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"getmygeo/internal/sandbox"
	"getmygeo/internal/state"
	"getmygeo/internal/uci"
)

func TestMergeSources_ConditionalHTTP304(t *testing.T) {
	var (
		etagA = `"a-v1"`
		etagB = `"b-v1"`
		bodyA = "alpha.example\n"
		bodyB = "beta.example\n"
		hitsA atomic.Int32
		hitsB atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.txt":
			hitsA.Add(1)
			if r.Header.Get("If-None-Match") == etagA {
				w.Header().Set("ETag", etagA)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etagA)
			_, _ = io.WriteString(w, bodyA)
		case "/b.txt":
			hitsB.Add(1)
			if r.Header.Get("If-None-Match") == etagB {
				w.Header().Set("ETag", etagB)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etagB)
			_, _ = io.WriteString(w, bodyB)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sb, sc, cfg := setupPipelineTest(t)
	urlA := srv.URL + "/a.txt"
	urlB := srv.URL + "/b.txt"
	list := &uci.List{
		Name:    "multi-304",
		Enabled: true,
		URL:     urlA,
		Sources: []string{urlB},
		Type:    "domain",
		OutType: "plain",
	}

	// 1. Initial fetch captures validators for both URLs.
	res1, err := Process(context.Background(), Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	if res1.NotModified || res1.Skipped {
		t.Fatalf("run 1 should not be skipped: %+v", res1)
	}
	if len(res1.SourceValidators) != 2 {
		t.Fatalf("expected 2 source validators, got %+v", res1.SourceValidators)
	}
	if res1.SourceValidators[urlA].ETag != etagA || res1.SourceValidators[urlB].ETag != etagB {
		t.Fatalf("unexpected validators: %+v", res1.SourceValidators)
	}

	// 2. Unchanged sources -> both return 304, pipeline skips rebuild.
	res2, err := Process(context.Background(), Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
		Meta:    &state.Entry{SourceValidators: res1.SourceValidators},
	})
	if err != nil {
		t.Fatalf("run 2: %v", err)
	}
	if !res2.NotModified || !res2.Skipped {
		t.Fatalf("run 2 expected NotModified+Skipped, got %+v", res2)
	}
	if hitsA.Load() != 2 || hitsB.Load() != 2 {
		t.Fatalf("unexpected hits after 304: a=%d b=%d", hitsA.Load(), hitsB.Load())
	}

	// 3. Only source B changes -> source A returns 304 then is re-fetched unconditionally.
	etagB = `"b-v2"`
	bodyB = "gamma.example\n"
	res3, err := Process(context.Background(), Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
		Meta:    &state.Entry{SourceValidators: res2.SourceValidators},
	})
	if err != nil {
		t.Fatalf("run 3: %v", err)
	}
	if res3.NotModified || res3.Skipped {
		t.Fatalf("run 3 should rebuild when source B changed: %+v", res3)
	}
	out, err := sb.ReadFile(sandbox.Output, res3.TargetPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "domain:alpha.example\ndomain:gamma.example\n" {
		t.Fatalf("merged output after partial change = %q", string(out))
	}
	if res3.SourceValidators[urlB].ETag != `"b-v2"` {
		t.Fatalf("validator B not updated: %+v", res3.SourceValidators)
	}
}
