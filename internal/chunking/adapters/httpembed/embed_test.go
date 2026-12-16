package httpembed

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAICompatibleEmbedder(t *testing.T) {
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if req.Model != "qwen3-embedding" {
			t.Errorf("model = %q", req.Model)
		}
		if len(req.Input) != 2 {
			t.Errorf("inputs = %v", req.Input)
		}
		resp := map[string]any{
			"data": []map[string]any{
				{"index": 0, "embedding": []float32{1, 0, 0}},
				{"index": 1, "embedding": []float32{0, 1, 0}},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	c, err := New(Config{
		Provider:  "openai",
		BaseURL:   srv.URL + "/v1",
		APIKey:    "secret",
		Model:     "qwen3-embedding",
		Dimension: 3,
		BatchSize: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	vecs, err := c.Embed(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 2 || vecs[1][1] != 1 {
		t.Fatalf("unexpected vectors: %v", vecs)
	}
	if gotPath != "/v1/embeddings" || gotAuth != "Bearer secret" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	if c.ModelID() != "qwen3-embedding" || c.Dimension() != 3 {
		t.Fatalf("metadata wrong")
	}
}

func TestOllamaEmbedder(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
		}
		if req.Model != "qwen3-embedding:0.6b" {
			t.Errorf("model = %q", req.Model)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"embeddings": [][]float32{{0.5, 0.5}},
		})
	}))
	defer srv.Close()

	c, err := New(Config{
		Provider:  "ollama",
		BaseURL:   srv.URL,
		Model:     "qwen3-embedding:0.6b",
		Dimension: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	vecs, err := c.Embed(context.Background(), []string{"hello"})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/embed" || len(vecs) != 1 || vecs[0][0] != 0.5 {
		t.Fatalf("path=%q vectors=%v", gotPath, vecs)
	}
}

func TestOllamaOpenAICompatiblePath(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"embedding": []float32{1, 2}}},
		})
	}))
	defer srv.Close()
	c, err := New(Config{
		Provider: "ollama", BaseURL: srv.URL + "/v1", Model: "m", Dimension: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Embed(context.Background(), []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/embeddings" {
		t.Fatalf("path = %q", gotPath)
	}
}

func TestEmbedderErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"embeddings": [][]float32{{1}}})
	}))
	defer srv.Close()

	c, err := New(Config{Provider: "openai", BaseURL: srv.URL + "/v1", Model: "m", Dimension: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Embed(context.Background(), []string{"x"}); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("expected 429 error, got %v", err)
	}

	c2, err := New(Config{Provider: "ollama", BaseURL: srv.URL, Model: "m", Dimension: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Embed(context.Background(), []string{"x"}); err == nil || !strings.Contains(err.Error(), "dimension") {
		t.Fatalf("expected dimension error, got %v", err)
	}

	if _, err := New(Config{BaseURL: srv.URL, Model: "m"}); err == nil {
		t.Fatal("expected dimension validation error")
	}
	if _, err := New(Config{Provider: "bad", BaseURL: srv.URL, Model: "m", Dimension: 1}); err == nil {
		t.Fatal("expected provider validation error")
	}
}
