package chunking

import (
	"context"
	"strings"
	"testing"
)

type docAwareExtractor struct{}

func (docAwareExtractor) Extract(_ context.Context, doc FullDoc, _ map[string]Chunk) ([]Entity, []Relation, error) {
	suffix := "from " + doc.DocID
	return []Entity{{Name: "Shared", Type: "concept", Description: "shared " + suffix}},
		[]Relation{{Source: "Shared", Target: "Other", Description: "rel " + suffix, Weight: 1}}, nil
}

type recordingSummarizer struct {
	entityCalls   int
	relationCalls int
}

func (s *recordingSummarizer) SummarizeEntity(_ context.Context, _ string, descriptions []string) (string, error) {
	s.entityCalls++
	return "SUMMARY:" + strings.Join(descriptions, "|"), nil
}

func (s *recordingSummarizer) SummarizeRelation(_ context.Context, source, target string, descriptions []string) (string, error) {
	s.relationCalls++
	return "SUMMARY:" + source + "->" + target + ":" + strings.Join(descriptions, "|"), nil
}

func TestPipelineRemovesGraphSourcesAndRebuildsDescriptions(t *testing.T) {
	ctx := context.Background()
	p, kv, vec, _ := newTestPipeline(t)
	graph := NewMemoryGraphStore()
	p.cfg.Graph = graph
	p.cfg.GraphExtractor = docAwareExtractor{}
	summarizer := &recordingSummarizer{}
	p.cfg.GraphSummarizer = summarizer

	opts := map[string]any{"chunk_token_size": 100, "chunk_overlap_token_size": 0}
	process := func(docID, content string) {
		if _, err := p.ProcessDocument(ctx, DocumentInput{
			DocID: docID, FilePath: docID + ".txt", ParseFormat: ParseFormatRaw,
			Content: content, ProcessOptions: "F", ChunkOptions: opts,
		}); err != nil {
			t.Fatalf("process %s: %v", docID, err)
		}
	}
	process("doc1", "alpha one two three")
	process("doc2", "beta four five six")

	if summarizer.entityCalls == 0 || summarizer.relationCalls == 0 {
		t.Fatalf("expected merge summaries to be invoked: entity=%d relation=%d", summarizer.entityCalls, summarizer.relationCalls)
	}
	ents, err := graph.GetEntities(ctx, "default", []string{"Shared"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || !strings.Contains(ents[0].Description, "shared from doc1") || !strings.Contains(ents[0].Description, "shared from doc2") {
		t.Fatalf("merged entity = %+v", ents)
	}
	if !strings.HasPrefix(ents[0].Description, "SUMMARY:") {
		t.Fatalf("expected summarized entity description, got %q", ents[0].Description)
	}

	// Delete doc1 contributions: descriptions must be rebuilt from doc2 only,
	// and the entity/relation vector text must reflect the new description.
	if err := p.RemoveGraphSources(ctx, "default", []string{"doc1-chunk-000"}); err != nil {
		t.Fatal(err)
	}
	ents, _ = graph.GetEntities(ctx, "default", []string{"Shared"})
	if len(ents) != 1 || ents[0].Description != "shared from doc2" {
		t.Fatalf("entity after partial delete = %+v", ents)
	}
	rels, _ := graph.ListRelations(ctx, "default")
	if len(rels) != 1 || rels[0].Description != "rel from doc2" {
		t.Fatalf("relation after partial delete = %+v", rels)
	}
	entVecs := vec.All(NSEntitiesVDB)
	sharedVec, ok := entVecs["entity:shared"]
	if !ok {
		t.Fatalf("shared entity vector missing: %+v", entVecs)
	}
	if strings.Contains(sharedVec.Content, "doc1") || !strings.Contains(sharedVec.Content, "shared from doc2") {
		t.Fatalf("entity vector content not rebuilt: %q", sharedVec.Content)
	}

	// Delete the last remaining source: graph rows and graph vectors are removed.
	if err := p.RemoveGraphSources(ctx, "default", []string{"doc2-chunk-000"}); err != nil {
		t.Fatal(err)
	}
	if ents, _ := graph.ListEntities(ctx, "default"); len(ents) != 0 {
		t.Fatalf("entities after full delete = %+v", ents)
	}
	if rels, _ := graph.ListRelations(ctx, "default"); len(rels) != 0 {
		t.Fatalf("relations after full delete = %+v", rels)
	}
	if got := len(vec.All(NSEntitiesVDB)); got != 0 {
		t.Fatalf("entity vectors after full delete = %d, want 0", got)
	}
	if got := len(vec.All(NSRelationsVDB)); got != 0 {
		t.Fatalf("relation vectors after full delete = %d, want 0", got)
	}
	if cached, _ := kv.List(ctx, NSLLMCache, graphExtractionCachePrefix); len(cached) != 0 {
		t.Fatalf("extraction cache after full delete = %d, want 0", len(cached))
	}
}

func TestPipelineSkipKGOptionSkipsGraphExtraction(t *testing.T) {
	ctx := context.Background()
	p, kv, _, _ := newTestPipeline(t)
	graph := NewMemoryGraphStore()
	p.cfg.Graph = graph
	p.cfg.GraphExtractor = fakeGraphExtractor{
		entities:  []Entity{{Name: "Alpha", Type: "concept", Description: "first"}},
		relations: []Relation{{Source: "Alpha", Target: "Beta", Description: "edge"}},
	}
	input := DocumentInput{
		DocID: "skipdoc", FilePath: "skip.txt", ParseFormat: ParseFormatRaw,
		Content: "alpha beta gamma", ProcessOptions: "F",
		ChunkOptions: map[string]any{"chunk_token_size": 100, "chunk_overlap_token_size": 0},
	}
	if _, err := p.ProcessDocument(ctx, input); err != nil {
		t.Fatal(err)
	}
	if ents, _ := graph.ListEntities(ctx, "default"); len(ents) == 0 {
		t.Fatal("expected graph entities before skipKG reprocess")
	}
	input.ProcessOptions = "F!"
	if _, err := p.ProcessDocument(ctx, input); err != nil {
		t.Fatal(err)
	}
	if ents, _ := graph.ListEntities(ctx, "default"); len(ents) != 0 {
		t.Fatalf("graph entities after skipKG reprocess = %+v, want none", ents)
	}
	if cached, _ := kv.List(ctx, NSLLMCache, graphExtractionCachePrefix); len(cached) != 0 {
		t.Fatalf("extraction cache after skipKG = %d, want 0", len(cached))
	}
}
