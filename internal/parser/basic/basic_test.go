package basic

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"

	"goretrieve/internal/document"
	"goretrieve/internal/ocr"
	"goretrieve/internal/parser"
)

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func parse(t *testing.T, b *Basic, path string) (*document.Metadata, []document.ContentBlock) {
	t.Helper()
	sink := &parser.CollectSink{}
	meta, err := b.Parse(context.Background(), parser.ParseRequest{FilePath: path, DocID: "doc1"}, sink)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return meta, sink.Blocks
}

func blockContents(blocks []document.ContentBlock) []string {
	out := make([]string, len(blocks))
	for i, b := range blocks {
		out[i] = b.Content
	}
	return out
}

func TestBasicTextParagraphs(t *testing.T) {
	path := writeFile(t, "a.txt", "Hello world\n\nSecond paragraph.\nStill second.\n\nThird.")
	meta, blocks := parse(t, New(parser.LimitsConfig{}), path)

	got := blockContents(blocks)
	want := []string{"Hello world", "Second paragraph.\nStill second.", "Third."}
	if len(got) != len(want) {
		t.Fatalf("got %d blocks %q, want %d %q", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("block[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if meta.Engine != "basic" || meta.ParseFormat != "raw" {
		t.Errorf("metadata = %+v", meta)
	}

	var runes int
	for _, b := range blocks {
		runes += utf8.RuneCountInString(b.Content)
	}
	if meta.CharCount != int64(runes) {
		t.Errorf("CharCount = %d, want %d", meta.CharCount, runes)
	}

	// Block IDs are deterministic and prefixed with the doc ID.
	if !strings.HasPrefix(blocks[0].ID, "doc1#") {
		t.Errorf("block ID = %q, want doc1# prefix", blocks[0].ID)
	}
}

func TestBasicLongParagraphSplit(t *testing.T) {
	word := strings.Repeat("x", 100)
	content := strings.Repeat(word+" ", 20) // 2020 bytes, no blank lines
	path := writeFile(t, "long.txt", content)
	meta, blocks := parse(t, New(parser.LimitsConfig{MaxBlockBytes: 512}), path)

	if len(blocks) <= 1 {
		t.Fatalf("expected multiple blocks, got %d", len(blocks))
	}
	for _, b := range blocks {
		if utf8.RuneCountInString(b.Content) > 512 {
			t.Errorf("block exceeds MaxBlockBytes: %d runes", utf8.RuneCountInString(b.Content))
		}
	}
	if meta.CharCount == 0 {
		t.Error("CharCount should be positive")
	}
}

func TestBasicCSVPlainText(t *testing.T) {
	path := writeFile(t, "data.csv", "a,b,c\n1,2,3\n4,5,6\n")
	_, blocks := parse(t, New(parser.LimitsConfig{}), path)
	if len(blocks) != 1 {
		t.Fatalf("expected 1 block, got %d", len(blocks))
	}
	if blocks[0].Content != "a,b,c\n1,2,3\n4,5,6" {
		t.Errorf("content = %q", blocks[0].Content)
	}
}

func TestBasicJSONPlainText(t *testing.T) {
	path := writeFile(t, "data.json", `{"a": 1, "b": [2, 3]}`)
	_, blocks := parse(t, New(parser.LimitsConfig{}), path)
	if len(blocks) != 1 || blocks[0].Content != `{"a": 1, "b": [2, 3]}` {
		t.Fatalf("blocks = %+v", blocks)
	}
}

func TestBasicHTMLStripsMarkupAndSkipsScript(t *testing.T) {
	doc := `<html><head><title>Hi</title><style>body{color:red}</style></head>` +
		`<body><p>Hello</p><script>var secret = 1;</script><p>World</p></body></html>`
	path := writeFile(t, "page.html", doc)
	_, blocks := parse(t, New(parser.LimitsConfig{}), path)

	got := blockContents(blocks)
	want := []string{"Hi", "Hello", "World"}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("block[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	joined := strings.Join(got, " ")
	if strings.Contains(joined, "secret") || strings.Contains(joined, "color:red") {
		t.Errorf("script/style content leaked into output: %q", joined)
	}
}

func TestBasicXMLText(t *testing.T) {
	doc := `<root><item>alpha</item><item>beta</item></root>`
	path := writeFile(t, "data.xml", doc)
	_, blocks := parse(t, New(parser.LimitsConfig{}), path)

	got := blockContents(blocks)
	want := []string{"alpha", "beta"}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("block[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestBasicUnsupported(t *testing.T) {
	path := writeFile(t, "img.png", "\x89PNG fake")
	_, err := New(parser.LimitsConfig{}).Parse(
		context.Background(),
		parser.ParseRequest{FilePath: path, DocID: "d"},
		&parser.CollectSink{},
	)
	if !errors.Is(err, parser.ErrUnsupported) {
		t.Fatalf("want ErrUnsupported, got %v", err)
	}
}

func TestBasicLegacyOfficeUnsupported(t *testing.T) {
	path := writeFile(t, "legacy.doc", "\xd0\xcf\x11\xe0 binary")
	_, err := New(parser.LimitsConfig{}).Parse(
		context.Background(),
		parser.ParseRequest{FilePath: path, DocID: "d"},
		&parser.CollectSink{},
	)
	if !errors.Is(err, parser.ErrUnsupported) {
		t.Fatalf("want ErrUnsupported, got %v", err)
	}
}

// writeZip builds a zip archive at a temp path with the given entries.
func writeZip(t *testing.T, name string, entries map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for entry, content := range entries {
		w, err := zw.Create(entry)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBasicDocx(t *testing.T) {
	doc := `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
		`<w:body><w:p><w:r><w:t>Hello DOCX</w:t></w:r></w:p>` +
		`<w:p><w:r><w:t>Second paragraph</w:t></w:r></w:p></w:body></w:document>`
	path := writeZip(t, "a.docx", map[string]string{"word/document.xml": doc})
	_, blocks := parse(t, New(parser.LimitsConfig{}), path)

	got := blockContents(blocks)
	want := []string{"Hello DOCX", "Second paragraph"}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("block[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestBasicPptx(t *testing.T) {
	presentation := `<p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" ` +
		`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
		`<p:sldIdLst><p:sldId id="256" r:id="rId1"/><p:sldId id="257" r:id="rId2"/></p:sldIdLst>` +
		`<p:sldSz cx="9144000" cy="6858000"/></p:presentation>`
	rels := `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/>` +
		`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide2.xml"/>` +
		`</Relationships>`
	slide1 := `<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" ` +
		`xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:cSld><p:spTree><p:sp><p:txBody>` +
		`<a:p><a:r><a:t>Slide One Title</a:t></a:r></a:p>` +
		`<a:p><a:pPr lvl="0"><a:buChar char="•"/></a:pPr><a:r><a:t>Bullet A</a:t></a:r></a:p>` +
		`</p:txBody></p:sp></p:spTree></p:cSld></p:sld>`
	slide2 := `<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" ` +
		`xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:cSld><p:spTree><p:sp><p:txBody>` +
		`<a:p><a:r><a:t>Slide Two Title</a:t></a:r></a:p>` +
		`</p:txBody></p:sp></p:spTree></p:cSld></p:sld>`
	path := writeZip(t, "a.pptx", map[string]string{
		"ppt/presentation.xml":            presentation,
		"ppt/_rels/presentation.xml.rels": rels,
		"ppt/slides/slide1.xml":           slide1,
		"ppt/slides/slide2.xml":           slide2,
	})
	_, blocks := parse(t, New(parser.LimitsConfig{}), path)

	joined := strings.Join(blockContents(blocks), " ")
	for _, want := range []string{"Slide One Title", "Bullet A", "Slide Two Title"} {
		if !strings.Contains(joined, want) {
			t.Errorf("pptx output missing %q: %q", want, joined)
		}
	}
}

func TestBasicXlsx(t *testing.T) {
	book := excelize.NewFile()
	defer book.Close()
	book.SetCellValue("Sheet1", "A1", "Alice")
	book.SetCellValue("Sheet1", "B1", "Bob")
	book.SetCellValue("Sheet1", "A2", 42)
	book.SetCellValue("Sheet1", "B2", 7)
	path := filepath.Join(t.TempDir(), "a.xlsx")
	if err := book.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	_, blocks := parse(t, New(parser.LimitsConfig{}), path)

	joined := strings.Join(blockContents(blocks), "\n")
	for _, want := range []string{"Alice", "Bob", "42", "7"} {
		if !strings.Contains(joined, want) {
			t.Errorf("xlsx output missing %q: %q", want, joined)
		}
	}
}

func TestBasicODT(t *testing.T) {
	content := `<office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" ` +
		`xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0"><office:body><office:text>` +
		`<text:p>ODT paragraph one</text:p><text:h>ODT heading</text:h>` +
		`<text:p>ODT paragraph two</text:p></office:text></office:body></office:document-content>`
	path := writeZip(t, "a.odt", map[string]string{"content.xml": content})
	_, blocks := parse(t, New(parser.LimitsConfig{}), path)

	got := blockContents(blocks)
	want := []string{"ODT paragraph one", "ODT heading", "ODT paragraph two"}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("block[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestBasicEpub(t *testing.T) {
	container := `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">` +
		`<rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`
	opf := `<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" version="3.0">` +
		`<manifest><item id="c1" href="ch1.xhtml" media-type="application/xhtml+xml"/>` +
		`<item id="c2" href="ch2.xhtml" media-type="application/xhtml+xml"/></manifest>` +
		`<spine><itemref idref="c2"/><itemref idref="c1"/></spine></package>`
	ch1 := `<html><body><p>Chapter One</p></body></html>`
	ch2 := `<html><body><p>Chapter Two</p></body></html>`
	path := writeZip(t, "a.epub", map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": container,
		"OEBPS/content.opf":      opf,
		"OEBPS/ch1.xhtml":        ch1,
		"OEBPS/ch2.xhtml":        ch2,
	})
	_, blocks := parse(t, New(parser.LimitsConfig{}), path)

	// Spine order is c2 then c1.
	got := blockContents(blocks)
	want := []string{"Chapter Two", "Chapter One"}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("block[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// buildPDF constructs a minimal single-page PDF containing the given text.
func buildPDF(text string) []byte {
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	offsets := []int{0, b.Len()}
	b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	offsets = append(offsets, b.Len())
	b.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	offsets = append(offsets, b.Len())
	b.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>\nendobj\n")
	offsets = append(offsets, b.Len())
	b.WriteString("4 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n")
	offsets = append(offsets, b.Len())
	stream := "BT /F1 24 Tf 72 720 Td (" + text + ") Tj ET"
	b.WriteString("5 0 obj\n<< /Length " + strconv.Itoa(len(stream)) + " >>\nstream\n" + stream + "\nendstream\nendobj\n")
	xref := b.Len()
	b.WriteString("xref\n0 6\n0000000000 65535 f \n")
	for i := 1; i <= 5; i++ {
		b.WriteString(fmt.Sprintf("%010d 00000 n \n", offsets[i]))
	}
	b.WriteString("trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n" + strconv.Itoa(xref) + "\n%%EOF\n")
	return []byte(b.String())
}

func TestBasicPDFText(t *testing.T) {
	path := writeFile(t, "a.pdf", string(buildPDF("Hello PDF")))
	meta, blocks := parse(t, New(parser.LimitsConfig{}), path)

	if len(blocks) == 0 || meta.CharCount == 0 {
		t.Fatalf("expected extracted text, blocks=%d charCount=%d", len(blocks), meta.CharCount)
	}
	joined := strings.Join(blockContents(blocks), " ")
	if !strings.Contains(joined, "Hello") || !strings.Contains(joined, "PDF") {
		t.Errorf("output = %q, want Hello and PDF", joined)
	}
}

func TestBasicPDFNoText(t *testing.T) {
	path := writeFile(t, "scanned.pdf", string(buildPDF("")))
	_, err := New(parser.LimitsConfig{}).Parse(
		context.Background(),
		parser.ParseRequest{FilePath: path, DocID: "d"},
		&parser.CollectSink{},
	)
	if !errors.Is(err, parser.ErrNoText) {
		t.Fatalf("want ErrNoText, got %v", err)
	}
}

func TestBasicMaxFileBytes(t *testing.T) {
	path := writeFile(t, "big.txt", strings.Repeat("a", 100))
	_, err := New(parser.LimitsConfig{MaxFileBytes: 10}).Parse(
		context.Background(),
		parser.ParseRequest{FilePath: path, DocID: "d"},
		&parser.CollectSink{},
	)
	if !errors.Is(err, parser.ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
}

func TestBasicMaxBlocks(t *testing.T) {
	path := writeFile(t, "many.txt", "one\n\ntwo\n\nthree\n\nfour")
	_, err := New(parser.LimitsConfig{MaxBlocks: 2}).Parse(
		context.Background(),
		parser.ParseRequest{FilePath: path, DocID: "d"},
		&parser.CollectSink{},
	)
	if !errors.Is(err, parser.ErrBlockLimit) {
		t.Fatalf("want ErrBlockLimit, got %v", err)
	}
}

func TestBasicImageOCRFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"TOTAL ETB 206,500"}}]}`))
	}))
	defer srv.Close()
	cfg := parser.Default().OCR
	cfg.Enabled = true
	cfg.BaseURL = srv.URL
	cfg.APIKey = "k"
	path := writeFile(t, "receipt.png", "\x89PNG\r\n\x1a\nfake")
	sink := &parser.CollectSink{}
	meta, err := NewWithOCR(parser.LimitsConfig{}, ocr.New(cfg)).Parse(
		context.Background(),
		parser.ParseRequest{FilePath: path, DocID: "d"},
		sink,
	)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(sink.Blocks) != 1 || !strings.Contains(sink.Blocks[0].Content, "206,500") {
		t.Fatalf("blocks = %+v", sink.Blocks)
	}
	if meta.Extra["ocr"] != "vision" {
		t.Errorf("meta extra = %+v", meta.Extra)
	}
}

func TestBasicNilSink(t *testing.T) {
	path := writeFile(t, "a.txt", "hello")
	_, err := New(parser.LimitsConfig{}).Parse(
		context.Background(),
		parser.ParseRequest{FilePath: path, DocID: "d"},
		nil,
	)
	if err == nil {
		t.Fatal("expected error for nil sink")
	}
}

func TestBasicSourcePathProvenance(t *testing.T) {
	path := writeFile(t, "converted.txt", "hello")
	sink := &parser.CollectSink{}
	meta, err := New(parser.LimitsConfig{}).Parse(context.Background(), parser.ParseRequest{
		FilePath:   path,
		SourcePath: "/original/report.doc",
		DocID:      "d",
	}, sink)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Path != "/original/report.doc" {
		t.Errorf("meta path = %q", meta.Path)
	}
	if meta.Extra["extension"] != "doc" {
		t.Errorf("extra = %v", meta.Extra)
	}
	if len(sink.Blocks) != 1 || sink.Blocks[0].Source.Path != "/original/report.doc" {
		t.Errorf("blocks = %+v", sink.Blocks)
	}
}
