package parser

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefault(t *testing.T) {
	cfg := Default()
	if cfg.Default != "internal" {
		t.Errorf("default = %q, want internal", cfg.Default)
	}
	if cfg.Routing[".pdf"] != "docling" {
		t.Errorf("routing[.pdf] = %q, want docling", cfg.Routing[".pdf"])
	}
	if cfg.Routing[".mdx"] != "internal" {
		t.Errorf("routing[.mdx] = %q, want internal", cfg.Routing[".mdx"])
	}
	if cfg.Routing[".docx"] != "internal" {
		t.Errorf("routing[.docx] = %q, want internal", cfg.Routing[".docx"])
	}
	if cfg.Fallback.Enabled {
		t.Error("fallback should be disabled by default")
	}
	if cfg.Limits.MaxFileBytes != 512<<20 {
		t.Errorf("MaxFileBytes = %d, want %d", cfg.Limits.MaxFileBytes, 512<<20)
	}
	if cfg.Docling.Mode != "sync" {
		t.Errorf("Docling.Mode = %q, want sync", cfg.Docling.Mode)
	}
	if cfg.Docling.TimeoutSeconds != 300 || cfg.Docling.PollIntervalMillis != 1000 {
		t.Errorf("Docling timeouts = %+v", cfg.Docling)
	}
	if cfg.Docling.MaxResponseBytes != 256<<20 {
		t.Errorf("Docling.MaxResponseBytes = %d", cfg.Docling.MaxResponseBytes)
	}
	if !cfg.Docling.CacheEnabled {
		t.Error("Docling cache should be enabled by default")
	}
	if cfg.Converter.Enabled || cfg.Converter.TimeoutSeconds != 120 {
		t.Errorf("Converter = %+v", cfg.Converter)
	}
}

func TestLoadNormalizes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rag.yaml")
	content := `default: internal
routing:
  pdf: docling
  .DOCX: parser
rules:
  - "doc*:internal"
  - "*:internal"
fallback:
  enabled: true
docling:
  endpoint: http://localhost:5001
  extra_suffixes:
    - .DOC
    - ppt
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Default != "internal" {
		t.Errorf("default = %q, want internal", cfg.Default)
	}
	if cfg.Routing[".pdf"] != "docling" {
		t.Errorf("routing[.pdf] = %q, want docling", cfg.Routing[".pdf"])
	}
	if cfg.Routing[".docx"] != "internal" {
		t.Errorf("routing[.docx] = %q, want internal", cfg.Routing[".docx"])
	}
	if !cfg.Fallback.Enabled {
		t.Error("fallback should be enabled")
	}
	if cfg.Docling.Endpoint != "http://localhost:5001" {
		t.Errorf("endpoint = %q", cfg.Docling.Endpoint)
	}
	if len(cfg.Docling.ExtraSuffixes) != 2 || cfg.Docling.ExtraSuffixes[0] != "doc" || cfg.Docling.ExtraSuffixes[1] != "ppt" {
		t.Errorf("extra suffixes = %v, want [doc ppt]", cfg.Docling.ExtraSuffixes)
	}
	if len(cfg.Rules) != 2 || cfg.Rules[0] != "doc*:internal" {
		t.Errorf("rules = %v", cfg.Rules)
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestDoclingExtraSuffixesExtendCapability(t *testing.T) {
	cfg := Default()
	cfg.Docling.Endpoint = "http://localhost:5001"
	cfg.Docling.ExtraSuffixes = []string{"doc", "ppt", "xls", "rtf"}
	reg := mustRegistry(t, cfg)

	for _, ext := range []string{"doc", "ppt", "xls", "rtf"} {
		sel, err := reg.Resolve("x."+ext, SelectOptions{Parser: "docling"})
		if err != nil {
			t.Errorf("resolve .%s: %v", ext, err)
			continue
		}
		if sel.Parser != "docling" {
			t.Errorf("resolve .%s = %q, want docling", ext, sel.Parser)
		}
	}
}
