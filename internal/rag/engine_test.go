package rag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"goretrieve/internal/parser"
	"goretrieve/internal/retrieval"
)

func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Ingest.OutputDir = t.TempDir()
	cfg.Embedding.Provider = "local"
	cfg.Embedding.Dimension = 128
	cfg.Chunking.ChunkTokenSize = 120
	cfg.Chunking.ChunkOverlap = 20
	cfg.LLM.Enabled = false
	eng, err := New(t.Context(), cfg, parser.Default())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(eng.Close)
	return eng
}

const leavePolicy = `Company Leave Policy

Employees receive twenty days of paid annual leave each calendar year.
Unused annual leave may roll over into the next year up to five days.

Requests for annual leave must be submitted two weeks in advance and
approved by the employee's manager. Sick leave is tracked separately.
`

const financeNote = `Quarterly Finance Memo

The finance team closes the quarterly budget and reconciles every invoice.
Expense reports must include itemized receipts and are due within thirty days.
`

func TestIngestTextChunksAndRetrieval(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t)

	leave, err := eng.IngestText(ctx, leavePolicy, IngestOptions{Name: "leave.txt", Strategy: "R"})
	if err != nil {
		t.Fatalf("IngestText leave: %v", err)
	}
	if leave.Status != "processed" || leave.Chunks < 2 {
		t.Fatalf("leave result = %+v, want processed with multiple chunks", leave)
	}
	if leave.ChunkMethod != "recursive_character" {
		t.Fatalf("chunk method = %q", leave.ChunkMethod)
	}
	if leave.Tokens <= 0 {
		t.Fatal("expected token count > 0")
	}

	finance, err := eng.IngestText(ctx, financeNote, IngestOptions{Name: "finance.txt", Strategy: "F"})
	if err != nil {
		t.Fatalf("IngestText finance: %v", err)
	}
	if finance.DocID == leave.DocID {
		t.Fatal("distinct content should produce distinct document ids")
	}
	if finance.ChunkMethod != "fixed_token" {
		t.Fatalf("finance chunk method = %q", finance.ChunkMethod)
	}

	docs, err := eng.Documents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 2 {
		t.Fatalf("documents = %d, want 2", len(docs))
	}

	detail, err := eng.GetDocument(ctx, leave.DocID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.DocID != leave.DocID || len(detail.Chunks) != leave.Chunks {
		t.Fatalf("detail mismatch: %+v", detail.DocumentSummary)
	}
	for i, ch := range detail.Chunks {
		if ch.ChunkID == "" || ch.Content == "" || ch.FullDocID != leave.DocID {
			t.Fatalf("bad chunk %d: %+v", i, ch)
		}
		if i > 0 && detail.Chunks[i-1].ChunkOrderIndex > ch.ChunkOrderIndex {
			t.Fatalf("chunks not ordered at %d", i)
		}
	}

	for _, mode := range []string{retrieval.ModeKeyword, retrieval.ModeVector, retrieval.ModeHybrid} {
		res, err := eng.Retrieve(ctx, "annual leave roll over", retrieval.Options{Mode: mode, TopK: 3})
		if err != nil {
			t.Fatalf("retrieve %s: %v", mode, err)
		}
		if len(res.Hits) == 0 {
			t.Fatalf("mode %s returned no hits", mode)
		}
		if res.Hits[0].DocID != leave.DocID {
			t.Fatalf("mode %s top doc = %s, want %s", mode, res.Hits[0].DocID, leave.DocID)
		}
		if res.Context == "" {
			t.Fatalf("mode %s empty context", mode)
		}
	}

	filtered, err := eng.Retrieve(ctx, "receipts invoices budget", retrieval.Options{Mode: retrieval.ModeHybrid, TopK: 5, DocID: finance.DocID})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Hits) == 0 || filtered.Hits[0].DocID != finance.DocID {
		t.Fatalf("filtered retrieval = %+v", filtered.Hits)
	}

	// Answer generation is disabled in this engine; retrieval still works.
	res, ans, answerErr := eng.Answer(ctx, "How many annual leave days?", retrieval.Options{Mode: retrieval.ModeHybrid})
	if res == nil || len(res.Hits) == 0 {
		t.Fatalf("answer retrieval missing: %+v", res)
	}
	if ans != nil || answerErr == nil {
		t.Fatalf("expected disabled answer error, got ans=%v err=%v", ans, answerErr)
	}
}

