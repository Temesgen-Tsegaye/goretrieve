package advanced

import (
	"archive/zip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"goretrieve/internal/document"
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

func parseAdv(t *testing.T, a *Advanced, path string) (*document.Metadata, []document.ContentBlock) {
	t.Helper()
	sink := &parser.CollectSink{}
	meta, err := a.Parse(context.Background(), parser.ParseRequest{FilePath: path, DocID: "doc1"}, sink)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return meta, sink.Blocks
}

func types(blocks []document.ContentBlock) []document.BlockType {
	out := make([]document.BlockType, len(blocks))
	for i, b := range blocks {
		out[i] = b.Type
	}
	return out
}

func TestMarkdownStructure(t *testing.T) {
	doc := "# Guide\n\nIntro text.\n\n## Setup\n\n- one\n- two\n\n" +
		"```go\nfmt.Println(\"hi\")\n```\n\n" +
		"| Name | Qty |\n| --- | --- |\n| A | 1 |\n| B | 2 |\n"
	path := writeFile(t, "guide.md", doc)
	meta, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)

	if meta.Engine != "advanced" || meta.ParseFormat != "structured" {
		t.Fatalf("metadata = %+v", meta)
	}
	want := []document.BlockType{
		document.TypeHeading, document.TypeParagraph, document.TypeHeading,
		document.TypeListItem, document.TypeListItem,
		document.TypeCode, document.TypeTable,
	}
	if len(blocks) != len(want) {
		t.Fatalf("got %d blocks %v, want %d", len(blocks), types(blocks), len(want))
	}
	for i := range want {
		if blocks[i].Type != want[i] {
			t.Errorf("block[%d] type = %q, want %q", i, blocks[i].Type, want[i])
		}
	}
	if blocks[0].Level != 1 || blocks[2].Level != 2 {
		t.Errorf("heading levels = %d, %d", blocks[0].Level, blocks[2].Level)
	}
	if strings.Join(blocks[3].Section, " / ") != "Guide / Setup" {
		t.Errorf("list section = %v", blocks[3].Section)
	}
	if blocks[5].Language != "go" || blocks[5].Content != "fmt.Println(\"hi\")" {
		t.Errorf("code = %+v", blocks[5])
	}
	tbl := blocks[6].Table
	if tbl == nil || strings.Join(tbl.Headers, ",") != "Name,Qty" || len(tbl.Rows) != 2 || strings.Join(tbl.Rows[1], ",") != "B,2" {
		t.Errorf("table = %+v", tbl)
	}
}

func TestHTMLAndCSV(t *testing.T) {
	html := `<html><body><h1>Main</h1><p>Hello <b>world</b>.</p>` +
		`<table><tr><th>Name</th><th>Qty</th></tr><tr><td>A</td><td>1</td></tr></table></body></html>`
	path := writeFile(t, "page.html", html)
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)
	if len(blocks) != 3 || blocks[0].Type != document.TypeHeading || blocks[1].Content != "Hello world." || blocks[2].Type != document.TypeTable {
		t.Fatalf("html blocks = %+v", blocks)
	}

	csvPath := writeFile(t, "data.csv", "name,qty\nAlice,2\nBob,5\n")
	_, blocks = parseAdv(t, New(parser.LimitsConfig{}), csvPath)
	if len(blocks) != 1 || blocks[0].Type != document.TypeTable || len(blocks[0].Table.Rows) != 2 {
		t.Fatalf("csv blocks = %+v", blocks)
	}

	tsvPath := writeFile(t, "data.tsv", "name\tqty\nAlice\t2\n")
	_, blocks = parseAdv(t, New(parser.LimitsConfig{}), tsvPath)
	if len(blocks) != 1 || strings.Join(blocks[0].Table.Headers, ",") != "name,qty" {
		t.Fatalf("tsv blocks = %+v", blocks)
	}
}

