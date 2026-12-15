package docling

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"goretrieve/internal/document"
	"goretrieve/internal/parser"
)

const fixtureDocument = `{
  "name": "sample",
  "body": {"children": [
    {"$ref": "#/texts/0"},
    {"$ref": "#/groups/0"},
    {"$ref": "#/tables/0"},
    {"$ref": "#/pictures/0"}
  ]},
  "texts": [
    {"self_ref": "#/texts/0", "label": "title", "text": "Doc Title", "prov": [{"page_no": 1}]},
    {"self_ref": "#/texts/1", "label": "section_header", "text": "Intro", "level": 2, "prov": [{"page_no": 1}]},
    {"self_ref": "#/texts/2", "label": "text", "text": "Hello world.", "prov": [{"page_no": 2}]},
    {"self_ref": "#/texts/3", "label": "list_item", "text": "First", "level": 1},
    {"self_ref": "#/texts/4", "label": "code", "text": "fmt.Println(1)", "code_language": "go"},
    {"self_ref": "#/texts/5", "label": "caption", "text": "Table caption"}
  ],
  "groups": [
    {"self_ref": "#/groups/0", "children": [
      {"$ref": "#/texts/1"}, {"$ref": "#/texts/2"},
      {"$ref": "#/texts/3"}, {"$ref": "#/texts/4"}
    ]}
  ],
  "tables": [
    {"self_ref": "#/tables/0", "label": "table",
     "captions": [{"$ref": "#/texts/5"}],
     "data": {"grid": [
       [{"text": "Name", "column_header": true}, {"text": "Qty", "column_header": true}],
       [{"text": "A"}, {"text": "1"}]
     ], "num_rows": 2, "num_cols": 2},
     "prov": [{"page_no": 2}]}
  ],
  "pictures": [
    {"self_ref": "#/pictures/0", "label": "picture",
     "captions": [{"$ref": "#/texts/5"}],
     "image": {"uri": "img.png", "mimetype": "image/png"},
     "prov": [{"page_no": 2}]}
  ],
  "pages": {"1": {}, "2": {}}
}`

type uploadRequest struct {
	Options map[string]any `json:"options"`
	Sources []struct {
		Kind         string `json:"kind"`
		Base64String string `json:"base64_string"`
		Filename     string `json:"filename"`
	} `json:"sources"`
}

