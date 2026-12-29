// Package server exposes the RAG engine over a Gin HTTP API.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"goretrieve/internal/parser"
	"goretrieve/internal/rag"
	"goretrieve/internal/retrieval"
)

// New builds the Gin engine with API routes and CORS middleware.
func New(engine *rag.Engine, cfg rag.Config, version string) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(requestLogger(), recoveryMiddleware(), corsMiddleware(cfg.Server.CORSOrigins))
	router.MaxMultipartMemory = 32 << 20
	jobs := newUploadJobStore(engine)

	api := router.Group("/api")
	{
		api.GET("/health", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"status":      "ok",
				"version":     version,
				"uptime_secs": int64(engine.Uptime() / time.Second),
			})
		})
		api.GET("/config", func(c *gin.Context) {
			c.JSON(http.StatusOK, engine.Info())
		})
		api.GET("/stats", func(c *gin.Context) {
			st, err := engine.Stats(c.Request.Context(), requestProjectID(c))
			if err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusOK, st)
		})
		api.GET("/graph", func(c *gin.Context) {
			view, err := engine.Graph(c.Request.Context(), requestProjectID(c))
			if err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusOK, view)
		})

		api.GET("/knowledge/summaries", func(c *gin.Context) {
			res, err := engine.KnowledgeSummaries(c.Request.Context(), requestProjectID(c))
			if err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusOK, res)
		})
		api.POST("/knowledge/compile", func(c *gin.Context) {
			res, err := engine.CompileKnowledge(c.Request.Context(), requestProjectID(c))
			if err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusOK, res)
		})

		api.GET("/parser/routing", func(c *gin.Context) {
			rc, engines, err := engine.ParserRouting(c.Request.Context(), requestProjectID(c))
			if err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusOK, gin.H{"config": rc, "engines": engines})
		})
		api.PUT("/parser/routing", func(c *gin.Context) {
			var rc parser.RoutingConfig
			if err := c.ShouldBindJSON(&rc); err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			projectID := requestProjectID(c)
			updated, err := engine.UpdateParserRouting(c.Request.Context(), rc, projectID)
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			_, engines, err := engine.ParserRouting(c.Request.Context(), projectID)
			if err != nil {
				fail(c, http.StatusInternalServerError, err)
				return
			}
			c.JSON(http.StatusOK, gin.H{"config": updated, "engines": engines})
		})
		api.DELETE("/parser/routing", func(c *gin.Context) {
			projectID := requestProjectID(c)
			rc, err := engine.ResetParserRouting(c.Request.Context(), projectID)
			if err != nil {
				failLookup(c, err)
				return
			}
			_, engines, err := engine.ParserRouting(c.Request.Context(), projectID)
			if err != nil {
				fail(c, http.StatusInternalServerError, err)
				return
			}
			c.JSON(http.StatusOK, gin.H{"config": rc, "engines": engines})
		})

		api.GET("/projects", func(c *gin.Context) {
			projects, err := engine.ListProjects(c.Request.Context())
			if err != nil {
				fail(c, http.StatusInternalServerError, err)
				return
			}
			c.JSON(http.StatusOK, gin.H{
				"projects":           projects,
				"count":              len(projects),
				"default_project_id": rag.DefaultProjectID,
			})
		})
		api.POST("/projects", func(c *gin.Context) {
			var input rag.CreateProjectInput
			if err := c.ShouldBindJSON(&input); err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			p, err := engine.CreateProject(c.Request.Context(), input)
			if err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusCreated, p)
		})
		api.GET("/projects/:id", func(c *gin.Context) {
			p, err := engine.GetProject(c.Request.Context(), c.Param("id"))
			if err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusOK, p)
		})
		api.PUT("/projects/:id", func(c *gin.Context) {
			var input rag.UpdateProjectInput
			if err := c.ShouldBindJSON(&input); err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			p, err := engine.UpdateProject(c.Request.Context(), c.Param("id"), input)
			if err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusOK, p)
		})
		api.DELETE("/projects/:id", func(c *gin.Context) {
			id := c.Param("id")
			if err := engine.DeleteProject(c.Request.Context(), id); err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusOK, gin.H{"deleted": rag.NormalizeProjectID(id)})
		})

		api.GET("/uploads/:id", func(c *gin.Context) {
			id := c.Param("id")
			snap, ok := jobs.snapshot(id)
			if !ok {
				detail, err := engine.GetIngestBatch(c.Request.Context(), id, requestProjectID(c))
				if err != nil {
					fail(c, http.StatusNotFound, errors.New("upload job not found"))
					return
				}
				snap = jobs.adopt(detail)
			}
			c.JSON(http.StatusOK, snap)
		})
		api.GET("/ingests", func(c *gin.Context) {
			projectID := requestProjectID(c)
			batches, err := engine.ListIngestBatches(c.Request.Context(), projectID)
			if err != nil {
				failLookup(c, err)
				return
			}
			// Recover batches left in an active phase by a previous server
			// process so the UI offers "Chunk" for remaining parsed entries.
			recovered := false
			for _, b := range batches {
				if b.Status != rag.IngestStatusParsing && b.Status != rag.IngestStatusChunking {
					continue
				}
				if _, ok := jobs.snapshot(b.ID); ok {
					continue
				}
				detail, derr := engine.GetIngestBatch(c.Request.Context(), b.ID, projectID)
				if derr != nil {
					continue
				}
				jobs.adopt(detail)
				recovered = true
			}
			if recovered {
				if refreshed, rerr := engine.ListIngestBatches(c.Request.Context(), projectID); rerr == nil {
					batches = refreshed
				}
			}
			c.JSON(http.StatusOK, gin.H{"ingests": batches, "count": len(batches)})
		})
		api.GET("/ingests/:id", func(c *gin.Context) {
			id := c.Param("id")
			detail, err := engine.GetIngestBatch(c.Request.Context(), id, requestProjectID(c))
			if err != nil {
				failLookup(c, err)
				return
			}
			if _, ok := jobs.snapshot(id); !ok && (detail.Status == rag.IngestStatusParsing || detail.Status == rag.IngestStatusChunking) {
				jobs.adopt(detail)
				if refreshed, gerr := engine.GetIngestBatch(c.Request.Context(), id, requestProjectID(c)); gerr == nil {
					detail = refreshed
				}
			}
			c.JSON(http.StatusOK, detail)
		})
		api.DELETE("/ingests/:id", func(c *gin.Context) {
			id := c.Param("id")
			if err := engine.DeleteIngestBatch(c.Request.Context(), id, requestProjectID(c)); err != nil {
				failLookup(c, err)
				return
			}
			jobs.remove(id)
			c.JSON(http.StatusOK, gin.H{"deleted": id})
		})
		api.DELETE("/ingests/:id/entries/:entryId", func(c *gin.Context) {
			id := c.Param("id")
			entryID := c.Param("entryId")
			batchDeleted, detail, err := engine.DeleteIngestEntry(c.Request.Context(), id, entryID, requestProjectID(c))
			if err != nil {
				failLookup(c, err)
				return
			}
			if batchDeleted {
				jobs.remove(id)
				c.JSON(http.StatusOK, gin.H{"deleted": entryID, "batch_deleted": true})
				return
			}
			jobs.refreshFromDetail(detail)
			c.JSON(http.StatusOK, gin.H{"deleted": entryID, "batch_deleted": false, "detail": detail})
		})
		api.POST("/ingests/:id/entries/:entryId/pause", func(c *gin.Context) {
			handleIngestEntryPause(c, jobs, engine, true)
		})
		api.POST("/ingests/:id/entries/:entryId/resume", func(c *gin.Context) {
			handleIngestEntryPause(c, jobs, engine, false)
		})
		api.GET("/ingests/:id/entries/:entryId/download", func(c *gin.Context) {
			data, filename, err := engine.ReadIngestEntryOriginal(c.Request.Context(), c.Param("id"), c.Param("entryId"), requestProjectID(c))
			if err != nil {
				failLookup(c, err)
				return
			}
			disposition := mime.FormatMediaType("attachment", map[string]string{"filename": filename})
			if disposition == "" {
				disposition = "attachment"
			}
			c.Header("Content-Disposition", disposition)
			c.Data(http.StatusOK, "application/octet-stream", data)
		})
		api.POST("/ingests/:id/entries/:entryId/replace", func(c *gin.Context) {
			if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			header, err := c.FormFile("file")
			if err != nil {
				fail(c, http.StatusBadRequest, errors.New("file field is required"))
				return
			}
			f, err := header.Open()
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			defer f.Close()
			projectID := strings.TrimSpace(c.PostForm("project_id"))
			if projectID == "" {
				projectID = requestProjectID(c)
			}
			detail, err := engine.ReplaceIngestEntry(c.Request.Context(), c.Param("id"), c.Param("entryId"), header.Filename, f, rag.IngestOptions{ProjectID: projectID})
			if err != nil {
				if detail != nil {
					jobs.refreshFromDetail(detail)
				}
				if errors.Is(err, rag.ErrNotFound) || errors.Is(err, rag.ErrProjectNotFound) {
					failLookup(c, err)
				} else {
					fail(c, http.StatusBadRequest, err)
				}
				return
			}
			jobs.refreshFromDetail(detail)
			c.JSON(http.StatusOK, detail)
		})
		api.POST("/uploads/:id/chunk", func(c *gin.Context) { handleUploadChunk(c, jobs, engine) })
		api.POST("/ingests/:id/chunk", func(c *gin.Context) { handleUploadChunk(c, jobs, engine) })
		api.POST("/documents/text", func(c *gin.Context) {
			var req ingestRequest
			if err := c.ShouldBindJSON(&req); err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			if strings.TrimSpace(req.ProjectID) == "" {
				req.ProjectID = requestProjectID(c)
			}
			res, err := engine.IngestText(c.Request.Context(), req.Content, req.toOptions())
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			slog.Info("text ingest complete",
				"doc_id", res.DocID,
				"file", res.FilePath,
				"chunks", res.Chunks,
				"tokens", res.Tokens,
				"duration_ms", res.DurationMS,
			)
			batchRes := &rag.IngestBatchResult{Results: []rag.IngestResult{*res}}
			persistSyncIngest(engine, req.ProjectID, res.FilePath, "text", batchRes, req.toOptions(), time.Duration(res.DurationMS)*time.Millisecond)
			res.IngestID = batchRes.IngestID
			c.JSON(http.StatusCreated, res)
		})
		api.POST("/documents/file", func(c *gin.Context) {
			uploadStart := time.Now()
			if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			header, err := c.FormFile("file")
			if err != nil {
				fail(c, http.StatusBadRequest, errors.New("file field is required"))
				return
			}
			projectID := strings.TrimSpace(c.PostForm("project_id"))
			if projectID == "" {
				projectID = requestProjectID(c)
			}
			opts := rag.IngestOptions{
				ProjectID:      projectID,
				DocID:          strings.TrimSpace(c.PostForm("doc_id")),
				ProcessOptions: strings.TrimSpace(c.PostForm("process_options")),
				Strategy:       strings.TrimSpace(c.PostForm("strategy")),
			}
			if v := strings.TrimSpace(c.PostForm("chunk_token_size")); v != "" {
				n, err := strconv.Atoi(v)
				if err != nil {
					fail(c, http.StatusBadRequest, errors.New("chunk_token_size must be an integer"))
					return
				}
				opts.ChunkTokenSize = &n
			}
			if v := strings.TrimSpace(c.PostForm("chunk_overlap_token_size")); v != "" {
				n, err := strconv.Atoi(v)
				if err != nil {
					fail(c, http.StatusBadRequest, errors.New("chunk_overlap_token_size must be an integer"))
					return
				}
				opts.ChunkOverlap = &n
			}
			f, err := header.Open()
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			defer f.Close()
			name := header.Filename
			if override := strings.TrimSpace(c.PostForm("name")); override != "" {
				name = override
			}
			displayName := rag.SanitizeFilename(name)
			slog.Info("upload received",
				"filename", displayName,
				"size_bytes", header.Size,
				"strategy", opts.Strategy,
				"process_options", opts.ProcessOptions,
				"doc_id", opts.DocID,
				"async", isAsyncForm(c),
			)
			if isAsyncForm(c) {
				tmpPath, err := saveUploadTemp(f, displayName)
				if err != nil {
					slog.Error("upload save failed", "filename", displayName, "error", err)
					fail(c, http.StatusBadRequest, err)
					return
				}
				snap := startUploadJob(jobs, engine, tmpPath, displayName, opts)
				slog.Info("upload parse job accepted", "job_id", snap.JobID, "filename", displayName, "entries", len(snap.Entries))
				c.JSON(http.StatusAccepted, snap)
				return
			}
			res, err := engine.IngestUpload(c.Request.Context(), f, name, opts)
			if err != nil {
				slog.Error("upload failed", "filename", name, "duration_ms", time.Since(uploadStart).Milliseconds(), "error", err)
				fail(c, http.StatusBadRequest, err)
				return
			}
			slog.Info("upload complete",
				"filename", name,
				"documents", len(res.Results),
				"errors", len(res.Errors),
				"skipped", len(res.Skipped),
				"duration_ms", time.Since(uploadStart).Milliseconds(),
			)
			for _, issue := range res.Errors {
				slog.Warn("upload entry failed", "filename", name, "file", issue.File, "error", issue.Message)
			}
			for _, issue := range res.Skipped {
				slog.Info("upload entry skipped", "filename", name, "file", issue.File, "reason", issue.Message)
			}
			kind := "file"
			if strings.HasSuffix(strings.ToLower(displayName), ".zip") {
				kind = "zip"
			}
			persistSyncIngest(engine, opts.ProjectID, displayName, kind, res, opts, time.Since(uploadStart))
			c.JSON(http.StatusCreated, res)
		})
		api.POST("/retrieve", func(c *gin.Context) {
			req, opts, err := bindQuery(c)
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			res, err := engine.Retrieve(c.Request.Context(), req.Query, opts)
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			c.JSON(http.StatusOK, res)
		})
		api.POST("/answer/stream", func(c *gin.Context) {
			req, opts, err := bindQuery(c)
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			res, err := engine.Retrieve(c.Request.Context(), req.Query, opts)
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			c.Writer.Header().Set("Content-Type", "text/event-stream")
			c.Writer.Header().Set("Cache-Control", "no-cache")
			c.Writer.Header().Set("Connection", "keep-alive")
			c.Writer.Header().Set("X-Accel-Buffering", "no")
			flusher, _ := c.Writer.(http.Flusher)
			send := func(event string, payload any) error {
				data, merr := json.Marshal(payload)
				if merr != nil {
					return merr
				}
				if _, werr := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, data); werr != nil {
					return werr
				}
				if flusher != nil {
					flusher.Flush()
				}
				return nil
			}
			meta := gin.H{
				"query":          res.Query,
				"mode":           res.Mode,
				"requested_mode": res.RequestedMode,
				"mode_reason":    res.ModeReason,
				"hits":           res.Hits,
				"graph_context":  res.GraphContext,
				"summaries":      res.Summaries,
				"query_keywords": res.QueryKeywords,
				"context":        res.Context,
				"tokens":         res.Tokens,
				"took_ms":        res.TookMS,
			}
			if err := send("meta", meta); err != nil {
				return
			}
			if len(res.Hits) == 0 && len(res.Summaries) == 0 {
				_ = send("error", gin.H{"error": "rag: no relevant chunks found"})
				return
			}
			projectID := opts.ProjectID
			if strings.TrimSpace(projectID) == "" {
				projectID = requestProjectID(c)
			}
			ans, aerr := engine.StreamAnswer(c.Request.Context(), projectID, req.Query, res, func(delta string) error {
				return send("delta", gin.H{"text": delta})
			})
			if aerr != nil {
				slog.Warn("streaming answer failed", "mode", res.Mode, "error", aerr)
				_ = send("error", gin.H{"error": aerr.Error()})
				return
			}
			_ = send("done", gin.H{"answer": ans.Answer, "model": ans.Model})
		})
		api.POST("/answer", func(c *gin.Context) {
			req, opts, err := bindQuery(c)
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			res, ans, answerErr := engine.Answer(c.Request.Context(), req.Query, opts)
			if res == nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			out := gin.H{
				"query":          res.Query,
				"mode":           res.Mode,
				"requested_mode": res.RequestedMode,
				"mode_reason":    res.ModeReason,
				"hits":           res.Hits,
				"graph_context":  res.GraphContext,
				"summaries":      res.Summaries,
				"query_keywords": res.QueryKeywords,
				"context":        res.Context,
				"tokens":         res.Tokens,
				"took_ms":        res.TookMS,
			}
			if ans != nil {
				out["answer"] = ans.Answer
				out["model"] = ans.Model
			}
			if answerErr != nil {
				slog.Warn("answer generation failed", "mode", res.Mode, "error", answerErr)
				out["answer_error"] = answerErr.Error()
			}
			c.JSON(http.StatusOK, out)
		})
	}
	return router
}

