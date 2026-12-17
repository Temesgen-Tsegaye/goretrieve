package rag

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	if len(res.Results) != 1 || len(res.Errors) != 0 {
		t.Fatalf("upload batch = %+v", res)
	}
	item := res.Results[0]
	if item.Status != "processed" || item.Chunks == 0 {
		t.Fatalf("upload result = %+v", item)
	}
	if item.ParseFormat != "lightrag" || item.ParseEngine != "advanced" {
		t.Fatalf("parse provenance = %q/%q", item.ParseFormat, item.ParseEngine)
	}
	if item.ChunkMethod != "paragraph_semantic" {
		t.Fatalf("chunk method = %q", item.ChunkMethod)
	}
	if item.SidecarPath == "" {
		t.Fatal("expected sidecar path")
	}

	got, err := eng.Retrieve(ctx, "itemized receipts expenses", retrieval.Options{Mode: retrieval.ModeHybrid, TopK: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hits) == 0 || got.Hits[0].DocID != item.DocID {
		t.Fatalf("retrieval = %+v, want doc %s", got.Hits, item.DocID)
	}
	if got.Hits[0].Heading == nil {
		t.Fatalf("expected heading provenance on sidecar chunk: %+v", got.Hits[0])
	}
}

func TestIngestUploadZipArchive(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeEntry := func(name, body string) {
		t.Helper()
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	const zipNotes = "Employees receive twenty days of paid annual leave each calendar year. Unused leave rolls over up to five days.\n"
	writeEntry("notes.txt", zipNotes)
	writeEntry("docs/finance.md", "# Finance\n\nExpense reports must include itemized receipts and are due within thirty days.\n")
	writeEntry("copy-of-notes.txt", zipNotes) // duplicate content: skipped
	// Nested archive should also expand.
	var inner bytes.Buffer
	izw := zip.NewWriter(&inner)
	iw, err := izw.Create("extra.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(iw, "Safety training is mandatory for all drivers each October.\n"); err != nil {
		t.Fatal(err)
	}
	if err := izw.Close(); err != nil {
		t.Fatal(err)
	}
	w, err := zw.Create("inner.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(inner.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	var events []IngestEntry
	batch, err := eng.IngestUpload(ctx, bytes.NewReader(buf.Bytes()), "bundle.zip", IngestOptions{
		OnEntry: func(entry IngestEntry) { events = append(events, entry) },
	})
	if err != nil {
		t.Fatalf("IngestUpload zip: %v", err)
	}
	eventStatuses := map[string]bool{}
	finalEvents := map[string]string{}
	for _, ev := range events {
		eventStatuses[ev.Status] = true
		if ev.Status == IngestEntryPassed || ev.Status == IngestEntryFailed || ev.Status == IngestEntrySkipped {
			finalEvents[ev.File] = ev.Status
		}
	}
	for _, status := range []string{IngestEntryProcessing, IngestEntryPassed, IngestEntrySkipped} {
		if !eventStatuses[status] {
			t.Fatalf("missing %q progress event in %+v", status, events)
		}
	}
	if finalEvents["bundle.zip!notes.txt"] != IngestEntryPassed ||
		finalEvents["bundle.zip!inner.zip!extra.txt"] != IngestEntryPassed ||
		finalEvents["bundle.zip!copy-of-notes.txt"] != IngestEntrySkipped {
		t.Fatalf("final progress events = %+v", finalEvents)
	}
	if len(batch.Results) != 3 {
		t.Fatalf("results = %d (%+v), errors=%+v skipped=%+v, want 3", len(batch.Results), batch.Results, batch.Errors, batch.Skipped)
	}
	if len(batch.Skipped) != 1 {
		t.Fatalf("skipped = %+v, want 1 duplicate", batch.Skipped)
	}
	if len(batch.Errors) != 0 {
		t.Fatalf("errors = %+v", batch.Errors)
	}
	seenIDs := map[string]bool{}
	labels := map[string]bool{}
	for _, res := range batch.Results {
		if res.DocID == "" || seenIDs[res.DocID] {
			t.Fatalf("duplicate or empty doc id in %+v", batch.Results)
		}
		seenIDs[res.DocID] = true
		labels[res.FilePath] = true
		if !strings.HasPrefix(res.FilePath, "bundle.zip!") {
			t.Fatalf("file path = %q, want bundle.zip! prefix", res.FilePath)
		}
		if res.Chunks == 0 || res.Status != "processed" {
			t.Fatalf("bad result = %+v", res)
		}
	}
	for _, want := range []string{"bundle.zip!notes.txt", "bundle.zip!docs/finance.md", "bundle.zip!inner.zip!extra.txt"} {
		if !labels[want] {
			t.Fatalf("missing result label %q in %+v", want, labels)
		}
	}

	docs, err := eng.Documents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 3 {
		t.Fatalf("documents = %d, want 3", len(docs))
	}
	got, err := eng.Retrieve(ctx, "safety training drivers October", retrieval.Options{Mode: retrieval.ModeHybrid, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hits) == 0 || !strings.HasPrefix(got.Hits[0].FilePath, "bundle.zip!inner.zip!extra.txt") {
		t.Fatalf("nested zip entry not retrievable: %+v", got.Hits)
	}

	// Re-uploading the same archive produces the same stable doc IDs.
	again, err := eng.IngestUpload(ctx, bytes.NewReader(buf.Bytes()), "bundle.zip", IngestOptions{})
	if err != nil {
		t.Fatalf("re-upload zip: %v", err)
	}
	for i, res := range again.Results {
		if res.DocID != batch.Results[i].DocID {
			t.Fatalf("doc id changed on re-upload: %q -> %q", batch.Results[i].DocID, res.DocID)
		}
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
