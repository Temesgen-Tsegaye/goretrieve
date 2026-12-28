// Package llm implements answer synthesis with Google's Agent Development Kit
// (ADK) for Go over an OpenAI-compatible Chat Completions endpoint. It defaults
// to DeepSeek but works with any compatible endpoint (Ollama, llama.cpp,
// OpenAI, ...).
package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/genai"
)

// Config configures the chat client.
type Config struct {
	Enabled        bool   `yaml:"enabled" json:"enabled"`
	BaseURL        string `yaml:"base_url" json:"base_url"`
	Model          string `yaml:"model" json:"model"`
	APIKey         string `yaml:"api_key" json:"api_key"`
	APIKeyEnv      string `yaml:"api_key_env" json:"api_key_env"`
	TimeoutSeconds int    `yaml:"timeout_seconds" json:"timeout_seconds"`
	SystemPrompt   string `yaml:"system_prompt" json:"-"`
}

// DefaultConfig returns the default DeepSeek configuration.
func DefaultConfig() Config {
	return Config{
		Enabled:        true,
		BaseURL:        "https://api.deepseek.com",
		Model:          "deepseek-chat",
		APIKeyEnv:      "DEEPSEEK_API_KEY",
		TimeoutSeconds: 120,
		SystemPrompt: "You are a retrieval-augmented assistant. Answer the user's question using only the " +
			"provided context. Cite sources inline as [1], [2] matching the context labels. " +
			"If the context does not contain the answer, say so plainly instead of guessing.",
	}
}

// Client answers questions using a Google ADK agent.
type Client struct {
	cfg      Config
	key      string
	timeout  time.Duration
	llmModel model.LLM
	adkAgent agent.Agent
	initErr  error
}

// New returns an ADK-backed chat client. A missing API key or invalid setup
// does not fail construction; Available reports the condition so the server
// can advertise the feature while retrieval keeps working.
func New(cfg Config) *Client {
	key := strings.TrimSpace(cfg.APIKey)
	if key == "" && cfg.APIKeyEnv != "" {
		key = strings.TrimSpace(os.Getenv(cfg.APIKeyEnv))
	}
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	c := &Client{cfg: cfg, key: key, timeout: timeout}
	if cfg.Enabled && key != "" && strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.Model) != "" {
		c.init()
	}
	return c
}

func (c *Client) init() {
	model, err := openaimodel.NewModel(context.Background(), c.cfg.Model, &openaimodel.ClientConfig{
		APIKey:     c.key,
		BaseURL:    c.cfg.BaseURL,
		HTTPClient: &http.Client{Timeout: c.timeout},
		API:        openaimodel.APIChatCompletions,
	})
	if err != nil {
		c.initErr = err
		return
	}
	c.llmModel = model
	system := c.cfg.SystemPrompt
	if strings.TrimSpace(system) == "" {
		system = DefaultConfig().SystemPrompt
	}
	temperature := float32(0.2)
	c.adkAgent, c.initErr = llmagent.New(llmagent.Config{
		Name:        "goretrieve_answer_agent",
		Description: "Answers questions from retrieved context and cites source chunks.",
		Model:       model,
		// InstructionProvider bypasses ADK's template expansion, preserving any
		// literal braces in a configured system prompt.
		InstructionProvider: func(agent.ReadonlyContext) (string, error) {
			return system, nil
		},
		GenerateContentConfig: &genai.GenerateContentConfig{
			Temperature: &temperature,
		},
	})
}

// Model returns the configured model name.
func (c *Client) Model() string {
	if c == nil {
		return ""
	}
	return c.cfg.Model
}

// Available reports whether answer generation is enabled and configured.
func (c *Client) Available() error {
	if c == nil || !c.cfg.Enabled {
		return errors.New("answer generation is disabled")
	}
	if c.key == "" {
		env := c.cfg.APIKeyEnv
		if env == "" {
			env = "DEEPSEEK_API_KEY"
		}
		return fmt.Errorf("answer generation API key is missing (set %s or llm.api_key)", env)
	}
	if strings.TrimSpace(c.cfg.BaseURL) == "" || strings.TrimSpace(c.cfg.Model) == "" {
		return errors.New("answer generation base_url/model is not configured")
	}
	if c.initErr != nil {
		return fmt.Errorf("answer generation ADK setup failed: %w", c.initErr)
	}
	if c.adkAgent == nil {
		return errors.New("answer generation ADK agent is not initialized")
	}
	return nil
}