type ingestRequest struct {
	ProjectID      string         `json:"project_id"`
	DocID          string         `json:"doc_id"`
	Name           string         `json:"name"`
	Content        string         `json:"content"`
	Strategy       string         `json:"strategy"`
	ProcessOptions string         `json:"process_options"`
	ChunkTokenSize *int           `json:"chunk_token_size"`
	ChunkOverlap   *int           `json:"chunk_overlap_token_size"`
	ChunkOptions   map[string]any `json:"chunk_options"`
}

func (r ingestRequest) toOptions() rag.IngestOptions {
	return rag.IngestOptions{
		ProjectID:      r.ProjectID,
		DocID:          r.DocID,
		Name:           r.Name,
		Strategy:       r.Strategy,
		ProcessOptions: r.ProcessOptions,
		ChunkTokenSize: r.ChunkTokenSize,
		ChunkOverlap:   r.ChunkOverlap,
		ChunkOptions:   r.ChunkOptions,
	}
}

type uploadChunkRequest struct {
	Strategy       string         `json:"strategy"`
	ProcessOptions string         `json:"process_options"`
	ChunkTokenSize *int           `json:"chunk_token_size"`
	ChunkOverlap   *int           `json:"chunk_overlap_token_size"`
	ChunkOptions   map[string]any `json:"chunk_options"`
}

