package rag

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"goretrieve/internal/chunking"
	"goretrieve/internal/llm"
	"goretrieve/internal/parser"
	"goretrieve/internal/retrieval"
)

type llmWireRequest struct {
	Model    string `json:"model"`
	Stream   bool   `json:"stream"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

func messageText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []map[string]any
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, part := range parts {
			if t, ok := part["text"].(string); ok {
				b.WriteString(t)
			}
		}
		return b.String()
	}
	return string(raw)
}

func writeChatJSON(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "application/json")
	payload, _ := json.Marshal(map[string]any{
		"id":      "chatcmpl-test",
		"object":  "chat.completion",
		"created": 1700000000,
		"model":   "test-model",
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]string{"role": "assistant", "content": content},
			"finish_reason": "stop",
		}},
	})
	_, _ = w.Write(payload)
}

func TestGraphExtractionGleaningUnlimitedChunksAndMergeSummary(t *testing.T) {
	var (
		mu                sync.Mutex
		extractCalls      int
		gleanCalls        int
		mergeCalls        int
		extractChunkCount = map[string]bool{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req llmWireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode llm request: %v", err)
			http.Error(w, "bad request", 400)
			return
		}
		var system, user string
		for _, m := range req.Messages {
			if m.Role == "system" {
				system = messageText(m.Content)
			} else if m.Role == "user" {
				user = messageText(m.Content)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.Contains(system, "You merge multiple GraphRAG descriptions"):
			mergeCalls++
			writeChatJSON(w, "Merged description.")
		case strings.Contains(system, "gleaning pass"):
			gleanCalls++
			writeChatJSON(w, `{"entities":[{"name":"Missed Entity","type":"concept","description":"missed desc"}],"relationships":[{"source":"Alice","target":"Missed Entity","description":"linked","weight":1}]}`)
		case strings.Contains(system, "GraphRAG information extraction engine"):
			extractCalls++
			chunkID := ""
			if idx := strings.Index(user, "Chunk: "); idx >= 0 {
				rest := user[idx+len("Chunk: "):]
				if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
					chunkID = rest[:nl]
					extractChunkCount[chunkID] = true
				}
			}
			descJSON, _ := json.Marshal("Alice works in " + chunkID)
			writeChatJSON(w, fmt.Sprintf(`{"entities":[{"name":"Alice","type":"person","description":%s}],"relationships":[]}`, descJSON))
		default:
			writeChatJSON(w, "{}")
		}
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.Ingest.OutputDir = t.TempDir()
	cfg.Embedding.Provider = "local"
	cfg.Embedding.Dimension = 128
	cfg.Chunking.ChunkTokenSize = 40
	cfg.Chunking.ChunkOverlap = 0
	cfg.Graph.Extraction = "llm"
	cfg.Graph.MaxChunksPerDoc = 0
	cfg.Graph.MaxGleanings = 1
	cfg.Graph.MergeSummary = true
	cfg.LLM.Enabled = true
	cfg.LLM.BaseURL = srv.URL
	cfg.LLM.Model = "test-model"
	cfg.LLM.APIKey = "test-key"
	cfg.LLM.TimeoutSeconds = 5
	cfg.LLM.CacheEnabled = true
	eng, err := New(context.Background(), cfg, parser.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	// 25 chunks is well beyond the old 8-chunk sampling cap.
	content := strings.Repeat("Alice works here in the logistics team every day. ", 20)
	chunkSize := 40
	overlap := 0
	if _, err := eng.IngestText(context.Background(), content, IngestOptions{
		Name: "long.txt", Strategy: "F", ChunkTokenSize: &chunkSize, ChunkOverlap: &overlap,
	}); err != nil {
		t.Fatal(err)
	}
	view, err := eng.Graph(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, e := range view.Entities {
		names[e.Name] = true
		if e.Name == "Alice" && e.Description != "Merged description." {
			t.Fatalf("Alice description not merge-summarized: %q", e.Description)
		}
	}
	if !names["Alice"] || !names["Missed Entity"] {
		t.Fatalf("graph entities = %+v, want Alice and gleaned Missed Entity", names)
	}
	mu.Lock()
	gotChunks := len(extractChunkCount)
	gotExtract, gotGlean, gotMerge := extractCalls, gleanCalls, mergeCalls
	mu.Unlock()
	if gotChunks <= 8 || gotExtract != gotChunks {
		t.Fatalf("extraction covered %d chunks with %d calls; want all >8 chunks extracted", gotChunks, gotExtract)
	}
	if gotGlean < gotChunks {
		t.Fatalf("glean calls = %d, want >= %d", gotGlean, gotChunks)
	}
	if gotMerge == 0 {
		t.Fatal("expected merge summary LLM calls")
	}

	// Reprocessing the same document reuses the LLM response cache.
	if _, err := eng.IngestText(context.Background(), content, IngestOptions{
		Name: "long.txt", Strategy: "F", ChunkTokenSize: &chunkSize, ChunkOverlap: &overlap,
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	afterExtract, afterGlean := extractCalls, gleanCalls
	mu.Unlock()
	if afterExtract != gotExtract || afterGlean != gotGlean {
		t.Fatalf("LLM cache miss on reprocess: extract %d->%d glean %d->%d", gotExtract, afterExtract, gotGlean, afterGlean)
	}
}

func TestRoleSpecificLLMsUsedByExtractKeywordAndQuery(t *testing.T) {
	var extractModels []string
	var extractMu sync.Mutex
	extractSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req llmWireRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		extractMu.Lock()
		extractModels = append(extractModels, req.Model)
		extractMu.Unlock()
		writeChatJSON(w, `{"entities":[{"name":"Leave","type":"concept","description":"Leave policy"}],"relationships":[]}`)
	}))
	defer extractSrv.Close()

	var queryModels []string
	var queryMu sync.Mutex
	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req llmWireRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		queryMu.Lock()
		queryModels = append(queryModels, req.Model)
		queryMu.Unlock()
		var system, user string
		for _, m := range req.Messages {
			if m.Role == "system" {
				system = messageText(m.Content)
			} else if m.Role == "user" {
				user = messageText(m.Content)
			}
		}
		switch {
		case strings.Contains(system, "retrieval router"):
			writeChatJSON(w, `{"mode":"hybrid","reason":"test"}`)
		case strings.Contains(system, "extract retrieval keywords"):
			writeChatJSON(w, `{"low_level_keywords":["leave"],"high_level_keywords":["policy"]}`)
		case req.Stream:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Answer [1].\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			_ = user
			writeChatJSON(w, "Answer [1].")
		}
	}))
	defer querySrv.Close()

	cfg := DefaultConfig()
	cfg.Ingest.OutputDir = t.TempDir()
	cfg.Embedding.Provider = "local"
	cfg.Embedding.Dimension = 128
	cfg.Graph.Extraction = "llm"
	cfg.Graph.MaxGleanings = 0
	cfg.Graph.MergeSummary = false
	cfg.LLM.Enabled = true
	cfg.LLM.BaseURL = querySrv.URL
	cfg.LLM.Model = "base-model"
	cfg.LLM.APIKey = "test-key"
	cfg.LLM.TimeoutSeconds = 5
	cfg.LLM.Roles.Extract = LLMRoleConfig{BaseURL: extractSrv.URL, Model: "extract-model", APIKey: "extract-key"}
	cfg.LLM.Roles.Keyword = LLMRoleConfig{Model: "keyword-model"}
	cfg.LLM.Roles.Query = LLMRoleConfig{Model: "query-model"}
	cfg.LLM.Roles.VLM = LLMRoleConfig{Model: "vlm-model"}
	eng, err := New(context.Background(), cfg, parser.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	info := eng.Info()
	if info.LLMRoleModels["query"] != "query-model" || info.LLMRoleModels["extract"] != "extract-model" ||
		info.LLMRoleModels["keyword"] != "keyword-model" || info.LLMRoleModels["vlm"] != "vlm-model" {
		t.Fatalf("role models = %+v", info.LLMRoleModels)
	}
	if !info.MultimodalEnabled {
		t.Fatalf("expected multimodal analyzer enabled when VLM available: %+v", info)
	}
	if _, err := eng.IngestText(context.Background(), leavePolicy, IngestOptions{Name: "leave.txt", Strategy: "R"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.Answer(context.Background(), "How many annual leave days?", retrieval.Options{Mode: retrieval.ModeAuto}); err != nil {
		t.Fatal(err)
	}
	extractMu.Lock()
	for _, m := range extractModels {
		if m != "extract-model" {
			t.Fatalf("extract server saw model %q", m)
		}
	}
	extractCount := len(extractModels)
	extractMu.Unlock()
	if extractCount == 0 {
		t.Fatal("extract role server was not called")
	}
	queryMu.Lock()
	defer queryMu.Unlock()
	sawQuery, sawKeyword := false, false
	for _, m := range queryModels {
		if m == "query-model" {
			sawQuery = true
		}
		if m == "keyword-model" {
			sawKeyword = true
		}
		if m == "base-model" {
			t.Fatalf("query/keyword client unexpectedly used base model: %v", queryModels)
		}
	}
	if !sawQuery || !sawKeyword {
		t.Fatalf("query server models = %v, want query-model and keyword-model", queryModels)
	}
}

func TestAnswerCacheAndStreaming(t *testing.T) {
	var normalAnswerCalls atomic.Int32
	var streamCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req llmWireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
		}
		if req.Stream {
			streamCalls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Streamed \"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer [1].\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		normalAnswerCalls.Add(1)
		writeChatJSON(w, "Cached answer [1].")
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.Ingest.OutputDir = t.TempDir()
	cfg.Embedding.Provider = "local"
	cfg.Embedding.Dimension = 128
	cfg.Graph.Extraction = "heuristic"
	cfg.LLM.Enabled = true
	cfg.LLM.BaseURL = srv.URL
	cfg.LLM.Model = "test-model"
	cfg.LLM.APIKey = "test-key"
	cfg.LLM.TimeoutSeconds = 5
	cfg.LLM.CacheEnabled = true
	eng, err := New(context.Background(), cfg, parser.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	ctx := context.Background()
	if _, err := eng.IngestText(ctx, leavePolicy, IngestOptions{Name: "leave.txt", Strategy: "R"}); err != nil {
		t.Fatal(err)
	}
	opts := retrieval.Options{Mode: retrieval.ModeKeyword, TopK: 3}
	_, ans1, err := eng.Answer(ctx, "How many annual leave days?", opts)
	if err != nil || ans1 == nil {
		t.Fatalf("first Answer: %v %+v", err, ans1)
	}
	_, ans2, err := eng.Answer(ctx, "How many annual leave days?", opts)
	if err != nil || ans2 == nil {
		t.Fatalf("second Answer: %v %+v", err, ans2)
	}
	if normalAnswerCalls.Load() != 1 {
		t.Fatalf("answer calls = %d, want 1 (cached)", normalAnswerCalls.Load())
	}

	// Streaming a new query calls the streaming endpoint and populates cache.
	res, err := eng.Retrieve(ctx, "annual leave roll over", opts)
	if err != nil {
		t.Fatal(err)
	}
	var deltas []string
	streamAns, err := eng.StreamAnswer(ctx, DefaultProjectID, "annual leave roll over", res, func(d string) error {
		deltas = append(deltas, d)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if streamAns.Answer != "Streamed answer [1]." || strings.Join(deltas, "") != streamAns.Answer {
		t.Fatalf("stream answer = %+v deltas = %v", streamAns, deltas)
	}
	if streamCalls.Load() != 1 {
		t.Fatalf("stream calls = %d, want 1", streamCalls.Load())
	}
	// Cached streamed query answered by non-streaming endpoint avoids LLM call.
	_, cached, err := eng.Answer(ctx, "annual leave roll over", opts)
	if err != nil || cached == nil || cached.Answer != "Streamed answer [1]." {
		t.Fatalf("cached streamed answer = %+v err=%v", cached, err)
	}
	if normalAnswerCalls.Load() != 1 {
		t.Fatalf("normal answer calls after cache hit = %d, want 1", normalAnswerCalls.Load())
	}

	// Ingest invalidates cached answers.
	if _, err := eng.IngestText(ctx, financeNote, IngestOptions{Name: "finance.txt", Strategy: "R"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.Answer(ctx, "How many annual leave days?", opts); err != nil {
		t.Fatal(err)
	}
	if normalAnswerCalls.Load() != 2 {
		t.Fatalf("answer calls after mutation = %d, want 2", normalAnswerCalls.Load())
	}
}

func TestMultimodalAnalyzerPaths(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var req llmWireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
		}
		var user string
		isVision := false
		for _, m := range req.Messages {
			if m.Role == "user" {
				user = messageText(m.Content)
				var parts []map[string]any
				if json.Unmarshal(m.Content, &parts) == nil {
					for _, p := range parts {
						if p["type"] == "image_url" {
							isVision = true
						}
					}
				}
			}
		}
		_ = user
		switch {
		case isVision:
			writeChatJSON(w, `{"name":"Org chart","type":"diagram","description":"Reporting structure"}`)
		case strings.Contains(user, "Equation"):
			writeChatJSON(w, `{"name":"ROI formula","description":"Return on investment","equation":"ROI=(G-C)/C"}`)
		default:
			writeChatJSON(w, `{"name":"Sales by region","description":"Revenue table by region"}`)
		}
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.LLM.Enabled = true
	cfg.LLM.BaseURL = srv.URL
	cfg.LLM.Model = "vlm-model"
	cfg.LLM.APIKey = "test-key"
	cfg.LLM.TimeoutSeconds = 5
	analyzer := newMultimodalAnalyzer(llm.New(cfg.toLLMConfigForRole("vlm")))
	if analyzer == nil {
		t.Fatal("expected multimodal analyzer")
	}
	ctx := context.Background()
	tableRes, err := analyzer.Analyze(ctx, chunking.MultimodalAnalyzeInput{
		DocID: "d", FilePath: "doc.pdf", Kind: "table", ID: "tb-1",
		Content: `[["Region","Revenue"],["East","100"]]`, Caption: "Sales", Headings: []string{"Finance"},
	})
	if err != nil || tableRes.Status != "success" || tableRes.Name != "Sales by region" {
		t.Fatalf("table result = %+v err=%v", tableRes, err)
	}
	eqRes, err := analyzer.Analyze(ctx, chunking.MultimodalAnalyzeInput{
		DocID: "d", FilePath: "doc.pdf", Kind: "equation", ID: "eq-1", Content: `ROI = \frac{G-C}{C}`,
	})
	if err != nil || eqRes.Status != "success" || eqRes.Equation == "" {
		t.Fatalf("equation result = %+v err=%v", eqRes, err)
	}
	imgPath := filepath.Join(t.TempDir(), "chart.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, 0o600); err != nil {
		t.Fatal(err)
	}
	imgRes, err := analyzer.Analyze(ctx, chunking.MultimodalAnalyzeInput{
		DocID: "d", FilePath: "doc.pdf", Kind: "drawing", ID: "dr-1",
		ImagePath: imgPath, MimeType: "image/png", Caption: "Org chart",
	})
	if err != nil || imgRes.Status != "success" || imgRes.Type != "diagram" {
		t.Fatalf("drawing result = %+v err=%v", imgRes, err)
	}
	missing, err := analyzer.Analyze(ctx, chunking.MultimodalAnalyzeInput{
		DocID: "d", FilePath: "doc.pdf", Kind: "drawing", ID: "dr-2", ImagePath: filepath.Join(t.TempDir(), "nope.png"),
	})
	if err != nil || missing.Status != "skipped" {
		t.Fatalf("missing drawing result = %+v err=%v", missing, err)
	}
	if requests.Load() < 3 {
		t.Fatalf("requests = %d, want >= 3", requests.Load())
	}
}
