package chunking

import (
	"context"
	"testing"
)

func TestMemoryGraphStoreUpsertNeighborsDeleteAndProjects(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryGraphStore()

	if err := store.UpsertGraph(ctx, "default", []Entity{
		{Name: "Alice", Type: "person", Description: "Engineer", SourceIDs: []string{"chunk-1"}, FilePaths: []string{"a.txt"}},
		{Name: "Bob", Type: "person", Description: "Manager", SourceIDs: []string{"chunk-1"}, FilePaths: []string{"a.txt"}},
	}, []Relation{
		{Source: "Alice", Target: "Bob", Description: "Alice reports to Bob", Keywords: []string{"reports"}, Weight: 1, SourceIDs: []string{"chunk-1"}, FilePaths: []string{"a.txt"}},
	}); err != nil {
		t.Fatal(err)
	}
	// Merge a second source into the same nodes/edge.
	if err := store.UpsertGraph(ctx, "default", []Entity{
		{Name: "alice", Type: "person", Description: "Lead engineer", SourceIDs: []string{"chunk-2"}},
	}, []Relation{
		{Source: "Alice", Target: "Bob", Description: "Alice mentors Bob", Weight: 2, SourceIDs: []string{"chunk-2"}},
	}); err != nil {
		t.Fatal(err)
	}
	entities, err := store.GetEntities(ctx, "default", []string{"alice"})
	if err != nil {
		t.Fatal(err)
	}
	if len(entities) != 1 || len(entities[0].SourceIDs) != 2 || entities[0].Description != "Engineer\nLead engineer" {
		t.Fatalf("merged entity = %+v", entities)
	}
	rels, err := store.ListRelations(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 1 || len(rels[0].SourceIDs) != 2 || rels[0].Weight != 2 {
		t.Fatalf("merged relations = %+v", rels)
	}

	// Neighbor traversal is case-insensitive and undirected.
	entities, rels, err = store.GetNeighbors(ctx, "default", []string{"bob"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(entities) != 2 || len(rels) != 1 {
		t.Fatalf("neighbors = entities %+v relations %+v", entities, rels)
	}

	// Project isolation.
	if err := store.UpsertGraph(ctx, "finance", []Entity{{Name: "Carol", SourceIDs: []string{"c1"}}}, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ListEntities(ctx, "default"); len(got) != 2 {
		t.Fatalf("default entities leaked project data: %+v", got)
	}
	if got, _ := store.ListEntities(ctx, "finance"); len(got) != 1 || got[0].Name != "Carol" {
		t.Fatalf("finance entities = %+v", got)
	}

	// Removing one chunk keeps shared entities; removing the last chunk deletes.
	if err := store.DeleteSources(ctx, "default", []string{"chunk-1"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ListEntities(ctx, "default"); len(got) != 2 {
		t.Fatalf("entities after partial delete = %+v", got)
	}
	if err := store.DeleteSources(ctx, "default", []string{"chunk-2"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ListEntities(ctx, "default"); len(got) != 0 {
		t.Fatalf("entities after full delete = %+v", got)
	}
	if got, _ := store.ListRelations(ctx, "default"); len(got) != 0 {
		t.Fatalf("relations after full delete = %+v", got)
	}

	if err := store.DropProject(ctx, "finance"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ListEntities(ctx, "finance"); len(got) != 0 {
		t.Fatalf("finance entities after drop = %+v", got)
	}
}

type fakeGraphExtractor struct {
	entities  []Entity
	relations []Relation
}

func (f fakeGraphExtractor) Extract(_ context.Context, _ FullDoc, _ map[string]Chunk) ([]Entity, []Relation, error) {
	return f.entities, f.relations, nil
}

func TestPipelineIndexesGraphAndCleansSupersededSources(t *testing.T) {
	ctx := context.Background()
	p, kv, vec, _ := newTestPipeline(t)
	graph := NewMemoryGraphStore()
	p.cfg.Graph = graph
	firstExtractor := fakeGraphExtractor{
		entities:  []Entity{{Name: "Alpha", Type: "concept", Description: "first entity"}},
		relations: []Relation{{Source: "Alpha", Target: "Beta", Description: "first relation", Weight: 1}},
	}
	p.cfg.GraphExtractor = firstExtractor

	first, err := p.ProcessDocument(ctx, DocumentInput{
		DocID:          "graph-doc",
		ProjectID:      "default",
		FilePath:       "graph.txt",
		ParseFormat:    ParseFormatRaw,
		Content:        "alpha alpha alpha",
		ProcessOptions: "R",
		ChunkOptions: map[string]any{
			"chunk_token_size":         50,
			"chunk_overlap_token_size": 0,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Chunks) == 0 {
		t.Fatal("expected chunks")
	}
	entities, err := graph.ListEntities(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(entities) != 2 {
		t.Fatalf("graph entities = %+v, want Alpha and endpoint Beta", entities)
	}
	relations, err := graph.ListRelations(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(relations) != 1 || relations[0].Source != "Alpha" || relations[0].Target != "Beta" {
		t.Fatalf("graph relations = %+v", relations)
	}
	// Entity and relation vectors are populated for graph-aware retrieval.
	entityVecs := vec.All(NSEntitiesVDB)
	relationVecs := vec.All(NSRelationsVDB)
	if len(entityVecs) != 2 || len(relationVecs) != 1 {
		t.Fatalf("graph vectors: entities=%d relations=%d", len(entityVecs), len(relationVecs))
	}

	// Reprocessing with different chunks must remove the old entities.
	p.cfg.GraphExtractor = fakeGraphExtractor{
		entities: []Entity{{Name: "Gamma", Type: "concept", Description: "second entity"}},
	}
	if _, err := p.ProcessDocument(ctx, DocumentInput{
		DocID:          "graph-doc",
		ProjectID:      "default",
		FilePath:       "graph.txt",
		ParseFormat:    ParseFormatRaw,
		Content:        "gamma gamma",
		ProcessOptions: "R",
		ChunkOptions: map[string]any{
			"chunk_token_size":         50,
			"chunk_overlap_token_size": 0,
		},
	}); err != nil {
		t.Fatal(err)
	}
	entities, err = graph.ListEntities(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(entities) != 1 || entities[0].Name != "Gamma" {
		t.Fatalf("graph after reprocess = %+v, want only Gamma", entities)
	}
	if docs, err := kv.List(ctx, NSTextChunks, ""); err != nil || len(docs) == 0 {
		t.Fatalf("chunks after reprocess = %v err=%v", len(docs), err)
	}
}
