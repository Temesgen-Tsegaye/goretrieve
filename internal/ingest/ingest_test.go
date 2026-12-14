package ingest

import (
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

	if results[0].Parser != "basic" || results[0].Blocks != 2 {
		t.Errorf("txt result = %+v", results[0])
	}
	blocks := readBlocks(t, results[0].Output)
	if len(blocks) != 2 || blocks[0].Content != "one" || blocks[1].Content != "two" {
		t.Errorf("txt blocks = %+v", blocks)
	}
	meta := readMeta(t, results[0].MetadataPath)
	if meta.Engine != "basic" || meta.ParseFormat != "raw" {
		t.Errorf("txt meta = %+v", meta)
	}

	if results[1].Parser != "advanced" || results[1].Blocks != 2 {
		t.Errorf("md result = %+v", results[1])
	}
	blocks = readBlocks(t, results[1].Output)
	if blocks[0].Type != document.TypeHeading || blocks[0].Content != "Title" {
		t.Errorf("md blocks = %+v", blocks)
	}
	meta = readMeta(t, results[1].MetadataPath)
	if meta.Engine != "advanced" || meta.ParseFormat != "structured" {
		t.Errorf("md meta = %+v", meta)
	}

	abs, _ := filepath.Abs(txt)
	if results[0].DocID != DefaultDocID(abs) {
		t.Errorf("doc id = %q, want %q", results[0].DocID, DefaultDocID(abs))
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
	if results[0].Parser != "basic" || results[0].Reason != "default parser" {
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
		if strings.HasSuffix(e.Name(), ".jsonl") || strings.HasSuffix(e.Name(), ".meta.json") {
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
