package rag

import (
	"context"
	"errors"
	"strings"
	"testing"

	"goretrieve/internal/parser"
)

func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Ingest.OutputDir = t.TempDir()
	cfg.Embedding.Provider = "local"
	cfg.Embedding.Dimension = 128
	cfg.Chunking.ChunkTokenSize = 120
	cfg.Chunking.ChunkOverlap = 20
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

func TestIngestTextChunks(t *testing.T) {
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

	chunks, err := eng.Chunks(ctx, leave.DocID)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != len(detail.Chunks) {
		t.Fatalf("chunks = %d, want %d", len(chunks), len(detail.Chunks))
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

	detail, err := eng.GetDocument(ctx, res.DocID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Chunks) != res.Chunks {
		t.Fatalf("detail chunks = %d, want %d", len(detail.Chunks), res.Chunks)
	}
	hasHeading := false
	for _, ch := range detail.Chunks {
		if ch.Heading != nil {
			hasHeading = true
			break
		}
	}
	if !hasHeading {
		t.Fatalf("expected heading provenance on sidecar chunks: %+v", detail.Chunks)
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
