package retrieval

import (
	"context"
	"encoding/json"
	"testing"

	"goretrieve/internal/chunking"
	"goretrieve/internal/embedding"
)

type testDoc struct {
	id, docID, content string
}

func seedCorpus(t *testing.T, r *Retriever, kv *chunking.MemoryKVStore, vec *chunking.MemoryVectorStore, docs []testDoc) {
	t.Helper()
	ctx := context.Background()
	texts := make([]string, len(docs))
	for i, d := range docs {
		texts[i] = d.content
	}
	vectors, err := r.embedder.Embed(ctx, texts)
	if err != nil {
		t.Fatal(err)
	}
	kvItems := map[string][]byte{}
	records := make([]chunking.VectorRecord, 0, len(docs))
	for i, d := range docs {
		ch := chunking.Chunk{
			ChunkID:         d.id,
			Content:         d.content,
			FullDocID:       d.docID,
			ChunkOrderIndex: i,
			FilePath:        d.docID + ".txt",
			Tokens:          len(d.content) / 4,
		}
		b, err := json.Marshal(ch)
		if err != nil {
			t.Fatal(err)
		}
		kvItems[d.id] = b
		records = append(records, chunking.VectorRecord{
			ID:      d.id,
			Vector:  vectors[i],
			Content: d.content,
			Metadata: map[string]any{
				"full_doc_id":       d.docID,
				"file_path":         d.docID + ".txt",
				"chunk_order_index": i,
			},
		})
	}
	if err := kv.Upsert(ctx, chunking.NSTextChunks, kvItems); err != nil {
		t.Fatal(err)
	}
	if err := vec.Upsert(ctx, chunking.NSChunksVDB, records); err != nil {
		t.Fatal(err)
	}
}

func newTestRetriever() (*Retriever, *chunking.MemoryKVStore, *chunking.MemoryVectorStore) {
	kv := chunking.NewMemoryKVStore()
	vec := chunking.NewMemoryVectorStore()
	emb := embedding.NewLocal(256)
	return New(kv, vec, emb, chunking.RuneTokenizer{}, Config{
		DefaultMode:   ModeHybrid,
		DefaultTopK:   5,
		MaxTopK:       10,
		VectorWeight:  0.5,
		KeywordWeight: 0.5,
		TokenBudget:   500,
	}), kv, vec
}

func TestSearchModesAndDocFilter(t *testing.T) {
	ctx := context.Background()
	r, kv, vec := newTestRetriever()
	seedCorpus(t, r, kv, vec, []testDoc{
		{"a-1", "a", "Employees receive twenty days of annual leave each calendar year. Unused leave may roll over."},
		{"b-1", "b", "The finance team closes the quarterly budget and reconciles invoices."},
		{"b-2", "b", "Annual audit reports are filed with the regulator every spring."},
	})

	for _, mode := range []string{ModeKeyword, ModeVector, ModeHybrid} {
		res, err := r.Search(ctx, "annual leave roll over", Options{Mode: mode, TopK: 2})
		if err != nil {
			t.Fatalf("mode %s: %v", mode, err)
		}
		if res.Mode != mode {
			t.Fatalf("mode = %q, want %q", res.Mode, mode)
		}
		if len(res.Hits) == 0 {
			t.Fatalf("mode %s returned no hits", mode)
		}
		if len(res.Hits) > 2 {
			t.Fatalf("mode %s returned %d hits, want <= 2", mode, len(res.Hits))
		}
		if res.Context == "" {
			t.Fatalf("mode %s returned empty context", mode)
		}
		if res.Tokens <= 0 || res.Tokens > 500 {
			t.Fatalf("mode %s context tokens = %d, want within budget", mode, res.Tokens)
		}
	}
	kw, err := r.Search(ctx, "annual leave", Options{Mode: ModeKeyword, TopK: 3})
	if err != nil {
		t.Fatal(err)
	}
	if kw.Hits[0].ChunkID != "a-1" {
		t.Fatalf("keyword top hit = %s, want a-1", kw.Hits[0].ChunkID)
	}
	if kw.Hits[0].KeywordScore != 1 || kw.Hits[0].VectorScore != 0 {
		t.Fatalf("unexpected score components: %+v", kw.Hits[0])
	}

	filtered, err := r.Search(ctx, "annual leave", Options{Mode: ModeHybrid, TopK: 5, DocID: "b"})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range filtered.Hits {
		if h.DocID != "b" {
			t.Fatalf("doc filter leaked hit %s (%s)", h.ChunkID, h.DocID)
		}
	}
	if len(filtered.Hits) == 0 || filtered.Hits[0].ChunkID != "b-2" {
		t.Fatalf("doc filter top hit = %+v, want b-2", filtered.Hits)
	}
}

func TestSearchValidation(t *testing.T) {
	ctx := context.Background()
	r, _, _ := newTestRetriever()
	if _, err := r.Search(ctx, "   ", Options{}); err == nil {
		t.Fatal("expected error for empty query")
	}
	if _, err := r.Search(ctx, "leave", Options{Mode: "magic"}); err == nil {
		t.Fatal("expected error for unknown mode")
	}
	res, err := r.Search(ctx, "zzzznotfound", Options{Mode: ModeKeyword})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 0 {
		t.Fatalf("expected no hits, got %d", len(res.Hits))
	}
}

func TestBuildContextRespectsBudget(t *testing.T) {
	hits := []Hit{
		{ChunkID: "1", FilePath: "/tmp/a.txt", Content: "first chunk content that is long enough to count"},
		{ChunkID: "2", FilePath: "/tmp/b.txt", Content: "second chunk content also long enough to count"},
	}
	ctx, used := BuildContext(hits, 40, chunking.RuneTokenizer{})
	if ctx == "" || used == 0 {
		t.Fatal("expected non-empty context")
	}
	if used > 40 {
		t.Fatalf("used %d tokens over budget 40", used)
	}
}
