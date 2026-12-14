package advanced

import (
	"archive/zip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func contents(blocks []document.ContentBlock) []string {
	out := make([]string, len(blocks))
	for i, b := range blocks {
		out[i] = b.Content
	}
	return out
}

func types(blocks []document.ContentBlock) []document.BlockType {
	out := make([]document.BlockType, len(blocks))
	for i, b := range blocks {
		out[i] = b.Type
	}
	return out
}

func TestMarkdownStructure(t *testing.T) {
	doc := "# Guide\n\nIntro text.\n\n## Setup\n\n- one\n- two\n  - nested\n\n" +
		"```go\nfmt.Println(\"hi\")\n```\n\n" +
		"| Name | Qty |\n| --- | --- |\n| A | 1 |\n| B | 2 |\n\n## Done\n"
	path := writeFile(t, "guide.md", doc)
	meta, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)

	if meta.Engine != "advanced" || meta.ParseFormat != "structured" {
		t.Fatalf("metadata = %+v", meta)
	}

	gotTypes := types(blocks)
	wantTypes := []document.BlockType{
		document.TypeHeading, document.TypeParagraph, document.TypeHeading,
		document.TypeListItem, document.TypeListItem, document.TypeListItem,
		document.TypeCode, document.TypeTable, document.TypeHeading,
	}
	if len(gotTypes) != len(wantTypes) {
		t.Fatalf("got %d blocks %v, want %d", len(gotTypes), gotTypes, len(wantTypes))
	}
	for i := range wantTypes {
		if gotTypes[i] != wantTypes[i] {
			t.Errorf("block[%d] type = %q, want %q", i, gotTypes[i], wantTypes[i])
		}
	}

	if blocks[0].Level != 1 || blocks[2].Level != 2 {
		t.Errorf("heading levels = %d, %d", blocks[0].Level, blocks[2].Level)
	}
	if got := strings.Join(blocks[3].Section, " / "); got != "Guide / Setup" {
		t.Errorf("list section = %q", got)
	}
	if blocks[4].Level != 1 || blocks[5].Level != 2 {
		t.Errorf("list levels = %d, %d, want 1, 2", blocks[4].Level, blocks[5].Level)
	}
	if blocks[6].Language != "go" || blocks[6].Content != "fmt.Println(\"hi\")" {
		t.Errorf("code block = %+v", blocks[6])
	}
	tbl := blocks[7].Table
	if tbl == nil {
		t.Fatal("table block missing data")
	}
	if strings.Join(tbl.Headers, ",") != "Name,Qty" || len(tbl.Rows) != 2 || strings.Join(tbl.Rows[1], ",") != "B,2" {
		t.Errorf("table = %+v", tbl)
	}
	if got := strings.Join(blocks[8].Section, " / "); got != "Guide / Done" {
		t.Errorf("done section = %q", got)
	}
}

func TestHTMLStructure(t *testing.T) {
	doc := `<html><head><title>Doc</title><style>p{color:red}</style></head><body>` +
		`<h1>Main</h1><p>Hello <b>world</b>.</p>` +
		`<ul><li>One</li><li>Two<ul><li>Nested</li></ul></li></ul>` +
		`<table><tr><th>Name</th><th>Qty</th></tr><tr><td>A</td><td>1</td></tr></table>` +
		`<pre><code class="language-go">x := 1</code></pre>` +
		`<img src="pic.png" alt="A picture"><script>var secret = 1;</script>` +
		`</body></html>`
	path := writeFile(t, "page.html", doc)
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)

	want := []document.BlockType{
		document.TypeHeading, document.TypeHeading, document.TypeParagraph,
		document.TypeListItem, document.TypeListItem, document.TypeListItem,
		document.TypeTable, document.TypeCode, document.TypeImage,
	}
	if len(blocks) != len(want) {
		t.Fatalf("got %d blocks (%v), want %d", len(blocks), types(blocks), len(want))
	}
	for i := range want {
		if blocks[i].Type != want[i] {
			t.Errorf("block[%d] type = %q, want %q", i, blocks[i].Type, want[i])
		}
	}
	if blocks[0].Content != "Doc" || blocks[1].Content != "Main" {
		t.Errorf("headings = %q, %q", blocks[0].Content, blocks[1].Content)
	}
	if blocks[2].Content != "Hello world." {
		t.Errorf("paragraph = %q", blocks[2].Content)
	}
	if blocks[4].Content != "Two" || blocks[5].Content != "Nested" || blocks[5].Level != 2 {
		t.Errorf("list = %+v / %+v", blocks[4], blocks[5])
	}
	if tbl := blocks[6].Table; tbl == nil || strings.Join(tbl.Headers, ",") != "Name,Qty" || len(tbl.Rows) != 1 {
		t.Errorf("table = %+v", blocks[6].Table)
	}
	if blocks[7].Language != "go" || blocks[7].Content != "x := 1" {
		t.Errorf("code = %+v", blocks[7])
	}
	if blocks[8].Content != "A picture" || blocks[8].Meta["src"] != "pic.png" {
		t.Errorf("image = %+v", blocks[8])
	}
	for _, b := range blocks {
		if strings.Contains(b.Content, "secret") || strings.Contains(b.Content, "color:red") {
			t.Errorf("skipped content leaked: %q", b.Content)
		}
	}
}

