package rag

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"goretrieve/internal/chunking"
	"goretrieve/internal/llm"
	"goretrieve/internal/parser"
	"goretrieve/internal/retrieval"
)

func TestHierarchicalCommunities(t *testing.T) {
	edges := []communityEdge{
		{a: 0, b: 1, weight: 1}, {a: 1, b: 2, weight: 1}, {a: 2, b: 0, weight: 1},
		{a: 3, b: 4, weight: 1}, {a: 4, b: 5, weight: 1}, {a: 5, b: 3, weight: 1},
	}
	levels := hierarchicalCommunities(6, edges, 4)
	if len(levels) == 0 {
		t.Fatal("expected at least one community level")
	}
	first := levels[0]
	if first.Count != 2 {
		t.Fatalf("first level communities = %d, want 2 (two triangles): %v", first.Count, first.Assign)
	}
	for _, pair := range [][2]int{{0, 1}, {1, 2}, {0, 2}} {
		if first.Assign[pair[0]] != first.Assign[pair[1]] {
			t.Fatalf("triangle nodes %v split across communities: %v", pair, first.Assign)
		}
	}
	if first.Assign[0] == first.Assign[3] {
		t.Fatalf("disconnected triangles share a community: %v", first.Assign)
	}
}

func newCompileTestEngine(t *testing.T) *Engine {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Ingest.OutputDir = t.TempDir()
	cfg.Embedding.Provider = "local"
	cfg.Embedding.Dimension = 128
	cfg.Chunking.ChunkTokenSize = 40
	cfg.Chunking.ChunkOverlap = 0
	cfg.Graph.Extraction = "heuristic"
	cfg.LLM.Enabled = false
	cfg.Compilation.TreeFanout = 2
	cfg.Compilation.MaxLevels = 4
	eng, err := New(t.Context(), cfg, parser.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	return eng
}

func TestCompileKnowledgeOfflineAndGlobalRetrieval(t *testing.T) {
	ctx := context.Background()
	eng := newCompileTestEngine(t)
	if _, err := eng.IngestText(ctx, leavePolicy, IngestOptions{Name: "leave.txt", Strategy: "R"}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.IngestText(ctx, financeNote, IngestOptions{Name: "finance.txt", Strategy: "R"}); err != nil {
		t.Fatal(err)
	}

	compiled, err := eng.CompileKnowledge(ctx, DefaultProjectID)
	if err != nil {
		t.Fatalf("CompileKnowledge: %v", err)
	}
	if compiled.Meta.CompiledAt == 0 || compiled.Meta.ChunkCount == 0 || compiled.Meta.DocumentCount != 2 {
		t.Fatalf("compilation meta = %+v", compiled.Meta)
	}
	if compiled.Meta.EntityCount == 0 || compiled.Meta.RelationCount == 0 {
		t.Fatalf("compilation did not use graph entities: %+v", compiled.Meta)
	}
	if len(compiled.Communities) == 0 {
		t.Fatal("expected community summaries")
	}
	if len(compiled.Tree) == 0 {
		t.Fatal("expected summary tree")
	}
	if compiled.Meta.TreeLevels < 2 {
		t.Fatalf("tree levels = %d, want a multi-level hierarchy", compiled.Meta.TreeLevels)
	}
	// Tree hierarchy: leaves at level 0, exactly one root with no parent, and
	// parent/child links agree.
	treeByID := map[string]chunking.SummaryRecord{}
	roots := 0
	leaves := 0
	for _, rec := range compiled.Tree {
		treeByID[rec.ID] = rec
		if rec.Level == 0 {
			leaves++
			if rec.ParentID == "" {
				t.Fatalf("leaf has no parent: %+v", rec)
			}
		}
		if rec.ParentID == "" {
			roots++
		}
		if rec.Title == "" || rec.Summary == "" || len(rec.SourceIDs) == 0 {
			t.Fatalf("incomplete tree node: %+v", rec)
		}
	}
	if leaves == 0 || roots != 1 {
		t.Fatalf("tree leaves=%d roots=%d", leaves, roots)
	}
	for _, rec := range compiled.Tree {
		for _, childID := range rec.ChildIDs {
			child, ok := treeByID[childID]
			if !ok {
				t.Fatalf("tree child %s missing", childID)
			}
			if child.ParentID != rec.ID {
				t.Fatalf("child %s parent = %q, want %q", childID, child.ParentID, rec.ID)
			}
		}
	}
	// Community hierarchy: dataset root or single top community.
	communityByID := map[string]chunking.SummaryRecord{}
	communityRoots := 0
	for _, rec := range compiled.Communities {
		communityByID[rec.ID] = rec
		if rec.ParentID == "" {
			communityRoots++
		}
		if rec.Title == "" || rec.Summary == "" {
			t.Fatalf("incomplete community node: %+v", rec)
		}
	}
	if communityRoots == 0 {
		t.Fatal("expected a community root summary")
	}
	for _, rec := range compiled.Communities {
		for _, childID := range rec.ChildIDs {
			child, ok := communityByID[childID]
			if !ok || child.ParentID != rec.ID {
				t.Fatalf("community child link broken: parent=%s child=%s", rec.ID, childID)
			}
		}
	}

	stored, err := eng.KnowledgeSummaries(ctx, DefaultProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Meta.Fingerprint != compiled.Meta.Fingerprint || len(stored.Communities) != len(compiled.Communities) || len(stored.Tree) != len(compiled.Tree) {
		t.Fatalf("stored artifacts mismatch: meta=%+v vs %+v", stored.Meta, compiled.Meta)
	}
	// Compiled summaries are indexed in the summary vector namespace.
	if got := len(eng.vector.(*chunking.MemoryVectorStore).All(chunking.NSSummariesVDB)); got == 0 {
		t.Fatal("summary vector index is empty")
	}

	// Auto retrieval routes dataset-wide questions to compiled summaries.
	res, err := eng.Retrieve(ctx, "What are the main themes across all documents?", retrieval.Options{TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != retrieval.ModeGlobal {
		t.Fatalf("auto mode = %q, want global (reason %q)", res.Mode, res.ModeReason)
	}
	if len(res.Summaries) == 0 {
		t.Fatalf("global retrieval returned no summaries: %+v", res)
	}
	if !strings.Contains(res.Context, "Dataset knowledge summaries:") {
		t.Fatalf("global context missing summary section:\n%s", res.Context)
	}
	if len(res.Hits) == 0 {
		t.Fatalf("global retrieval returned no supporting chunks: %+v", res)
	}
	// Explicit global mode works too and does not recompile a fresh project.
	before := stored.Meta.CompiledAt
	res2, err := eng.Retrieve(ctx, "overall summary of the whole dataset", retrieval.Options{Mode: retrieval.ModeGlobal, TopK: 3})
	if err != nil || len(res2.Summaries) == 0 {
		t.Fatalf("explicit global retrieval = %+v err=%v", res2, err)
	}
	after, _ := eng.KnowledgeSummaries(ctx, DefaultProjectID)
	if after.Meta.CompiledAt != before {
		t.Fatalf("fresh summary artifacts were unexpectedly recompiled: %d -> %d", before, after.Meta.CompiledAt)
	}

	// Ingestion invalidates compiled artifacts; the next global query lazily
	// recompiles them.
	if _, err := eng.IngestText(ctx, "Calibration procedures require quarterly meter checks and safety sign-off.", IngestOptions{Name: "ops.txt", Strategy: "R"}); err != nil {
		t.Fatal(err)
	}
	invalidated, err := eng.KnowledgeSummaries(ctx, DefaultProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if invalidated.Meta.CompiledAt != 0 || len(invalidated.Communities) != 0 || len(invalidated.Tree) != 0 {
		t.Fatalf("artifacts not invalidated after ingest: %+v", invalidated.Meta)
	}
	res3, err := eng.Retrieve(ctx, "overall summary of the whole dataset", retrieval.Options{Mode: retrieval.ModeGlobal, TopK: 3})
	if err != nil || len(res3.Summaries) == 0 {
		t.Fatalf("lazy recompile global retrieval = %+v err=%v", res3, err)
	}
	recompiled, _ := eng.KnowledgeSummaries(ctx, DefaultProjectID)
	if recompiled.Meta.CompiledAt == 0 || recompiled.Meta.DocumentCount != 3 {
		t.Fatalf("lazy recompilation meta = %+v", recompiled.Meta)
	}
}

func TestSummaryGeneratorUsesLLMAndCache(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req llmWireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		payload, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{
				"index": 0,
				"message": map[string]string{
					"role":    "assistant",
					"content": `{"title":"LLM community title","summary":"LLM generated summary."}`,
				},
				"finish_reason": "stop",
			}},
		})
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.LLM.Enabled = true
	cfg.LLM.BaseURL = srv.URL
	cfg.LLM.Model = "compile-model"
	cfg.LLM.APIKey = "test-key"
	cfg.LLM.TimeoutSeconds = 5
	cfg.LLM.CacheEnabled = true
	chat := llm.New(cfg.toLLMConfigForRole("extract"))
	kv := chunking.NewMemoryKVStore()
	gen := &summaryGenerator{chat: chat, kv: kv, cacheEnabled: true, projectID: "default"}
	title, summary := gen.generate(context.Background(), "community", "Summarize", "Alice -> Bob", "fallback", "fallback summary")
	if title != "LLM community title" || summary != "LLM generated summary." || !gen.usedLLM {
		t.Fatalf("generate = %q / %q usedLLM=%v", title, summary, gen.usedLLM)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
	title2, summary2 := gen.generate(context.Background(), "community", "Summarize", "Alice -> Bob", "fallback", "fallback summary")
	if title2 != title || summary2 != summary {
		t.Fatalf("cached generate mismatch: %q / %q", title2, summary2)
	}
	if calls.Load() != 1 {
		t.Fatalf("cached call hit LLM: calls = %d", calls.Load())
	}
}
