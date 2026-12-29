package retrieval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"goretrieve/internal/chunking"
	"goretrieve/internal/embedding"
)

type fakeSummaryRefresher struct {
	calls int
	seed  func()
}

func (f *fakeSummaryRefresher) EnsureSummaryArtifacts(ctx context.Context, projectID string) error {
	f.calls++
	if f.seed != nil {
		f.seed()
	}
	return nil
}

func TestGlobalModeRetrievesSummariesAndSupportingChunks(t *testing.T) {
	ctx := context.Background()
	kv := chunking.NewMemoryKVStore()
	vec := chunking.NewMemoryVectorStore()
	emb := embedding.NewLocal(256)
	graph := chunking.NewMemoryGraphStore()
	docID := "doc-a"
	refresher := &fakeSummaryRefresher{seed: func() {
		// Seed a dataset root community summary and a tree root summary.
		coastal := chunking.SummaryRecord{
			ID: "community-root", Kind: chunking.SummaryKindCommunity, Level: 2,
			Title: "Dataset overview", Summary: "The dataset covers annual leave policy, rollover limits and finance expense deadlines across the company.",
			SourceIDs: []string{"a-1"},
		}
		treeLeaf := chunking.SummaryRecord{
			ID: "tree-l00-0000", Kind: chunking.SummaryKindTree, Level: 0,
			Title: "Leave policy", Summary: "Employees get annual leave.",
			ParentID: "tree-l01-0000", SourceIDs: []string{"a-1"},
		}
		treeRoot := chunking.SummaryRecord{
			ID: "tree-l01-0000", Kind: chunking.SummaryKindTree, Level: 1,
			Title: "Employee handbook summary", Summary: "Annual leave rollover and expense report deadlines are the main themes.",
			ChildIDs: []string{"tree-l00-0000"}, SourceIDs: []string{"a-1"},
		}
		for ns, recs := range map[string][]chunking.SummaryRecord{
			chunking.NSCommunitySummaries: {coastal},
			chunking.NSSummaryTree:        {treeLeaf, treeRoot},
		} {
			items := map[string][]byte{}
			for _, rec := range recs {
				b, _ := json.Marshal(rec)
				items[rec.ID] = b
			}
			if err := kv.Upsert(ctx, ns, items); err != nil {
				t.Fatal(err)
			}
		}
		recs := []chunking.SummaryRecord{coastal, treeRoot}
		texts := make([]string, len(recs))
		for i, rec := range recs {
			texts[i] = rec.Title + "\n" + rec.Summary
		}
		vecs, err := emb.Embed(ctx, texts)
		if err != nil {
			t.Fatal(err)
		}
		records := make([]chunking.VectorRecord, 0, len(recs))
		for i, rec := range recs {
			records = append(records, chunking.VectorRecord{
				ID: "summary:" + rec.ID, Vector: vecs[i], Content: texts[i],
				Metadata: map[string]any{"summary_id": rec.ID, "kind": rec.Kind, "level": rec.Level},
			})
		}
		if err := vec.Upsert(ctx, chunking.NSSummariesVDB, records); err != nil {
			t.Fatal(err)
		}
	}}

	r := New(kv, vec, emb, chunking.RuneTokenizer{}, Config{
		DefaultMode: ModeGlobal, DefaultTopK: 5, MaxTopK: 10,
		VectorWeight: 0.5, KeywordWeight: 0.5, TokenBudget: 1200,
		SummaryTopK: 4, SummaryRefresher: refresher,
	}, graph)
	seedCorpus(t, r, kv, vec, []testDoc{
		{"a-1", docID, "Employees receive twenty days of annual leave each calendar year. Unused leave may roll over."},
	})

	res, err := r.Search(ctx, "What are the main themes across all documents?", Options{Mode: ModeGlobal, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if refresher.calls != 1 {
		t.Fatalf("summary refresher calls = %d, want 1", refresher.calls)
	}
	if res.Mode != ModeGlobal || len(res.Summaries) == 0 {
		t.Fatalf("global result = %+v, want summaries", res)
	}
	if len(res.Hits) == 0 || res.Hits[0].DocID != docID {
		t.Fatalf("global supporting hits = %+v, want chunk from %s", res.Hits, docID)
	}
	if !strings.Contains(res.Context, "Dataset knowledge summaries:") || !strings.Contains(res.Context, "annual leave") {
		t.Fatalf("context missing compiled summary:\\n%s", res.Context)
	}
	if res.Tokens <= 0 || res.Tokens > 1200 {
		t.Fatalf("context tokens = %d, want within budget", res.Tokens)
	}
}

func TestAutoModeRoutesGlobalQuestions(t *testing.T) {
	ctx := context.Background()
	kv := chunking.NewMemoryKVStore()
	vec := chunking.NewMemoryVectorStore()
	emb := embedding.NewLocal(256)
	graph := chunking.NewMemoryGraphStore()
	refresher := &fakeSummaryRefresher{}
	r := New(kv, vec, emb, chunking.RuneTokenizer{}, Config{
		DefaultMode: ModeAuto, DefaultTopK: 5, MaxTopK: 10,
		VectorWeight: 0.5, KeywordWeight: 0.5, TokenBudget: 500,
		SummaryTopK: 4, SummaryRefresher: refresher,
	}, graph)
	seedCorpus(t, r, kv, vec, []testDoc{{"a-1", "a", "some document text"}})
	rec := chunking.SummaryRecord{
		ID: "community-root", Kind: chunking.SummaryKindCommunity, Level: 1,
		Title: "Dataset overview", Summary: "Main themes and summary of the corpus.",
		SourceIDs: []string{"a-1"},
	}
	b, _ := json.Marshal(rec)
	if err := kv.Upsert(ctx, chunking.NSCommunitySummaries, map[string][]byte{rec.ID: b}); err != nil {
		t.Fatal(err)
	}
	res, err := r.Search(ctx, "What are the main themes across all documents?", Options{TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != ModeGlobal || res.RequestedMode != ModeAuto || res.ModeReason == "" {
		t.Fatalf("auto global decision = mode %q requested %q reason %q", res.Mode, res.RequestedMode, res.ModeReason)
	}
	if len(res.Summaries) == 0 {
		t.Fatalf("auto global summaries = %+v", res.Summaries)
	}
	if refresher.calls != 1 {
		t.Fatalf("refresher calls = %d, want 1", refresher.calls)
	}
}