// Message is one chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Answer is a synthesized answer.
type Answer struct {
	Answer string `json:"answer"`
	Model  string `json:"model"`
}

// Answer asks the ADK agent to answer question using the supplied context.
func (c *Client) Answer(ctx context.Context, question, contextText string) (*Answer, error) {
	if err := c.Available(); err != nil {
		return nil, err
	}
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	r, err := runner.NewInMemory("goretrieve", c.adkAgent)
	if err != nil {
		return nil, fmt.Errorf("llm: create ADK runner: %w", err)
	}

	userPrompt := "Context:\n" + contextText + "\n\nQuestion: " + question
	var reply strings.Builder
	for event, err := range r.Run(ctx, "goretrieve", "answer", genai.NewContentFromText(userPrompt, genai.RoleUser), agent.RunConfig{
		StreamingMode: agent.StreamingModeNone,
	}) {
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, fmt.Errorf("llm: ADK run timed out after %s: %w", c.timeout, err)
			}
			return nil, fmt.Errorf("llm: ADK run failed: %w", err)
		}
		if event == nil {
			continue
		}
		if event.LLMResponse.ErrorCode != "" || event.LLMResponse.ErrorMessage != "" {
			msg := event.LLMResponse.ErrorMessage
			if msg == "" {
				msg = event.LLMResponse.ErrorCode
			} else if event.LLMResponse.ErrorCode != "" {
				msg = event.LLMResponse.ErrorCode + ": " + msg
			}
			return nil, fmt.Errorf("llm: provider error: %s", msg)
		}
		if event.LLMResponse.Partial || event.LLMResponse.Content == nil || !event.IsFinalResponse() {
			continue
		}
		if text := contentText(event.LLMResponse.Content); text != "" {
			reply.Reset()
			reply.WriteString(text)
		}
	}
	answer := strings.TrimSpace(reply.String())
	if answer == "" {
		return nil, errors.New("llm: provider returned an empty answer")
	}
	return &Answer{Answer: answer, Model: c.cfg.Model}, nil
}

// Complete runs a single-turn chat completion with an explicit system prompt.
// It is used for structured extraction tasks such as graph entity/relation
// extraction.
func (c *Client) Complete(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	if err := c.Available(); err != nil {
		return "", err
	}
	if c.llmModel == nil {
		return "", errors.New("llm: chat model is not initialized")
	}
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	temperature := float32(0.1)
	req := &model.LLMRequest{
		Model:    c.cfg.Model,
		Contents: []*genai.Content{genai.NewContentFromText(userPrompt, genai.RoleUser)},
		Config: &genai.GenerateContentConfig{
			Temperature:       &temperature,
			SystemInstruction: genai.NewContentFromText(systemPrompt, "system"),
		},
	}
	var reply strings.Builder
	for resp, err := range c.llmModel.GenerateContent(ctx, req, false) {
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return "", fmt.Errorf("llm: completion timed out after %s: %w", c.timeout, err)
			}
			return "", fmt.Errorf("llm: completion failed: %w", err)
		}
		if resp == nil {
			continue
		}
		if resp.ErrorCode != "" || resp.ErrorMessage != "" {
			msg := resp.ErrorMessage
			if msg == "" {
				msg = resp.ErrorCode
			} else if resp.ErrorCode != "" {
				msg = resp.ErrorCode + ": " + msg
			}
			return "", fmt.Errorf("llm: provider error: %s", msg)
		}
		if resp.Content != nil {
			if text := contentText(resp.Content); text != "" {
				reply.Reset()
				reply.WriteString(text)
			}
		}
	}
	out := strings.TrimSpace(reply.String())
	if out == "" {
		return "", errors.New("llm: provider returned an empty completion")
	}
	return out, nil
}

func contentText(content *genai.Content) string {
	if content == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range content.Parts {
		if part != nil && !part.Thought {
			b.WriteString(part.Text)
		}
	}
	return strings.TrimSpace(b.String())
}
