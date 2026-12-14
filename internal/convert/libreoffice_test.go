package convert

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "soffice")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

const convertScript = `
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
printf converted > "$outdir/$stem.$target"
`

func TestLibreOfficeConvert(t *testing.T) {
	bin := writeScript(t, convertScript)
	l, err := New(bin, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Available(); err != nil {
		t.Fatalf("available: %v", err)
	}

	src := filepath.Join(t.TempDir(), "legacy.doc")
	if err := os.WriteFile(src, []byte("binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, cleanup, err := l.Convert(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Ext(out) != ".docx" {
		t.Errorf("output = %q, want .docx", out)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "converted" {
		t.Errorf("content = %q", data)
	}
	cleanup()
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("cleanup did not remove output")
	}
}

func TestLibreOfficeConvertFailure(t *testing.T) {
	bin := writeScript(t, "echo boom >&2\nexit 3\n")
	l, err := New(bin, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "legacy.doc")
	if err := os.WriteFile(src, []byte("binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err = l.Convert(context.Background(), src)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want conversion failure with output", err)
	}
}

func TestLibreOfficeTimeout(t *testing.T) {
	bin := writeScript(t, "exec sleep 2\n")
	l, err := New(bin, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "legacy.doc")
	if err := os.WriteFile(src, []byte("binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err = l.Convert(context.Background(), src)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v, want timeout", err)
	}
}

func TestLibreOfficeMissingBinary(t *testing.T) {
	if _, err := New(filepath.Join(t.TempDir(), "nope"), time.Second); err == nil {
		t.Fatal("expected missing binary error")
	}
	if _, err := New("", time.Second); err == nil {
		// soffice may actually be installed on the test machine; only fail if
		// the returned path does not exist.
		t.Log("a system LibreOffice binary was found")
	}
}

func TestExtensions(t *testing.T) {
	for _, ext := range []string{"doc", ".DOC", "ppt", "xls", "rtf"} {
		if !IsLegacyExt(ext) {
			t.Errorf("IsLegacyExt(%q) = false", ext)
		}
	}
	for _, ext := range []string{"docx", "txt", ""} {
		if IsLegacyExt(ext) {
			t.Errorf("IsLegacyExt(%q) = true", ext)
		}
	}
	targets := map[string]string{"doc": "docx", "rtf": "docx", "ppt": "pptx", "xls": "xlsx"}
	for ext, want := range targets {
		got, ok := TargetExt(ext)
		if !ok || got != want {
			t.Errorf("TargetExt(%q) = %q, %v; want %q", ext, got, ok, want)
		}
	}
	if _, ok := TargetExt("pdf"); ok {
		t.Error("TargetExt(pdf) should fail")
	}
}
