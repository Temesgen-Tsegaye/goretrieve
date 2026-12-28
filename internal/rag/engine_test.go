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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goretrieve/internal/chunking"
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
	if leave.Chunks < 2 {
		t.Fatalf("leave result = %+v, want multiple chunks", leave)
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
	if item.Chunks == 0 {
		t.Fatalf("upload result = %+v", item)
	}
	if item.ParseFormat != "lightrag" || item.ParseEngine != "internal" {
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

func TestChunkParsedDocumentsTracksChunkFailurePhase(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, entry := range []struct{ name, body string }{
		{"good.txt", "Safety training is mandatory for drivers each October."},
		{"broken.txt", "Deliveries require a signed packing list for every shipment."},
	} {
		w, err := zw.Create(entry.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "bundle.zip")
	if err := os.WriteFile(src, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	parsed, err := eng.ParseFile(ctx, src, "bundle.zip", IngestOptions{})
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if len(parsed.Documents) != 2 {
		t.Fatalf("parsed documents = %+v, want 2", parsed.Documents)
	}
	// Corrupt one sidecar so chunking fails for exactly one file while the
	// other file is still indexed.
	for _, doc := range parsed.Documents {
		if doc.File == "bundle.zip!broken.txt" {
			if err := os.WriteFile(doc.BlocksPath, []byte("not-json\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	var events []IngestEntry
	chunked, err := eng.ChunkParsedDocuments(ctx, parsed.Documents, IngestOptions{
		Strategy: "R",
		OnEntry:  func(entry IngestEntry) { events = append(events, entry) },
	})
	if err != nil {
		t.Fatalf("ChunkParsedDocuments: %v", err)
	}
	if len(chunked.Results) != 1 || chunked.Results[0].FilePath != "bundle.zip!good.txt" {
		t.Fatalf("results = %+v, want only good.txt", chunked.Results)
	}
	if len(chunked.Errors) != 1 || chunked.Errors[0].File != "bundle.zip!broken.txt" || chunked.Errors[0].Phase != IngestPhaseChunk {
		t.Fatalf("errors = %+v, want chunk-phase failure for broken.txt", chunked.Errors)
	}
	sawChunkFailure := false
	for _, ev := range events {
		if ev.File == "bundle.zip!broken.txt" && ev.Status == IngestEntryFailed {
			sawChunkFailure = true
			if ev.FailedPhase != IngestPhaseChunk {
				t.Fatalf("failed event = %+v, want failed_phase chunk", ev)
			}
		}
	}
	if !sawChunkFailure {
		t.Fatalf("events = %+v, want failed chunk event", events)
	}
	docs, err := eng.Documents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 2 {
		t.Fatalf("stored documents = %+v, want good and failed records", docs)
	}
	for _, doc := range docs {
		raw, ok, err := eng.kv.Get(ctx, chunking.NSDocStatus, doc.DocID)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Fatalf("doc_status missing for %s", doc.DocID)
		}
		var rec chunking.DocStatusRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		switch doc.FilePath {
		case "bundle.zip!good.txt":
			if doc.ChunksCount == 0 || rec.Status != chunking.StatusProcessed {
				t.Fatalf("good document = %+v status=%+v, want chunked/processed", doc, rec)
			}
		case "bundle.zip!broken.txt":
			if doc.ChunksCount != 0 || rec.Status != chunking.StatusFailed {
				t.Fatalf("broken document = %+v status=%+v, want failed with no chunks", doc, rec)
			}
		default:
			t.Fatalf("unexpected document = %+v", doc)
		}
	}
}

func TestRecountIngestBatchSeparatesParseAndChunkFailures(t *testing.T) {
	batch := &IngestBatch{}
	entries := []IngestEntry{
		{File: "passed.txt", Status: IngestEntryPassed, Chunks: 2},
		{File: "parse-failed.txt", Status: IngestEntryFailed, FailedPhase: IngestPhaseParse},
		{File: "chunk-failed.txt", Status: IngestEntryFailed, FailedPhase: IngestPhaseChunk},
		{File: "duplicate.txt", Status: IngestEntrySkipped},
	}
	RecountIngestBatch(batch, entries)
	if batch.TotalEntries != 4 || batch.ParsedEntries != 2 || batch.ChunkedEntries != 1 ||
		batch.FailedEntries != 2 || batch.ParseFailedEntries != 1 || batch.ChunkFailedEntries != 1 ||
		batch.SkippedEntries != 1 {
		t.Fatalf("counts = %+v", batch)
	}
}

func TestProcessDocumentSafelyRecoversPanic(t *testing.T) {
	res, err := processDocumentSafely(context.Background(), nil, chunking.DocumentInput{DocID: "doc_panic"}, "bundle.zip!bad.txt")
	if err == nil {
		t.Fatal("expected panic to be converted to an error")
	}
	if res != nil {
		t.Fatalf("result = %+v, want nil", res)
	}
	if !strings.Contains(err.Error(), "internal panic while chunking bundle.zip!bad.txt") {
		t.Fatalf("error = %q, want file label", err)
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
		if res.Chunks == 0 {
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

func TestParseAndChunkAreSeparateSteps(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t)
	src := filepath.Join(t.TempDir(), "leave.txt")
	if err := os.WriteFile(src, []byte(leavePolicy), 0o600); err != nil {
		t.Fatal(err)
	}

	var parseEvents []IngestEntry
	parsed, err := eng.ParseFile(ctx, src, "leave.txt", IngestOptions{
		OnEntry: func(entry IngestEntry) { parseEvents = append(parseEvents, entry) },
	})
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if len(parsed.Documents) != 1 || len(parsed.Errors) != 0 || len(parsed.Skipped) != 0 {
		t.Fatalf("parse batch = %+v", parsed)
	}
	doc := parsed.Documents[0]
	if doc.DocID == "" || doc.BlocksPath == "" {
		t.Fatalf("parsed document = %+v", doc)
	}
	if _, err := os.Stat(doc.BlocksPath); err != nil {
		t.Fatalf("parse sidecar blocks missing: %v", err)
	}
	sawParsed := false
	for _, ev := range parseEvents {
		if ev.Status == IngestEntryPassed {
			t.Fatalf("parse step should not emit indexed/passed events: %+v", ev)
		}
		if ev.Status == IngestEntryParsed {
			sawParsed = true
			if ev.DocID != doc.DocID {
				t.Fatalf("parsed event = %+v, want doc id %s", ev, doc.DocID)
			}
		}
	}
	if !sawParsed {
		t.Fatalf("parse events = %+v, want parsed event", parseEvents)
	}
	docs, err := eng.Documents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 0 {
		t.Fatalf("documents after parse only = %d, want 0 before chunking", len(docs))
	}

	var chunkEvents []IngestEntry
	chunked, err := eng.ChunkParsedDocuments(ctx, parsed.Documents, IngestOptions{
		Strategy: "P",
		OnEntry:  func(entry IngestEntry) { chunkEvents = append(chunkEvents, entry) },
	})
	if err != nil {
		t.Fatalf("ChunkParsedDocuments: %v", err)
	}
	if len(chunked.Results) != 1 || len(chunked.Errors) != 0 {
		t.Fatalf("chunk batch = %+v", chunked)
	}
	item := chunked.Results[0]
	if item.DocID != doc.DocID || item.Chunks == 0 || item.Tokens == 0 {
		t.Fatalf("chunk result = %+v", item)
	}
	sawProcessing, sawPassed := false, false
	for _, ev := range chunkEvents {
		if ev.Status == IngestEntryProcessing {
			sawProcessing = true
		}
		if ev.Status == IngestEntryPassed {
			sawPassed = true
		}
	}
	if !sawProcessing || !sawPassed {
		t.Fatalf("chunk events = %+v, want processing and passed", chunkEvents)
	}
	docs, err = eng.Documents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].DocID != doc.DocID {
		t.Fatalf("documents after chunk = %+v", docs)
	}
	got, err := eng.Retrieve(ctx, "annual leave roll over", retrieval.Options{Mode: retrieval.ModeHybrid, TopK: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hits) == 0 || got.Hits[0].DocID != doc.DocID {
		t.Fatalf("retrieval after chunk = %+v", got.Hits)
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

func TestParserRoutingPersistenceAndReset(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t)

	rc, engines, err := eng.ParserRouting(ctx)
	if err != nil {
		t.Fatalf("ParserRouting: %v", err)
	}
	if rc.Default != "internal" || len(rc.Routing) == 0 || rc.Fallback.Enabled {
		t.Fatalf("initial routing = %+v", rc)
	}
	if len(engines) != 2 {
		t.Fatalf("engines = %+v, want 3", engines)
	}
	for _, info := range engines {
		if info.Name == "docling" && info.Available {
			t.Fatalf("docling should be unavailable without endpoint: %+v", info)
		}
	}

	next := parser.RoutingConfig{
		Default:  "internal",
		Routing:  map[string]string{".pdf": "internal", "TXT": "internal"},
		Rules:    []string{"doc*:internal", "xls:internal"},
		Fallback: parser.FallbackConfig{Enabled: true},
	}
	updated, err := eng.UpdateParserRouting(ctx, next)
	if err != nil {
		t.Fatalf("UpdateParserRouting: %v", err)
	}
	if updated.Default != "internal" || updated.Routing[".txt"] != "internal" ||
		updated.Routing[".pdf"] != "internal" || !updated.Fallback.Enabled || len(updated.Rules) != 2 {
		t.Fatalf("updated routing = %+v", updated)
	}
	got, _, err := eng.ParserRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Default != "internal" || !got.Fallback.Enabled || got.Routing[".txt"] != "internal" {
		t.Fatalf("active routing = %+v", got)
	}
	stored, ok, err := LoadParserRouting(ctx, eng.kv)
	if err != nil || !ok || stored.Default != "internal" || !stored.Fallback.Enabled {
		t.Fatalf("stored routing = %+v ok=%v err=%v", stored, ok, err)
	}

	if _, err := eng.UpdateParserRouting(ctx, parser.RoutingConfig{
		Default: "internal",
		Routing: map[string]string{".txt": "bogus"},
	}); err == nil {
		t.Fatal("expected validation error for unknown engine")
	}
	got, _, _ = eng.ParserRouting(ctx)
	if got.Routing[".txt"] != "internal" || got.Default != "internal" {
		t.Fatalf("invalid update changed active routing: %+v", got)
	}

	reset, err := eng.ResetParserRouting(ctx)
	if err != nil {
		t.Fatalf("ResetParserRouting: %v", err)
	}
	if reset.Default != "internal" || reset.Fallback.Enabled || reset.Routing[".pdf"] != "docling" {
		t.Fatalf("reset routing = %+v", reset)
	}
	if _, ok, err := LoadParserRouting(ctx, eng.kv); err != nil || ok {
		t.Fatalf("stored routing after reset ok=%v err=%v", ok, err)
	}
}

func TestProjectIsolationLifecycleAndRouting(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t)

	projects, err := eng.ListProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 1 || projects[0].ID != DefaultProjectID {
		t.Fatalf("initial projects = %+v, want default only", projects)
	}
	if _, err := eng.CreateProject(ctx, CreateProjectInput{Name: "Finance Reports", ID: "bad id!"}); err == nil {
		t.Fatal("expected invalid project id error")
	}
	finance, err := eng.CreateProject(ctx, CreateProjectInput{ID: "finance", Name: "Finance", Description: "Quarterly reports"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if finance.ID != "finance" || finance.Name != "Finance" {
		t.Fatalf("finance project = %+v", finance)
	}
	if _, err := eng.CreateProject(ctx, CreateProjectInput{ID: "finance", Name: "Again"}); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("duplicate project err = %v, want ErrProjectExists", err)
	}
	auto, err := eng.CreateProject(ctx, CreateProjectInput{Name: "HR Handbook"})
	if err != nil || auto.ID != "hr-handbook" {
		t.Fatalf("slug project = %+v, err = %v", auto, err)
	}

	// Same content in two projects yields the same doc id but isolated data.
	leave, err := eng.IngestText(ctx, leavePolicy, IngestOptions{Name: "leave.txt", Strategy: "R"})
	if err != nil {
		t.Fatal(err)
	}
	financeDoc, err := eng.IngestText(ctx, leavePolicy, IngestOptions{Name: "finance-leave.txt", Strategy: "R", ProjectID: "finance"})
	if err != nil {
		t.Fatal(err)
	}
	if leave.ProjectID != DefaultProjectID || financeDoc.ProjectID != "finance" || leave.DocID != financeDoc.DocID {
		t.Fatalf("project ingest results = default:%+v finance:%+v", leave, financeDoc)
	}
	if _, err := eng.IngestText(ctx, financeNote, IngestOptions{Name: "budget.txt", Strategy: "R", ProjectID: "finance"}); err != nil {
		t.Fatal(err)
	}

	defaultDocs, err := eng.Documents(ctx)
	if err != nil || len(defaultDocs) != 1 || defaultDocs[0].ProjectID != DefaultProjectID || defaultDocs[0].FilePath != "leave.txt" {
		t.Fatalf("default docs = %+v, err=%v", defaultDocs, err)
	}
	financeDocs, err := eng.Documents(ctx, "finance")
	if err != nil || len(financeDocs) != 2 {
		t.Fatalf("finance docs = %+v, err=%v", financeDocs, err)
	}
	for _, d := range financeDocs {
		if d.ProjectID != "finance" {
			t.Fatalf("finance doc project = %q", d.ProjectID)
		}
	}

	// Keyword search in default only sees default content.
	got, err := eng.Retrieve(ctx, "finance budget invoices receipts", retrieval.Options{Mode: retrieval.ModeKeyword, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hits) != 0 {
		t.Fatalf("default project leaked finance hits: %+v", got.Hits)
	}
	got, err = eng.Retrieve(ctx, "finance budget invoices receipts", retrieval.Options{Mode: retrieval.ModeKeyword, TopK: 5, ProjectID: "finance"})
	if err != nil || len(got.Hits) == 0 || got.Hits[0].FilePath != "budget.txt" {
		t.Fatalf("finance retrieve = %+v, err=%v", got, err)
	}
	if _, err := eng.Retrieve(ctx, "leave", retrieval.Options{ProjectID: "missing"}); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("missing project retrieve err = %v, want ErrProjectNotFound", err)
	}

	// Deleting the same doc id in finance must not delete the default copy.
	if err := eng.DeleteDocument(ctx, financeDoc.DocID, "finance"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.GetDocument(ctx, financeDoc.DocID, "finance"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("finance doc after delete err = %v, want ErrNotFound", err)
	}
	if detail, err := eng.GetDocument(ctx, leave.DocID); err != nil || len(detail.Chunks) == 0 {
		t.Fatalf("default doc lost after finance delete: detail=%+v err=%v", detail, err)
	}

	// Per-project parser routing and fallback are isolated.
	defaultRouting, _, err := eng.ParserRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	updatedRouting, err := eng.UpdateParserRouting(ctx, parser.RoutingConfig{
		Default:  "internal",
		Routing:  map[string]string{".md": "internal"},
		Rules:    []string{"doc*:internal"},
		Fallback: parser.FallbackConfig{Enabled: true},
	}, "finance")
	if err != nil {
		t.Fatalf("UpdateParserRouting finance: %v", err)
	}
	if updatedRouting.Default != "internal" || !updatedRouting.Fallback.Enabled {
		t.Fatalf("updated finance routing = %+v", updatedRouting)
	}
	gotFinanceRouting, _, err := eng.ParserRouting(ctx, "finance")
	if err != nil || gotFinanceRouting.Default != "internal" || gotFinanceRouting.Routing[".md"] != "internal" || len(gotFinanceRouting.Rules) != 1 {
		t.Fatalf("finance routing = %+v, err=%v", gotFinanceRouting, err)
	}
	gotDefaultRouting, _, err := eng.ParserRouting(ctx, "default")
	if err != nil || gotDefaultRouting.Default != defaultRouting.Default || gotDefaultRouting.Fallback.Enabled != defaultRouting.Fallback.Enabled {
		t.Fatalf("default routing changed by finance update: %+v vs %+v", gotDefaultRouting, defaultRouting)
	}

	// Parsed output is stored under <output>/<project>/<doc_id>/.
	src := filepath.Join(t.TempDir(), "route.md")
	if err := os.WriteFile(src, []byte("# Title\n\nBody"), 0o600); err != nil {
		t.Fatal(err)
	}
	parsed, err := eng.ParseFile(ctx, src, "route.md", IngestOptions{ProjectID: "finance"})
	if err != nil || len(parsed.Documents) != 1 {
		t.Fatalf("ParseFile finance = %+v, err=%v", parsed, err)
	}
	if parsed.Documents[0].ProjectID != "finance" || parsed.Documents[0].Parser != "internal" ||
		!strings.Contains(filepath.ToSlash(parsed.Documents[0].BlocksPath), "/finance/") {
		t.Fatalf("parsed project doc = %+v, want internal parser and /finance/ path", parsed.Documents[0])
	}
	if _, err := eng.ChunkParsedDocuments(ctx, parsed.Documents, IngestOptions{ProjectID: "finance", Strategy: "P"}); err != nil {
		t.Fatalf("ChunkParsedDocuments finance: %v", err)
	}
	parsedDefault, err := eng.ParseFile(ctx, src, "route.md", IngestOptions{})
	if err != nil || len(parsedDefault.Documents) != 1 || parsedDefault.Documents[0].Parser != "internal" {
		t.Fatalf("ParseFile default = %+v, err=%v, want internal parser", parsedDefault, err)
	}

	// Project update and deletion.
	newName := "Finance & Accounting"
	updated, err := eng.UpdateProject(ctx, "finance", UpdateProjectInput{Name: &newName})
	if err != nil || updated.Name != newName {
		t.Fatalf("UpdateProject = %+v, err=%v", updated, err)
	}
	if err := eng.DeleteProject(ctx, DefaultProjectID); !errors.Is(err, ErrProjectInvalid) {
		t.Fatalf("delete default err = %v, want ErrProjectInvalid", err)
	}
	if err := eng.DeleteProject(ctx, "finance"); err != nil {
		t.Fatalf("DeleteProject finance: %v", err)
	}
	if _, err := eng.GetProject(ctx, "finance"); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("GetProject after delete err = %v", err)
	}
	if _, err := eng.Documents(ctx, "finance"); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("Documents after delete err = %v", err)
	}
	if detail, err := eng.GetDocument(ctx, leave.DocID); err != nil || len(detail.Chunks) == 0 {
		t.Fatalf("default doc affected by project delete: detail=%+v err=%v", detail, err)
	}
	if _, err := eng.GetProject(ctx, "hr-handbook"); err != nil {
		t.Fatalf("other project lost: %v", err)
	}
	if _, err := os.Stat(filepath.Join(eng.outputDir, "finance")); !os.IsNotExist(err) {
		t.Fatalf("finance output dir should be removed, stat err = %v", err)
	}
}
