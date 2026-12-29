package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

func (c *Client) chatCompletionsURL() string {
	base := strings.TrimRight(strings.TrimSpace(c.cfg.BaseURL), "/")
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	return base + "/chat/completions"
}

func (c *Client) systemPromptText() string {
	if strings.TrimSpace(c.cfg.SystemPrompt) != "" {
		return c.cfg.SystemPrompt
	}
	return DefaultConfig().SystemPrompt
}

// AnswerStream streams answer tokens from an OpenAI-compatible chat
// completions endpoint using SSE. onDelta is invoked for each text delta.
func (c *Client) AnswerStream(ctx context.Context, question, contextText string, onDelta func(string) error) (*Answer, error) {
	if err := c.Available(); err != nil {
		return nil, err
	}
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	userPrompt := "Context:\n" + contextText + "\n\nQuestion: " + question
	body, err := json.Marshal(map[string]any{
		"model": c.cfg.Model,
		"messages": []map[string]string{
			{"role": "system", "content": c.systemPromptText()},
			{"role": "user", "content": userPrompt},
		},
		"temperature": 0.2,
		"stream":      true,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.chatCompletionsURL(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+c.key)

	client := &http.Client{Timeout: 0}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("llm: streaming answer timed out after %s: %w", c.timeout, err)
		}
		return nil, fmt.Errorf("llm: streaming request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("llm: provider error (status %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	var reply strings.Builder
	emit := func(delta string) error {
		if delta == "" {
			return nil
		}
		reply.WriteString(delta)
		if onDelta != nil {
			return onDelta(delta)
		}
		return nil
	}
	if strings.Contains(contentType, "application/json") {
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if rerr != nil {
			return nil, fmt.Errorf("llm: read response: %w", rerr)
		}
		text, perr := parseChatCompletionContent(raw)
		if perr != nil {
			return nil, perr
		}
		if err := emit(strings.TrimSpace(text)); err != nil {
			return nil, err
		}
	} else {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, ":") || strings.HasPrefix(line, "event:") || strings.HasPrefix(line, "id:") {
				continue
			}
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "" {
				continue
			}
			if payload == "[DONE]" {
				break
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
					Message struct {
						Content string `json:"content"`
					} `json:"message"`
				} `json:"choices"`
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
				continue
			}
			if chunk.Error != nil && chunk.Error.Message != "" {
				return nil, fmt.Errorf("llm: provider stream error: %s", chunk.Error.Message)
			}
			if len(chunk.Choices) == 0 {
				continue
			}
			delta := chunk.Choices[0].Delta.Content
			if delta == "" {
				delta = chunk.Choices[0].Message.Content
			}
			if err := emit(delta); err != nil {
				return nil, err
			}
		}
		if err := sc.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
				return nil, fmt.Errorf("llm: streaming answer timed out after %s: %w", c.timeout, err)
			}
			return nil, fmt.Errorf("llm: read stream: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("llm: streaming answer timed out after %s: %w", c.timeout, err)
		}
		return nil, err
	}
	answer := strings.TrimSpace(reply.String())
	if answer == "" {
		return nil, errors.New("llm: provider returned an empty answer")
	}
	return &Answer{Answer: answer, Model: c.cfg.Model}, nil
}

func parseChatCompletionContent(raw []byte) (string, error) {
	var resp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("llm: decode provider response: %w", err)
	}
	if resp.Error != nil && resp.Error.Message != "" {
		return "", fmt.Errorf("llm: provider error: %s", resp.Error.Message)
	}
	if len(resp.Choices) == 0 {
		return "", errors.New("llm: provider returned no choices")
	}
	return resp.Choices[0].Message.Content, nil
}

// CompleteVision sends one image plus a text prompt to a vision-capable
// OpenAI-compatible chat completions model (the VLM role).
func (c *Client) CompleteVision(ctx context.Context, systemPrompt, userPrompt string, image []byte, mime string) (string, error) {
	if err := c.Available(); err != nil {
		return "", err
	}
	if len(image) == 0 {
		return "", errors.New("llm: vision request requires image bytes")
	}
	if strings.TrimSpace(mime) == "" {
		mime = "image/png"
	}
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	dataURI := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(image)
	body, err := json.Marshal(map[string]any{
		"model": c.cfg.Model,
		"messages": []map[string]any{
			{"role": "system", "content": systemPrompt},
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": userPrompt},
					{"type": "image_url", "image_url": map[string]string{"url": dataURI}},
				},
			},
		},
		"temperature": 0.1,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.chatCompletionsURL(), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.key)
	client := &http.Client{Timeout: c.timeout}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("llm: vision completion timed out after %s: %w", c.timeout, err)
		}
		return "", fmt.Errorf("llm: vision request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", fmt.Errorf("llm: read vision response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(raw))
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		return "", fmt.Errorf("llm: vision provider error (status %d): %s", resp.StatusCode, snippet)
	}
	text, err := parseChatCompletionContent(raw)
	if err != nil {
		return "", err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("llm: vision provider returned an empty completion")
	}
	return text, nil
}
