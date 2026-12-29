package rerank

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRerankHTTPClient(t *testing.T) {
	var got struct {
		Model     string   `json:"model"`
		Query     string   `json:"query"`
		Documents []string `json:"documents"`
		TopN      int      `json:"top_n"`
	}
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"results":[{"index":1,"relevance_score":0.9},{"index":0,"score":0.1}]}`)
	}))
	defer srv.Close()

	client, err := New(Config{BaseURL: srv.URL, Model: "reranker-v1", APIKey: "secret", Timeout: 5 * time.Second, TopN: 2})
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Rerank(context.Background(), "leave policy", []string{"doc one", "doc two"})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer secret" || got.Model != "reranker-v1" || got.Query != "leave policy" || len(got.Documents) != 2 || got.TopN != 2 {
		t.Fatalf("request = %+v auth=%q", got, gotAuth)
	}
	if len(res) != 2 || res[0].Index != 1 || res[0].Score != 0.9 || res[1].Index != 0 || res[1].Score != 0.1 {
		t.Fatalf("results = %+v", res)
	}
}

func TestRerankBareArrayAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"index":0,"relevance_score":0.5}]`)
	}))
	defer srv.Close()

	client, err := New(Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Rerank(context.Background(), "q", []string{"a"})
	if err != nil || len(res) != 1 || res[0].Score != 0.5 {
		t.Fatalf("bare array result = %+v err=%v", res, err)
	}
	bad, err := New(Config{BaseURL: srv.URL + "/fail"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Rerank(context.Background(), "q", []string{"a"}); err == nil {
		t.Fatal("expected provider status error")
	}
	if _, err := New(Config{}); err == nil {
		t.Fatal("expected validation error for empty base_url")
	}
}
