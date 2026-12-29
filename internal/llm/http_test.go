package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnswerStreamSSE(t *testing.T) {
	var got struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Employees \"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"receive twenty days [1].\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.BaseURL = srv.URL
	cfg.Model = "test-model"
	cfg.APIKey = "test-key"
	cfg.TimeoutSeconds = 5
	client := New(cfg)
	var deltas []string
	ans, err := client.AnswerStream(context.Background(), "How many days?", "[1] leave.txt: twenty days", func(d string) error {
		deltas = append(deltas, d)
		return nil
	})
	if err != nil {
		t.Fatalf("AnswerStream: %v", err)
	}
	if ans.Answer != "Employees receive twenty days [1]." || ans.Model != "test-model" {
		t.Fatalf("answer = %+v", ans)
	}
	if len(deltas) != 2 || strings.Join(deltas, "") != ans.Answer {
		t.Fatalf("deltas = %v", deltas)
	}
	if !got.Stream || got.Model != "test-model" || len(got.Messages) != 2 || got.Messages[0].Role != "system" || !strings.Contains(got.Messages[1].Content, "How many days?") {
		t.Fatalf("request = %+v", got)
	}
}

func TestAnswerStreamProviderError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"bad key"}}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	cfg := DefaultConfig()
	cfg.BaseURL = srv.URL
	cfg.Model = "test-model"
	cfg.APIKey = "bad-key"
	cfg.TimeoutSeconds = 5
	if _, err := New(cfg).AnswerStream(context.Background(), "q", "ctx", nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("AnswerStream error = %v, want provider status", err)
	}
}

func TestCompleteVisionSendsImage(t *testing.T) {
	var got struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"{\"name\":\"Chart\",\"type\":\"chart\",\"description\":\"A bar chart\"}"}}]}`)
	}))
	defer srv.Close()
	cfg := DefaultConfig()
	cfg.BaseURL = srv.URL
	cfg.Model = "vision-model"
	cfg.APIKey = "vision-key"
	cfg.TimeoutSeconds = 5
	out, err := New(cfg).CompleteVision(context.Background(), "system", "describe", []byte{0x89, 0x50, 0x4e, 0x47}, "image/png")
	if err != nil {
		t.Fatalf("CompleteVision: %v", err)
	}
	if !strings.Contains(out, "bar chart") {
		t.Fatalf("out = %q", out)
	}
	if gotAuth != "Bearer vision-key" || got.Model != "vision-model" || len(got.Messages) != 2 {
		t.Fatalf("request = %+v auth=%q", got, gotAuth)
	}
	body := string(got.Messages[1].Content)
	if !strings.Contains(body, "data:image/png;base64,") || !strings.Contains(body, "image_url") {
		t.Fatalf("vision content = %s", body)
	}
}
