package retrieval

import (
	"context"
	"errors"
	"strings"
	"testing"

	"goretrieve/internal/chunking"
	"goretrieve/internal/embedding"
)

func TestGraphSearchUsesRelationshipVectorsAndBuildsContext(t *testing.T) {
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
		TokenBudget:   3000,
		GraphWeight:   0.3,
		GraphMaxHops:  1,
		GraphTopK:     8,
	}, graph)
	seedCorpus(t, r, kv, vec, []testDoc{
		{"c-1", "c", "Quarterly budget reconciliation details."},
	})
	if err := graph.UpsertGraph(ctx, "default",
		[]chunking.Entity{
			{Name: "Zephyr Initiative", Type: "project", Description: "Internal codename project", SourceIDs: []string{"c-1"}},
			{Name: "Atlas Program", Type: "project", SourceIDs: []string{"c-1"}},
		},
		[]chunking.Relation{
			{Source: "Zephyr Initiative", Target: "Atlas Program", Description: "Zephyr funds Atlas", Keywords: []string{"grant", "funding"}, Weight: 1, SourceIDs: []string{"c-1"}},
		},
	); err != nil {
		t.Fatal(err)
	}
	// Seed ONLY the relationship vector store; entity vectors are empty. The
	// query overlaps with relationship keywords, not the entity names.
	relVec, err := emb.Embed(ctx, []string{"Zephyr Initiative -> Atlas Program Zephyr funds Atlas grant, funding"})
	if err != nil {
		t.Fatal(err)
	}
	if err := vec.Upsert(ctx, chunking.NSRelationsVDB, []chunking.VectorRecord{{
		ID:      "relation:zephyr initiative->atlas program",
		Vector:  relVec[0],
		Content: "Zephyr Initiative -> Atlas Program Zephyr funds Atlas grant, funding",
		Metadata: map[string]any{
			"kind":        "relation",
			"source":      "Zephyr Initiative",
			"target":      "Atlas Program",
			"description": "Zephyr funds Atlas",
			"keywords":    []string{"grant", "funding"},
			"weight":      1.0,
			"source_ids":  []string{"c-1"},
		},
	}}); err != nil {
		t.Fatal(err)
	}

	res, err := r.Search(ctx, "grant funding", Options{Mode: ModeGraph, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 || res.Hits[0].ChunkID != "c-1" {
		t.Fatalf("relationship vector retrieval hits = %+v, want c-1", res.Hits)
	}
	if res.Hits[0].GraphScore <= 0 {
		t.Fatalf("expected positive graph score: %+v", res.Hits[0])
	}
	if res.GraphContext == nil || len(res.GraphContext.Relations) == 0 {
		t.Fatalf("graph context missing relations: %+v", res.GraphContext)
	}
	foundDesc := false
	for _, rel := range res.GraphContext.Relations {
		if rel.Description == "Zephyr funds Atlas" {
			foundDesc = true
		}
	}
	if !foundDesc {
		t.Fatalf("graph context relations = %+v, want Zephyr funds Atlas", res.GraphContext.Relations)
	}
	if !strings.Contains(res.Context, "Knowledge graph relationships:") || !strings.Contains(res.Context, "Zephyr funds Atlas") {
		t.Fatalf("context missing graph evidence:\n%s", res.Context)
	}
}

type fakeKeywordExtractor struct {
	kw QueryKeywords
}

func (f fakeKeywordExtractor) ExtractKeywords(context.Context, string) (QueryKeywords, error) {
	return f.kw, nil
}

func TestKeywordExtractionSeedsGraphAndIsReturned(t *testing.T) {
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
		KeywordExtractor: fakeKeywordExtractor{kw: QueryKeywords{
			LowLevel:  []string{"Zephyr Initiative"},
			HighLevel: []string{"secret project"},
		}},
	}, graph)
	seedCorpus(t, r, kv, vec, []testDoc{
		{"k-1", "k", "Project codename documentation."},
	})
	if err := graph.UpsertGraph(ctx, "default",
		[]chunking.Entity{{Name: "Zephyr Initiative", Type: "project", Description: "Internal codename project", SourceIDs: []string{"k-1"}}},
		nil,
	); err != nil {
		t.Fatal(err)
	}
	res, err := r.Search(ctx, "what is the secret codename?", Options{Mode: ModeGraph, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 || res.Hits[0].ChunkID != "k-1" {
		t.Fatalf("keyword-seeded graph hits = %+v", res.Hits)
	}
	if res.QueryKeywords == nil || len(res.QueryKeywords.LowLevel) == 0 {
		t.Fatalf("query keywords missing: %+v", res.QueryKeywords)
	}
	if res.GraphContext == nil || len(res.GraphContext.Entities) == 0 || res.GraphContext.Entities[0].Description != "Internal codename project" {
		t.Fatalf("graph context entities = %+v", res.GraphContext)
	}
	if !strings.Contains(res.Context, "Internal codename project") {
		t.Fatalf("context missing entity description: %s", res.Context)
	}
}

type fakeReranker struct {
	results []RerankResult
	err     error
}

func (f fakeReranker) Rerank(context.Context, string, []string) ([]RerankResult, error) {
	return f.results, f.err
}

func TestRerankerReordersAndFallsBackOnError(t *testing.T) {
	ctx := context.Background()
	docs := []testDoc{
		{"a-1", "a", "Employees receive twenty days of annual leave each year."},
		{"b-1", "b", "Unused annual leave may roll over up to five days."},
	}
	kv := chunking.NewMemoryKVStore()
	vec := chunking.NewMemoryVectorStore()
	emb := embedding.NewLocal(256)
	r := New(kv, vec, emb, chunking.RuneTokenizer{}, Config{
		DefaultMode: ModeHybrid, DefaultTopK: 5, MaxTopK: 10,
		VectorWeight: 0.5, KeywordWeight: 0.5, TokenBudget: 500,
		Reranker: fakeReranker{results: []RerankResult{{Index: 1, Score: 0.95}, {Index: 0, Score: 0.2}}},
	})
	seedCorpus(t, r, kv, vec, docs)
	res, err := r.Search(ctx, "annual leave", Options{Mode: ModeKeyword, TopK: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 2 || res.Hits[0].ChunkID != "b-1" || res.Hits[0].RerankScore != 0.95 || res.Hits[1].ChunkID != "a-1" {
		t.Fatalf("reranked hits = %+v", res.Hits)
	}

	// Errors fall back to the original order.
	kv2 := chunking.NewMemoryKVStore()
	vec2 := chunking.NewMemoryVectorStore()
	r2 := New(kv2, vec2, emb, chunking.RuneTokenizer{}, Config{
		DefaultMode: ModeKeyword, DefaultTopK: 5, MaxTopK: 10, TokenBudget: 500,
		Reranker: fakeReranker{err: errors.New("rerank down")},
	})
	seedCorpus(t, r2, kv2, vec2, docs)
	fallback, err := r2.Search(ctx, "annual leave", Options{Mode: ModeKeyword, TopK: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(fallback.Hits) != 2 || fallback.Hits[0].ChunkID != "a-1" || fallback.Hits[0].RerankScore != 0 {
		t.Fatalf("fallback hits = %+v", fallback.Hits)
	}
}

func TestBuildContextIncludesGraphWithinBudget(t *testing.T) {
	g := &GraphContext{
		Entities:  []chunking.Entity{{Name: "Alice", Type: "person", Description: "Leads the logistics team"}},
		Relations: []chunking.Relation{{Source: "Alice", Target: "Acme", Description: "works at", Keywords: []string{"employment"}}},
	}
	hits := []Hit{{ChunkID: "1", FilePath: "/tmp/a.txt", Content: "Alice works at Acme in logistics."}}
	ctx, used := BuildContext(hits, 900, chunking.RuneTokenizer{}, g)
	if used > 900 {
		t.Fatalf("used %d tokens over budget 900", used)
	}
	if !strings.Contains(ctx, "Knowledge graph entities:") || !strings.Contains(ctx, "Leads the logistics team") {
		t.Fatalf("graph context missing: %s", ctx)
	}
	if !strings.Contains(ctx, "Alice -> Acme") {
		t.Fatalf("relationship context missing: %s", ctx)
	}
}
