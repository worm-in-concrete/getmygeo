package list

import (
	"context"
	"path/filepath"
	"testing"

	"getmygeo/internal/converters/dat"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/uci"
)

func TestInspectAndInspectTag_ReturnsSectionsAndBoundedPreview(t *testing.T) {
	initial := []uci.List{
		{
			Name:    "site",
			Type:    "domain",
			OutType: "dat",
			URL:     "https://example.com/site.dat",
		},
	}
	h, cfg, _, outDir, _ := setupListTest(t, initial)
	target := filepath.Join(outDir, "site.dat")
	cfg.Lists[0].Path = outDir

	writeSB, err := sandbox.New(sandbox.Roots{Tmp: []string{outDir}})
	if err != nil {
		t.Fatalf("write sandbox.New: %v", err)
	}
	defer func() { _ = writeSB.Close() }()

	sections := dat.GeositeSections{
		"ALPHA": {
			{Type: dat.TypeDomain, Value: "a.example"},
			{Type: dat.TypeFull, Value: "b.example"},
			{Type: dat.TypeDomain, Value: "c.example", Attrs: map[string]bool{"ads": true}},
		},
		"BETA": {
			{Type: dat.TypePlain, Value: "track"},
		},
	}
	if err := dat.EncodeGeositeFile(sections, target, writeSB); err != nil {
		t.Fatalf("EncodeGeositeFile: %v", err)
	}

	resp := h.inspect(context.Background(), wireframe.Caller{}, InspectPayload{Name: "site"})
	if !resp.OK {
		t.Fatalf("list.inspect failed: %s", resp.Error)
	}
	var got InspectResponse
	if err := resp.DecodeData(&got); err != nil {
		t.Fatalf("DecodeData: %v", err)
	}
	if got.Format != "geosite" || got.SourceSize <= 0 {
		t.Fatalf("unexpected header: %+v", got)
	}
	if len(got.Sections) != 2 || got.Sections[0].Tag != "ALPHA" || got.Sections[0].Count != 3 || got.Sections[1].Tag != "BETA" || got.Sections[1].Count != 1 {
		t.Fatalf("unexpected sections: %+v", got.Sections)
	}
	if len(got.Tags) != 2 || got.Tags[0] != "ALPHA" || got.Tags[1] != "BETA" {
		t.Fatalf("unexpected tags: %+v", got.Tags)
	}

	presp := h.inspectTag(context.Background(), wireframe.Caller{}, InspectTagPayload{
		Name:  "site",
		Tag:   "alpha",
		Limit: 2,
	})
	if !presp.OK {
		t.Fatalf("list.inspect_tag failed: %s", presp.Error)
	}
	var pgot InspectTagResponse
	if err := presp.DecodeData(&pgot); err != nil {
		t.Fatalf("DecodeData inspect_tag: %v", err)
	}
	if pgot.Tag != "ALPHA" || pgot.Total != 3 || !pgot.Truncated || len(pgot.Lines) != 2 {
		t.Fatalf("unexpected preview: %+v", pgot)
	}
}