func (r uploadChunkRequest) toOptions() rag.IngestOptions {
	return rag.IngestOptions{
		Strategy:       r.Strategy,
		ProcessOptions: r.ProcessOptions,
		ChunkTokenSize: r.ChunkTokenSize,
		ChunkOverlap:   r.ChunkOverlap,
		ChunkOptions:   r.ChunkOptions,
	}
}

func handleIngestEntryPause(c *gin.Context, jobs *uploadJobStore, engine *rag.Engine, paused bool) {
	id := c.Param("id")
	entryID := c.Param("entryId")
	projectID := requestProjectID(c)
	if _, ok := jobs.snapshot(id); !ok {
		detail, err := engine.GetIngestBatch(c.Request.Context(), id, projectID)
		if err != nil {
			failLookup(c, err)
			return
		}
		jobs.adopt(detail)
	}
	snap, status, err := jobs.setEntryPaused(id, entryID, paused)
	if err != nil {
		fail(c, status, err)
		return
	}
	c.JSON(http.StatusOK, snap)
}

func handleUploadChunk(c *gin.Context, jobs *uploadJobStore, engine *rag.Engine) {
	id := c.Param("id")
	var req uploadChunkRequest
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
	}
	jobSnap, ok := jobs.snapshot(id)
	if !ok {
		detail, err := engine.GetIngestBatch(c.Request.Context(), id, requestProjectID(c))
		if err != nil {
			fail(c, http.StatusNotFound, errors.New("upload job not found"))
			return
		}
		jobSnap = jobs.adopt(detail)
	}
	opts := req.toOptions()
	opts.ProjectID = jobSnap.ProjectID
	if _, _, err := engine.ResolveIngestOptions(opts); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	docs, status, err := jobs.beginChunk(id, opts)
	if err != nil {
		fail(c, status, err)
		return
	}
	snap, ok := jobs.snapshot(id)
	if !ok {
		fail(c, http.StatusNotFound, errors.New("upload job not found"))
		return
	}
	startChunkJob(jobs, engine, id, docs, opts)
	slog.Info("upload chunk accepted",
		"job_id", id,
		"documents", len(docs),
		"strategy", opts.Strategy,
		"process_options", opts.ProcessOptions,
	)
	c.JSON(status, snap)
}

