package ocr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goretrieve/internal/parser"
)

func TestExtractImageOpenAICompatible(t *testing.T) {
	var gotModel, gotAuth string
	var gotHasImage bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel, _ = body["model"].(string)
		raw, _ := json.Marshal(body)
		gotHasImage = strings.Contains(string(raw), "image_url") && strings.Contains(string(raw), "data:image/png;base64,")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"TOTAL ETB 206,500"}}]}`))
	}))
	defer srv.Close()

	cfg := parser.Default().OCR
	cfg.Enabled = true
	cfg.BaseURL = srv.URL
	cfg.APIKey = "test-key"
	cfg.Model = "deepseek-flash"
	client := New(cfg)

	img := filepath.Join(t.TempDir(), "receipt.png")
	if err := os.WriteFile(img, []byte("\x89PNG\r\n\x1a\nfake"), 0o644); err != nil {
		t.Fatal(err)
	}
	text, err := client.ExtractImage(context.Background(), img)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if text != "TOTAL ETB 206,500" {
		t.Errorf("text = %q", text)
	}
	if gotAuth != "Bearer test-key" || gotModel != "deepseek-flash" || !gotHasImage {
		t.Errorf("request auth=%q model=%q hasImage=%v", gotAuth, gotModel, gotHasImage)
	}
}

func TestOCRUnavailableWithoutKey(t *testing.T) {
	cfg := parser.Default().OCR
	cfg.Enabled = true
	cfg.APIKey = ""
	cfg.APIKeyEnv = "OCR_TEST_MISSING_KEY"
	client := New(cfg)
	if err := client.Available(); err == nil {
		t.Fatal("expected availability error without API key")
	}
}
