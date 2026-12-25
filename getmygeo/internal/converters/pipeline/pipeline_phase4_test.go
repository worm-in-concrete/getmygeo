package pipeline

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"getmygeo/internal/converters/mrs"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/uci"
)

func TestProcess_Phase4FormatConversions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/domains.txt":
			_, _ = io.WriteString(w, "example.com\nfull:api.example.org\n")
		case "/adblock.txt":
			_, _ = io.WriteString(w, "[Adblock Plus 2.0]\n||ads.example.com^\n@@||ok.example.com^\n")
		case "/ips.txt":
			_, _ = io.WriteString(w, "10.0.0.0/24\n10.0.1.0/24\n192.0.2.1/32\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sb, sc, cfg := setupPipelineTest(t)

	// plain -> sing-box JSON v3
	resJSON, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:          "sb-dom",
			Enabled:       true,
			URL:           srv.URL + "/domains.txt",
			Type:          "domain",
			OutType:       "json",
			FormatVersion: 3,
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("plain->json: %v", err)
	}
	if resJSON.RecordCount != 2 {
		t.Fatalf("json RecordCount = %d, want 2", resJSON.RecordCount)
	}
	jsonBytes, _ := sb.ReadFile(sandbox.Output, resJSON.TargetPath)
	if !strings.Contains(string(jsonBytes), `"version": 3`) || !strings.Contains(string(jsonBytes), `"domain_suffix"`) {
		t.Fatalf("unexpected json output:\n%s", string(jsonBytes))
	}

	// adblock -> dnsmasq
	resDM, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:         "ads-dm",
			Enabled:      true,
			URL:          srv.URL + "/adblock.txt",
			Type:         "domain",
			OutType:      "dnsmasq",
			FormatTarget: "address:0.0.0.0",
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("adblock->dnsmasq: %v", err)
	}
	dmBytes, _ := sb.ReadFile(sandbox.Output, resDM.TargetPath)
	if string(dmBytes) != "address=/ads.example.com/0.0.0.0\n" {
		t.Fatalf("unexpected dnsmasq output: %q", string(dmBytes))
	}

	// plain -> nftables
	resNFT, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:         "ips-nft",
			Enabled:      true,
			URL:          srv.URL + "/ips.txt",
			Type:         "ip",
			OutType:      "nftables",
			FormatTarget: "vpn",
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("plain->nftables: %v", err)
	}
	nftBytes, _ := sb.ReadFile(sandbox.Output, resNFT.TargetPath)
	if !strings.Contains(string(nftBytes), "10.0.0.0/23") || !strings.Contains(string(nftBytes), "set vpn_v4") {
		t.Fatalf("unexpected nftables output:\n%s", string(nftBytes))
	}

	// plain -> mihomo YAML
	resMH, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:         "dom-mh",
			Enabled:      true,
			URL:          srv.URL + "/domains.txt",
			Type:         "domain",
			OutType:      "mihomo",
			FormatTarget: "domain",
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("plain->mihomo: %v", err)
	}
	mhBytes, _ := sb.ReadFile(sandbox.Output, resMH.TargetPath)
	if !strings.Contains(string(mhBytes), "'+.example.com'") {
		t.Fatalf("unexpected mihomo output:\n%s", string(mhBytes))
	}

	// plain IP -> binary .srs -> plain
	resSRS, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:          "ips-srs",
			Enabled:       true,
			URL:           srv.URL + "/ips.txt",
			Type:          "ip",
			OutType:       "srs",
			FormatVersion: 2,
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("plain->srs: %v", err)
	}
	if resSRS.RecordCount != 2 {
		t.Fatalf("srs RecordCount = %d, want 2 (aggregated)", resSRS.RecordCount)
	}
	resBack, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:    "ips-back",
			Enabled: true,
			URL:     "file://" + resSRS.TargetPath,
			Type:    "ip",
			OutType: "plain",
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("srs->plain: %v", err)
	}
	backBytes, _ := sb.ReadFile(sandbox.Output, resBack.TargetPath)
	if string(backBytes) != "cidr:10.0.0.0/23\ncidr:192.0.2.1/32\n" {
		t.Fatalf("srs->plain output = %q", string(backBytes))
	}

	// plain IP -> binary .mrs -> plain
	resMRS, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:    "ips-mrs",
			Enabled: true,
			URL:     srv.URL + "/ips.txt",
			Type:    "ip",
			OutType: "mrs",
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("plain->mrs (ip): %v", err)
	}
	if resMRS.RecordCount != 2 {
		t.Fatalf("mrs ip RecordCount = %d, want 2 (merged)", resMRS.RecordCount)
	}
	resMRSBack, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:    "ips-mrs-back",
			Enabled: true,
			URL:     "file://" + resMRS.TargetPath,
			Type:    "ip",
			OutType: "plain",
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("mrs->plain (ip): %v", err)
	}
	mrsBackBytes, _ := sb.ReadFile(sandbox.Output, resMRSBack.TargetPath)
	if string(mrsBackBytes) != "cidr:10.0.0.0/23\ncidr:192.0.2.1/32\n" {
		t.Fatalf("mrs->plain ip output = %q", string(mrsBackBytes))
	}

	// plain domain -> binary .mrs -> plain
	resMRSDom, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:    "dom-mrs",
			Enabled: true,
			URL:     srv.URL + "/domains.txt",
			Type:    "domain",
			OutType: "mrs",
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("plain->mrs (domain): %v", err)
	}
	resMRSDomBack, err := Process(context.Background(), Request{
		List: &uci.List{
			Name:    "dom-mrs-back",
			Enabled: true,
			URL:     "file://" + resMRSDom.TargetPath,
			Type:    "domain",
			OutType: "plain",
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if err != nil {
		t.Fatalf("mrs->plain (domain): %v", err)
	}
	mrsDomBackBytes, _ := sb.ReadFile(sandbox.Output, resMRSDomBack.TargetPath)
	if string(mrsDomBackBytes) != "full:api.example.org\ndomain:example.com\n" {
		t.Fatalf("mrs->plain domain output = %q", string(mrsDomBackBytes))
	}

	// classical behavior is explicitly unsupported by .mrs
	_, err = Process(context.Background(), Request{
		List: &uci.List{
			Name:         "cls-mrs",
			Enabled:      true,
			URL:          srv.URL + "/domains.txt",
			Type:         "domain",
			OutType:      "mrs",
			FormatTarget: "classical",
		},
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
	})
	if !errors.Is(err, mrs.ErrUnsupported) {
		t.Fatalf("expected mrs.ErrUnsupported for classical, got %v", err)
	}
}
