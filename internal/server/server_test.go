package server

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"goretrieve/internal/parser"
	"goretrieve/internal/rag"
)

func newTestServer(t *testing.T) (http.Handler, *rag.Engine, rag.Config) {
	t.Helper()
	cfg := rag.DefaultConfig()
	cfg.Ingest.OutputDir = t.TempDir()
	cfg.Embedding.Provider = "local"
	cfg.Embedding.Dimension = 128
	eng, err := rag.New(t.Context(), cfg, parser.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	return New(eng, cfg, "test"), eng, cfg
}

func doJSON(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestIngestAndDeleteFlow(t *testing.T) {
	h, _, _ := newTestServer(t)

	health := doJSON(t, h, http.MethodGet, "/api/health", nil)
	if health.Code != http.StatusOK {
		t.Fatalf("health status = %d: %s", health.Code, health.Body.String())
	}

	rec := doJSON(t, h, http.MethodPost, "/api/documents/text", map[string]any{
		"name":     "leave.txt",
		"content":  "Employees receive twenty days of annual leave. Unused leave rolls over up to five days.",
		"strategy": "R",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("ingest status = %d: %s", rec.Code, rec.Body.String())
	}
	var ingested rag.IngestResult
	if err := json.Unmarshal(rec.Body.Bytes(), &ingested); err != nil {
		t.Fatal(err)
	}
	if ingested.DocID == "" || ingested.Chunks == 0 || ingested.Status != "processed" {
		t.Fatalf("ingest result = %+v", ingested)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/documents", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d", rec.Code)
	}
	var list struct {
		Documents []rag.DocumentSummary `json:"documents"`
		Count     int                   `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Count != 1 || list.Documents[0].DocID != ingested.DocID {
		t.Fatalf("documents = %+v", list)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/documents/"+ingested.DocID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status = %d: %s", rec.Code, rec.Body.String())
	}
	var detail rag.DocumentDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Chunks) != ingested.Chunks {
		t.Fatalf("detail chunks = %d, want %d", len(detail.Chunks), ingested.Chunks)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/documents/"+ingested.DocID+"/chunks", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("chunks status = %d: %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodGet, "/api/documents/missing", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing doc status = %d, want 404", rec.Code)
	}

	rec = doJSON(t, h, http.MethodDelete, "/api/documents/"+ingested.DocID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d: %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/documents/"+ingested.DocID, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("detail after delete status = %d, want 404", rec.Code)
	}
}

func TestUploadEndpointAndConfig(t *testing.T) {
	h, _, _ := newTestServer(t)

	rec := doJSON(t, h, http.MethodGet, "/api/config", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("config status = %d", rec.Code)
	}
	var cfgInfo rag.Info
	if err := json.Unmarshal(rec.Body.Bytes(), &cfgInfo); err != nil {
		t.Fatal(err)
	}
	if cfgInfo.EmbeddingProvider != "local" || cfgInfo.StorageBackend != "memory" {
		t.Fatalf("config info = %+v", cfgInfo)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "notes.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(fw, "# Notes\n\nProject deadlines are every Friday.\n"); err != nil {
		t.Fatal(err)
	}
	_ = mw.WriteField("strategy", "R")
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/documents/file", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	uploadRec := httptest.NewRecorder()
	h.ServeHTTP(uploadRec, req)
	if uploadRec.Code != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", uploadRec.Code, uploadRec.Body.String())
	}
	var uploaded rag.IngestResult
	if err := json.Unmarshal(uploadRec.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if uploaded.DocID == "" || uploaded.Chunks == 0 || uploaded.ParseFormat != "lightrag" {
		t.Fatalf("upload result = %+v", uploaded)
	}

	// Multipart without a file field is a client error.
	req = httptest.NewRequest(http.MethodPost, "/api/documents/file", strings.NewReader(""))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=xyz")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, req)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("missing file status = %d, want 400", badRec.Code)
	}
}

func TestCORS(t *testing.T) {
	h, _, cfg := newTestServer(t)
	origin := cfg.Server.CORSOrigins[0]

	req := httptest.NewRequest(http.MethodOptions, "/api/documents/text", nil)
	req.Header.Set("Origin", origin)
	req.Header.Set("Access-Control-Request-Method", "POST")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != origin {
		t.Fatalf("allow-origin = %q, want %q", got, origin)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set("Origin", "http://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unexpected allow-origin for disallowed origin")
	}
}
