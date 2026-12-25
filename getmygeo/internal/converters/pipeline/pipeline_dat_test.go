package pipeline

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"getmygeo/internal/converters/dat"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/uci"
)

func TestConvertToDat_DeterministicSortAndDedupWithoutTransforms(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dom.txt":
			_, _ = io.WriteString(w, "zeta.example @ads\nalpha.example @cn\nzeta.example @cn\nalpha.example @cn\n")
		case "/ip.txt":
			_, _ = io.WriteString(w, "5.45.205.0/24\n1.0.1.0/24\n5.45.205.0/24\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sb, sc, cfg := setupPipelineTest(t)

	// Domain plain -> dat (no transforms configured) must still sort, dedup, and merge @attrs.
	resDom, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:    "dom-dat",
			Enabled: true,
			URL:     srv.URL + "/dom.txt",
			Type:    "domain",
			OutType: "dat",
			Tag:     "test",
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("dom plain->dat: %v", err)
	}
	if resDom.RecordCount != 2 {
		t.Fatalf("dom RecordCount = %d, want 2 (deduped)", resDom.RecordCount)
	}
	domBytes, err := sb.ReadFile(sandbox.Output, resDom.TargetPath)
	if err != nil {
		t.Fatal(err)
	}
	idxDom, err := dat.BuildIndex(bytes.NewReader(domBytes), "geosite", int64(len(domBytes)), 0, "")
	if err != nil {
		t.Fatalf("BuildIndex dom: %v", err)
	}
	var domOut bytes.Buffer
	if _, err := dat.ExtractGeositeStream(bytes.NewReader(domBytes), idxDom, "TEST", &domOut, true); err != nil {
		t.Fatalf("ExtractGeositeStream: %v", err)
	}
	wantDom := "domain:alpha.example @cn\ndomain:zeta.example @ads @cn\n"
	if domOut.String() != wantDom {
		t.Fatalf("geosite round-trip:\ngot:\n%s\nwant:\n%s", domOut.String(), wantDom)
	}

	// IP plain -> dat (no transforms configured) must still sort and dedup.
	resIP, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:    "ip-dat",
			Enabled: true,
			URL:     srv.URL + "/ip.txt",
			Type:    "ip",
			OutType: "dat",
			Tag:     "test",
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("ip plain->dat: %v", err)
	}
	if resIP.RecordCount != 2 {
		t.Fatalf("ip RecordCount = %d, want 2 (deduped)", resIP.RecordCount)
	}
	ipBytes, err := sb.ReadFile(sandbox.Output, resIP.TargetPath)
	if err != nil {
		t.Fatal(err)
	}
	idxIP, err := dat.BuildIndex(bytes.NewReader(ipBytes), "geoip", int64(len(ipBytes)), 0, "")
	if err != nil {
		t.Fatalf("BuildIndex ip: %v", err)
	}
	var ipOut bytes.Buffer
	if _, err := dat.ExtractGeoIPPlainStream(bytes.NewReader(ipBytes), idxIP, "TEST", &ipOut); err != nil {
		t.Fatalf("ExtractGeoIPPlainStream: %v", err)
	}
	wantIP := strings.Join([]string{"1.0.1.0/24", "5.45.205.0/24"}, "\n") + "\n"
	if ipOut.String() != wantIP {
		t.Fatalf("geoip round-trip:\ngot:\n%s\nwant:\n%s", ipOut.String(), wantIP)
	}
}
