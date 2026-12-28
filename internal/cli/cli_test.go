package cli

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goretrieve/internal/document"
)

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := NewRootCommand("test-version")
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

func TestIngestCommand(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(src, []byte("one\n\ntwo"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")

	got, err := runCLI(t, "ingest", "--output", out, src)
	if err != nil {
		t.Fatalf("execute: %v\n%s", err, got)
	}
	if !strings.Contains(got, "1 file(s): 1 ok, 0 failed") {
		t.Errorf("output = %q", got)
	}
	files, err := filepath.Glob(filepath.Join(out, "default", "*", "content.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("jsonl files = %v", files)
	}
}

func TestIngestDryRun(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(src, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")

	got, err := runCLI(t, "ingest", "--dry-run", "--output", out, src)
	if err != nil {
		t.Fatalf("execute: %v\n%s", err, got)
	}
	if !strings.Contains(got, "FILE") || !strings.Contains(got, "default parser") || !strings.Contains(got, "internal") {
		t.Errorf("plan = %q", got)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("dry run created %s", out)
	}
}

func TestIngestMissingInputFails(t *testing.T) {
	got, err := runCLI(t, "ingest", filepath.Join(t.TempDir(), "missing.txt"))
	if err == nil {
		t.Fatalf("expected error, output=%q", got)
	}
	if !strings.Contains(got, "FAIL") || !strings.Contains(err.Error(), "failed") {
		t.Errorf("output = %q, err = %v", got, err)
	}
}

func TestIngestRejectsInvalidFlags(t *testing.T) {
	if _, err := runCLI(t, "ingest", "--workers", "0", "a.txt"); err == nil {
		t.Error("workers=0 should fail")
	}
	if _, err := runCLI(t, "ingest", "--format", "xml", "a.txt"); err == nil {
		t.Error("unsupported format should fail")
	}
}

func TestParsersCommand(t *testing.T) {
	got, err := runCLI(t, "parsers")
	if err != nil {
		t.Fatalf("execute: %v\n%s", err, got)
	}
	for _, want := range []string{"ENGINE", "internal", "internal", "docling", "unavailable"} {
		if !strings.Contains(got, want) {
			t.Errorf("parsers output missing %q:\n%s", want, got)
		}
	}
}

func TestVersionCommand(t *testing.T) {
	got, err := runCLI(t, "version")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if strings.TrimSpace(got) != "test-version" {
		t.Errorf("version = %q", got)
	}
}

func writeDocxFixture(t *testing.T, path string) string {
	t.Helper()
	doc := `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
		`<w:body><w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Converted Title</w:t></w:r></w:p>` +
		`<w:p><w:r><w:t>Converted body</w:t></w:r></w:p></w:body></w:document>`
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

func writeFakeSoffice(t *testing.T) string {
	t.Helper()
	script := `#!/bin/sh
outdir=""
target=""
while [ $# -gt 0 ]; do
  case "$1" in
    --outdir) outdir="$2"; shift 2 ;;
    --convert-to) target="$2"; shift 2 ;;
    -*) shift ;;
    *) src="$1"; shift ;;
  esac
done
stem=$(basename "$src")
stem=${stem%.*}
cp "$FAKE_DOCX" "$outdir/$stem.$target"
`
	path := filepath.Join(t.TempDir(), "soffice")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestIngestConvertsLegacyFile(t *testing.T) {
	dir := t.TempDir()
	docx := writeDocxFixture(t, filepath.Join(t.TempDir(), "converted.docx"))
	t.Setenv("FAKE_DOCX", docx)
	script := writeFakeSoffice(t)

	src := filepath.Join(dir, "legacy.doc")
	if err := os.WriteFile(src, []byte("old binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")

	got, err := runCLI(t, "ingest", "--output", out, "--libreoffice", script, src)
	if err != nil {
		t.Fatalf("execute: %v\n%s", err, got)
	}
	if !strings.Contains(got, "1 file(s): 1 ok") {
		t.Errorf("output = %q", got)
	}

	files, err := filepath.Glob(filepath.Join(out, "default", "*", "content.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("jsonl files = %v, err = %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var block document.ContentBlock
	if err := json.Unmarshal(bytes.SplitN(data, []byte("\n"), 2)[0], &block); err != nil {
		t.Fatal(err)
	}
	if block.Type != document.TypeHeading || block.Content != "Converted Title" {
		t.Errorf("block = %+v", block)
	}
	if block.Source == nil || block.Source.Path != src {
		t.Errorf("source path = %+v, want %q", block.Source, src)
	}

	metaFiles, err := filepath.Glob(filepath.Join(out, "default", "*", "meta.json"))
	if err != nil || len(metaFiles) != 1 {
		t.Fatalf("meta files = %v, err = %v", metaFiles, err)
	}
	metaData, err := os.ReadFile(metaFiles[0])
	if err != nil {
		t.Fatal(err)
	}
	var meta document.Metadata
	if err := json.Unmarshal(metaData, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Path != src || meta.Engine != "internal" {
		t.Errorf("meta = %+v", meta)
	}
}

func TestIngestDryRunWithLegacyConverter(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FAKE_DOCX", writeDocxFixture(t, filepath.Join(t.TempDir(), "converted.docx")))
	script := writeFakeSoffice(t)
	src := filepath.Join(dir, "legacy.doc")
	if err := os.WriteFile(src, []byte("old binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := runCLI(t, "ingest", "--dry-run", "--libreoffice", script, src)
	if err != nil {
		t.Fatalf("execute: %v\n%s", err, got)
	}
	if !strings.Contains(got, "internal") || !strings.Contains(got, "will convert from .doc") {
		t.Errorf("plan = %q", got)
	}
}

func TestRoutingCommands(t *testing.T) {
	got, err := runCLI(t, "routing", "show", "--json")
	if err != nil {
		t.Fatalf("routing show: %v\n%s", err, got)
	}
	if !strings.Contains(got, `"default": "internal"`) || !strings.Contains(got, `".md": "internal"`) {
		t.Errorf("routing show output = %q", got)
	}

	got, err = runCLI(t, "routing", "set",
		"--default", "internal",
		"--fallback",
		"--route", "md=internal",
		"--route", "pdf=internal",
		"--rule", "doc*:internal",
		"--rule", "pdf:internal",
	)
	if err != nil {
		t.Fatalf("routing set: %v\n%s", err, got)
	}
	for _, want := range []string{
		"warning: storage.backend=memory",
		"default: internal",
		"fallback.enabled: true",
		".md -> internal",
		".pdf -> internal",
		"1. doc*:internal",
		"2. pdf:internal",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("routing set output missing %q:\n%s", want, got)
		}
	}

	if _, err := runCLI(t, "routing", "set", "--route", "md=bogus"); err == nil {
		t.Fatal("expected unknown engine error")
	}
	if _, err := runCLI(t, "routing", "set", "--default", "bogus"); err == nil {
		t.Fatal("expected unknown default error")
	}
	if _, err := runCLI(t, "routing", "set", "--route", "missing-equals"); err == nil {
		t.Fatal("expected malformed route error")
	}
	if _, err := runCLI(t, "routing", "show", "--project", "missing"); err == nil {
		t.Fatal("expected missing project error")
	}

	got, err = runCLI(t, "routing", "reset")
	if err != nil {
		t.Fatalf("routing reset: %v\n%s", err, got)
	}
	if !strings.Contains(got, "source: rag.yaml") || !strings.Contains(got, "default: internal") {
		t.Errorf("routing reset output = %q", got)
	}
}

func TestProjectsAndProjectScopedIngestCLI(t *testing.T) {
	got, err := runCLI(t, "projects", "list")
	if err != nil {
		t.Fatalf("projects list: %v\n%s", err, got)
	}
	if !strings.Contains(got, "default (default)") || !strings.Contains(got, "Default project") {
		t.Errorf("projects list output = %q", got)
	}

	got, err = runCLI(t, "projects", "show", "default", "--json")
	if err != nil {
		t.Fatalf("projects show: %v\n%s", err, got)
	}
	if !strings.Contains(got, `"id": "default"`) {
		t.Errorf("projects show output = %q", got)
	}

	got, err = runCLI(t, "projects", "create", "Finance Docs", "--id", "finance", "--description", "Quarterly reports")
	if err != nil {
		t.Fatalf("projects create: %v\n%s", err, got)
	}
	if !strings.Contains(got, "created project finance (Finance Docs)") || !strings.Contains(got, "warning: storage.backend=memory") {
		t.Errorf("projects create output = %q", got)
	}

	if _, err := runCLI(t, "projects", "create", "Bad", "--id", "Bad ID!"); err == nil {
		t.Fatal("expected invalid project id error")
	}
	if _, err := runCLI(t, "projects", "delete", "default"); err == nil {
		t.Fatal("expected default project delete error")
	}
	if _, err := runCLI(t, "projects", "delete", "missing"); err == nil {
		t.Fatal("expected missing project delete error")
	}

	got, err = runCLI(t, "projects", "update", "default", "--name", "Main Workspace")
	if err != nil {
		t.Fatalf("projects update: %v\n%s", err, got)
	}
	if !strings.Contains(got, "updated project default (Main Workspace)") {
		t.Errorf("projects update output = %q", got)
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(src, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "ingest", "--project", "missing", "--output", filepath.Join(dir, "out"), src); err == nil {
		t.Fatal("expected missing project error for ingest")
	}
}
