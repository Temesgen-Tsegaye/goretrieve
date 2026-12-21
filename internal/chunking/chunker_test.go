package chunking

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestChunker() *Chunker {
	return &Chunker{
		Tokenizer: RuneTokenizer{},
		Embedder:  &FakeEmbedder{Dim: 8},
	}
}

func TestParseProcessOptions(t *testing.T) {
	opts, err := ParseProcessOptions("ietP")
	if err != nil {
		t.Fatalf("ParseProcessOptions: %v", err)
	}
	if !opts.Images || !opts.Tables || !opts.Equations || opts.Chunking != "P" || !opts.ChunkingExplicit {
		t.Fatalf("unexpected options: %+v", opts)
	}
	opts, err = ParseProcessOptions("R!")
	if err != nil {
		t.Fatalf("ParseProcessOptions R!: %v", err)
	}
	if opts.Chunking != "R" || !opts.SkipKG {
		t.Fatalf("unexpected options: %+v", opts)
	}
	if _, err := ParseProcessOptions("FR"); err == nil {
		t.Fatal("expected error for multiple chunk selectors")
	}
	if _, err := ParseProcessOptions("x"); err == nil {
		t.Fatal("expected error for unknown option")
	}
}

func TestResolveStrategyOptions(t *testing.T) {
	o, err := ResolveStrategyOptions("P", nil)
	if err != nil {
		t.Fatal(err)
	}
	if o.ChunkTokenSize != DefaultParagraphChunkTokenSize {
		t.Fatalf("P default size = %d", o.ChunkTokenSize)
	}
	o, err = ResolveStrategyOptions("F", map[string]any{
		"fixed_token": map[string]any{
			"chunk_token_size":         10,
			"chunk_overlap_token_size": 2,
			"split_by_character":       "\n",
			"split_by_character_only":  true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if o.ChunkTokenSize != 10 || o.ChunkOverlap != 2 || o.SplitByCharacter != "\n" || !o.SplitByCharacterOnly {
		t.Fatalf("unexpected options: %+v", o)
	}
	if _, err := ResolveStrategyOptions("F", map[string]any{"chunk_token_size": 4, "chunk_overlap_token_size": 4}); err == nil {
		t.Fatal("expected overlap validation error")
	}
	o, err = ResolveStrategyOptions("R", map[string]any{"separators": []any{"\n\n", "\n", " "}})
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Separators) != 3 {
		t.Fatalf("separators = %v", o.Separators)
	}
}

func TestFixedChunker(t *testing.T) {
	c := newTestChunker()
	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		FilePath:       "a.txt",
		Content:        "abcdefghij",
		ProcessOptions: "F",
		ChunkOptions: map[string]any{
			"chunk_token_size":         4,
			"chunk_overlap_token_size": 1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ChunkMethod != ChunkMethodFixed {
		t.Fatalf("method = %s", out.ChunkMethod)
	}
	want := []string{"abcd", "defg", "ghij"}
	if len(out.Ordered) != len(want) {
		t.Fatalf("got %d chunks: %+v", len(out.Ordered), out.Ordered)
	}
	for i, w := range want {
		if out.Ordered[i].Content != w {
			t.Errorf("chunk %d = %q want %q", i, out.Ordered[i].Content, w)
		}
		if out.Ordered[i].Tokens != 4 {
			t.Errorf("chunk %d tokens = %d", i, out.Ordered[i].Tokens)
		}
		if out.Ordered[i].ChunkOrderIndex != i {
			t.Errorf("chunk %d order = %d", i, out.Ordered[i].ChunkOrderIndex)
		}
	}
	m := BuildChunkMap(out.Ordered, "doc1", "a.txt", c.Tokenizer)
	if len(m) != 3 {
		t.Fatalf("chunk map len = %d", len(m))
	}
	if _, ok := m["doc1-chunk-000"]; !ok {
		t.Fatalf("missing positional key: %v", m)
	}
}

func TestFixedChunkerSplitByCharacter(t *testing.T) {
	c := newTestChunker()
	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		Content:        "aa|bb|cc",
		ProcessOptions: "F",
		ChunkOptions: map[string]any{
			"chunk_token_size":   2,
			"split_by_character": "|",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Ordered) != 3 || out.Ordered[0].Content != "aa" || out.Ordered[2].Content != "cc" {
		t.Fatalf("unexpected chunks: %+v", out.Ordered)
	}
	if _, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		Content:        "aa|bbbb",
		ProcessOptions: "F",
		ChunkOptions: map[string]any{
			"chunk_token_size":        2,
			"split_by_character":      "|",
			"split_by_character_only": true,
		},
	}); err == nil {
		t.Fatal("expected split_by_character_only overflow error")
	}
}

func TestRecursiveChunker(t *testing.T) {
	c := newTestChunker()
	content := "First paragraph with words.\n\nSecond paragraph is a bit longer here.\n\nThird paragraph."
	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		Content:        content,
		ProcessOptions: "R",
		ChunkOptions: map[string]any{
			"chunk_token_size":         30,
			"chunk_overlap_token_size": 0,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ChunkMethod != ChunkMethodRecursive {
		t.Fatalf("method = %s", out.ChunkMethod)
	}
	if len(out.Ordered) < 2 {
		t.Fatalf("expected multiple chunks: %+v", out.Ordered)
	}
	for i, ch := range out.Ordered {
		if ch.Tokens > 30 {
			t.Errorf("chunk %d tokens %d > 30", i, ch.Tokens)
		}
		if ch.Content == "" {
			t.Errorf("chunk %d empty", i)
		}
	}
	joined := ""
	for _, ch := range out.Ordered {
		joined += ch.Content
	}
	if !strings.Contains(joined, "First paragraph") || !strings.Contains(joined, "Third paragraph") {
		t.Fatalf("content lost: %q", joined)
	}
}

func TestSemanticVectorChunker(t *testing.T) {
	c := newTestChunker()
	content := "Cats sleep a lot. Cats purr softly. Quantum mechanics is complex! Quantum fields are strange?"
	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		Content:        content,
		ProcessOptions: "V",
		ChunkOptions: map[string]any{
			"chunk_token_size": 40,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ChunkMethod != ChunkMethodSemanticVector {
		t.Fatalf("method = %s", out.ChunkMethod)
	}
	if len(out.Ordered) == 0 {
		t.Fatal("no chunks")
	}
	for i, ch := range out.Ordered {
		if ch.Tokens > 40 {
			t.Errorf("chunk %d tokens %d > 40", i, ch.Tokens)
		}
	}
	c.Embedder = nil
	if _, err := c.Chunk(context.Background(), ChunkInput{
		DocID: "doc1", Content: content, ProcessOptions: "V",
	}); !errors.Is(err, ErrMissingEmbedder) {
		t.Fatalf("expected ErrMissingEmbedder, got %v", err)
	}
}

func TestCustomChunker(t *testing.T) {
	c := newTestChunker()
	c.CustomChunker = CustomChunkFunc(func(_ context.Context, in CustomChunkInput) ([]Chunk, error) {
		if in.Context.DocID != "doc1" {
			t.Errorf("doc id = %q", in.Context.DocID)
		}
		return []Chunk{{Content: "custom one"}, {Content: "custom two"}}, nil
	})
	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID: "doc1", FilePath: "a.txt", Content: "ignored", ProcessOptions: "C",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ChunkMethod != ChunkMethodCustom {
		t.Fatalf("method = %s", out.ChunkMethod)
	}
	if len(out.Ordered) != 2 || out.Ordered[1].Content != "custom two" {
		t.Fatalf("unexpected chunks: %+v", out.Ordered)
	}
	m := BuildChunkMap(out.Ordered, "doc1", "a.txt", c.Tokenizer)
	if _, ok := m["doc1-chunk-000"]; !ok {
		t.Fatalf("missing key: %v", m)
	}

	// Without a custom callback, C falls back to fixed-token chunking.
	c.CustomChunker = nil
	out, err = c.Chunk(context.Background(), ChunkInput{
		DocID: "doc1", Content: "hello world", ProcessOptions: "C",
		ChunkOptions: map[string]any{"chunk_token_size": 5, "chunk_overlap_token_size": 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ChunkMethod != ChunkMethodCustomFallback {
		t.Fatalf("method = %s", out.ChunkMethod)
	}
	if len(out.Ordered) != 3 {
		t.Fatalf("got %d chunks", len(out.Ordered))
	}
}

func writeSidecar(t *testing.T, dir, base string, blocks []Block, tables, drawings, equations map[string]map[string]any) string {
	t.Helper()
	blocksPath := filepath.Join(dir, base+".blocks.jsonl")
	var lines []string
	meta := map[string]any{"type": "meta", "format": "lightrag", "version": "1.0", "blocks": len(blocks)}
	mb, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	lines = append(lines, string(mb))
	for _, blk := range blocks {
		if blk.Type == "" {
			blk.Type = "content"
		}
		b, err := json.Marshal(blk)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}
	if err := os.WriteFile(blocksPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	write := func(ext, root string, items map[string]map[string]any) {
		if items == nil {
			return
		}
		data := map[string]any{"version": "1.0", root: items}
		b, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, base+ext), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".tables.json", "tables", tables)
	write(".drawings.json", "drawings", drawings)
	write(".equations.json", "equations", equations)
	return blocksPath
}

func TestParagraphSemanticChunker(t *testing.T) {
	dir := t.TempDir()
	blocks := []Block{
		{Type: "content", BlockID: "b1", Content: "# Intro\nFirst paragraph.", Heading: "Intro", Level: 1},
		{Type: "content", BlockID: "b2", Content: "Second short paragraph.", Heading: "Intro", Level: 1},
		{Type: "content", BlockID: "b3", Content: "# Methods\nMethod paragraph.", Heading: "Methods", Level: 1},
		{Type: "content", BlockID: "b4", Content: "# References\n[1] Citation.", Heading: "References", Level: 1},
	}
	blocksPath := writeSidecar(t, dir, "doc", blocks, nil, nil, nil)
	c := newTestChunker()

	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		FilePath:       "doc.md",
		BlocksPath:     blocksPath,
		ParseFormat:    ParseFormatLightRAG,
		ProcessOptions: "P",
		ChunkOptions: map[string]any{
			"paragraph_semantic": map[string]any{
				"chunk_token_size":         40,
				"chunk_overlap_token_size": 5,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ChunkMethod != ChunkMethodParagraphSemantic {
		t.Fatalf("method = %s", out.ChunkMethod)
	}
	if len(out.Ordered) == 0 {
		t.Fatal("no chunks")
	}
	sawIntroHeading := false
	sawRef := false
	for i, ch := range out.Ordered {
		if ch.Sidecar == nil || ch.Sidecar.Type != "block" || ch.Sidecar.ID == "" || len(ch.Sidecar.Refs) == 0 {
			t.Errorf("chunk %d missing sidecar refs: %+v", i, ch.Sidecar)
		}
		if ch.Heading != nil && ch.Heading.Heading == "Intro" {
			sawIntroHeading = true
		}
		if strings.Contains(ch.Content, "Citation") {
			sawRef = true
		}
		if ch.Tokens > 40 {
			t.Errorf("chunk %d tokens %d > 40", i, ch.Tokens)
		}
	}
	if !sawIntroHeading {
		t.Error("expected chunk heading Intro")
	}
	if !sawRef {
		t.Error("expected references block to be present when drop_references is off")
	}

	// drop_references=true drops the references block.
	out2, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		FilePath:       "doc.md",
		BlocksPath:     blocksPath,
		ParseFormat:    ParseFormatLightRAG,
		ProcessOptions: "P",
		ChunkOptions: map[string]any{
			"paragraph_semantic": map[string]any{
				"chunk_token_size": 40,
				"drop_references":  true,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range out2.Ordered {
		if strings.Contains(ch.Content, "Citation") {
			t.Fatalf("references not dropped: %+v", out2.Ordered)
		}
	}
}

func TestParagraphOversizedTableSplit(t *testing.T) {
	dir := t.TempDir()
	table := `<table id="tb-1" format="json">[["name","value"],["alpha","1"],["beta","2"],["gamma","3"],["delta","4"]]</table>`
	blocks := []Block{
		{Type: "content", BlockID: "t1", Content: "Lead text.\n\n" + table + "\n\nTrailing text.", Heading: "Data", Level: 1},
	}
	blocksPath := writeSidecar(t, dir, "doc", blocks, nil, nil, nil)
	c := newTestChunker()
	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		BlocksPath:     blocksPath,
		ParseFormat:    ParseFormatLightRAG,
		ProcessOptions: "P",
		ChunkOptions: map[string]any{
			"paragraph_semantic": map[string]any{
				"chunk_token_size": 100,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Ordered) < 2 {
		t.Fatalf("expected table split into multiple pieces, got %+v", out.Ordered)
	}
	for _, ch := range out.Ordered {
		if ch.Tokens > 100 {
			t.Errorf("chunk tokens %d > 100: %q", ch.Tokens, ch.Content)
		}
		if ch.Sidecar == nil || ch.Sidecar.ID != "t1" {
			t.Errorf("missing sidecar ref: %+v", ch.Sidecar)
		}
	}
}

func TestParagraphCorruptSidecarFails(t *testing.T) {
	dir := t.TempDir()
	blocksPath := filepath.Join(dir, "bad.blocks.jsonl")
	if err := os.WriteFile(blocksPath, []byte(`{"type":"meta"}`+"\n"+`{bad json`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := newTestChunker()
	_, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		BlocksPath:     blocksPath,
		ParseFormat:    ParseFormatLightRAG,
		ProcessOptions: "P",
	})
	var corrupt *BlocksSidecarCorruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("expected BlocksSidecarCorruptError, got %v", err)
	}

	// P degrades to R when no sidecar exists.
	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		BlocksPath:     filepath.Join(dir, "missing.blocks.jsonl"),
		ParseFormat:    ParseFormatLightRAG,
		ProcessOptions: "P",
		Content:        "one two three four five six seven eight nine ten",
		ChunkOptions: map[string]any{
			"paragraph_semantic": map[string]any{"chunk_token_size": 8},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ChunkMethod != ChunkMethodRecursive {
		t.Fatalf("method = %s, want recursive fallback", out.ChunkMethod)
	}
}

func TestMultimodalChunks(t *testing.T) {
	dir := t.TempDir()
	blocks := []Block{{Type: "content", BlockID: "b1", Content: "body", Heading: "Sec", Level: 1}}
	tables := map[string]map[string]any{
		"tb-1": {
			"id":             "tb-1",
			"heading":        "Sec",
			"footnotes":      []string{"note1", "note2"},
			"llm_cache_list": []string{"c1"},
			"llm_analyze_result": map[string]any{
				"status":      "success",
				"name":        "Inventory",
				"description": "Table of inventory items",
			},
		},
	}
	drawings := map[string]map[string]any{
		"im-1": {
			"id":      "im-1",
			"heading": "Sec",
			"llm_analyze_result": map[string]any{
				"status":      "success",
				"name":        "Diagram",
				"description": "A system diagram",
				"type":        "diagram",
			},
		},
		"im-2": {
			"id":                 "im-2",
			"llm_analyze_result": map[string]any{"status": "skipped"},
		},
	}
	equations := map[string]map[string]any{
		"eq-1": {
			"id":      "eq-1",
			"heading": "Sec",
			"llm_analyze_result": map[string]any{
				"status":      "success",
				"name":        "Energy",
				"description": "Mass energy relation",
				"equation":    "E = mc^2",
			},
		},
	}
	blocksPath := writeSidecar(t, dir, "doc", blocks, tables, drawings, equations)
	sidecar, err := ReadSidecar(blocksPath)
	if err != nil {
		t.Fatal(err)
	}
	tok := RuneTokenizer{}
	mm, err := BuildMMChunks(sidecar, "iteP", tok, "doc1", "doc.docx", 5, 200, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(mm) != 3 {
		t.Fatalf("got %d mm chunks: %+v", len(mm), mm)
	}
	if mm[0].ChunkID != "doc1-mm-drawing-000" || mm[1].ChunkID != "doc1-mm-table-000" || mm[2].ChunkID != "doc1-mm-equation-000" {
		t.Fatalf("unexpected chunk ids: %s %s %s", mm[0].ChunkID, mm[1].ChunkID, mm[2].ChunkID)
	}
	if !strings.Contains(mm[0].Content, "[Image Name]Diagram\n[Image Type]diagram") {
		t.Errorf("drawing content = %q", mm[0].Content)
	}
	if !strings.Contains(mm[1].Content, "[Table Name]Inventory") || !strings.Contains(mm[1].Content, "[Table Footnotes]note1; note2") {
		t.Errorf("table content = %q", mm[1].Content)
	}
	if len(mm[1].LLMCacheList) != 1 || mm[1].LLMCacheList[0] != "c1" {
		t.Errorf("cache list = %v", mm[1].LLMCacheList)
	}
	if !strings.Contains(mm[2].Content, "E = mc^2\n[Equation Name]Energy") {
		t.Errorf("equation content = %q", mm[2].Content)
	}
	if mm[2].Sidecar == nil || mm[2].Sidecar.Type != "equation" || mm[2].Sidecar.ID != "eq-1" {
		t.Errorf("equation sidecar = %+v", mm[2].Sidecar)
	}

	// Disabled modalities are skipped.
	mmTables, err := BuildMMChunks(sidecar, "t", tok, "doc1", "doc.docx", 0, 200, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(mmTables) != 1 || !strings.HasPrefix(mmTables[0].ChunkID, "doc1-mm-table-") {
		t.Fatalf("unexpected table chunks: %+v", mmTables)
	}

	// Failure is an error.
	sidecar.Tables["tb-1"].LLMAnalyzeResult.Status = "failure"
	if _, err := BuildMMChunks(sidecar, "t", tok, "doc1", "doc.docx", 0, 200, 10); err == nil {
		t.Fatal("expected multimodal failure error")
	} else {
		var me *MultimodalAnalysisError
		if !errors.As(err, &me) {
			t.Fatalf("error type = %T", err)
		}
	}

	// Description truncation obeys max token budget.
	sidecar.Tables["tb-1"].LLMAnalyzeResult.Status = "success"
	sidecar.Tables["tb-1"].LLMAnalyzeResult.Description = strings.Repeat("word ", 80)
	mmTrunc, err := BuildMMChunks(sidecar, "t", tok, "doc1", "doc.docx", 0, 80, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(mmTrunc) != 1 || mmTrunc[0].Tokens > 80 {
		t.Fatalf("truncation failed: %+v", mmTrunc)
	}
}

func TestRecursiveBackfillPreservesBlockBoundaries(t *testing.T) {
	dir := t.TempDir()
	longBlock := strings.Repeat("truck 3-AA-39126 departed Addis odo 261976 km ", 6)
	blocks := []Block{
		{Type: "content", BlockID: "b1", Content: "FIELD LOGBOOK VOLUME 01"},
		{Type: "content", BlockID: "b2", Content: longBlock},
		{Type: "content", BlockID: "b3", Content: "FIELD LOGBOOK VOLUME 02"},
		{Type: "content", BlockID: "b4", Content: "Page 2 final entry"},
	}
	blocksPath := writeSidecar(t, dir, "doc", blocks, nil, nil, nil)
	sidecar, err := ReadSidecar(blocksPath)
	if err != nil {
		t.Fatal(err)
	}
	content := sidecar.MergedContent()

	pieces := splitRecursive(RuneTokenizer{}, content, 60, defaultRSeparators)
	if got := strings.Join(pieces, ""); got != content {
		t.Fatalf("recursive split lost whitespace:\n got %q\nwant %q", got, content)
	}

	c := newTestChunker()
	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		FilePath:       "logbook.pdf",
		BlocksPath:     blocksPath,
		ParseFormat:    ParseFormatLightRAG,
		Content:        content,
		ProcessOptions: "R",
		ChunkOptions: map[string]any{
			"chunk_token_size":         60,
			"chunk_overlap_token_size": 12,
		},
	})
	if err != nil {
		t.Fatalf("recursive chunking with sidecar refs: %v", err)
	}
	if len(out.Ordered) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(out.Ordered))
	}
	seen := map[string]bool{}
	for _, ch := range out.Ordered {
		if ch.Sidecar == nil || len(ch.Sidecar.Refs) == 0 {
			t.Fatalf("chunk missing sidecar ref: %+v", ch)
		}
		for _, ref := range ch.Sidecar.Refs {
			seen[ref.ID] = true
		}
	}
	for _, id := range []string{"b1", "b2", "b3", "b4"} {
		if !seen[id] {
			t.Errorf("missing sidecar ref %q in %+v", id, out.Ordered)
		}
	}
}

func TestBackfillChunkRefs(t *testing.T) {
	dir := t.TempDir()
	blocks := []Block{
		{Type: "content", BlockID: "b1", Content: "alpha beta gamma"},
		{Type: "content", BlockID: "b2", Content: "delta epsilon zeta"},
	}
	blocksPath := writeSidecar(t, dir, "doc", blocks, nil, nil, nil)
	c := newTestChunker()
	// Use F over the merged sidecar content.
	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID:          "doc1",
		FilePath:       "a.txt",
		BlocksPath:     blocksPath,
		ParseFormat:    ParseFormatLightRAG,
		Content:        "alpha beta gamma\n\ndelta epsilon zeta",
		ProcessOptions: "F",
		ChunkOptions: map[string]any{
			"chunk_token_size":         15,
			"chunk_overlap_token_size": 0,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Ordered) == 0 {
		t.Fatal("no chunks")
	}
	foundB1, foundB2 := false, false
	for _, ch := range out.Ordered {
		if ch.Sidecar == nil {
			t.Fatalf("chunk missing sidecar ref: %+v", ch)
		}
		for _, r := range ch.Sidecar.Refs {
			if r.ID == "b1" {
				foundB1 = true
			}
			if r.ID == "b2" {
				foundB2 = true
			}
		}
	}
	if !foundB1 || !foundB2 {
		t.Fatalf("refs missing: b1=%v b2=%v chunks=%+v", foundB1, foundB2, out.Ordered)
	}

	// A chunk not present in the sidecar must fail.
	sidecar, err := ReadSidecar(blocksPath)
	if err != nil {
		t.Fatal(err)
	}
	bad := []Chunk{{Content: "not in sidecar", ChunkOrderIndex: 0}}
	var matchErr *ChunkBlockMatchError
	if err := BackfillChunkRefs(bad, sidecar); !errors.As(err, &matchErr) {
		t.Fatalf("expected ChunkBlockMatchError, got %v", err)
	}
}

func TestEmbeddingLimitSplit(t *testing.T) {
	c := newTestChunker()
	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID:                 "doc1",
		Content:               "abcdefghij",
		ProcessOptions:        "F",
		EmbeddingTokenLimit:   4,
		EmbeddingChunkOverlap: 0,
		ChunkOptions: map[string]any{
			"chunk_token_size":         100,
			"chunk_overlap_token_size": 0,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.HardFallbackSplit == "" {
		t.Fatal("expected hard fallback split metadata")
	}
	if len(out.Ordered) != 3 {
		t.Fatalf("got %d chunks: %+v", len(out.Ordered), out.Ordered)
	}
	for i, ch := range out.Ordered {
		if ch.Tokens > 4 {
			t.Errorf("chunk %d tokens %d > 4", i, ch.Tokens)
		}
	}
	// Split children preserve sidecar refs and heading.
	dir := t.TempDir()
	blocks := []Block{{Type: "content", BlockID: "b1", Content: strings.Repeat("abcd", 5), Heading: "H", Level: 1}}
	blocksPath := writeSidecar(t, dir, "doc", blocks, nil, nil, nil)
	out2, err := c.Chunk(context.Background(), ChunkInput{
		DocID:                 "doc1",
		BlocksPath:            blocksPath,
		ParseFormat:           ParseFormatLightRAG,
		ProcessOptions:        "P",
		EmbeddingTokenLimit:   5,
		EmbeddingChunkOverlap: 0,
		ChunkOptions: map[string]any{
			"paragraph_semantic": map[string]any{"chunk_token_size": 100},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out2.Ordered) < 2 {
		t.Fatalf("expected split chunks: %+v", out2.Ordered)
	}
	for _, ch := range out2.Ordered {
		if ch.Sidecar == nil || ch.Sidecar.ID != "b1" {
			t.Errorf("lost sidecar ref: %+v", ch)
		}
		if ch.Heading == nil || ch.Heading.Heading != "H" {
			t.Errorf("lost heading: %+v", ch)
		}
	}
}

func TestChunkMapCollisionGuard(t *testing.T) {
	chunks := []Chunk{
		{ChunkID: "custom", Content: "same"},
		{ChunkID: "custom", Content: "other"},
	}
	m := BuildChunkMap(chunks, "doc1", "a.txt", nil)
	if len(m) != 2 {
		t.Fatalf("expected collision guard to retain both chunks: %v", m)
	}
	if _, ok := m["doc1-custom"]; !ok {
		t.Fatalf("missing explicit key: %v", m)
	}
	// Explicit chunk_id already prefixed is preserved.
	m2 := BuildChunkMap([]Chunk{{ChunkID: "doc1-mm-table-000", Content: "x"}}, "doc1", "a.txt", nil)
	if _, ok := m2["doc1-mm-table-000"]; !ok {
		t.Fatalf("missing prefixed key: %v", m2)
	}
}

func TestSplitSentencesExact(t *testing.T) {
	text := "Hello world. 你好。Next sentence! Last one?"
	parts := splitSentencesExact(text)
	if len(parts) < 2 {
		t.Fatalf("expected multiple sentences: %v", parts)
	}
	if strings.Join(parts, "") != text {
		t.Fatalf("sentences do not concatenate to input: %q", parts)
	}
}

func TestOptionsErrorPropagation(t *testing.T) {
	c := newTestChunker()
	out, err := c.Chunk(context.Background(), ChunkInput{
		DocID: "d", Content: "abc", ProcessOptions: "",
		ChunkOptions: map[string]any{"chunk_token_size": 0},
	})
	if err == nil {
		t.Fatalf("expected error, got %+v", out)
	}
	if !errors.Is(err, ErrChunkOptions) {
		t.Fatalf("error = %v", err)
	}
	_ = fmt.Sprint()
}
