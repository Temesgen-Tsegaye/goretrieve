package chunking

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

type fakeMultimodalAnalyzer struct {
	calls map[string]int
}

func (f *fakeMultimodalAnalyzer) Analyze(_ context.Context, in MultimodalAnalyzeInput) (*AnalyzeResult, error) {
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[in.Kind]++
	switch in.Kind {
	case "table":
		return &AnalyzeResult{Status: "success", Name: "Sales table", Description: "Revenue by region"}, nil
	case "drawing":
		return &AnalyzeResult{Status: "success", Name: "Org chart", Description: "Reporting lines", Type: "diagram"}, nil
	case "equation":
		return &AnalyzeResult{Status: "success", Name: "ROI formula", Description: "Return on investment", Equation: in.Content}, nil
	default:
		return &AnalyzeResult{Status: "skipped"}, nil
	}
}

func TestPipelineMultimodalAnalyzerPopulatesAndPersistsSidecarResults(t *testing.T) {
	dir := t.TempDir()
	blocks := []Block{{Type: "content", BlockID: "b1", Content: "A document with a table and figure.", Heading: "Sec", Level: 1}}
	tables := map[string]map[string]any{
		"tb-1": {"id": "tb-1", "content": `[["Region","Revenue"],["East","100"]]`, "caption": "Sales"},
	}
	drawings := map[string]map[string]any{
		"dr-1": {"id": "dr-1", "caption": "Org chart", "path": "assets/chart.png"},
	}
	blocksPath := writeSidecar(t, dir, "doc", blocks, tables, drawings, nil)
	p, kv, _, _ := newTestPipeline(t)
	analyzer := &fakeMultimodalAnalyzer{}
	p.cfg.MultimodalAnalyzer = analyzer

	input := DocumentInput{
		DocID: "docmm2", FilePath: "doc.docx", BlocksPath: blocksPath,
		ParseFormat: ParseFormatLightRAG, ProcessOptions: "itP",
		ChunkOptions: map[string]any{"paragraph_semantic": map[string]any{"chunk_token_size": 200}},
	}
	res, err := p.ProcessDocument(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if res.MMChunks != 2 {
		t.Fatalf("mm chunks = %d, want 2", res.MMChunks)
	}
	if analyzer.calls["table"] != 1 || analyzer.calls["drawing"] != 1 {
		t.Fatalf("analyzer calls = %+v", analyzer.calls)
	}
	if analyzer.calls["equation"] != 0 {
		t.Fatalf("equation analysis should not run when option e is off: %+v", analyzer.calls)
	}

	// Results were persisted back into the modality JSON wrappers.
	raw, err := os.ReadFile(filepath.Join(dir, "doc.tables.json"))
	if err != nil {
		t.Fatal(err)
	}
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		t.Fatal(err)
	}
	if _, ok := wrapper["version"]; !ok {
		t.Fatalf("tables sidecar wrapper lost metadata: %s", raw)
	}
	var parsed struct {
		Tables map[string]SidecarObject `json:"tables"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	got := parsed.Tables["tb-1"]
	if got.LLMAnalyzeResult == nil || got.LLMAnalyzeResult.Status != "success" || got.LLMAnalyzeResult.Name != "Sales table" {
		t.Fatalf("persisted analysis = %+v", got.LLMAnalyzeResult)
	}

	// Reprocessing reuses the persisted results without calling the analyzer.
	if _, err := p.ProcessDocument(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if analyzer.calls["table"] != 1 || analyzer.calls["drawing"] != 1 {
		t.Fatalf("analyzer was re-invoked on persisted results: %+v", analyzer.calls)
	}
	// A table/equation failure from the analyzer is surfaced by BuildMMChunks.
	sidecar := &Sidecar{
		Tables: map[string]SidecarObject{
			"bad": {ID: "bad", LLMAnalyzeResult: &AnalyzeResult{Status: "failure", Message: "vlm down"}},
		},
	}
	if _, err := BuildMMChunks(sidecar, "t", RuneTokenizer{}, "d", "f.docx", 0, 100, 10); err == nil {
		t.Fatal("expected multimodal failure error")
	}
	_ = fmt.Sprint(kv)
}
