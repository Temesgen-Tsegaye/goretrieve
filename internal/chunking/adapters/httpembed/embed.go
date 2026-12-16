// Package httpembed provides embedding providers for local Ollama/llama.cpp
// servers and hosted OpenAI-compatible embedding APIs. It implements
// chunking.Embedder over plain HTTP (the Go standard library), keeping the
// provider swappable without changing pipeline code.
package httpembed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Config configures an HTTP embedding provider.
type Config struct {
	Provider   string // "ollama" or "openai" (OpenAI-compatible)
	BaseURL    string
	APIKey     string
	Model      string
	Dimension  int
	MaxTokens  int
	BatchSize  int
	Timeout    time.Duration
	HTTPClient *http.Client
}

// Client implements chunking.Embedder.
type Client struct {
	provider  string
	baseURL   string
	apiKey    string
	model     string
	dimension int
	maxTokens int
	batchSize int
	http      *http.Client
}

const maxResponseBytes = 64 << 20

// New validates cfg and returns an HTTP embedding client.
func New(cfg Config) (*Client, error) {
	provider := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if provider == "" {
		provider = "openai"
	}
	if provider != "ollama" && provider != "openai" && provider != "openai-compatible" {
		return nil, fmt.Errorf("httpembed: unsupported provider %q", cfg.Provider)
	}
	if provider == "openai-compatible" {
		provider = "openai"
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil, errors.New("httpembed: base_url is required")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, errors.New("httpembed: model is required")
	}
	if cfg.Dimension <= 0 {
		return nil, errors.New("httpembed: dimension must be > 0")
	}
	batch := cfg.BatchSize
	if batch <= 0 {
		batch = 64
	}
	hc := cfg.HTTPClient
	if hc == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = 60 * time.Second
		}
		hc = &http.Client{Timeout: timeout}
	}
	return &Client{
		provider:  provider,
		baseURL:   base,
		apiKey:    strings.TrimSpace(cfg.APIKey),
		model:     strings.TrimSpace(cfg.Model),
		dimension: cfg.Dimension,
		maxTokens: cfg.MaxTokens,
		batchSize: batch,
		http:      hc,
	}, nil
}

// ModelID implements chunking.Embedder.
func (c *Client) ModelID() string { return c.model }

// Dimension implements chunking.Embedder.
func (c *Client) Dimension() int { return c.dimension }

// MaxTokens implements chunking.Embedder.
func (c *Client) MaxTokens() int { return c.maxTokens }

// Embed implements chunking.Embedder, batching requests.
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(texts) == 0 {
		return nil, nil
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += c.batchSize {
		end := start + c.batchSize
		if end > len(texts) {
			end = len(texts)
		}
		part, err := c.embedBatch(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	return out, nil
}

func (c *Client) embedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	switch c.provider {
	case "ollama":
		return c.embedOllama(ctx, texts)
	default:
		return c.embedOpenAI(ctx, texts)
	}
}

func (c *Client) embedOllama(ctx context.Context, texts []string) ([][]float32, error) {
	endpoint := c.baseURL
	if strings.HasSuffix(endpoint, "/v1") {
		endpoint += "/embeddings"
		// Ollama's OpenAI-compatible endpoint takes OpenAI's request shape.
		return c.embedOpenAIEndpoint(ctx, endpoint, texts)
	}
	if !strings.HasSuffix(endpoint, "/api/embed") {
		endpoint += "/api/embed"
	}
	body, err := json.Marshal(map[string]any{
		"model": c.model,
		"input": texts,
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Embeddings [][]float32 `json:"embeddings"`
		Error      string      `json:"error"`
	}
	if err := c.doJSON(ctx, endpoint, body, nil, &resp); err != nil {
		return nil, err
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("httpembed: ollama: %s", resp.Error)
	}
	if err := c.validateVectors(resp.Embeddings, len(texts)); err != nil {
		return nil, err
	}
	return resp.Embeddings, nil
}

func (c *Client) embedOpenAI(ctx context.Context, texts []string) ([][]float32, error) {
	endpoint := c.baseURL
	if strings.HasSuffix(endpoint, "/embeddings") {
		// already complete
	} else if strings.HasSuffix(endpoint, "/v1") {
		endpoint += "/embeddings"
	} else {
		endpoint += "/v1/embeddings"
	}
	return c.embedOpenAIEndpoint(ctx, endpoint, texts)
}

func (c *Client) embedOpenAIEndpoint(ctx context.Context, endpoint string, texts []string) ([][]float32, error) {
	body, err := json.Marshal(map[string]any{
		"model": c.model,
		"input": texts,
	})
	if err != nil {
		return nil, err
	}
	headers := map[string]string{}
	if c.apiKey != "" {
		headers["Authorization"] = "Bearer " + c.apiKey
	}
	var resp struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
			Index     int       `json:"index"`
		} `json:"data"`
		Error any `json:"error"`
	}
	if err := c.doJSON(ctx, endpoint, body, headers, &resp); err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("httpembed: provider error: %v", resp.Error)
	}
	if len(resp.Data) != len(texts) {
		return nil, fmt.Errorf("httpembed: provider returned %d embeddings for %d inputs", len(resp.Data), len(texts))
	}
	out := make([][]float32, len(texts))
	// Providers normally return data with distinct 0..n-1 indices; if indices
	// are absent or invalid, fall back to response order.
	validIndices := true
	seen := make(map[int]bool, len(resp.Data))
	for _, d := range resp.Data {
		if d.Index < 0 || d.Index >= len(texts) || seen[d.Index] {
			validIndices = false
			break
		}
		seen[d.Index] = true
	}
	for i, d := range resp.Data {
		idx := i
		if validIndices {
			idx = d.Index
		}
		out[idx] = d.Embedding
	}
	if err := c.validateVectors(out, len(texts)); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) validateVectors(vecs [][]float32, want int) error {
	if len(vecs) != want {
		return fmt.Errorf("httpembed: got %d vectors for %d inputs", len(vecs), want)
	}
	for i, v := range vecs {
		if len(v) != c.dimension {
			return fmt.Errorf("httpembed: vector %d has dimension %d, want %d", i, len(v), c.dimension)
		}
	}
	return nil
}

func (c *Client) doJSON(ctx context.Context, endpoint string, body []byte, headers map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("httpembed: request %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxResponseBytes {
		return errors.New("httpembed: response exceeds size limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return fmt.Errorf("httpembed: %s returned %s: %s", endpoint, resp.Status, msg)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("httpembed: decode response: %w", err)
	}
	return nil
}