func writeFile(t *testing.T, name string, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func successJSON(w http.ResponseWriter) {
	fmt.Fprintf(w, `{"document":{"json_content":%s},"status":"success"}`, fixtureDocument)
}

func newTestParser(t *testing.T, cfg parser.DoclingConfig) *Parser {
	t.Helper()
	if cfg.CacheDir == "" {
		cfg.CacheDir = t.TempDir()
	}
	p, err := New(cfg, parser.LimitsConfig{})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	return p
}

func parseDoc(t *testing.T, p *Parser, path string) (*document.Metadata, []document.ContentBlock) {
	t.Helper()
	sink := &parser.CollectSink{}
	meta, err := p.Parse(context.Background(), parser.ParseRequest{FilePath: path, DocID: "doc1"}, sink)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return meta, sink.Blocks
}

func TestDoclingSync(t *testing.T) {
	content := bytes.Repeat([]byte("goretrieve-docling-test-"), 6000) // > 48 KiB
	path := writeFile(t, "sample.pdf", content)

	var gotAuth, gotFilename, gotBase64 string
	var gotOptions map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/convert/source" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("X-Api-Key")
		var req uploadRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		gotOptions = req.Options
		if len(req.Sources) == 1 {
			if req.Sources[0].Kind != "file" {
				t.Errorf("source kind = %q, want file", req.Sources[0].Kind)
			}
			gotFilename = req.Sources[0].Filename
			gotBase64 = req.Sources[0].Base64String
		}
		successJSON(w)
	}))
	defer srv.Close()

	p := newTestParser(t, parser.DoclingConfig{
		Endpoint:           srv.URL,
		APIKey:             "secret",
		Mode:               "sync",
		TimeoutSeconds:     5,
		PollIntervalMillis: 5,
		MaxResponseBytes:   1 << 20,
	})
	meta, blocks := parseDoc(t, p, path)

	if gotAuth != "secret" {
		t.Errorf("X-Api-Key = %q, want secret", gotAuth)
	}
	if gotFilename != "sample.pdf" {
		t.Errorf("filename = %q", gotFilename)
	}
	decoded, err := base64.StdEncoding.DecodeString(gotBase64)
	if err != nil {
		t.Fatalf("base64: %v", err)
	}
	if !bytes.Equal(decoded, content) {
		t.Errorf("uploaded bytes differ: got %d, want %d", len(decoded), len(content))
	}
	formats, ok := gotOptions["to_formats"].([]any)
	if !ok || len(formats) != 2 || formats[0] != "json" || formats[1] != "md" {
		t.Errorf("to_formats = %#v", gotOptions["to_formats"])
	}
	if gotOptions["include_images"] != true {
		t.Errorf("include_images = %#v", gotOptions["include_images"])
	}
	if gotOptions["image_export_mode"] != "embedded" {
		t.Errorf("image_export_mode = %#v", gotOptions["image_export_mode"])
	}

	if meta.Engine != "docling" || meta.ParseFormat != "structured" || meta.PageCount != 2 || meta.CharCount == 0 {
		t.Errorf("metadata = %+v", meta)
	}
	if len(blocks) != 7 {
		t.Fatalf("got %d blocks, want 7: %+v", len(blocks), blocks)
	}
	if blocks[0].Type != document.TypeHeading || blocks[0].Content != "Doc Title" || blocks[0].Level != 1 {
		t.Errorf("title = %+v", blocks[0])
	}
	if blocks[1].Type != document.TypeHeading || blocks[1].Level != 2 || strings.Join(blocks[1].Section, "/") != "Doc Title/Intro" {
		t.Errorf("section = %+v", blocks[1])
	}
	if blocks[2].Content != "Hello world." || blocks[2].Source.Page != 2 {
		t.Errorf("paragraph = %+v", blocks[2])
	}
	if blocks[3].Type != document.TypeListItem || blocks[3].Level != 1 {
		t.Errorf("list item = %+v", blocks[3])
	}
	if blocks[4].Type != document.TypeCode || blocks[4].Language != "go" {
		t.Errorf("code = %+v", blocks[4])
	}
	tbl := blocks[5].Table
	if tbl == nil || strings.Join(tbl.Headers, ",") != "Name,Qty" || len(tbl.Rows) != 1 || blocks[5].Content != "Table caption" {
		t.Errorf("table = %+v content=%q", tbl, blocks[5].Content)
	}
	if blocks[6].Type != document.TypeImage || blocks[6].Content != "Table caption" || blocks[6].Meta["src"] != "img.png" {
		t.Errorf("image = %+v", blocks[6])
	}
	for i, b := range blocks {
		if b.Source == nil || b.Source.Engine != "docling" || b.Source.Sequence != i {
			t.Errorf("block[%d] source = %+v", i, b.Source)
		}
	}
}

func TestDoclingAsync(t *testing.T) {
	path := writeFile(t, "a.pdf", []byte("%PDF fake"))
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/convert/source/async":
			fmt.Fprint(w, `{"task_id":"t1","task_status":"pending"}`)
		case "/v1/status/poll/t1":
			if polls.Add(1) < 2 {
				fmt.Fprint(w, `{"task_id":"t1","task_status":"started"}`)
				return
			}
			fmt.Fprint(w, `{"task_id":"t1","task_status":"success"}`)
		case "/v1/result/t1":
			successJSON(w)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := newTestParser(t, parser.DoclingConfig{
		Endpoint:           srv.URL,
		Mode:               "async",
		TimeoutSeconds:     5,
		PollIntervalMillis: 1,
		MaxResponseBytes:   1 << 20,
	})
	meta, blocks := parseDoc(t, p, path)
	if len(blocks) != 7 || meta.Engine != "docling" {
		t.Fatalf("async blocks = %d meta=%+v", len(blocks), meta)
	}
	if polls.Load() < 2 {
		t.Errorf("poll count = %d, want >= 2", polls.Load())
	}
}

func TestDoclingAutoFallsBackToAsync(t *testing.T) {
	path := writeFile(t, "a.pdf", []byte("%PDF fake"))
	var asyncUsed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/convert/source":
			http.NotFound(w, r)
		case "/v1/convert/source/async":
			asyncUsed.Store(true)
			fmt.Fprint(w, `{"task_id":"t2","task_status":"success"}`)
		case "/v1/result/t2":
			successJSON(w)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := newTestParser(t, parser.DoclingConfig{
		Endpoint:           srv.URL,
		Mode:               "auto",
		TimeoutSeconds:     5,
		PollIntervalMillis: 1,
		MaxResponseBytes:   1 << 20,
	})
	_, blocks := parseDoc(t, p, path)
	if len(blocks) != 7 {
		t.Fatalf("blocks = %d", len(blocks))
	}
	if !asyncUsed.Load() {
		t.Error("async endpoint was not used as fallback")
	}
}

