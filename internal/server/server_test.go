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
	if current.Config.Default != "basic" || len(current.Engines) != 3 {
		t.Fatalf("initial routing response = %+v", current)
	}

	updated := parser.RoutingConfig{
		Default:  "advanced",
		Routing:  map[string]string{".md": "basic", ".pdf": "advanced"},
		Rules:    []string{"doc*:advanced"},
		Fallback: parser.FallbackConfig{Enabled: true},
	}
	rec = doJSON(t, h, http.MethodPut, "/api/parser/routing", updated)
	if rec.Code != http.StatusOK {
		t.Fatalf("put routing status = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	if current.Config.Default != "advanced" || current.Config.Routing[".md"] != "basic" ||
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
	if job.Status != "parsed" || len(job.Entries) != 1 || job.Entries[0].Parser != "basic" {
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
	if current.Config.Default != "basic" || current.Config.Routing[".md"] != "advanced" ||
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

	rec = doJSONProject(t, h, http.MethodGet, "/api/documents", "finance", nil)
	var docs struct {
		Documents []rag.DocumentSummary `json:"documents"`
		Count     int                   `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &docs); err != nil {
		t.Fatal(err)
	}
	if docs.Count != 1 || docs.Documents[0].FilePath != "finance.txt" || docs.Documents[0].ProjectID != "finance" {
		t.Fatalf("finance documents = %+v", docs)
	}
	rec = doJSONProject(t, h, http.MethodGet, "/api/documents", "", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &docs); err != nil {
		t.Fatal(err)
	}
	if docs.Count != 1 || docs.Documents[0].FilePath != "leave.txt" {
		t.Fatalf("default documents = %+v", docs)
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
	rec = doJSONProject(t, h, http.MethodGet, "/api/documents/"+ingested.DocID, "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("finance doc visible in default status = %d, want 404", rec.Code)
	}

	// Routing/fallback is project-scoped too.
	rec = doJSONProject(t, h, http.MethodPut, "/api/parser/routing", "finance", parser.RoutingConfig{
		Default:  "advanced",
		Routing:  map[string]string{".txt": "basic"},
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
	if routingResp.Config.Default != "advanced" || !routingResp.Config.Fallback.Enabled {
		t.Fatalf("finance routing = %+v", routingResp.Config)
	}
	rec = doJSONProject(t, h, http.MethodGet, "/api/parser/routing", "", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &routingResp); err != nil {
		t.Fatal(err)
	}
	if routingResp.Config.Default != "basic" || routingResp.Config.Fallback.Enabled {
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
	rec = doJSONProject(t, h, http.MethodGet, "/api/documents", "finance", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("documents after project delete status = %d, want 404: %s", rec.Code, rec.Body.String())
	}
	rec = doJSONProject(t, h, http.MethodGet, "/api/documents", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("default documents after finance delete status = %d: %s", rec.Code, rec.Body.String())
	}
}
