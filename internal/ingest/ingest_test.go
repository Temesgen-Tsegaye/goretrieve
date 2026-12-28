package ingest

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"goretrieve/internal/app"
	"goretrieve/internal/document"
	"goretrieve/internal/parser"
)

func writeFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func newOrch(t *testing.T, cfg parser.Config, output string, mutate func(*Options)) *Orchestrator {
	t.Helper()
	reg, err := app.Build(cfg)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{
		Registry:  reg,
		OutputDir: output,
		Workers:   2,
	}
	if mutate != nil {
		mutate(&opts)
	}
	orch, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return orch
}

func readBlocks(t *testing.T, path string) []document.ContentBlock {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []document.ContentBlock
	dec := json.NewDecoder(strings.NewReader(string(data)))
	for dec.More() {
		var b document.ContentBlock
		if err := dec.Decode(&b); err != nil {
			t.Fatalf("decode block: %v", err)
		}
		out = append(out, b)
	}
	return out
}

func readMeta(t *testing.T, path string) document.Metadata {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m document.Metadata
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRunWritesJSONLAndMetadata(t *testing.T) {
	dir := t.TempDir()
	txt := writeFile(t, filepath.Join(dir, "a.txt"), "one\n\ntwo")
	md := writeFile(t, filepath.Join(dir, "b.md"), "# Title\n\nBody")
	out := filepath.Join(dir, "out")

	orch := newOrch(t, parser.Default(), out, nil)
	results, err := orch.Run(context.Background(), []string{txt, md})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if Failed(results) {
		t.Fatalf("results: %+v", results)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d", len(results))
	}

	if results[0].Parser != "internal" || results[0].Blocks != 2 {
		t.Errorf("txt result = %+v", results[0])
	}
	docDir := filepath.Join(out, results[0].DocID)
	if results[0].Output != filepath.Join(docDir, "content.jsonl") ||
		results[0].MetadataPath != filepath.Join(docDir, "meta.json") ||
		results[0].SidecarPath != filepath.Join(docDir, "parsed") {
		t.Errorf("unexpected per-document layout: %+v", results[0])
	}
	blocks := readBlocks(t, results[0].Output)
	if len(blocks) != 2 || blocks[0].Content != "one" || blocks[1].Content != "two" {
		t.Errorf("txt blocks = %+v", blocks)
	}
	meta := readMeta(t, results[0].MetadataPath)
	if meta.Engine != "internal" || meta.ParseFormat != "raw" {
		t.Errorf("txt meta = %+v", meta)
	}

	if results[1].Parser != "internal" || results[1].Blocks != 2 {
		t.Errorf("md result = %+v", results[1])
	}
	blocks = readBlocks(t, results[1].Output)
	if blocks[0].Type != document.TypeHeading || blocks[0].Content != "Title" {
		t.Errorf("md blocks = %+v", blocks)
	}
	meta = readMeta(t, results[1].MetadataPath)
	if meta.Engine != "internal" || meta.ParseFormat != "structured" {
		t.Errorf("md meta = %+v", meta)
	}

	abs, _ := filepath.Abs(txt)
	if results[0].DocID != DefaultDocID(abs) {
		t.Errorf("doc id = %q, want %q", results[0].DocID, DefaultDocID(abs))
	}
}

func TestRunWritesSidecarsAndAssets(t *testing.T) {
	dir := t.TempDir()
	png := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	src := writeFile(t, filepath.Join(dir, "a.md"),
		"# Title\n\n![cat](data:image/png;base64,"+png+")\n\n| A | B |\n| --- | --- |\n| 1 | 2 |\n")
	out := filepath.Join(dir, "out")

	orch := newOrch(t, parser.Default(), out, nil)
	results, err := orch.Run(context.Background(), []string{src})
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Err != nil {
		t.Fatalf("result err = %v", results[0].Err)
	}
	if results[0].SidecarPath == "" {
		t.Fatal("SidecarPath is empty")
	}
	for _, name := range []string{
		"blocks.jsonl", "meta.json", "tables.json", "drawings.json",
		"document.md",
	} {
		if _, err := os.Stat(filepath.Join(results[0].SidecarPath, name)); err != nil {
			t.Errorf("missing sidecar %s: %v", name, err)
		}
	}
	assets, err := filepath.Glob(filepath.Join(results[0].SidecarPath, "assets", "*"))
	if err != nil || len(assets) != 1 {
		t.Fatalf("assets = %v, err = %v", assets, err)
	}
	asset, err := os.ReadFile(assets[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(asset), "\x89PNG") {
		t.Errorf("asset is not PNG data")
	}

	data, err := os.ReadFile(filepath.Join(results[0].SidecarPath, "blocks.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 4 {
		t.Fatalf("sidecar blocks lines = %d, want 4\n%s", len(lines), data)
	}
	var head map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &head); err != nil {
		t.Fatal(err)
	}
	if head["type"] != "meta" || head["blocks"] != float64(3) {
		t.Errorf("sidecar meta = %v", head)
	}

	var tables struct {
		Tables map[string]struct {
			Content string `json:"content"`
		} `json:"tables"`
	}
	tableData, err := os.ReadFile(filepath.Join(results[0].SidecarPath, "tables.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(tableData, &tables); err != nil {
		t.Fatal(err)
	}
	if len(tables.Tables) != 1 {
		t.Fatalf("tables = %+v", tables)
	}
	for _, tbl := range tables.Tables {
		if !strings.Contains(tbl.Content, `"A"`) || !strings.Contains(tbl.Content, `"2"`) {
			t.Errorf("table content = %s", tbl.Content)
		}
	}
}

func TestDocWriterEquationSidecar(t *testing.T) {
	dir := t.TempDir()
	w, err := newDocWriter(context.Background(), dir, "doc_eq", false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.abort()
	if err := w.WriteBlock(context.Background(), document.ContentBlock{
		ID:      "doc_eq#0",
		Type:    document.TypeEquation,
		Content: "E=mc^2",
		Source:  &document.SourceRef{Page: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.commit(&document.Metadata{
		DocID:       "doc_eq",
		Path:        "paper.docx",
		Engine:      "internal",
		ParseFormat: "structured",
	}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "doc_eq", "parsed", "equations.json"))
	if err != nil {
		t.Fatal(err)
	}
	var eqs struct {
		Equations map[string]struct {
			Content string `json:"content"`
			Format  string `json:"format"`
		} `json:"equations"`
	}
	if err := json.Unmarshal(data, &eqs); err != nil {
		t.Fatal(err)
	}
	eq, ok := eqs.Equations["doc_eq#0"]
	if !ok || eq.Content != "E=mc^2" || eq.Format != "latex" {
		t.Errorf("equations = %+v", eqs)
	}
}

func TestDocWriterRejectsEscapingArtifact(t *testing.T) {
	dir := t.TempDir()
	w, err := newDocWriter(context.Background(), dir, "doc_bad", false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.abort()
	if err := w.WriteArtifact(context.Background(), "../escape.txt", []byte("x")); err == nil {
		t.Fatal("expected invalid artifact path error")
	}
}

func TestRunDirectoryRecursive(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "root.txt"), "root")
	writeFile(t, filepath.Join(dir, "sub", "nested.txt"), "nested")

	orch := newOrch(t, parser.Default(), filepath.Join(t.TempDir(), "out"), nil)
	results, err := orch.Run(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || filepath.Base(results[0].File) != "root.txt" {
		t.Fatalf("non-recursive results = %+v", results)
	}

	orch = newOrch(t, parser.Default(), filepath.Join(t.TempDir(), "out"), func(o *Options) { o.Recursive = true })
	results, err = orch.Run(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("recursive results = %d, want 2", len(results))
	}
	names := []string{filepath.Base(results[0].File), filepath.Base(results[1].File)}
	sort.Strings(names)
	if strings.Join(names, ",") != "nested.txt,root.txt" {
		t.Errorf("names = %v", names)
	}
}

func TestRunSkipsOutputDirectory(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "one")
	out := filepath.Join(dir, "extracted")
	writeFile(t, filepath.Join(out, "old.jsonl"), "{}\n")

	orch := newOrch(t, parser.Default(), out, func(o *Options) { o.Recursive = true })
	results, err := orch.Run(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || filepath.Base(results[0].File) != "a.txt" {
		t.Fatalf("results = %+v", results)
	}
}

func TestRunDryRun(t *testing.T) {
	dir := t.TempDir()
	txt := writeFile(t, filepath.Join(dir, "a.txt"), "one")
	png := writeFile(t, filepath.Join(dir, "img.png"), "png")
	out := filepath.Join(dir, "out")

	orch := newOrch(t, parser.Default(), out, func(o *Options) { o.DryRun = true })
	results, err := orch.Run(context.Background(), []string{txt, png})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d", len(results))
	}
	if results[0].Parser != "internal" || results[0].Reason != "default parser" {
		t.Errorf("txt plan = %+v", results[0])
	}
	if !errors.Is(results[1].Err, parser.ErrUnavailable) {
		t.Errorf("png plan err = %v, want ErrUnavailable", results[1].Err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("dry run created output directory")
	}
}

func TestRunOverwrite(t *testing.T) {
	dir := t.TempDir()
	txt := writeFile(t, filepath.Join(dir, "a.txt"), "one")
	out := filepath.Join(dir, "out")

	orch := newOrch(t, parser.Default(), out, nil)
	if _, err := orch.Run(context.Background(), []string{txt}); err != nil {
		t.Fatal(err)
	}
	docDir := filepath.Join(out, DefaultDocID(mustAbs(t, txt)))
	if _, err := os.Stat(filepath.Join(docDir, "parsed")); err != nil {
		t.Fatalf("sidecar missing after first run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(docDir, "content.jsonl")); err != nil {
		t.Fatalf("content missing after first run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(docDir, "meta.json")); err != nil {
		t.Fatalf("metadata missing after first run: %v", err)
	}

	orch = newOrch(t, parser.Default(), out, nil)
	results, err := orch.Run(context.Background(), []string{txt})
	if err != nil {
		t.Fatal(err)
	}
	var exists *OutputExistsError
	if !errors.As(results[0].Err, &exists) {
		t.Fatalf("second run err = %v, want OutputExistsError", results[0].Err)
	}

	orch = newOrch(t, parser.Default(), out, func(o *Options) { o.Overwrite = true })
	results, err = orch.Run(context.Background(), []string{txt})
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Err != nil {
		t.Fatalf("overwrite err = %v", results[0].Err)
	}
	if blocks := readBlocks(t, results[0].Output); len(blocks) != 1 {
		t.Errorf("blocks = %+v", blocks)
	}
	if results[0].SidecarPath == "" {
		t.Errorf("sidecar path missing after overwrite")
	}
}

func mustAbs(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestRunParserFailureLeavesNoOutput(t *testing.T) {
	dir := t.TempDir()
	txt := writeFile(t, filepath.Join(dir, "a.txt"), "one\n\ntwo")
	out := filepath.Join(dir, "out")

	cfg := parser.Default()
	cfg.Limits.MaxBlocks = 1
	orch := newOrch(t, cfg, out, nil)
	results, err := orch.Run(context.Background(), []string{txt})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(results[0].Err, parser.ErrBlockLimit) {
		t.Fatalf("err = %v, want ErrBlockLimit", results[0].Err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".jsonl") || strings.HasSuffix(e.Name(), ".meta.json") ||
			strings.Contains(e.Name(), ".parsed") || strings.Contains(e.Name(), ".tmp") {
			t.Errorf("leftover output %q", e.Name())
		}
	}
}

func TestDefaultDocIDStable(t *testing.T) {
	a := DefaultDocID("/tmp/a.txt")
	b := DefaultDocID("/tmp/a.txt")
	c := DefaultDocID("/tmp/b.txt")
	if a != b || a == c {
		t.Errorf("ids = %q %q %q", a, b, c)
	}
	if !strings.HasPrefix(a, "doc_") || len(a) != len("doc_")+16 {
		t.Errorf("id = %q", a)
	}
}

type fakeConverter struct {
	target  string
	err     error
	calls   int
	cleaned bool
}

func (f *fakeConverter) Convert(context.Context, string) (string, func(), error) {
	f.calls++
	if f.err != nil {
		return "", nil, f.err
	}
	return f.target, func() { f.cleaned = true }, nil
}

func writeDocx(t *testing.T, path string) string {
	t.Helper()
	doc := `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
		`<w:body><w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Title</w:t></w:r></w:p>` +
		`<w:p><w:r><w:t>Body</w:t></w:r></w:p></w:body></w:document>`
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunConvertsLegacyWithOriginalProvenance(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, filepath.Join(dir, "legacy.doc"), "old binary")
	docx := writeDocx(t, filepath.Join(t.TempDir(), "converted.docx"))
	fc := &fakeConverter{target: docx}

	orch := newOrch(t, parser.Default(), filepath.Join(dir, "out"), func(o *Options) {
		o.LegacyConverter = fc
	})
	results, err := orch.Run(context.Background(), []string{src})
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Err != nil {
		t.Fatalf("result err = %v", results[0].Err)
	}
	if fc.calls != 1 {
		t.Errorf("converter calls = %d", fc.calls)
	}
	if results[0].Parser != "internal" || results[0].ConvertedFrom != src {
		t.Errorf("result = %+v", results[0])
	}
	if !strings.Contains(results[0].Reason, "converted from .doc") {
		t.Errorf("reason = %q", results[0].Reason)
	}

	blocks := readBlocks(t, results[0].Output)
	if len(blocks) != 2 || blocks[0].Type != document.TypeHeading {
		t.Fatalf("blocks = %+v", blocks)
	}
	if blocks[0].Source.Path != src || blocks[1].Source.Path != src {
		t.Errorf("block provenance = %q, %q; want %q", blocks[0].Source.Path, blocks[1].Source.Path, src)
	}
	meta := readMeta(t, results[0].MetadataPath)
	if meta.Path != src || meta.Engine != "internal" {
		t.Errorf("meta = %+v", meta)
	}
	if !fc.cleaned {
		t.Error("conversion cleanup was not called")
	}
}

func TestRunConverterFailure(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, filepath.Join(dir, "legacy.doc"), "old binary")
	out := filepath.Join(dir, "out")
	fc := &fakeConverter{err: errors.New("broken converter")}

	orch := newOrch(t, parser.Default(), out, func(o *Options) { o.LegacyConverter = fc })
	results, err := orch.Run(context.Background(), []string{src})
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Err == nil || !strings.Contains(results[0].Err.Error(), "broken converter") {
		t.Fatalf("err = %v", results[0].Err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".jsonl") {
			t.Errorf("leftover output %q", e.Name())
		}
	}
}

func TestRunDoesNotConvertModernFiles(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, filepath.Join(dir, "a.txt"), "text")
	fc := &fakeConverter{target: filepath.Join(dir, "never.docx")}

	orch := newOrch(t, parser.Default(), filepath.Join(dir, "out"), func(o *Options) { o.LegacyConverter = fc })
	results, err := orch.Run(context.Background(), []string{src})
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Err != nil || results[0].Parser != "internal" {
		t.Fatalf("result = %+v", results[0])
	}
	if fc.calls != 0 {
		t.Errorf("converter called for non-legacy file")
	}
}

func TestRunDryRunPlansLegacyConversion(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, filepath.Join(dir, "legacy.doc"), "old binary")
	fc := &fakeConverter{target: "unused"}

	orch := newOrch(t, parser.Default(), filepath.Join(dir, "out"), func(o *Options) {
		o.DryRun = true
		o.LegacyConverter = fc
	})
	results, err := orch.Run(context.Background(), []string{src})
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Parser != "internal" || !strings.Contains(results[0].Reason, "will convert from .doc") {
		t.Errorf("plan = %+v", results[0])
	}
	if fc.calls != 0 {
		t.Errorf("dry-run converted files")
	}
}