type queryRequest struct {
	ProjectID string `json:"project_id"`
	Query     string `json:"query"`
	Mode      string `json:"mode"`
	TopK      int    `json:"top_k"`
	DocID     string `json:"doc_id"`
}

func bindQuery(c *gin.Context) (queryRequest, retrieval.Options, error) {
	var req queryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		return req, retrieval.Options{}, err
	}
	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" {
		return req, retrieval.Options{}, errors.New("query is required")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case "", "auto", "keyword", "naive", "vector", "hybrid", "graph", "global":
	default:
		return req, retrieval.Options{}, errors.New("mode must be auto, hybrid, keyword, vector, graph or global")
	}
	projectID := strings.TrimSpace(req.ProjectID)
	if projectID == "" {
		projectID = requestProjectID(c)
	}
	return req, retrieval.Options{TopK: req.TopK, Mode: req.Mode, DocID: strings.TrimSpace(req.DocID), ProjectID: projectID}, nil
}

func requestProjectID(c *gin.Context) string {
	if v := strings.TrimSpace(c.GetHeader("X-Project-ID")); v != "" {
		return rag.NormalizeProjectID(v)
	}
	if v := strings.TrimSpace(c.Query("project_id")); v != "" {
		return rag.NormalizeProjectID(v)
	}
	return rag.DefaultProjectID
}

