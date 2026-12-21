package basic

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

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
func TestBasicRejectsStructuredFormats(t *testing.T) {
	for _, name := range []string{"a.docx", "a.pptx", "a.xlsx", "a.odt", "a.epub", "a.pdf", "receipt.png"} {
		path := writeFile(t, name, "binary-ish content")
		_, err := New(parser.LimitsConfig{}).Parse(
			context.Background(),
			parser.ParseRequest{FilePath: path, DocID: "d"},
			&parser.CollectSink{},
		)
		if !errors.Is(err, parser.ErrUnsupported) {
			t.Errorf("%s: want ErrUnsupported, got %v", name, err)
		}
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
