// Package rerank implements a small HTTP cross-encoder reranker client used by
// the retrieval layer. It targets the common JSON shapes exposed by Jina,
// Cohere, vLLM and local rerank servers:
//
//	POST {model, query, documents: [...], top_n}
//	-> {"results":[{"index":0,"relevance_score":0.92}]}
//
// Responses shaped as {"data":[...]} or a bare array are accepted too.
package rerank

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

	"goretrieve/internal/retrieval"
)

// Config configures the HTTP reranker.
type Config struct {
	BaseURL string
	Model   string
	APIKey  string
	Timeout time.Duration
	TopN    int
}

// Client calls an HTTP reranking endpoint.
type Client struct {
	url     string
	model   string
	apiKey  string
	topN    int
	client  *http.Client
	timeout time.Duration
}

// New validates cfg and returns a reranker client.
func New(cfg Config) (*Client, error) {
	url := strings.TrimSpace(cfg.BaseURL)
	if url == "" {
		return nil, errors.New("rerank: base_url is required")
	}
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return nil, fmt.Errorf("rerank: base_url %q must start with http:// or https://", url)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Client{
		url:     url,
		model:   strings.TrimSpace(cfg.Model),
		apiKey:  strings.TrimSpace(cfg.APIKey),
		topN:    cfg.TopN,
		client:  &http.Client{Timeout: timeout},
		timeout: timeout,
	}, nil
}

type requestBody struct {
	Model     string   `json:"model,omitempty"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      int      `json:"top_n,omitempty"`
}

type responseItem struct {
	Index          int      `json:"index"`
	RelevanceScore *float64 `json:"relevance_score"`
	Score          *float64 `json:"score"`
}

// Rerank implements retrieval.Reranker.
func (c *Client) Rerank(ctx context.Context, query string, documents []string) ([]retrieval.RerankResult, error) {
	if len(documents) == 0 {
		return nil, nil
	}
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	body, err := json.Marshal(requestBody{
		Model:     c.model,
		Query:     query,
		Documents: documents,
		TopN:      c.topN,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rerank: request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("rerank: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(raw))
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		return nil, fmt.Errorf("rerank: provider returned status %d: %s", resp.StatusCode, snippet)
	}
	items, err := parseRerankResponse(raw)
	if err != nil {
		return nil, err
	}
	out := make([]retrieval.RerankResult, 0, len(items))
	for _, item := range items {
		score := 0.0
		if item.RelevanceScore != nil {
			score = *item.RelevanceScore
		} else if item.Score != nil {
			score = *item.Score
		}
		out = append(out, retrieval.RerankResult{Index: item.Index, Score: score})
	}
	return out, nil
}

func parseRerankResponse(raw []byte) ([]responseItem, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("rerank: empty response")
	}
	if trimmed[0] == '[' {
		var items []responseItem
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, fmt.Errorf("rerank: decode response: %w", err)
		}
		return items, nil
	}
	var obj struct {
		Results []responseItem `json:"results"`
		Data    []responseItem `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, fmt.Errorf("rerank: decode response: %w", err)
	}
	if len(obj.Results) > 0 {
		return obj.Results, nil
	}
	if len(obj.Data) > 0 {
		return obj.Data, nil
	}
	return nil, errors.New("rerank: response contains no results")
}

var _ retrieval.Reranker = (*Client)(nil)
