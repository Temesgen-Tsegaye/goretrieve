package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAvailable(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Enabled = false
		if err := New(cfg).Available(); err == nil || !strings.Contains(err.Error(), "disabled") {
			t.Fatalf("Available() = %v, want disabled error", err)
		}
	})

	t.Run("missing key", func(t *testing.T) {
		t.Setenv("TEST_LLM_KEY", "")
		cfg := DefaultConfig()
		cfg.APIKeyEnv = "TEST_LLM_KEY"
		if err := New(cfg).Available(); err == nil || !strings.Contains(err.Error(), "TEST_LLM_KEY") {
			t.Fatalf("Available() = %v, want missing key error naming env", err)
		}
	})

	t.Run("valid", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.APIKey = "test-key"
		if err := New(cfg).Available(); err != nil {
			t.Fatalf("Available() = %v, want nil", err)
		}
	})

	t.Run("key from env", func(t *testing.T) {
		t.Setenv("TEST_LLM_KEY", "env-key")
		cfg := DefaultConfig()
		cfg.APIKeyEnv = "TEST_LLM_KEY"
		if err := New(cfg).Available(); err != nil {
			t.Fatalf("Available() = %v, want nil", err)
		}
	})
}

func TestAnswerWithADKChatCompletions(t *testing.T) {
	type wireMessage struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	type wireRequest struct {
		Model       string        `json:"model"`
		Messages    []wireMessage `json:"messages"`
		Temperature *float64      `json:"temperature"`
		Stream      bool          `json:"stream"`
	}

	var (
		gotPath string
		gotAuth string
		gotReq  wireRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id": "chatcmpl-test",
			"object": "chat.completion",
			"created": 1700000000,
			"model": "test-model",
			"choices": [{
				"index": 0,
				"message": {"role": "assistant", "content": "  Twenty days [1].  "},
				"finish_reason": "stop"
			}],
			"usage": {"prompt_tokens": 10, "completion_tokens": 4, "total_tokens": 14}
		}`)
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.BaseURL = srv.URL
	cfg.Model = "test-model"
	cfg.APIKey = "test-key"
	cfg.TimeoutSeconds = 5
	client := New(cfg)

	ans, err := client.Answer(context.Background(), "How many leave days?", "[1] leave.txt: Employees receive twenty days.")
	if err != nil {
		t.Fatalf("Answer() error = %v", err)
	}
	if ans.Answer != "Twenty days [1]." || ans.Model != "test-model" {
		t.Fatalf("Answer() = %+v", ans)
	}

	if gotPath != "/chat/completions" {
		t.Errorf("request path = %q, want /chat/completions", gotPath)
	}
	if gotAuth != "Bearer test-key" {
		t.Errorf("Authorization = %q, want Bearer test-key", gotAuth)
	}
	if gotReq.Model != "test-model" {
		t.Errorf("model = %q, want test-model", gotReq.Model)
	}
	if gotReq.Temperature == nil || math.Abs(*gotReq.Temperature-0.2) > 1e-6 {
		t.Errorf("temperature = %v, want 0.2", gotReq.Temperature)
	}
	if gotReq.Stream {
		t.Error("stream = true, want false")
	}
	if len(gotReq.Messages) != 2 {
		t.Fatalf("messages = %+v, want system and user", gotReq.Messages)
	}
	if gotReq.Messages[0].Role != "system" || !strings.Contains(gotReq.Messages[0].Content, DefaultConfig().SystemPrompt) {
		t.Errorf("system message = %+v, want configured system prompt", gotReq.Messages[0])
	}
	user := gotReq.Messages[1]
	if user.Role != "user" || !strings.Contains(user.Content, "[1] leave.txt: Employees receive twenty days.") ||
		!strings.Contains(user.Content, "How many leave days?") {
		t.Errorf("user message = %+v, want context and question", user)
	}
}

func TestAnswerProviderError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"invalid API key","type":"authentication_error"}}`)
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.BaseURL = srv.URL
	cfg.Model = "test-model"
	cfg.APIKey = "bad-key"
	cfg.TimeoutSeconds = 5
	_, err := New(cfg).Answer(context.Background(), "question", "context")
	if err == nil {
		t.Fatal("Answer() error = nil, want provider error")
	}
	if !strings.Contains(err.Error(), "ADK") && !strings.Contains(err.Error(), "401") && !strings.Contains(err.Error(), "invalid API key") {
		t.Fatalf("Answer() error = %v, want provider error details", err)
	}
}

func TestAnswerTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
			return
		}
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.BaseURL = srv.URL
	cfg.Model = "test-model"
	cfg.APIKey = "test-key"
	cfg.TimeoutSeconds = 1
	_, err := New(cfg).Answer(context.Background(), "question", "context")
	if err == nil {
		t.Fatal("Answer() error = nil, want timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") && !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("Answer() error = %v, want timeout", err)
	}
}
