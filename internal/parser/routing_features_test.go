package parser

import "testing"

func TestRoutingForNewFormats(t *testing.T) {
	cfg := Default()
	cases := map[string]string{
		".eml":  "internal",
		".mbox": "internal",
		".doc":  "internal",
		".xls":  "internal",
		".pdf":  "docling",
		".zip":  "",
	}
	for ext, want := range cases {
		if got := cfg.Routing[ext]; got != want {
			t.Errorf("routing[%s] = %q, want %q", ext, got, want)
		}
	}
	if cfg.OCR.Enabled {
		t.Error("OCR should be disabled in default config")
	}
	if cfg.OCR.Model != "deepseek-flash" || cfg.OCR.APIKeyEnv != "DEEPSEEK_API_KEY" {
		t.Errorf("unexpected OCR defaults: %+v", cfg.OCR)
	}
}

func TestBuiltinEngineCapabilities(t *testing.T) {
	cfg := Default()
	cfg.OCR.Enabled = true
	specs := map[string]EngineSpec{}
	for _, spec := range BuiltinEngineSpecs(cfg) {
		specs[spec.Name] = spec
	}
	if _, ok := specs["internal"]; !ok {
		t.Fatal("missing parser engine")
	}
	if _, ok := specs["docling"]; !ok {
		t.Fatal("missing docling engine")
	}
	if len(specs) != 2 {
		t.Fatalf("engines = %v, want parser and docling", specs)
	}
	for _, ext := range []string{"txt", "md", "docx", "pdf", "eml"} {
		if !containsStr(specs["internal"].Extensions, ext) {
			t.Errorf("parser should advertise %q", ext)
		}
	}
	for _, ext := range []string{"pdf", "png", "docx"} {
		if !containsStr(specs["docling"].Extensions, ext) {
			t.Errorf("docling should advertise %q", ext)
		}
	}
}
