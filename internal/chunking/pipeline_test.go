package chunking

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestPipeline(t *testing.T) (*Pipeline, *MemoryKVStore, *MemoryVectorStore, *FakeEmbedder) {
	t.Helper()
	kv := NewMemoryKVStore()
	vec := NewMemoryVectorStore()
	emb := &FakeEmbedder{Dim: 8, Model: "fake-8"}
	p, err := NewPipeline(PipelineConfig{
		KV:        kv,
		Vector:    vec,
		Embedder:  emb,
		Tokenizer: RuneTokenizer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p, kv, vec, emb
}

func readDocStatus(t *testing.T, kv KVStore, docID string) DocStatusRecord {
	t.Helper()
	data, ok, err := kv.Get(context.Background(), NSDocStatus, docID)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("doc_status record missing for %s", docID)
	}
	var stored DocStatusRecord
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestPipelineProcessDocument(t *testing.T) {
	dir := t.TempDir()
	blocks := []Block{
		{Type: "content", BlockID: "b1", Content: "# Intro\nAlpha beta gamma delta.", Heading: "Intro", Level: 1},
		{Type: "content", BlockID: "b2", Content: "Second paragraph under intro.", Heading: "Intro", Level: 1},
	}
	blocksPath := writeSidecar(t, dir, "doc", blocks, nil, nil, nil)
	p, kv, vec, emb := newTestPipeline(t)

	res, err := p.ProcessDocument(context.Background(), DocumentInput{
		DocID:          "doc1",
		FilePath:       "doc.md",
		BlocksPath:     blocksPath,
		ParseFormat:    ParseFormatLightRAG,
		ParseEngine:    "native",
		ProcessOptions: "P",
		ChunkOptions: map[string]any{
			"paragraph_semantic": map[string]any{"chunk_token_size": 200},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ChunkMethod != ChunkMethodParagraphSemantic {
		t.Fatalf("method = %s", res.ChunkMethod)
	}
	if len(res.Chunks) == 0 {
		t.Fatal("no chunks produced")
	}

	// full_docs and doc_status persisted.
	if _, ok, _ := kv.Get(context.Background(), NSFullDocs, "doc1"); !ok {
		t.Fatal("full_docs record missing")
	}
	stored := readDocStatus(t, kv, "doc1")
	if stored.Status != StatusProcessed || stored.ChunksCount != len(res.Chunks) {
		t.Fatalf("stored status = %+v", stored)
	}
	if stored.Metadata["chunk_method"] != ChunkMethodParagraphSemantic {
		t.Fatalf("metadata = %v", stored.Metadata)
	}
	if stored.Metadata["parse_engine"] != "native" {
		t.Fatalf("parse_engine metadata = %v", stored.Metadata["parse_engine"])
	}

	// text_chunks persisted with matching vectors.
	texts, _ := kv.List(context.Background(), NSTextChunks, "")
	if len(texts) != len(res.Chunks) {
		t.Fatalf("text_chunks len = %d want %d", len(texts), len(res.Chunks))
	}
	vecAll := vec.All(NSChunksVDB)
	if len(vecAll) != len(res.Chunks) {
		t.Fatalf("chunks_vdb len = %d want %d", len(vecAll), len(res.Chunks))
	}
	for i, key := range sortedChunkKeys(res.Chunks) {
		if i >= len(stored.ChunksList) || stored.ChunksList[i] != key {
			t.Fatalf("chunks_list mismatch at %d: %v vs %s", i, stored.ChunksList, key)
		}
		if _, ok := texts[key]; !ok {
			t.Fatalf("text chunk %s missing", key)
		}
		rec, ok := vecAll[key]
		if !ok {
			t.Fatalf("vector %s missing", key)
		}
		if len(rec.Vector) != emb.Dimension() {
			t.Fatalf("vector dim = %d", len(rec.Vector))
		}
		if rec.Metadata["full_doc_id"] != "doc1" {
			t.Fatalf("vector metadata = %v", rec.Metadata)
		}
	}

	// Similarity search finds the chunk.
	firstKey := stored.ChunksList[0]
	queryVec, err := emb.Embed(context.Background(), []string{res.Chunks[firstKey].Content})
	if err != nil {
		t.Fatal(err)
	}
	hits, err := vec.Query(context.Background(), NSChunksVDB, queryVec[0], 1, VectorFilter{"full_doc_id": "doc1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ID != firstKey {
		t.Fatalf("unexpected hits: %+v", hits)
	}

	// ProcessStoredDocument reprocesses the stored row (purge + rebuild).
	res2, err := p.ProcessStoredDocument(context.Background(), "doc1")
	if err != nil {
		t.Fatal(err)
	}
	if readDocStatus(t, kv, "doc1").Status != StatusProcessed || len(res2.Chunks) != len(res.Chunks) {
		t.Fatalf("reprocess result: %+v", res2.Chunks)
	}
}

func TestPipelineRawContentAndResumePurge(t *testing.T) {
	p, kv, vec, _ := newTestPipeline(t)
	ctx := context.Background()

	res1, err := p.ProcessDocument(ctx, DocumentInput{
		DocID:          "doc1",
		FilePath:       "a.txt",
		ParseFormat:    ParseFormatRaw,
		Content:        "abcdefghijkl",
		ProcessOptions: "F",
		ChunkOptions: map[string]any{
			"chunk_token_size":         4,
			"chunk_overlap_token_size": 0,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res1.Chunks) != 3 {
		t.Fatalf("got %d chunks", len(res1.Chunks))
	}
	oldKeys := append([]string(nil), readDocStatus(t, kv, "doc1").ChunksList...)

	// Reprocess same doc with shorter content: old chunks must be purged.
	res2, err := p.ProcessDocument(ctx, DocumentInput{
		DocID:          "doc1",
		FilePath:       "a.txt",
		ParseFormat:    ParseFormatRaw,
		Content:        "xy",
		ProcessOptions: "F",
		ChunkOptions: map[string]any{
			"chunk_token_size":         4,
			"chunk_overlap_token_size": 0,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Chunks) != 1 {
		t.Fatalf("got %d chunks after reprocess", len(res2.Chunks))
	}
	texts, _ := kv.List(ctx, NSTextChunks, "")
	if len(texts) != 1 {
		t.Fatalf("old chunks not purged: %v", texts)
	}
	vecAll := vec.All(NSChunksVDB)
	if len(vecAll) != 1 {
		t.Fatalf("old vectors not purged: %v", vecAll)
	}
	newStatus := readDocStatus(t, kv, "doc1")
	for _, k := range oldKeys {
		if k == newStatus.ChunksList[0] {
			continue
		}
		if _, ok := texts[k]; ok {
			t.Errorf("old chunk %s still present", k)
		}
		if _, ok := vecAll[k]; ok {
			t.Errorf("old vector %s still present", k)
		}
	}
}

func TestPipelineFailureMarksFailed(t *testing.T) {
	dir := t.TempDir()
	badPath := filepath.Join(dir, "bad.blocks.jsonl")
	if err := os.WriteFile(badPath, []byte(`{"type":"meta"}`+"\n"+`{not json`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, kv, vec, _ := newTestPipeline(t)
	_, err := p.ProcessDocument(context.Background(), DocumentInput{
		DocID:          "doc1",
		FilePath:       "bad.docx",
		BlocksPath:     badPath,
		ParseFormat:    ParseFormatLightRAG,
		ProcessOptions: "P",
	})
	if err == nil {
		t.Fatal("expected error")
	}
	data, ok, _ := kv.Get(context.Background(), NSDocStatus, "doc1")
	if !ok {
		t.Fatal("failed doc_status missing")
	}
	var st DocStatusRecord
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	if st.Status != StatusFailed {
		t.Fatalf("status = %s", st.Status)
	}
	if st.Metadata["error_stage"] != "chunking" {
		t.Fatalf("error_stage = %v", st.Metadata["error_stage"])
	}
	if len(vec.All(NSChunksVDB)) != 0 {
		t.Fatal("failed pipeline wrote chunks")
	}
}

func TestPipelineValidationAndVectorChunking(t *testing.T) {
	if _, err := NewPipeline(PipelineConfig{}); err == nil {
		t.Fatal("expected validation error")
	}
	p, kv, _, _ := newTestPipeline(t)
	res, err := p.ProcessDocument(context.Background(), DocumentInput{
		DocID:          "docv",
		FilePath:       "v.txt",
		ParseFormat:    ParseFormatRaw,
		Content:        "Dogs bark loudly. Dogs chase balls! Quantum theory is strange? Quantum fields are stranger.",
		ProcessOptions: "V",
		ChunkOptions: map[string]any{
			"chunk_token_size": 60,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ChunkMethod != ChunkMethodSemanticVector || len(res.Chunks) == 0 {
		t.Fatalf("unexpected result: method=%s chunks=%d", res.ChunkMethod, len(res.Chunks))
	}
	if _, ok, _ := kv.Get(context.Background(), NSFullDocs, "docv"); !ok {
		t.Fatal("full_docs missing")
	}

	// Parse options containing ! (skip KG) are accepted by the chunking phase.
	_, err = p.ProcessDocument(context.Background(), DocumentInput{
		DocID:          "docskip",
		FilePath:       "s.txt",
		ParseFormat:    ParseFormatRaw,
		Content:        "hello world",
		ProcessOptions: "R!",
		ChunkOptions: map[string]any{
			"chunk_token_size": 20,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if readDocStatus(t, kv, "docskip").Status != StatusProcessed {
		t.Fatalf("status = %s", readDocStatus(t, kv, "docskip").Status)
	}
}

func TestPipelineMultimodalEndToEnd(t *testing.T) {
	dir := t.TempDir()
	blocks := []Block{{Type: "content", BlockID: "b1", Content: "A document with a table.", Heading: "Sec", Level: 1}}
	tables := map[string]map[string]any{
		"tb-12345678-0001": {
			"id":      "tb-12345678-0001",
			"heading": "Sec",
			"llm_analyze_result": map[string]any{
				"status":      "success",
				"name":        "Sales table",
				"description": "Sales by region",
			},
		},
	}
	blocksPath := writeSidecar(t, dir, "doc", blocks, tables, nil, nil)
	p, kv, vec, _ := newTestPipeline(t)
	res, err := p.ProcessDocument(context.Background(), DocumentInput{
		DocID:          "docmm",
		FilePath:       "doc.docx",
		BlocksPath:     blocksPath,
		ParseFormat:    ParseFormatLightRAG,
		ProcessOptions: "tP",
		ChunkOptions: map[string]any{
			"paragraph_semantic": map[string]any{"chunk_token_size": 200},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.MMChunks != 1 {
		t.Fatalf("mm chunks = %d, want 1", res.MMChunks)
	}
	foundMM := false
	for k, ch := range res.Chunks {
		if strings.HasPrefix(k, "docmm-mm-table-") {
			foundMM = true
			if ch.Sidecar == nil || ch.Sidecar.Type != "table" {
				t.Fatalf("mm sidecar = %+v", ch.Sidecar)
			}
			if !strings.Contains(ch.Content, "[Table Name]Sales table") {
				t.Fatalf("mm content = %q", ch.Content)
			}
		}
	}
	if !foundMM {
		t.Fatalf("mm chunk not found: %v", res.Chunks)
	}
	if got := len(vec.All(NSChunksVDB)); got != len(res.Chunks) {
		t.Fatalf("vectors = %d chunks = %d", got, len(res.Chunks))
	}
	statusData, _, _ := kv.Get(context.Background(), NSDocStatus, "docmm")
	var st DocStatusRecord
	if err := json.Unmarshal(statusData, &st); err != nil {
		t.Fatal(err)
	}
	if st.Metadata["mm_chunks"] != float64(1) && st.Metadata["mm_chunks"] != 1 {
		t.Fatalf("mm_chunks metadata = %#v", st.Metadata["mm_chunks"])
	}
}

func TestEmbedderErrorPropagates(t *testing.T) {
	kv := NewMemoryKVStore()
	vec := NewMemoryVectorStore()
	p, err := NewPipeline(PipelineConfig{
		KV:       kv,
		Vector:   vec,
		Embedder: &FakeEmbedder{Dim: 4, FailWith: errors.New("embed down")},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.ProcessDocument(context.Background(), DocumentInput{
		DocID: "d", FilePath: "a.txt", ParseFormat: ParseFormatRaw,
		Content: "hello", ProcessOptions: "F",
	})
	if err == nil || !strings.Contains(err.Error(), "embed down") {
		t.Fatalf("expected embed error, got %v", err)
	}
	data, ok, _ := kv.Get(context.Background(), NSDocStatus, "d")
	if !ok {
		t.Fatal("status missing")
	}
	var st DocStatusRecord
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	if st.Status != StatusFailed || st.Metadata["error_stage"] != "embedding" {
		t.Fatalf("status = %+v", st)
	}
}