func TestDOCXStructure(t *testing.T) {
	doc := `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
		`<w:body>` +
		`<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Title</w:t></w:r></w:p>` +
		`<w:p><w:r><w:t>Body text</w:t></w:r></w:p>` +
		`<w:p><w:pPr><w:numPr><w:ilvl w:val="0"/><w:numId w:val="1"/></w:numPr></w:pPr><w:r><w:t>Item one</w:t></w:r></w:p>` +
		`</w:body></w:document>`
	numbering := `<?xml version="1.0"?><w:numbering xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
		`<w:abstractNum w:abstractNumId="0"><w:lvl w:ilvl="0"><w:start w:val="1"/><w:numFmt w:val="bullet"/><w:lvlText w:val="•"/></w:lvl></w:abstractNum>` +
		`<w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num></w:numbering>`
	path := writeZip(t, "a.docx", map[string]string{
		"word/document.xml":  doc,
		"word/numbering.xml": numbering,
	})
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)
	if len(blocks) != 3 {
		t.Fatalf("docx blocks = %+v", blocks)
	}
	if blocks[0].Type != document.TypeHeading || blocks[0].Level != 1 || blocks[0].Content != "Title" {
		t.Errorf("heading = %+v", blocks[0])
	}
	if blocks[1].Content != "Body text" {
		t.Errorf("paragraph = %+v", blocks[1])
	}
	if blocks[2].Type != document.TypeListItem {
		t.Errorf("list item = %+v", blocks[2])
	}
}

func TestXLSXStructure(t *testing.T) {
	book := excelize.NewFile()
	defer book.Close()
	book.SetCellValue("Sheet1", "A1", "Name")
	book.SetCellValue("Sheet1", "B1", "Qty")
	book.SetCellValue("Sheet1", "A2", "Alice")
	book.SetCellValue("Sheet1", "B2", 2)
	book.SetCellValue("Sheet1", "A3", "Bob")
	book.SetCellValue("Sheet1", "B3", 5)
	path := filepath.Join(t.TempDir(), "a.xlsx")
	if err := book.SaveAs(path); err != nil {
		t.Fatal(err)
	}

	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)
	if len(blocks) != 1 || blocks[0].Type != document.TypeTable {
		t.Fatalf("xlsx blocks = %+v", blocks)
	}
	tbl := blocks[0].Table
	if tbl == nil || len(tbl.Rows) == 0 {
		t.Fatalf("table = %+v", tbl)
	}
	// Header handling differs by spreadsheet semantics; check visible cell text.
	joined := tableText(tbl)
	for _, want := range []string{"Name", "Qty", "Alice", "Bob", "2", "5"} {
		if !strings.Contains(joined, want) {
			t.Errorf("table missing %q: %q", want, joined)
		}
	}
}

func tableText(tbl *document.TableData) string {
	var b strings.Builder
	b.WriteString(strings.Join(tbl.Headers, " "))
	for _, row := range tbl.Rows {
		b.WriteString(" ")
		b.WriteString(strings.Join(row, " "))
	}
	return b.String()
}

func TestODFStructure(t *testing.T) {
	content := `<office:document-content ` +
		`xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" ` +
		`xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" ` +
		`xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0">` +
		`<office:body><office:text>` +
		`<text:h text:outline-level="1">Chapter</text:h>` +
		`<text:p>Body text</text:p>` +
		`<text:list><text:list-item><text:p>Item one</text:p></text:list-item></text:list>` +
		`<table:table table:name="T"><table:table-row>` +
		`<table:table-cell><text:p>A</text:p></table:table-cell>` +
		`<table:table-cell office:value-type="float" office:value="42"/>` +
		`</table:table-row></table:table>` +
		`</office:text></office:body></office:document-content>`
	path := writeZip(t, "a.odt", map[string]string{"content.xml": content})
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)

	if len(blocks) != 4 {
		t.Fatalf("got %d blocks %v, want 4", len(blocks), types(blocks))
	}
	if blocks[0].Type != document.TypeHeading || blocks[0].Content != "Chapter" || blocks[0].Level != 1 {
		t.Errorf("heading = %+v", blocks[0])
	}
	if blocks[1].Content != "Body text" {
		t.Errorf("paragraph = %+v", blocks[1])
	}
	if blocks[2].Type != document.TypeListItem || blocks[2].Content != "Item one" {
		t.Errorf("list item = %+v", blocks[2])
	}
	if blocks[3].Table == nil || strings.Join(blocks[3].Table.Rows[0], ",") != "A,42" {
		t.Errorf("table = %+v", blocks[3].Table)
	}
}

