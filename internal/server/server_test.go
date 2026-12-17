package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"goretrieve/internal/parser"
	"goretrieve/internal/rag"
)

func newTestServer(t *testing.T) (http.Handler, *rag.Engine, rag.Config) {
	t.Helper()
	cfg := rag.DefaultConfig()
	cfg.Ingest.OutputDir = t.TempDir()
	cfg.Embedding.Provider = "local"
	cfg.Embedding.Dimension = 128
	cfg.LLM.Enabled = false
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

func TestIngestRetrieveAndDeleteFlow(t *testing.T) {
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

	for _, mode := range []string{"keyword", "vector", "hybrid"} {
		rec = doJSON(t, h, http.MethodPost, "/api/retrieve", map[string]any{
			"query": "annual leave roll over",
			"mode":  mode,
			"top_k": 3,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("retrieve %s status = %d: %s", mode, rec.Code, rec.Body.String())
		}
		var result struct {
			Mode string `json:"mode"`
			Hits []struct {
				ChunkID string  `json:"chunk_id"`
				DocID   string  `json:"doc_id"`
				Score   float64 `json:"score"`
				Content string  `json:"content"`
			} `json:"hits"`
			Context string `json:"context"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Mode != mode || len(result.Hits) == 0 || result.Context == "" {
			t.Fatalf("retrieve %s result = %+v", mode, result)
		}
		if result.Hits[0].DocID != ingested.DocID || result.Hits[0].ChunkID == "" {
			t.Fatalf("retrieve %s top hit = %+v", mode, result.Hits[0])
		}
	}

	rec = doJSON(t, h, http.MethodPost, "/api/answer", map[string]any{"query": "annual leave"})
	if rec.Code != http.StatusOK {
		t.Fatalf("answer status = %d: %s", rec.Code, rec.Body.String())
	}
	var answer map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer["answer_error"] == nil || answer["hits"] == nil {
		t.Fatalf("expected hits with answer_error when LLM is disabled: %v", answer)
	}

	rec = doJSON(t, h, http.MethodPost, "/api/retrieve", map[string]any{"query": ""})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty query status = %d, want 400", rec.Code)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/retrieve", map[string]any{"query": "x", "mode": "bogus"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad mode status = %d, want 400", rec.Code)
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
	var uploaded rag.IngestBatchResult
	if err := json.Unmarshal(uploadRec.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if len(uploaded.Results) != 1 {
		t.Fatalf("upload batch = %+v", uploaded)
	}
	if uploaded.Results[0].DocID == "" || uploaded.Results[0].Chunks == 0 || uploaded.Results[0].ParseFormat != "lightrag" {
		t.Fatalf("upload result = %+v", uploaded.Results[0])
	}

	// A zip upload expands into one document per entry.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for name, body := range map[string]string{
		"a.txt":     "Warehouse safety rules require helmets inside the yard.",
		"b/b.md":    "# Receiving\n\nDeliveries are checked against the packing list.",
		"c/dup.txt": "Warehouse safety rules require helmets inside the yard.",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	body.Reset()
	mw = multipart.NewWriter(&body)
	fw, err = mw.CreateFormFile("file", "bundle.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(zipBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	_ = mw.WriteField("strategy", "R")
	_ = mw.Close()
	req = httptest.NewRequest(http.MethodPost, "/api/documents/file", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	zipRec := httptest.NewRecorder()
	h.ServeHTTP(zipRec, req)
	if zipRec.Code != http.StatusCreated {
		t.Fatalf("zip upload status = %d: %s", zipRec.Code, zipRec.Body.String())
	}
	var zipBatch rag.IngestBatchResult
	if err := json.Unmarshal(zipRec.Body.Bytes(), &zipBatch); err != nil {
		t.Fatal(err)
	}
	if len(zipBatch.Results) != 2 || len(zipBatch.Skipped) != 1 || len(zipBatch.Errors) != 0 {
		t.Fatalf("zip batch = %+v", zipBatch)
	}
	for _, item := range zipBatch.Results {
		if item.DocID == "" || !strings.HasPrefix(item.FilePath, "bundle.zip!") {
			t.Fatalf("zip item = %+v", item)
		}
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

func TestAsyncZipUploadJobProgress(t *testing.T) {
	h, _, _ := newTestServer(t)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	entries := []struct{ name, body string }{
		{"a/notes.txt", "Safety training is mandatory for drivers each October.\n"},
		{"b/readme.md", "# Readme\n\nDeliveries require a signed packing list.\n"},
		{"c/copy.txt", "Safety training is mandatory for drivers each October.\n"},
	}
	for _, e := range entries {
		w, err := zw.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "bundle.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(zipBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	_ = mw.WriteField("async", "1")
	_ = mw.WriteField("strategy", "R")
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/documents/file", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("async upload status = %d: %s", rec.Code, rec.Body.String())
	}
	var job uploadJobSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	if job.JobID == "" || len(job.Entries) != 3 || job.Status != "pending" {
		t.Fatalf("initial job = %+v", job)
	}
	for _, entry := range job.Entries {
		if entry.Status != rag.IngestEntryPending || !strings.HasPrefix(entry.File, "bundle.zip!") {
			t.Fatalf("initial entry = %+v", entry)
		}
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/uploads/"+job.JobID, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("job status = %d: %s", rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		if job.Status == "completed" || job.Status == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job did not finish: %+v", job.Entries)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if job.Status != "completed" || len(job.Results) != 2 || len(job.Skipped) != 1 || len(job.Errors) != 0 {
		t.Fatalf("finished job = %+v", job)
	}
	counts := map[string]int{}
	for _, entry := range job.Entries {
		counts[entry.Status]++
		if entry.Status == rag.IngestEntryPassed && (entry.Chunks == 0 || entry.DocID == "") {
			t.Fatalf("passed entry missing result data: %+v", entry)
		}
	}
	if counts[rag.IngestEntryPassed] != 2 || counts[rag.IngestEntrySkipped] != 1 || counts[rag.IngestEntryPending] != 0 || counts[rag.IngestEntryProcessing] != 0 {
		t.Fatalf("entry status counts = %+v (%+v)", counts, job.Entries)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/uploads/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing job status = %d, want 404", rec.Code)
	}
}

func TestCORS(t *testing.T) {
	h, _, cfg := newTestServer(t)
	origin := cfg.Server.CORSOrigins[0]

	req := httptest.NewRequest(http.MethodOptions, "/api/retrieve", nil)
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
