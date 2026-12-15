package parser

import "testing"

func TestRoutingForNewFormats(t *testing.T) {
	cfg := Default()
	cases := map[string]string{
		".eml":  "advanced",
		".mbox": "advanced",
		".doc":  "advanced",
		".xls":  "advanced",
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

func TestBasicImagesOnlyWithOCR(t *testing.T) {
	plain := BuiltinEngineSpecs(Default())
	for _, spec := range plain {
		if spec.Name == "basic" && containsStr(spec.Extensions, "png") {
			t.Error("basic should not advertise png without OCR")
		}
	}
	cfg := Default()
	cfg.OCR.Enabled = true
	withOCR := BuiltinEngineSpecs(cfg)
	found := false
	for _, spec := range withOCR {
		if spec.Name == "basic" && containsStr(spec.Extensions, "png") {
			found = true
		}
	}
	if !found {
		t.Error("basic should advertise image extensions when OCR is enabled")
	}
}
