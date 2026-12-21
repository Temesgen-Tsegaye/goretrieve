package ingest

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goretrieve/internal/app"
	"goretrieve/internal/document"
	"goretrieve/internal/parser"
)

func TestSniffExtensionlessAndMisnamed(t *testing.T) {
	dir := t.TempDir()
	notes := writeFile(t, filepath.Join(dir, "NOTES"), "call Almaz re: insurance renewal")
	if got := sniffExtension(notes); got != "txt" {
		t.Errorf("sniff NOTES = %q, want txt", got)
	}
	// A DOCX named .pdf should be sniffed as docx.
	docx := filepath.Join(dir, "weird.pdf")
	f, err := os.Create(docx)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("word/document.xml")
	_, _ = w.Write([]byte(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>Hello</w:t></w:r></w:p></w:body></w:document>`))
	_ = zw.Close()
	_ = f.Close()
	if got := sniffExtension(docx); got != "docx" {
		t.Errorf("sniff misnamed docx = %q, want docx", got)
	}

	out := filepath.Join(dir, "out")
	reg, err := app.Build(parser.Default())
	if err != nil {
		t.Fatal(err)
	}
	orch, err := New(Options{Registry: reg, OutputDir: out, Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	results, err := orch.Run(context.Background(), []string{notes, docx})
	if err != nil {
		t.Fatal(err)
	}
	if Failed(results) {
		t.Fatalf("results: %+v", results)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d", len(results))
	}
	for _, r := range results {
		if r.Parser == "" || r.Output == "" {
			t.Errorf("unexpected result: %+v", r)
		}
	}
	if !strings.Contains(results[0].Reason, "content sniffed") {
		t.Errorf("NOTES reason = %q", results[0].Reason)
	}
	if !strings.Contains(results[1].Reason, "content sniffed as .docx") {
		t.Errorf("misnamed reason = %q", results[1].Reason)
	}
}

func TestZipArchiveExpansionAndDedupe(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bundle.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("2025/summary.txt")
	_, _ = w.Write([]byte("2025 revenue: ETB 131 million.\n"))
	zw.Close()
	f.Close()

	nestedPath := filepath.Join(dir, "outer.zip")
	nf, err := os.Create(nestedPath)
	if err != nil {
		t.Fatal(err)
	}
	nzw := zip.NewWriter(nf)
	// duplicate content at two paths
	w, _ = nzw.Create("a/summary.txt")
	_, _ = w.Write([]byte("same content"))
	w, _ = nzw.Create("b/copy.txt")
	_, _ = w.Write([]byte("same content"))
	_ = nzw.Close()
	_ = nf.Close()

	out := filepath.Join(dir, "out")
	reg, _ := app.Build(parser.Default())
	orch, _ := New(Options{Registry: reg, OutputDir: out, Workers: 1})
	results, err := orch.Run(context.Background(), []string{zipPath, nestedPath})
	if err != nil {
		t.Fatal(err)
	}
	if Failed(results) {
		t.Fatalf("failed: %+v", results)
	}
	var summary, duplicateOf string
	var summaryMeta document.Metadata
	for _, r := range results {
		if strings.HasSuffix(r.File, "summary.txt") && strings.Contains(r.File, "bundle.zip!") {
			summary = r.Output
			summaryMeta = readMeta(t, r.MetadataPath)
		}
		if r.DuplicateOf != "" {
			duplicateOf = r.DuplicateOf
		}
	}
	if summary == "" {
		t.Fatalf("zip entry not ingested: %+v", results)
	}
	if duplicateOf == "" {
		t.Errorf("expected duplicate content to be skipped: %+v", results)
	}
	if archive, _ := summaryMeta.Extra["archive"].(string); filepath.Base(archive) != "bundle.zip" ||
		summaryMeta.Extra["archive_path"] != "2025/summary.txt" {
		t.Errorf("archive metadata = %+v, want bundle.zip and 2025/summary.txt", summaryMeta.Extra)
	}
}

func TestZipSlipRejected(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "evil.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("../../escape.txt")
	_, _ = w.Write([]byte("evil"))
	zw.Close()
	f.Close()

	reg, _ := app.Build(parser.Default())
	orch, _ := New(Options{Registry: reg, OutputDir: filepath.Join(dir, "out"), Workers: 1})
	results, err := orch.Run(context.Background(), []string{zipPath})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 || results[0].Err == nil {
		t.Fatalf("expected zip-slip error, got %+v", results)
	}
	if !strings.Contains(results[0].Err.Error(), "unsafe zip entry") {
		t.Errorf("error = %v", results[0].Err)
	}
}
