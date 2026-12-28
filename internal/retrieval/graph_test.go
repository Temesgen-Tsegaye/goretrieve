package retrieval

import (
	"context"
	"testing"

	"goretrieve/internal/chunking"
	"goretrieve/internal/embedding"
)

func TestGraphSearchAndHybridExpansion(t *testing.T) {
	ctx := context.Background()
	kv := chunking.NewMemoryKVStore()
	vec := chunking.NewMemoryVectorStore()
	emb := embedding.NewLocal(256)
	graph := chunking.NewMemoryGraphStore()
	r := New(kv, vec, emb, chunking.RuneTokenizer{}, Config{
		DefaultMode:   ModeHybrid,
		DefaultTopK:   5,
		MaxTopK:       10,
		VectorWeight:  0.5,
		KeywordWeight: 0.5,
		TokenBudget:   500,
		GraphWeight:   0.3,
		GraphMaxHops:  1,
		GraphTopK:     8,
	}, graph)
	seedCorpus(t, r, kv, vec, []testDoc{
		{"a-1", "a", "Acme Corp signed the annual logistics contract."},
		{"b-1", "b", "Bob works in compliance and approves warehouse audits."},
	})
	if err := graph.UpsertGraph(ctx, "default",
		[]chunking.Entity{
			{Name: "Acme Corp", Type: "organization", SourceIDs: []string{"a-1"}},
			{Name: "Bob", Type: "person", SourceIDs: []string{"b-1"}},
		},
		[]chunking.Relation{
			{Source: "Acme Corp", Target: "Bob", Description: "Bob audits Acme Corp", Weight: 2, SourceIDs: []string{"a-1", "b-1"}},
		},
	); err != nil {
		t.Fatal(err)
	}

	res, err := r.Search(ctx, "What does Acme Corp do?", Options{Mode: ModeGraph, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != ModeGraph || len(res.Hits) < 2 {
		t.Fatalf("graph result = %+v, want both connected chunks", res)
	}
	if res.Hits[0].GraphScore <= 0 || len(res.Hits[0].MatchedEntities) == 0 {
		t.Fatalf("graph hit provenance missing: %+v", res.Hits[0])
	}
	for _, h := range res.Hits {
		if h.ChunkID != "a-1" && h.ChunkID != "b-1" {
			t.Fatalf("unexpected graph hit %+v", h)
		}
	}

	// Document filter applies to graph retrieval too.
	filtered, err := r.Search(ctx, "What does Acme Corp do?", Options{Mode: ModeGraph, TopK: 5, DocID: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Hits) == 0 {
		t.Fatal("expected filtered graph hit")
	}
	for _, h := range filtered.Hits {
		if h.DocID != "b" {
			t.Fatalf("doc filter leaked %+v", h)
		}
	}

	// Hybrid retrieval includes graph-expanded chunk b-1 even though the query
	// only matches a-1 lexically/vectorially.
	hybrid, err := r.Search(ctx, "Acme Corp", Options{Mode: ModeHybrid, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	foundB := false
	for _, h := range hybrid.Hits {
		if h.ChunkID == "b-1" && h.GraphScore > 0 {
			foundB = true
		}
	}
	if !foundB {
		t.Fatalf("hybrid graph expansion missing b-1: %+v", hybrid.Hits)
	}
}

func TestAutoModeChoosesRetrievalStrategy(t *testing.T) {
	ctx := context.Background()
	kv := chunking.NewMemoryKVStore()
	vec := chunking.NewMemoryVectorStore()
	emb := embedding.NewLocal(256)
	graph := chunking.NewMemoryGraphStore()
	r := New(kv, vec, emb, chunking.RuneTokenizer{}, Config{
		DefaultMode:   ModeAuto,
		DefaultTopK:   5,
		MaxTopK:       10,
		VectorWeight:  0.5,
		KeywordWeight: 0.5,
		TokenBudget:   500,
		GraphWeight:   0.3,
		GraphMaxHops:  1,
		GraphTopK:     8,
	}, graph)
	seedCorpus(t, r, kv, vec, []testDoc{
		{"a-1", "a", "Hanna Tesfaye joined as Fleet Manager on 1 October 2026."},
		{"b-1", "b", "The 2027 budget is ETB 52 million."},
	})
	if err := graph.UpsertGraph(ctx, "default",
		[]chunking.Entity{
			{Name: "Hanna Tesfaye", SourceIDs: []string{"a-1"}},
			{Name: "Fleet Manager", SourceIDs: []string{"a-1"}},
		},
		[]chunking.Relation{{Source: "Hanna Tesfaye", Target: "Fleet Manager", SourceIDs: []string{"a-1"}}},
	); err != nil {
		t.Fatal(err)
	}
	res, err := r.Search(ctx, "Who is the current Fleet Manager?", Options{Mode: ModeAuto, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != ModeGraph || res.RequestedMode != ModeAuto || res.ModeReason == "" {
		t.Fatalf("auto decision = mode %q requested %q reason %q", res.Mode, res.RequestedMode, res.ModeReason)
	}
	if len(res.Hits) == 0 || res.Hits[0].ChunkID != "a-1" {
		t.Fatalf("graph auto hits = %+v", res.Hits)
	}
	// Exact identifiers/numbers route to keyword search.
	res, err = r.Search(ctx, "What is ticket TKT-13?", Options{Mode: ModeAuto, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != ModeKeyword {
		t.Fatalf("exact lookup selected %q, want keyword", res.Mode)
	}
}

func TestGraphModeUsesEntityVectors(t *testing.T) {
	ctx := context.Background()
	kv := chunking.NewMemoryKVStore()
	vec := chunking.NewMemoryVectorStore()
	emb := embedding.NewLocal(256)
	graph := chunking.NewMemoryGraphStore()
	r := New(kv, vec, emb, chunking.RuneTokenizer{}, Config{
		DefaultMode:   ModeGraph,
		DefaultTopK:   5,
		MaxTopK:       10,
		VectorWeight:  0.5,
		KeywordWeight: 0.5,
		TokenBudget:   500,
		GraphWeight:   0.3,
		GraphMaxHops:  1,
		GraphTopK:     8,
	}, graph)
	seedCorpus(t, r, kv, vec, []testDoc{
		{"c-1", "c", "Quarterly budget reconciliation details."},
	})
	if err := graph.UpsertGraph(ctx, "default",
		[]chunking.Entity{{Name: "Zephyr Initiative", Type: "project", SourceIDs: []string{"c-1"}}}, nil); err != nil {
		t.Fatal(err)
	}
	vectors, err := emb.Embed(ctx, []string{"Zephyr Initiative — project"})
	if err != nil {
		t.Fatal(err)
	}
	if err := vec.Upsert(ctx, chunking.NSEntitiesVDB, []chunking.VectorRecord{{
		ID:      "entity:zephyr initiative",
		Vector:  vectors[0],
		Content: "Zephyr Initiative — project",
		Metadata: map[string]any{
			"kind": "entity",
			"name": "Zephyr Initiative",
		},
	}}); err != nil {
		t.Fatal(err)
	}
	// Query has no lexical entity-name overlap; the entity vector index seeds
	// the graph lookup and resolves the connected chunk.
	res, err := r.Search(ctx, "What is the secret codename?", Options{Mode: ModeGraph, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].ChunkID != "c-1" {
		t.Fatalf("graph vector-seeded hits = %+v, want c-1", res.Hits)
	}
}