func isAsyncForm(c *gin.Context) bool {
	switch strings.ToLower(strings.TrimSpace(c.PostForm("async"))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func fail(c *gin.Context, status int, err error) {
	msg := "request failed"
	if err != nil {
		msg = err.Error()
	}
	_ = c.Error(errors.New(msg))
	c.JSON(status, gin.H{"error": msg})
}

// requestLogger emits one structured log line per request with latency, status
// and the handler error (when one was recorded via fail).
func requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		status := c.Writer.Status()
		attrs := []any{
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", status,
			"latency_ms", time.Since(start).Milliseconds(),
			"client_ip", c.ClientIP(),
		}
		if raw := c.Request.URL.RawQuery; raw != "" {
			attrs = append(attrs, "query", raw)
		}
		if c.Request.ContentLength > 0 {
			attrs = append(attrs, "request_bytes", c.Request.ContentLength)
		}
		if len(c.Errors) > 0 {
			attrs = append(attrs, "error", c.Errors.Last().Err.Error())
		}
		switch {
		case status >= http.StatusInternalServerError:
			slog.Error("http request failed", attrs...)
		case status >= http.StatusBadRequest:
			slog.Warn("http request rejected", attrs...)
		case c.Request.Method == http.MethodGet && strings.HasPrefix(c.Request.URL.Path, "/api/uploads/"):
			// Job polling is frequent; keep it at debug level.
			slog.Debug("http request", attrs...)
		default:
			slog.Info("http request", attrs...)
		}
	}
}

