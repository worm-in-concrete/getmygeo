package dat

import (
	"bytes"
	"path/filepath"
	"testing"

	"getmygeo/internal/sandbox"
)

func TestNormalizeRules_MergesAttrs(t *testing.T) {
	origA := map[string]bool{"cn": true}
	origB := map[string]bool{"ads": true}

	got := normalizeRules([]Rule{
		{Type: TypeDomain, Value: "example.com", Attrs: origA},
		{Type: TypeDomain, Value: "example.com", Attrs: origB},
	})
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	if !got[0].Attrs["cn"] || !got[0].Attrs["ads"] {
		t.Fatalf("merged attrs = %+v, want cn=true and ads=true", got[0].Attrs)
	}
	if origA["ads"] {
		t.Fatal("normalizeRules mutated caller's Attrs map")
	}
}

func TestEncodeGeositeFile_DeterministicAttrs(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	sections := GeositeSections{
		"TEST": {
			{
				Type:  TypeDomain,
				Value: "example.com",
				Attrs: map[string]bool{
					"zeta":  true,
					"alpha": true,
					"mid":   false,
					"beta":  true,
					"gamma": true,
					"delta": false,
				},
			},
		},
	}

	outPath := filepath.Join(dir, "geosite.dat")
	if err := EncodeGeositeFile(sections, outPath, sb); err != nil {
		t.Fatalf("first encode: %v", err)
	}
	first, err := sb.ReadFile(sandbox.Tmp, outPath)
	if err != nil {
		t.Fatalf("read first: %v", err)
	}

	for i := 0; i < 10; i++ {
		if err := EncodeGeositeFile(sections, outPath, sb); err != nil {
			t.Fatalf("encode %d: %v", i, err)
		}
		cur, err := sb.ReadFile(sandbox.Tmp, outPath)
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		if !bytes.Equal(first, cur) {
			t.Fatalf("encode %d produced non-deterministic bytes", i)
		}
	}
}