func TestAnswerUsesADKChatClient(t *testing.T) {
	ctx := context.Background()
	var gotRequest struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotRequest); err != nil {
			t.Errorf("decode chat request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id": "chatcmpl-engine",
			"object": "chat.completion",
			"created": 1700000000,
			"model": "test-model",
			"choices": [{
				"index": 0,
				"message": {"role": "assistant", "content": "Employees receive twenty days [1]."},
				"finish_reason": "stop"
			}]
		}`)
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.Ingest.OutputDir = t.TempDir()
	cfg.Embedding.Provider = "local"
	cfg.Embedding.Dimension = 128
	cfg.Chunking.ChunkTokenSize = 120
	cfg.Chunking.ChunkOverlap = 20
	cfg.LLM.Enabled = true
	cfg.LLM.BaseURL = srv.URL
	cfg.LLM.Model = "test-model"
	cfg.LLM.APIKey = "test-key"
	cfg.LLM.TimeoutSeconds = 5
	eng, err := New(ctx, cfg, parser.Default())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(eng.Close)

	if _, err := eng.IngestText(ctx, leavePolicy, IngestOptions{Name: "leave.txt", Strategy: "R"}); err != nil {
		t.Fatalf("IngestText: %v", err)
	}
	res, ans, err := eng.Answer(ctx, "How many annual leave days?", retrieval.Options{Mode: retrieval.ModeHybrid})
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if ans == nil || ans.Answer != "Employees receive twenty days [1]." || ans.Model != "test-model" {
		t.Fatalf("answer = %+v", ans)
	}
	if res == nil || len(res.Hits) == 0 || res.Context == "" {
		t.Fatalf("retrieval result = %+v", res)
	}
	if gotRequest.Model != "test-model" || len(gotRequest.Messages) != 2 ||
		gotRequest.Messages[0].Role != "system" || gotRequest.Messages[1].Role != "user" ||
		!strings.Contains(gotRequest.Messages[1].Content, "How many annual leave days?") {
		t.Fatalf("chat request = %+v", gotRequest)
	}
}

func TestIngestUploadMarkdownWithParagraphChunking(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t)
	md := "# Employee Handbook\n\n## Leave\n\nEmployees receive twenty-five days of annual leave every year.\n\n## Expenses\n\nSubmit itemized receipts within thirty days of purchase.\n"
	res, err := eng.IngestUpload(ctx, strings.NewReader(md), "handbook.md", IngestOptions{Strategy: "P"})
	if err != nil {
		t.Fatalf("IngestUpload: %v", err)
	}
	if res.Status != "processed" || res.Chunks == 0 {
		t.Fatalf("upload result = %+v", res)
	}
	if res.ParseFormat != "lightrag" || res.ParseEngine != "advanced" {
		t.Fatalf("parse provenance = %q/%q", res.ParseFormat, res.ParseEngine)
	}
	if res.ChunkMethod != "paragraph_semantic" {
		t.Fatalf("chunk method = %q", res.ChunkMethod)
	}
	if res.SidecarPath == "" {
		t.Fatal("expected sidecar path")
	}

	got, err := eng.Retrieve(ctx, "itemized receipts expenses", retrieval.Options{Mode: retrieval.ModeHybrid, TopK: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hits) == 0 || got.Hits[0].DocID != res.DocID {
		t.Fatalf("retrieval = %+v, want doc %s", got.Hits, res.DocID)
	}
	if got.Hits[0].Heading == nil {
		t.Fatalf("expected heading provenance on sidecar chunk: %+v", got.Hits[0])
	}
}

func TestIngestValidationAndDelete(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t)

	if _, err := eng.IngestText(ctx, "hello world", IngestOptions{Strategy: "Z"}); err == nil {
		t.Fatal("expected invalid strategy error")
	}
	if _, err := eng.IngestText(ctx, "hello world", IngestOptions{ProcessOptions: "@"}); err == nil {
		t.Fatal("expected invalid process options error")
	}
	if _, err := eng.IngestText(ctx, "   ", IngestOptions{}); err == nil {
		t.Fatal("expected empty content error")
	}
	zero := 0
	if _, err := eng.IngestText(ctx, "hello world", IngestOptions{ChunkTokenSize: &zero}); err == nil {
		t.Fatal("expected invalid chunk token size error")
	}

	res, err := eng.IngestText(ctx, leavePolicy, IngestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.GetDocument(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if err := eng.DeleteDocument(ctx, res.DocID); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.GetDocument(ctx, res.DocID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if err := eng.DeleteDocument(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting missing doc, got %v", err)
	}
	got, err := eng.Retrieve(ctx, "annual leave", retrieval.Options{Mode: retrieval.ModeHybrid})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hits) != 0 {
		t.Fatalf("deleted document still retrievable: %+v", got.Hits)
	}
	st, err := eng.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Documents != 0 || st.Chunks != 0 {
		t.Fatalf("stats after delete = %+v", st)
	}
}

func TestResolveIngestOptionsDefaults(t *testing.T) {
	eng := newTestEngine(t)
	proc, opts, err := eng.ResolveIngestOptions(IngestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if proc != "R" {
		t.Fatalf("process options = %q, want R", proc)
	}
	if opts["chunk_token_size"] != 120 || opts["chunk_overlap_token_size"] != 20 {
		t.Fatalf("chunk options = %v", opts)
	}

	proc, _, err = eng.ResolveIngestOptions(IngestOptions{Strategy: "F", ProcessOptions: "itF"})
	if err != nil {
		t.Fatal(err)
	}
	if proc != "itF" {
		t.Fatalf("explicit selector should not be duplicated: %q", proc)
	}
}