func TestDoclingFailureStatus(t *testing.T) {
	path := writeFile(t, "a.pdf", []byte("%PDF fake"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"document":{},"status":"failure","errors":[{"message":"boom"}]}`)
	}))
	defer srv.Close()

	p := newTestParser(t, parser.DoclingConfig{Endpoint: srv.URL, Mode: "sync"})
	_, err := p.Parse(context.Background(), parser.ParseRequest{FilePath: path, DocID: "d"}, &parser.CollectSink{})
	if err == nil || !strings.Contains(err.Error(), "failure") {
		t.Fatalf("err = %v, want failure status", err)
	}
}

func TestDoclingNoText(t *testing.T) {
	path := writeFile(t, "a.pdf", []byte("%PDF fake"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"document":{"json_content":{}},"status":"success"}`)
	}))
	defer srv.Close()

	p := newTestParser(t, parser.DoclingConfig{Endpoint: srv.URL, Mode: "sync"})
	_, err := p.Parse(context.Background(), parser.ParseRequest{FilePath: path, DocID: "d"}, &parser.CollectSink{})
	if !errors.Is(err, parser.ErrNoText) {
		t.Fatalf("want ErrNoText, got %v", err)
	}
}

func TestDoclingFallbackText(t *testing.T) {
	path := writeFile(t, "a.pdf", []byte("%PDF fake"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"document":{"text_content":"one\n\ntwo"},"status":"success"}`)
	}))
	defer srv.Close()

	p := newTestParser(t, parser.DoclingConfig{Endpoint: srv.URL, Mode: "sync"})
	meta, blocks := parseDoc(t, p, path)
	if meta.ParseFormat != "raw" {
		t.Errorf("ParseFormat = %q, want raw", meta.ParseFormat)
	}
	if len(blocks) != 2 || blocks[0].Content != "one" || blocks[1].Content != "two" {
		t.Errorf("blocks = %+v", blocks)
	}
}

func TestDoclingResponseLimit(t *testing.T) {
	path := writeFile(t, "a.pdf", []byte("%PDF fake"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		successJSON(w)
	}))
	defer srv.Close()

	p := newTestParser(t, parser.DoclingConfig{
		Endpoint:         srv.URL,
		Mode:             "sync",
		MaxResponseBytes: 16,
	})
	_, err := p.Parse(context.Background(), parser.ParseRequest{FilePath: path, DocID: "d"}, &parser.CollectSink{})
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("want ErrResponseTooLarge, got %v", err)
	}
}

func TestDoclingMaxFileBytes(t *testing.T) {
	path := writeFile(t, "a.pdf", []byte("%PDF fake"))
	p, err := New(parser.DoclingConfig{Endpoint: "http://localhost:1"}, parser.LimitsConfig{MaxFileBytes: 3})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Parse(context.Background(), parser.ParseRequest{FilePath: path, DocID: "d"}, &parser.CollectSink{})
	if !errors.Is(err, parser.ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
}

func TestDoclingNilSink(t *testing.T) {
	path := writeFile(t, "a.pdf", []byte("%PDF fake"))
	p := newTestParser(t, parser.DoclingConfig{Endpoint: "http://localhost:1"})
	_, err := p.Parse(context.Background(), parser.ParseRequest{FilePath: path, DocID: "d"}, nil)
	if err == nil {
		t.Fatal("expected nil sink error")
	}
}

func TestDoclingSourcePathProvenance(t *testing.T) {
	path := writeFile(t, "a.pdf", []byte("%PDF fake"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		successJSON(w)
	}))
	defer srv.Close()

	p := newTestParser(t, parser.DoclingConfig{Endpoint: srv.URL, Mode: "sync"})
	sink := &parser.CollectSink{}
	meta, err := p.Parse(context.Background(), parser.ParseRequest{
		FilePath:   path,
		SourcePath: "/original/report.pdf",
		DocID:      "d",
	}, sink)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Path != "/original/report.pdf" {
		t.Errorf("meta path = %q", meta.Path)
	}
	for i, b := range sink.Blocks {
		if b.Source.Path != "/original/report.pdf" {
			t.Errorf("block[%d] path = %q", i, b.Source.Path)
		}
	}
}

func TestNewClientValidation(t *testing.T) {
	if _, err := New(parser.DoclingConfig{}, parser.LimitsConfig{}); err == nil {
		t.Error("empty endpoint should fail")
	}
	if _, err := New(parser.DoclingConfig{Endpoint: "ftp://example.com"}, parser.LimitsConfig{}); err == nil {
		t.Error("non-http endpoint should fail")
	}
	if _, err := New(parser.DoclingConfig{Endpoint: "http://example.com", Mode: "bogus"}, parser.LimitsConfig{}); err == nil {
		t.Error("invalid mode should fail")
	}
}

func TestTableRowsFromCells(t *testing.T) {
	headers, rows := tableRows(TableData{
		NumRows: 2,
		NumCols: 2,
		TableCells: []Cell{
			{Text: "Name", StartRowOffsetIdx: 0, StartColOffsetIdx: 0, ColumnHeader: true},
			{Text: "Qty", StartRowOffsetIdx: 0, StartColOffsetIdx: 1, ColumnHeader: true},
			{Text: "A", StartRowOffsetIdx: 1, StartColOffsetIdx: 0},
			{Text: "1", StartRowOffsetIdx: 1, StartColOffsetIdx: 1},
		},
	})
	if strings.Join(headers, ",") != "Name,Qty" {
		t.Fatalf("headers = %v", headers)
	}
	if len(rows) != 1 || strings.Join(rows[0], ",") != "A,1" {
		t.Fatalf("rows = %v", rows)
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

func TestDoclingArtifactsAndImages(t *testing.T) {
	png := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	doc := `{
	  "body": {"children": [{"$ref": "#/texts/0"}, {"$ref": "#/pictures/0"}]},
	  "texts": [{"self_ref": "#/texts/0", "label": "text", "text": "Hello"}],
	  "pictures": [{"self_ref": "#/pictures/0", "label": "picture",
	    "image": {"uri": "data:image/png;base64,` + png + `", "mimetype": "image/png"}}],
	  "pages": {"1": {}}
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"document":{"json_content":%s,"md_content":"Hello"},"status":"success"}`, doc)
	}))
	defer srv.Close()

	path := writeFile(t, "a.pdf", []byte("%PDF fake"))
	p := newTestParser(t, parser.DoclingConfig{Endpoint: srv.URL, Mode: "sync"})
	sink := &artifactSink{}
	meta, err := p.Parse(context.Background(), parser.ParseRequest{FilePath: path, DocID: "doc1"}, sink)
	if err != nil {
		t.Fatal(err)
	}
	if meta.PageCount != 1 {
		t.Errorf("PageCount = %d", meta.PageCount)
	}
	if len(sink.Blocks) != 2 || sink.Blocks[1].Type != document.TypeImage {
		t.Fatalf("blocks = %+v", sink.Blocks)
	}
	if src, _ := sink.Blocks[1].Meta["src"].(string); !strings.HasPrefix(src, "assets/image-") {
		t.Errorf("image src = %q", src)
	}
	if len(sink.artifacts["docling.json"]) == 0 || len(sink.artifacts["document.md"]) == 0 {
		t.Errorf("artifacts = %v", sink.artifacts)
	}
	var asset []byte
	for name, data := range sink.artifacts {
		if strings.HasPrefix(name, "assets/image-") {
			asset = data
		}
	}
	if !strings.HasPrefix(string(asset), "\x89PNG") {
		t.Errorf("image asset missing or invalid")
	}
}

func TestDoclingFormulaBecomesEquation(t *testing.T) {
	doc := `{"body":{"children":[{"$ref":"#/texts/0"}]},` +
		`"texts":[{"self_ref":"#/texts/0","label":"formula","text":"E=mc^2"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"document":{"json_content":%s},"status":"success"}`, doc)
	}))
	defer srv.Close()

	path := writeFile(t, "a.pdf", []byte("%PDF fake"))
	p := newTestParser(t, parser.DoclingConfig{Endpoint: srv.URL, Mode: "sync"})
	sink := &parser.CollectSink{}
	_, err := p.Parse(context.Background(), parser.ParseRequest{FilePath: path, DocID: "d"}, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(sink.Blocks) != 1 || sink.Blocks[0].Type != document.TypeEquation {
		t.Fatalf("blocks = %+v", sink.Blocks)
	}
}

func TestDoclingCacheReusesResponse(t *testing.T) {
	path := writeFile(t, "cached.pdf", []byte("%PDF cache-v1"))
	cacheDir := filepath.Join(t.TempDir(), "cache")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		successJSON(w)
	}))
	defer srv.Close()

	cfg := parser.DoclingConfig{
		Endpoint:         srv.URL,
		Mode:             "sync",
		CacheEnabled:     true,
		CacheDir:         cacheDir,
		MaxResponseBytes: 1 << 20,
	}
	parseDoc(t, newTestParser(t, cfg), path)
	parseDoc(t, newTestParser(t, cfg), path)
	if got := hits.Load(); got != 1 {
		t.Fatalf("server hits = %d, want 1 (cache hit)", got)
	}

	if err := os.WriteFile(path, []byte("%PDF cache-v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	parseDoc(t, newTestParser(t, cfg), path)
	if got := hits.Load(); got != 2 {
		t.Fatalf("server hits = %d, want 2 after content change", got)
	}
}
