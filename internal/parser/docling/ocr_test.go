package docling

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"goretrieve/internal/ocr"
	"goretrieve/internal/parser"
)

func testOCRClient(t *testing.T, reply string) *ocr.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%s}}]}`, mustJSON(reply))
	}))
	t.Cleanup(srv.Close)
	cfg := parser.Default().OCR
	cfg.Enabled = true
	cfg.BaseURL = srv.URL
	cfg.Model = "deepseek-flash"
	cfg.APIKey = "test-key"
	return ocr.New(cfg)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestDoclingImageUsesOCR(t *testing.T) {
	var doclingCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doclingCalls++
		http.Error(w, "docling should not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()

	p, err := NewWithOCR(parser.DoclingConfig{
		Endpoint:           srv.URL,
		Mode:               "sync",
		TimeoutSeconds:     5,
		PollIntervalMillis: 5,
		MaxResponseBytes:   1 << 20,
		CacheDir:           t.TempDir(),
	}, parser.LimitsConfig{}, testOCRClient(t, "WHITEBOARD\nBay 1: coffee"))
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	path := writeFile(t, "whiteboard.png", []byte("\x89PNG\r\n\x1a\nfake"))
	meta, blocks := parseDoc(t, p, path)
	if doclingCalls != 0 {
		t.Errorf("docling called %d times, want 0", doclingCalls)
	}
	if meta.ParseFormat != "raw" || meta.Engine != "docling" || meta.PageCount != 1 {
		t.Errorf("meta = %+v", meta)
	}
	if meta.Extra["ocr"] != "vision" || meta.Extra["ocr_provider"] != "deepseek" {
		t.Errorf("extra = %+v", meta.Extra)
	}
	if len(blocks) != 1 || blocks[0].Type != "paragraph" || blocks[0].Content != "WHITEBOARD\nBay 1: coffee" {
		t.Fatalf("blocks = %+v", blocks)
	}
	if blocks[0].Source == nil || blocks[0].Source.ElementPath != "ocr:deepseek" || blocks[0].Source.Page != 1 {
		t.Errorf("source = %+v", blocks[0].Source)
	}
}

func TestPDFHasTextLayer(t *testing.T) {
	textPDF := buildTestPDF("(Hello PDF)")
	if !pdfHasTextLayer(writeFile(t, "text.pdf", textPDF), parser.LimitsConfig{}) {
		t.Error("text PDF not detected")
	}
	blankPDF := buildTestPDF("")
	if pdfHasTextLayer(writeFile(t, "scan.pdf", blankPDF), parser.LimitsConfig{}) {
		t.Error("blank/scanned PDF detected as having a text layer")
	}
}

func TestDoclingScannedPDFUsesOCR(t *testing.T) {
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Skip("pdftoppm not installed")
	}
	var doclingCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doclingCalls++
		http.Error(w, "docling should not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()

	p, err := NewWithOCR(parser.DoclingConfig{
		Endpoint:           srv.URL,
		Mode:               "sync",
		TimeoutSeconds:     5,
		PollIntervalMillis: 5,
		MaxResponseBytes:   1 << 20,
		CacheDir:           t.TempDir(),
	}, parser.LimitsConfig{}, testOCRClient(t, "Scanned page text"))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	path := writeFile(t, "scan.pdf", buildTestPDF(""))
	sink := &parser.CollectSink{}
	meta, err := p.Parse(context.Background(), parser.ParseRequest{FilePath: path, DocID: "doc1"}, sink)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if doclingCalls != 0 {
		t.Errorf("docling called %d times, want 0", doclingCalls)
	}
	if len(sink.Blocks) != 1 || !strings.Contains(sink.Blocks[0].Content, "Scanned page text") {
		t.Fatalf("blocks = %+v", sink.Blocks)
	}
	if meta.PageCount != 1 || meta.Extra["ocr"] != "vision" {
		t.Errorf("meta = %+v", meta)
	}
}

// buildTestPDF builds a minimal one-page PDF. An empty stream produces a
// page with no extractable text (a stand-in for a scanned page).
func buildTestPDF(content string) []byte {
	stream := ""
	if content != "" {
		stream = fmt.Sprintf("BT /F1 24 Tf 72 720 Td %s Tj ET", content)
	}
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, 0, len(objects))
	for i, obj := range objects {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n", len(objects)+1)
	b.WriteString("0000000000 65535 f \n")
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return []byte(b.String())
}