func TestEPUBStructure(t *testing.T) {
	container := `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">` +
		`<rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`
	opf := `<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" version="3.0">` +
		`<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Test</dc:title></metadata>` +
		`<manifest><item id="c1" href="ch1.xhtml" media-type="application/xhtml+xml"/></manifest>` +
		`<spine><itemref idref="c1"/></spine></package>`
	ch1 := `<html><body><h2>Chapter One</h2><p>Read me.</p></body></html>`
	path := writeZip(t, "a.epub", map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": container,
		"OEBPS/content.opf":      opf,
		"OEBPS/ch1.xhtml":        ch1,
	})
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)
	if len(blocks) != 2 {
		t.Fatalf("epub blocks = %+v", blocks)
	}
	if blocks[0].Type != document.TypeHeading || blocks[0].Content != "Chapter One" {
		t.Errorf("heading = %+v", blocks[0])
	}
	if blocks[1].Content != "Read me." {
		t.Errorf("paragraph = %+v", blocks[1])
	}
}

type artifactSink struct {
	parser.CollectSink
	artifacts map[string][]byte
}

func (s *artifactSink) WriteArtifact(_ context.Context, name string, data []byte) error {
	if s.artifacts == nil {
		s.artifacts = map[string][]byte{}
	}
	s.artifacts[name] = append([]byte(nil), data...)
	return nil
}

func TestLibraryArtifacts(t *testing.T) {
	png := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	doc := "# Title\n\n![cat](data:image/png;base64," + png + ")\n"
	path := writeFile(t, "a.md", doc)
	sink := &artifactSink{}
	meta, err := New(parser.LimitsConfig{}).Parse(context.Background(), parser.ParseRequest{
		FilePath: path, DocID: "doc1",
	}, sink)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Engine != "advanced" {
		t.Errorf("meta = %+v", meta)
	}
	if len(sink.Blocks) != 2 || sink.Blocks[1].Type != document.TypeImage {
		t.Fatalf("blocks = %+v", sink.Blocks)
	}
	if src, _ := sink.Blocks[1].Meta["src"].(string); !strings.HasPrefix(src, "assets/image-") {
		t.Errorf("image src = %q", src)
	}
	for _, name := range []string{"docling.json", "document.md", "content_list.json"} {
		if len(sink.artifacts[name]) == 0 {
			t.Errorf("missing artifact %q", name)
		}
	}
	var asset []byte
	for name, data := range sink.artifacts {
		if strings.HasPrefix(name, "assets/image-") {
			asset = data
		}
	}
	if len(asset) == 0 {
		t.Fatalf("no image asset: %v", sink.artifacts)
	}
	if !strings.HasPrefix(string(asset), "\x89PNG") {
		t.Errorf("asset is not PNG data")
	}
}

func TestAdvancedFallsBackToRaw(t *testing.T) {
	path := writeFile(t, "notes.txt", "one\n\ntwo")
	meta, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)
	if meta.Engine != "advanced" || meta.ParseFormat != "raw" {
		t.Fatalf("metadata = %+v", meta)
	}
	if len(blocks) != 2 || blocks[0].Source.Engine != "advanced" {
		t.Errorf("blocks = %+v", blocks)
	}
}

func TestAdvancedUnsupported(t *testing.T) {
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

func TestAdvancedLimits(t *testing.T) {
	path := writeFile(t, "big.md", "# Title\n\nsome text")
	_, err := New(parser.LimitsConfig{MaxFileBytes: 5}).Parse(
		context.Background(),
		parser.ParseRequest{FilePath: path, DocID: "d"},
		&parser.CollectSink{},
	)
	if !errors.Is(err, parser.ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}

	path = writeFile(t, "many.md", "# One\n\n# Two\n")
	_, err = New(parser.LimitsConfig{MaxBlocks: 1}).Parse(
		context.Background(),
		parser.ParseRequest{FilePath: path, DocID: "d"},
		&parser.CollectSink{},
	)
	if !errors.Is(err, parser.ErrBlockLimit) {
		t.Fatalf("want ErrBlockLimit, got %v", err)
	}
}

func TestAdvancedNilSink(t *testing.T) {
	path := writeFile(t, "a.md", "# hi")
	_, err := New(parser.LimitsConfig{}).Parse(
		context.Background(),
		parser.ParseRequest{FilePath: path, DocID: "d"},
		nil,
	)
	if err == nil {
		t.Fatal("expected error for nil sink")
	}
}
