package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"goretrieve/internal/chunking"
	"goretrieve/internal/parser"
	"goretrieve/internal/rag"
)

func newTestServer(t *testing.T) (http.Handler, *rag.Engine, rag.Config) {
	t.Helper()
	cfg := rag.DefaultConfig()
	cfg.Ingest.OutputDir = t.TempDir()
	cfg.Ingest.OriginalDir = t.TempDir()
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
	if ingested.DocID == "" || ingested.Chunks == 0 {
		t.Fatalf("ingest result = %+v", ingested)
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

	// Library document APIs were removed.
	rec = doJSON(t, h, http.MethodGet, "/api/documents", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("removed documents list status = %d, want 404", rec.Code)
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
		if job.Status == "parsed" || job.Status == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("parse job did not finish: %+v", job.Entries)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if job.Status != "parsed" || job.Phase != "parse" {
		t.Fatalf("parse job = %+v, want status parsed in parse phase", job)
	}
	if len(job.Results) != 0 {
		t.Fatalf("parse-only job should not have chunk results yet: %+v", job.Results)
	}
	parseCounts := map[string]int{}
	for _, entry := range job.Entries {
		parseCounts[entry.Status]++
		if entry.Status == rag.IngestEntryParsed && entry.DocID == "" {
			t.Fatalf("parsed entry missing doc id: %+v", entry)
		}
	}
	if parseCounts[rag.IngestEntryParsed] != 2 || parseCounts[rag.IngestEntrySkipped] != 1 ||
		parseCounts[rag.IngestEntryPending] != 0 || parseCounts[rag.IngestEntryProcessing] != 0 {
		t.Fatalf("parse entry status counts = %+v (%+v)", parseCounts, job.Entries)
	}

	// Chunking is a separate explicit step after reviewing parse results.
	chunkRec := doJSON(t, h, http.MethodPost, "/api/uploads/"+job.JobID+"/chunk", map[string]any{"strategy": "R"})
	if chunkRec.Code != http.StatusAccepted {
		t.Fatalf("chunk start status = %d: %s", chunkRec.Code, chunkRec.Body.String())
	}
	var started uploadJobSnapshot
	if err := json.Unmarshal(chunkRec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.Status != "running" || started.Phase != "chunk" {
		t.Fatalf("chunk start snapshot = %+v", started)
	}
	job = started

	deadline = time.Now().Add(10 * time.Second)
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
			t.Fatalf("chunk job did not finish: %+v", job.Entries)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if job.Status != "completed" || job.Phase != "chunk" || len(job.Results) != 2 || len(job.Skipped) != 1 || len(job.Errors) != 0 {
		t.Fatalf("finished job = %+v", job)
	}
	counts := map[string]int{}
	for _, entry := range job.Entries {
		counts[entry.Status]++
		if entry.Status == rag.IngestEntryPassed && (entry.Chunks == 0 || entry.DocID == "") {
			t.Fatalf("passed entry missing result data: %+v", entry)
		}
	}
	if counts[rag.IngestEntryPassed] != 2 || counts[rag.IngestEntrySkipped] != 1 ||
		counts[rag.IngestEntryPending] != 0 || counts[rag.IngestEntryProcessing] != 0 ||
		counts[rag.IngestEntryParsed] != 0 {
		t.Fatalf("entry status counts = %+v (%+v)", counts, job.Entries)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/uploads/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing job status = %d, want 404", rec.Code)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/uploads/missing/chunk", map[string]any{"strategy": "R"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing chunk job status = %d, want 404", rec.Code)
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

func TestParserRoutingAPIAndIngestUsesUpdatedRoute(t *testing.T) {
	h, _, _ := newTestServer(t)

	rec := doJSON(t, h, http.MethodGet, "/api/parser/routing", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get routing status = %d: %s", rec.Code, rec.Body.String())
	}
	var current struct {
		Config  parser.RoutingConfig   `json:"config"`
		Engines []rag.ParserEngineInfo `json:"engines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	if current.Config.Default != "internal" || len(current.Engines) != 2 {
		t.Fatalf("initial routing response = %+v", current)
	}

	updated := parser.RoutingConfig{
		Default:  "internal",
		Routing:  map[string]string{".md": "internal", ".pdf": "internal"},
		Rules:    []string{"doc*:internal"},
		Fallback: parser.FallbackConfig{Enabled: true},
	}
	rec = doJSON(t, h, http.MethodPut, "/api/parser/routing", updated)
	if rec.Code != http.StatusOK {
		t.Fatalf("put routing status = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	if current.Config.Default != "internal" || current.Config.Routing[".md"] != "internal" ||
		!current.Config.Fallback.Enabled {
		t.Fatalf("updated routing response = %+v", current)
	}

	// A .md upload now follows the database route to the Basic text parser
	// instead of the rag.yaml Advanced route.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "routed.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(fw, "# Heading\n\nBody text."); err != nil {
		t.Fatal(err)
	}
	_ = mw.WriteField("async", "1")
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/documents/file", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("upload status = %d: %s", rec.Code, rec.Body.String())
	}
	var job uploadJobSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/uploads/"+job.JobID, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("job status = %d: %s", rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		if job.Status == "parsed" || job.Status == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("parse job timeout: %+v", job)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if job.Status != "parsed" || len(job.Entries) != 1 || job.Entries[0].Parser != "internal" {
		t.Fatalf("routed parse job = %+v", job)
	}

	// Invalid engine names are rejected and leave existing config intact.
	rec = doJSON(t, h, http.MethodPut, "/api/parser/routing", parser.RoutingConfig{
		Default: "bogus",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid put status = %d: %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/parser/routing", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete routing status = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	if current.Config.Default != "internal" || current.Config.Routing[".md"] != "internal" ||
		current.Config.Fallback.Enabled {
		t.Fatalf("reset routing response = %+v", current)
	}
}

func doJSONProject(t *testing.T, h http.Handler, method, path, projectID string, body any) *httptest.ResponseRecorder {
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
	if projectID != "" {
		req.Header.Set("X-Project-ID", projectID)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestProjectsAPIAndIsolation(t *testing.T) {
	h, _, _ := newTestServer(t)

	rec := doJSONProject(t, h, http.MethodGet, "/api/projects", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list projects status = %d: %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Projects []rag.Project `json:"projects"`
		Count    int           `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Count != 1 || list.Projects[0].ID != rag.DefaultProjectID {
		t.Fatalf("initial projects = %+v", list)
	}

	rec = doJSONProject(t, h, http.MethodPost, "/api/projects", "", map[string]any{
		"id":          "finance",
		"name":        "Finance",
		"description": "Quarterly reports",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project status = %d: %s", rec.Code, rec.Body.String())
	}
	var created rag.Project
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID != "finance" || created.Name != "Finance" {
		t.Fatalf("created project = %+v", created)
	}

	// Invalid and duplicate project ids are rejected cleanly.
	rec = doJSONProject(t, h, http.MethodPost, "/api/projects", "", map[string]any{"id": "bad id!", "name": "Bad"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid project status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	rec = doJSONProject(t, h, http.MethodPost, "/api/projects", "", map[string]any{"id": "finance", "name": "Again"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate project status = %d, want 409: %s", rec.Code, rec.Body.String())
	}

	// Ingest text into finance via header; same endpoint without header writes default.
	rec = doJSONProject(t, h, http.MethodPost, "/api/documents/text", "finance", map[string]any{
		"name":     "finance.txt",
		"content":  "Quarterly budget closes every invoice with itemized receipts.",
		"strategy": "R",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("finance ingest status = %d: %s", rec.Code, rec.Body.String())
	}
	var ingested rag.IngestResult
	if err := json.Unmarshal(rec.Body.Bytes(), &ingested); err != nil {
		t.Fatal(err)
	}
	if ingested.ProjectID != "finance" || ingested.DocID == "" {
		t.Fatalf("finance ingest result = %+v", ingested)
	}
	rec = doJSONProject(t, h, http.MethodPost, "/api/documents/text", "", map[string]any{
		"name":     "leave.txt",
		"content":  "Employees receive twenty days of annual leave each year.",
		"strategy": "R",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("default ingest status = %d: %s", rec.Code, rec.Body.String())
	}

	rec = doJSONProject(t, h, http.MethodPost, "/api/retrieve", "finance", map[string]any{
		"query": "quarterly budget invoices receipts",
		"mode":  "keyword",
		"top_k": 3,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("finance retrieve status = %d: %s", rec.Code, rec.Body.String())
	}
	var res struct {
		Hits []struct {
			DocID string `json:"doc_id"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 || res.Hits[0].DocID != ingested.DocID {
		t.Fatalf("finance retrieve hits = %+v", res.Hits)
	}
	// Routing/fallback is project-scoped too.
	rec = doJSONProject(t, h, http.MethodPut, "/api/parser/routing", "finance", parser.RoutingConfig{
		Default:  "internal",
		Routing:  map[string]string{".txt": "internal"},
		Fallback: parser.FallbackConfig{Enabled: true},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update finance routing status = %d: %s", rec.Code, rec.Body.String())
	}
	rec = doJSONProject(t, h, http.MethodGet, "/api/parser/routing", "finance", nil)
	var routingResp struct {
		Config parser.RoutingConfig `json:"config"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &routingResp); err != nil {
		t.Fatal(err)
	}
	if routingResp.Config.Default != "internal" || !routingResp.Config.Fallback.Enabled {
		t.Fatalf("finance routing = %+v", routingResp.Config)
	}
	rec = doJSONProject(t, h, http.MethodGet, "/api/parser/routing", "", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &routingResp); err != nil {
		t.Fatal(err)
	}
	if routingResp.Config.Default != "internal" || routingResp.Config.Fallback.Enabled {
		t.Fatalf("default routing leaked finance settings: %+v", routingResp.Config)
	}

	// Project metadata update and deletion rules.
	rec = doJSONProject(t, h, http.MethodPut, "/api/projects/finance", "", map[string]any{"name": "Finance & Accounting"})
	if rec.Code != http.StatusOK {
		t.Fatalf("update project status = %d: %s", rec.Code, rec.Body.String())
	}
	rec = doJSONProject(t, h, http.MethodDelete, "/api/projects/default", "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("delete default status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	rec = doJSONProject(t, h, http.MethodDelete, "/api/projects/finance", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete finance status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestIngestTraceAndSurgicalReplace(t *testing.T) {
	h, eng, cfg := newTestServer(t)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create("docs/bad.docx")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("this is not a valid docx zip"))
	w, err = zw.Create("docs/good.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("Safety training is mandatory for drivers."))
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
	batchID := job.JobID

	waitIngestStatus := func(want ...string) *rag.IngestDetail {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			getReq := httptest.NewRequest(http.MethodGet, "/api/ingests/"+batchID, nil)
			getRec := httptest.NewRecorder()
			h.ServeHTTP(getRec, getReq)
			if getRec.Code != http.StatusOK {
				t.Fatalf("get ingest status = %d: %s", getRec.Code, getRec.Body.String())
			}
			var detail rag.IngestDetail
			if err := json.Unmarshal(getRec.Body.Bytes(), &detail); err != nil {
				t.Fatal(err)
			}
			for _, w := range want {
				if detail.Status == w {
					return &detail
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("ingest %s stayed in status %q, want %v: %+v", batchID, detail.Status, want, detail.Entries)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	detail := waitIngestStatus(rag.IngestStatusParsed, rag.IngestStatusParsedWithErrors)
	if detail.Status != rag.IngestStatusParsedWithErrors {
		t.Fatalf("detail status = %q, want parsed_with_errors", detail.Status)
	}
	if len(detail.Entries) != 2 {
		t.Fatalf("entries = %+v, want 2", detail.Entries)
	}
	var failed *rag.IngestEntry
	var parsedEntry *rag.IngestEntry
	for i := range detail.Entries {
		switch detail.Entries[i].Status {
		case rag.IngestEntryFailed:
			failed = &detail.Entries[i]
		case rag.IngestEntryParsed:
			parsedEntry = &detail.Entries[i]
		}
	}
	if failed == nil || parsedEntry == nil {
		t.Fatalf("entries = %+v, want one failed and one parsed", detail.Entries)
	}
	if failed.RelativePath != "docs/bad.docx" || failed.ID == "" {
		t.Fatalf("failed entry = %+v", failed)
	}
	if parsedEntry.RelativePath != "docs/good.txt" || parsedEntry.DocID == "" {
		t.Fatalf("parsed entry = %+v", parsedEntry)
	}

	// Batch list should include the persisted ingest record.
	listReq := httptest.NewRequest(http.MethodGet, "/api/ingests", nil)
	listRec := httptest.NewRecorder()
	h.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list ingests status = %d: %s", listRec.Code, listRec.Body.String())
	}
	var listed struct {
		Ingests []rag.IngestBatch `json:"ingests"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range listed.Ingests {
		if b.ID == batchID && b.Kind == "zip" && b.Name == "bundle.zip" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ingest list missing %s: %+v", batchID, listed.Ingests)
	}

	// Partial success: chunking continues with the parsed entry even though one
	// entry failed.
	chunkBody := bytes.NewReader([]byte(`{"strategy":"R"}`))
	chunkReq := httptest.NewRequest(http.MethodPost, "/api/ingests/"+batchID+"/chunk", chunkBody)
	chunkReq.Header.Set("Content-Type", "application/json")
	chunkRec := httptest.NewRecorder()
	h.ServeHTTP(chunkRec, chunkReq)
	if chunkRec.Code != http.StatusAccepted {
		t.Fatalf("chunk status = %d: %s", chunkRec.Code, chunkRec.Body.String())
	}
	detail = waitIngestStatus(rag.IngestStatusCompleted, rag.IngestStatusCompletedWithError)
	if detail.Status != rag.IngestStatusCompletedWithError || detail.FailedEntries != 1 || detail.ChunkedEntries != 1 {
		t.Fatalf("chunked batch = %+v", detail.IngestBatch)
	}

	// Replace the failed entry surgically.
	var replBody bytes.Buffer
	rmw := multipart.NewWriter(&replBody)
	rfw, err := rmw.CreateFormFile("file", "fixed.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rfw.Write([]byte("Replacement safety handbook for all drivers."))
	_ = rmw.Close()
	replaceReq := httptest.NewRequest(http.MethodPost, "/api/ingests/"+batchID+"/entries/"+failed.ID+"/replace", &replBody)
	replaceReq.Header.Set("Content-Type", rmw.FormDataContentType())
	replaceRec := httptest.NewRecorder()
	h.ServeHTTP(replaceRec, replaceReq)
	if replaceRec.Code != http.StatusOK {
		t.Fatalf("replace status = %d: %s", replaceRec.Code, replaceRec.Body.String())
	}
	var replaced rag.IngestDetail
	if err := json.Unmarshal(replaceRec.Body.Bytes(), &replaced); err != nil {
		t.Fatal(err)
	}
	if replaced.Status != rag.IngestStatusCompleted || replaced.FailedEntries != 0 || replaced.ChunkedEntries != 2 {
		t.Fatalf("replaced batch = %+v", replaced.IngestBatch)
	}
	var replacedEntry *rag.IngestEntry
	for i := range replaced.Entries {
		if replaced.Entries[i].ID == failed.ID {
			replacedEntry = &replaced.Entries[i]
		}
	}
	if replacedEntry == nil || replacedEntry.Status != rag.IngestEntryPassed || replacedEntry.DocID == "" {
		t.Fatalf("replaced entry = %+v", replacedEntry)
	}
	if replacedEntry.Error != "" || replacedEntry.ReplacementPath == "" || !strings.Contains(replacedEntry.ReplacementPath, "replacements") {
		t.Fatalf("replaced entry paths/error = %+v", replacedEntry)
	}
	contentPath := filepath.Join(replacedEntry.ExtractedPath, "content.jsonl")
	if data, err := os.ReadFile(contentPath); err != nil {
		t.Fatalf("read replaced content: %v", err)
	} else if !strings.Contains(string(data), "Replacement safety handbook") {
		t.Fatalf("replaced content not overwritten: %s", data)
	}
	if _, err := os.Stat(filepath.Join(cfg.Ingest.OutputDir, "default", "bundle", "docs", "bad.docx")); err != nil {
		t.Fatalf("mirrored output dir missing after replace: %v", err)
	}
	// Original download endpoint serves the preserved source bytes.
	dlReq := httptest.NewRequest(http.MethodGet, "/api/ingests/"+batchID+"/entries/"+parsedEntry.ID+"/download", nil)
	dlRec := httptest.NewRecorder()
	h.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK || !strings.Contains(dlRec.Body.String(), "Safety training is mandatory") {
		t.Fatalf("original download = %d: %s", dlRec.Code, dlRec.Body.String())
	}
	dlReq = httptest.NewRequest(http.MethodGet, "/api/ingests/"+batchID+"/entries/"+failed.ID+"/download", nil)
	dlRec = httptest.NewRecorder()
	h.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK || !strings.Contains(dlRec.Body.String(), "Replacement safety handbook") {
		t.Fatalf("replacement download = %d: %s", dlRec.Code, dlRec.Body.String())
	}
	// Chunked replacement document should be retrievable/searchable.
	docDetail, err := eng.GetDocument(t.Context(), replacedEntry.DocID)
	if err != nil || len(docDetail.Chunks) == 0 || !strings.Contains(docDetail.Chunks[0].Content, "Replacement safety handbook") {
		t.Fatalf("replacement document = %+v, err=%v", docDetail, err)
	}

	// Successful entries can also be updated by uploading a new file.
	var updateBody bytes.Buffer
	umw := multipart.NewWriter(&updateBody)
	ufw, err := umw.CreateFormFile("file", "updated_policy.md")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ufw.Write([]byte("# Updated Policy\n\nAll drivers must complete refreshed safety training."))
	_ = umw.Close()
	updateReq := httptest.NewRequest(http.MethodPost, "/api/ingests/"+batchID+"/entries/"+parsedEntry.ID+"/replace", &updateBody)
	updateReq.Header.Set("Content-Type", umw.FormDataContentType())
	updateRec := httptest.NewRecorder()
	h.ServeHTTP(updateRec, updateReq)
	if updateRec.Code != http.StatusOK {
		t.Fatalf("update successful entry status = %d: %s", updateRec.Code, updateRec.Body.String())
	}
	var updated rag.IngestDetail
	if err := json.Unmarshal(updateRec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	var updatedEntry *rag.IngestEntry
	for i := range updated.Entries {
		if updated.Entries[i].ID == parsedEntry.ID {
			updatedEntry = &updated.Entries[i]
		}
	}
	if updatedEntry == nil || updatedEntry.Status != rag.IngestEntryPassed || updatedEntry.Name != "updated_policy.md" {
		t.Fatalf("updated successful entry = %+v", updatedEntry)
	}
	if updatedEntry.RelativePath != "docs/updated_policy.md" || updatedEntry.File != "bundle.zip!docs/updated_policy.md" {
		t.Fatalf("updated successful entry paths = %+v", updatedEntry)
	}
	docDetail, err = eng.GetDocument(t.Context(), updatedEntry.DocID)
	if err != nil || len(docDetail.Chunks) == 0 || !strings.Contains(docDetail.Chunks[0].Content, "refreshed safety training") {
		t.Fatalf("updated document = %+v, err=%v", docDetail, err)
	}
}

func TestDeleteIngestEntryAndBatch(t *testing.T) {
	h, eng, cfg := newTestServer(t)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for _, e := range []struct{ name, body string }{
		{"docs/one.txt", "First file content for deletion test."},
		{"docs/two.txt", "Second file content for deletion test."},
	} {
		w, err := zw.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, e.body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "delete-me.zip")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(zipBuf.Bytes())
	_ = mw.WriteField("strategy", "R")
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/documents/file", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("zip upload status = %d: %s", rec.Code, rec.Body.String())
	}
	var uploaded rag.IngestBatchResult
	if err := json.Unmarshal(rec.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	batchID := uploaded.IngestID
	if batchID == "" {
		t.Fatal("missing ingest id")
	}
	detail, err := eng.GetIngestBatch(t.Context(), batchID, "default")
	if err != nil || len(detail.Entries) != 2 {
		t.Fatalf("detail = %+v, err=%v", detail, err)
	}
	entry := detail.Entries[0]
	docID := entry.DocID
	extracted := entry.ExtractedPath
	if extracted == "" {
		t.Fatal("missing extracted path")
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/api/ingests/"+batchID+"/entries/"+entry.ID, nil)
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete entry status = %d: %s", delRec.Code, delRec.Body.String())
	}
	var delResp struct {
		BatchDeleted bool              `json:"batch_deleted"`
		Detail       *rag.IngestDetail `json:"detail"`
	}
	if err := json.Unmarshal(delRec.Body.Bytes(), &delResp); err != nil {
		t.Fatal(err)
	}
	if delResp.BatchDeleted || delResp.Detail == nil || len(delResp.Detail.Entries) != 1 {
		t.Fatalf("delete entry response = %+v", delResp)
	}
	if _, err := os.Stat(extracted); !os.IsNotExist(err) {
		t.Fatalf("extracted entry dir still exists: %v", err)
	}
	if _, err := eng.GetDocument(t.Context(), docID); !errors.Is(err, rag.ErrNotFound) {
		t.Fatalf("deleted entry document err = %v, want ErrNotFound", err)
	}
	origPath := filepath.Join(cfg.Ingest.OriginalDir, "default", "delete-me.zip")
	if _, err := os.Stat(origPath); err != nil {
		t.Fatalf("original zip should remain after single entry delete: %v", err)
	}

	// Deleting the remaining entry removes the whole batch and original.
	remaining := delResp.Detail.Entries[0]
	delReq = httptest.NewRequest(http.MethodDelete, "/api/ingests/"+batchID+"/entries/"+remaining.ID, nil)
	delRec = httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete last entry status = %d: %s", delRec.Code, delRec.Body.String())
	}
	if err := json.Unmarshal(delRec.Body.Bytes(), &delResp); err != nil {
		t.Fatal(err)
	}
	if !delResp.BatchDeleted {
		t.Fatalf("delete last entry response = %+v", delResp)
	}
	if _, err := eng.GetIngestBatch(t.Context(), batchID, "default"); !errors.Is(err, rag.ErrNotFound) {
		t.Fatalf("batch after last entry delete err = %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(origPath); !os.IsNotExist(err) {
		t.Fatalf("original zip still exists after batch delete: %v", err)
	}

	// Single file upload can be deleted as a whole batch.
	var singleBody bytes.Buffer
	smw := multipart.NewWriter(&singleBody)
	sfw, err := smw.CreateFormFile("file", "single.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = sfw.Write([]byte("Single file to delete."))
	_ = smw.Close()
	req = httptest.NewRequest(http.MethodPost, "/api/documents/file", &singleBody)
	req.Header.Set("Content-Type", smw.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("single upload status = %d: %s", rec.Code, rec.Body.String())
	}
	var single rag.IngestBatchResult
	if err := json.Unmarshal(rec.Body.Bytes(), &single); err != nil {
		t.Fatal(err)
	}
	singleDetail, err := eng.GetIngestBatch(t.Context(), single.IngestID, "default")
	if err != nil || len(singleDetail.Entries) != 1 {
		t.Fatalf("single detail = %+v, err=%v", singleDetail, err)
	}
	singleExtracted := singleDetail.Entries[0].ExtractedPath
	delReq = httptest.NewRequest(http.MethodDelete, "/api/ingests/"+single.IngestID, nil)
	delRec = httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete single batch status = %d: %s", delRec.Code, delRec.Body.String())
	}
	if _, err := os.Stat(singleExtracted); !os.IsNotExist(err) {
		t.Fatalf("single extracted dir still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Ingest.OriginalDir, "default", "single.txt")); !os.IsNotExist(err) {
		t.Fatalf("single original still exists: %v", err)
	}
}

func TestUploadPreservesOriginalAndMirrorsZipFolders(t *testing.T) {
	h, _, cfg := newTestServer(t)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	entries := []struct{ name, body string }{
		{"messy/docs/report.txt", "Quarterly revenue was ETB 48.2 million.\n"},
		{"messy/docs/readme.md", "# Readme\n\nNested folder file.\n"},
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
	_ = mw.WriteField("strategy", "R")
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/documents/file", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("zip upload status = %d: %s", rec.Code, rec.Body.String())
	}

	origPath := filepath.Join(cfg.Ingest.OriginalDir, "default", "bundle.zip")
	saved, err := os.ReadFile(origPath)
	if err != nil {
		t.Fatalf("preserved original missing at %s: %v", origPath, err)
	}
	if !bytes.Equal(saved, zipBuf.Bytes()) {
		t.Fatalf("preserved original bytes differ")
	}

	wantDoc := filepath.Join(cfg.Ingest.OutputDir, "default", "bundle", "messy", "docs", "report.txt")
	for _, name := range []string{"content.jsonl", "meta.json", "parsed/blocks.jsonl", "parsed/meta.json"} {
		if _, err := os.Stat(filepath.Join(wantDoc, filepath.FromSlash(name))); err != nil {
			t.Errorf("mirrored extracted file missing at %s: %v", filepath.Join(wantDoc, name), err)
		}
	}
	metaBytes, err := os.ReadFile(filepath.Join(wantDoc, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Path  string         `json:"path"`
		Extra map[string]any `json:"extra"`
	}
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Path != origPath+"!messy/docs/report.txt" {
		t.Errorf("meta path = %q, want preserved original path", meta.Path)
	}
	if archive, _ := meta.Extra["archive"].(string); archive != origPath {
		t.Errorf("meta archive = %q, want %q", archive, origPath)
	}
}

func TestStreamingAnswerEndpoint(t *testing.T) {
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"Answer [1]."},"finish_reason":"stop"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Employees \"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"get twenty days [1].\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer llmSrv.Close()

	cfg := rag.DefaultConfig()
	cfg.Ingest.OutputDir = t.TempDir()
	cfg.Ingest.OriginalDir = t.TempDir()
	cfg.Embedding.Provider = "local"
	cfg.Embedding.Dimension = 128
	cfg.Graph.Extraction = "heuristic"
	cfg.LLM.Enabled = true
	cfg.LLM.BaseURL = llmSrv.URL
	cfg.LLM.Model = "test-model"
	cfg.LLM.APIKey = "test-key"
	cfg.LLM.TimeoutSeconds = 5
	eng, err := rag.New(t.Context(), cfg, parser.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	h := New(eng, cfg, "test")
	if _, err := eng.IngestText(t.Context(), "Employees receive twenty days of annual leave each year.", rag.IngestOptions{Name: "leave.txt", Strategy: "R"}); err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, h, http.MethodPost, "/api/answer/stream", map[string]any{
		"query": "annual leave days", "mode": "keyword", "top_k": 3,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{"event: meta", "event: delta", "event: done", "Employees ", "get twenty days [1].", `"answer":"Employees get twenty days [1]."`} {
		if !strings.Contains(body, want) {
			t.Fatalf("SSE body missing %q:\n%s", want, body)
		}
	}
}

func TestKnowledgeCompilationEndpoints(t *testing.T) {
	h, eng, _ := newTestServer(t)
	ctx := context.Background()
	if _, err := eng.IngestText(ctx, "Company leave policy grants twenty days of annual leave and up to five rollover days.", rag.IngestOptions{Name: "leave.txt", Strategy: "R"}); err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, h, http.MethodPost, "/api/knowledge/compile", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("compile status = %d: %s", rec.Code, rec.Body.String())
	}
	var compiled chunking.CompilationResult
	if err := json.Unmarshal(rec.Body.Bytes(), &compiled); err != nil {
		t.Fatal(err)
	}
	if compiled.Meta.ChunkCount == 0 || len(compiled.Tree) == 0 {
		t.Fatalf("compile response = %+v", compiled)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/knowledge/summaries", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("summaries status = %d: %s", rec.Code, rec.Body.String())
	}
	var stored chunking.CompilationResult
	if err := json.Unmarshal(rec.Body.Bytes(), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Meta.Fingerprint != compiled.Meta.Fingerprint || len(stored.Tree) != len(compiled.Tree) {
		t.Fatalf("stored summaries mismatch")
	}
	rec = doJSON(t, h, http.MethodPost, "/api/retrieve", map[string]any{
		"query": "overall summary of the whole dataset", "mode": "global", "top_k": 3,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("global retrieve status = %d: %s", rec.Code, rec.Body.String())
	}
	var result struct {
		Mode      string                   `json:"mode"`
		Hits      []json.RawMessage        `json:"hits"`
		Summaries []chunking.SummaryRecord `json:"summaries"`
		Context   string                   `json:"context"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Mode != "global" || len(result.Summaries) == 0 || !strings.Contains(result.Context, "Dataset knowledge summaries:") {
		t.Fatalf("global retrieve result = %+v", result)
	}
}
