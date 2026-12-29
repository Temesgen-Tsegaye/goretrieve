package rag

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"goretrieve/internal/chunking"
	"goretrieve/internal/retrieval"
)

func TestHeuristicGraphExtractorAndParseGraphResponse(t *testing.T) {
	doc := chunking.FullDoc{DocID: "doc-1", ProjectID: "default", FilePath: "handbook.md"}
	ch := chunking.Chunk{ChunkID: "chunk-1", Content: "Employees receive annual leave. Managers approve annual leave requests."}
	entities, relations := extractGraphHeuristic(doc, ch)
	if len(entities) == 0 || len(relations) == 0 {
		t.Fatalf("heuristic extraction = entities %+v relations %+v", entities, relations)
	}
	for _, e := range entities {
		if len(e.SourceIDs) != 1 || e.SourceIDs[0] != "chunk-1" {
			t.Fatalf("entity source ids = %+v", e)
		}
	}
	parsed, err := parseGraphResponse("```json\n{\"entities\":[{\"name\":\"Alice\",\"type\":\"person\"}],\"relationships\":[{\"source\":\"Alice\",\"target\":\"Bob\",\"description\":\"knows\"}]}\n```")
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Entities) != 1 || len(parsed.Relationships) != 1 {
		t.Fatalf("parsed = %+v", parsed)
	}
}

func TestSampleChunkIDsCapsLargeDocuments(t *testing.T) {
	ids := make([]string, 0, 100)
	for i := 0; i < 100; i++ {
		ids = append(ids, fmt.Sprintf("chunk-%03d", i))
	}
	got := sampleChunkIDs(ids, 32)
	if len(got) != 32 || got[0] != ids[0] || got[len(got)-1] != ids[len(ids)-1] {
		t.Fatalf("sampled ids = %v (len %d)", got, len(got))
	}
	if small := sampleChunkIDs(ids[:5], 32); len(small) != 5 {
		t.Fatalf("small list should not be sampled: %v", small)
	}
}

func TestEngineGraphRAGLifecycle(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t)
	if _, err := eng.IngestText(ctx, leavePolicy, IngestOptions{Name: "leave.txt", Strategy: "R"}); err != nil {
		t.Fatal(err)
	}
	view, err := eng.Graph(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Entities) == 0 || len(view.Relations) == 0 {
		t.Fatalf("graph = %+v, want extracted entities and relations", view)
	}
	st, err := eng.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Entities != len(view.Entities) || st.Relations != len(view.Relations) || st.Entities == 0 {
		t.Fatalf("stats graph counts = %+v, view entities=%d relations=%d", st, len(view.Entities), len(view.Relations))
	}
	res, err := eng.Retrieve(ctx, "annual leave roll over", retrieval.Options{Mode: retrieval.ModeGraph, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 {
		t.Fatalf("graph retrieval returned no hits: %+v", res)
	}
	if res.GraphContext == nil || len(res.GraphContext.Entities) == 0 {
		t.Fatalf("graph retrieval missing graph context: %+v", res.GraphContext)
	}
	if !strings.Contains(res.Context, "Knowledge graph entities:") {
		t.Fatalf("prompt context missing graph entity section:\n%s", res.Context)
	}
	// Graph retrieval works in hybrid mode too, adding graph provenance.
	hybrid, err := eng.Retrieve(ctx, "annual leave roll over", retrieval.Options{Mode: retrieval.ModeHybrid, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	foundGraph := false
	for _, h := range hybrid.Hits {
		if h.GraphScore > 0 {
			foundGraph = true
			break
		}
	}
	if !foundGraph {
		t.Fatalf("hybrid retrieval missing graph scores: %+v", hybrid.Hits)
	}

	// Custom projects have isolated graphs.
	if _, err := eng.CreateProject(ctx, CreateProjectInput{ID: "finance", Name: "Finance"}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.IngestText(ctx, financeNote, IngestOptions{Name: "finance.txt", ProjectID: "finance", Strategy: "R"}); err != nil {
		t.Fatal(err)
	}
	finView, err := eng.Graph(ctx, "finance")
	if err != nil {
		t.Fatal(err)
	}
	if len(finView.Entities) == 0 || len(finView.Entities) == len(view.Entities) {
		t.Fatalf("finance graph = %+v", finView)
	}
	defaultView, err := eng.Graph(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(defaultView.Entities) != len(view.Entities) {
		t.Fatalf("finance ingest leaked into default graph: %+v", defaultView)
	}

	// Deleting the document removes its graph contributions.
	docs, err := eng.Documents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var leaveDocID string
	for _, d := range docs {
		if strings.Contains(d.FilePath, "leave.txt") {
			leaveDocID = d.DocID
			break
		}
	}
	if leaveDocID == "" {
		t.Fatalf("leave document missing: %+v", docs)
	}
	if err := eng.DeleteDocument(ctx, leaveDocID); err != nil {
		t.Fatal(err)
	}
	afterDelete, err := eng.Graph(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterDelete.Entities) != 0 || len(afterDelete.Relations) != 0 {
		t.Fatalf("graph after delete = %+v", afterDelete)
	}
}
