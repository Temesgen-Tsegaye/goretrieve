package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	files, err := filepath.Glob(filepath.Join(out, "*.jsonl"))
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
	if !strings.Contains(got, "FILE") || !strings.Contains(got, "default parser") || !strings.Contains(got, "basic") {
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
	for _, want := range []string{"ENGINE", "basic", "advanced", "docling", "unavailable"} {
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