func TestCSVTable(t *testing.T) {
	path := writeFile(t, "data.csv", "name,qty\nAlice,2\nBob,5\n")
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)
	if len(blocks) != 1 || blocks[0].Type != document.TypeTable {
		t.Fatalf("blocks = %+v", blocks)
	}
	tbl := blocks[0].Table
	if strings.Join(tbl.Headers, ",") != "name,qty" || len(tbl.Rows) != 2 || strings.Join(tbl.Rows[0], ",") != "Alice,2" {
		t.Errorf("table = %+v", tbl)
	}
}

func TestDocxStructure(t *testing.T) {
	doc := `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
		`<w:body>` +
		`<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Title</w:t></w:r></w:p>` +
		`<w:p><w:r><w:t>Body text</w:t></w:r></w:p>` +
		`<w:p><w:pPr><w:numPr><w:ilvl w:val="0"/></w:numPr></w:pPr><w:r><w:t>Item one</w:t></w:r></w:p>` +
		`<w:p><w:pPr><w:numPr><w:ilvl w:val="1"/></w:numPr></w:pPr><w:r><w:t>Nested item</w:t></w:r></w:p>` +
		`<w:tbl>` +
		`<w:tr><w:trPr><w:tblHeader/></w:trPr><w:tc><w:p><w:r><w:t>Name</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>Qty</w:t></w:r></w:p></w:tc></w:tr>` +
		`<w:tr><w:tc><w:p><w:r><w:t>Alice</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>2</w:t></w:r></w:p></w:tc></w:tr>` +
		`</w:tbl></w:body></w:document>`
	path := writeZip(t, "a.docx", map[string]string{"word/document.xml": doc})
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)

	if len(blocks) != 5 {
		t.Fatalf("got %d blocks %v, want 5", len(blocks), types(blocks))
	}
	if blocks[0].Type != document.TypeHeading || blocks[0].Content != "Title" || blocks[0].Level != 1 {
		t.Errorf("heading = %+v", blocks[0])
	}
	if blocks[1].Content != "Body text" {
		t.Errorf("paragraph = %+v", blocks[1])
	}
	if blocks[2].Type != document.TypeListItem || blocks[2].Level != 1 {
		t.Errorf("list item = %+v", blocks[2])
	}
	if blocks[3].Level != 2 {
		t.Errorf("nested level = %d, want 2", blocks[3].Level)
	}
	tbl := blocks[4].Table
	if tbl == nil || strings.Join(tbl.Headers, ",") != "Name,Qty" || len(tbl.Rows) != 1 {
		t.Errorf("table = %+v", tbl)
	}
}

func TestPptxStructure(t *testing.T) {
	slide := `<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" ` +
		`xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:cSld><p:spTree>` +
		`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr>` +
		`<p:txBody><a:p><a:r><a:t>Slide Title</a:t></a:r></a:p></p:txBody></p:sp>` +
		`<p:sp><p:nvSpPr><p:nvPr><p:ph type="body"/></p:nvPr></p:nvSpPr><p:txBody>` +
		`<a:p><a:pPr lvl="0"><a:buChar char="•"/></a:pPr><a:r><a:t>Bullet A</a:t></a:r></a:p>` +
		`<a:p><a:pPr lvl="1"><a:buChar char="•"/></a:pPr><a:r><a:t>Bullet B</a:t></a:r></a:p>` +
		`</p:txBody></p:sp></p:spTree></p:cSld></p:sld>`
	second := `<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" ` +
		`xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:cSld><p:spTree>` +
		`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr>` +
		`<p:txBody><a:p><a:r><a:t>Second Title</a:t></a:r></a:p></p:txBody></p:sp>` +
		`</p:spTree></p:cSld></p:sld>`
	path := writeZip(t, "a.pptx", map[string]string{
		"ppt/slides/slide1.xml": slide,
		"ppt/slides/slide2.xml": second,
	})
	meta, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)

	if meta.PageCount != 2 {
		t.Errorf("PageCount = %d, want 2", meta.PageCount)
	}
	if len(blocks) != 4 {
		t.Fatalf("got %d blocks %v, want 4", len(blocks), types(blocks))
	}
	if blocks[0].Type != document.TypeHeading || blocks[0].Content != "Slide Title" {
		t.Errorf("title = %+v", blocks[0])
	}
	if blocks[1].Type != document.TypeListItem || blocks[1].Level != 1 || blocks[2].Level != 2 {
		t.Errorf("bullets = %+v / %+v", blocks[1], blocks[2])
	}
	if blocks[3].Source.Page != 2 || blocks[3].Content != "Second Title" {
		t.Errorf("second slide = %+v", blocks[3])
	}
}

