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

func TestBasicIsTextOnly(t *testing.T) {
	cfg := Default()
	cfg.OCR.Enabled = true
	for _, spec := range BuiltinEngineSpecs(cfg) {
		if spec.Name != "basic" {
			continue
		}
		for _, ext := range []string{"png", "jpg", "pdf", "docx", "pptx", "xlsx", "odt", "epub"} {
			if containsStr(spec.Extensions, ext) {
				t.Errorf("basic should not advertise %q", ext)
			}
		}
	}
}