// recoveryMiddleware logs panics with their stack trace and returns a JSON 500
// so failures are diagnosable from both the client and the server logs.
func recoveryMiddleware() gin.HandlerFunc {
	return gin.CustomRecovery(func(c *gin.Context, recovered any) {
		slog.Error("handler panic",
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"panic", fmt.Sprint(recovered),
			"stack", string(debug.Stack()),
		)
		panicMsg := fmt.Sprintf("internal server error: %v", recovered)
		_ = c.Error(errors.New(panicMsg))
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": panicMsg})
	})
}

func failLookup(c *gin.Context, err error) {
	switch {
	case errors.Is(err, rag.ErrNotFound), errors.Is(err, rag.ErrProjectNotFound):
		fail(c, http.StatusNotFound, err)
	case errors.Is(err, rag.ErrProjectExists):
		fail(c, http.StatusConflict, err)
	case errors.Is(err, rag.ErrProjectInvalid):
		fail(c, http.StatusBadRequest, err)
	default:
		fail(c, http.StatusInternalServerError, err)
	}
}

func corsMiddleware(origins []string) gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(origins))
	wildcard := false
	for _, o := range origins {
		o = strings.TrimRight(strings.TrimSpace(o), "/")
		if o == "" {
			continue
		}
		if o == "*" {
			wildcard = true
		}
		allowed[o] = struct{}{}
	}
	return func(c *gin.Context) {
		origin := strings.TrimRight(c.GetHeader("Origin"), "/")
		if origin != "" {
			_, ok := allowed[origin]
			if wildcard || ok {
				c.Header("Access-Control-Allow-Origin", origin)
				c.Header("Vary", "Origin")
				c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Project-ID")
				c.Header("Access-Control-Max-Age", "600")
			}
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}