func TestXlsxStructure(t *testing.T) {
	shared := `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		`<si><t>Alice</t></si><si><t>Bob</t></si></sst>`
	workbook := `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" ` +
		`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
		`<sheets><sheet name="Data" sheetId="1" r:id="rId1"/></sheets></workbook>`
	rels := `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Target="worksheets/sheet1.xml" Type="worksheet"/></Relationships>`
	sheet := `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
		`<row><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row>` +
		`<row><c r="C2" t="inlineStr"><is><t>42</t></is></c></row>` +
		`</sheetData></worksheet>`
	path := writeZip(t, "a.xlsx", map[string]string{
		"xl/workbook.xml":            workbook,
		"xl/_rels/workbook.xml.rels": rels,
		"xl/sharedStrings.xml":       shared,
		"xl/worksheets/sheet1.xml":   sheet,
	})
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)

	if len(blocks) != 1 || blocks[0].Type != document.TypeTable {
		t.Fatalf("blocks = %+v", blocks)
	}
	tbl := blocks[0].Table
	if tbl == nil || len(tbl.Rows) != 2 {
		t.Fatalf("table = %+v", tbl)
	}
	if strings.Join(tbl.Rows[0], ",") != "Alice,Bob" {
		t.Errorf("row 0 = %v", tbl.Rows[0])
	}
	if strings.Join(tbl.Rows[1], ",") != ",,42" {
		t.Errorf("row 1 = %v", tbl.Rows[1])
	}
	if blocks[0].Meta["sheet"] != "Data" {
		t.Errorf("sheet meta = %v", blocks[0].Meta)
	}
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
	tbl := blocks[3].Table
	if tbl == nil || len(tbl.Rows) != 1 || strings.Join(tbl.Rows[0], ",") != "A,42" {
		t.Errorf("table = %+v", tbl)
	}
	if blocks[3].Meta["table"] != "T" {
		t.Errorf("table meta = %v", blocks[3].Meta)
	}
}

func TestEpubStructure(t *testing.T) {
	container := `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">` +
		`<rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`
	opf := `<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" version="3.0">` +
		`<manifest><item id="c1" href="ch1.xhtml" media-type="application/xhtml+xml"/></manifest>` +
		`<spine><itemref idref="c1"/></spine></package>`
	ch1 := `<html><body><h2>Chapter One</h2><p>Read me.</p></body></html>`
	path := writeZip(t, "a.epub", map[string]string{
		"META-INF/container.xml": container,
		"OEBPS/content.opf":      opf,
		"OEBPS/ch1.xhtml":        ch1,
	})
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)

	if len(blocks) != 2 {
		t.Fatalf("got %d blocks %v, want 2", len(blocks), types(blocks))
	}
	if blocks[0].Type != document.TypeHeading || blocks[0].Level != 2 || blocks[0].Content != "Chapter One" {
		t.Errorf("heading = %+v", blocks[0])
	}
	if blocks[1].Content != "Read me." || strings.Join(blocks[1].Section, "/") != "Chapter One" {
		t.Errorf("paragraph = %+v", blocks[1])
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
