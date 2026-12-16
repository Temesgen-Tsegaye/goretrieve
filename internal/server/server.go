// Package server exposes the RAG chunking engine over a Gin HTTP API.
package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"goretrieve/internal/rag"
)

// New builds the Gin engine with API routes and CORS middleware.
func New(engine *rag.Engine, cfg rag.Config, version string) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Logger(), gin.Recovery(), corsMiddleware(cfg.Server.CORSOrigins))
	router.MaxMultipartMemory = 32 << 20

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
			st, err := engine.Stats(c.Request.Context())
			if err != nil {
				fail(c, http.StatusInternalServerError, err)
				return
			}
			c.JSON(http.StatusOK, st)
		})

		api.GET("/documents", func(c *gin.Context) {
			docs, err := engine.Documents(c.Request.Context())
			if err != nil {
				fail(c, http.StatusInternalServerError, err)
				return
			}
			c.JSON(http.StatusOK, gin.H{"documents": docs, "count": len(docs)})
		})
		api.POST("/documents/text", func(c *gin.Context) {
			var req ingestRequest
			if err := c.ShouldBindJSON(&req); err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			res, err := engine.IngestText(c.Request.Context(), req.Content, req.toOptions())
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			c.JSON(http.StatusCreated, res)
		})
		api.POST("/documents/file", func(c *gin.Context) {
			if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			header, err := c.FormFile("file")
			if err != nil {
				fail(c, http.StatusBadRequest, errors.New("file field is required"))
				return
			}
			opts := rag.IngestOptions{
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
			res, err := engine.IngestUpload(c.Request.Context(), f, name, opts)
			if err != nil {
				fail(c, http.StatusBadRequest, err)
				return
			}
			c.JSON(http.StatusCreated, res)
		})
		api.GET("/documents/:id", func(c *gin.Context) {
			detail, err := engine.GetDocument(c.Request.Context(), c.Param("id"))
			if err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusOK, detail)
		})
		api.GET("/documents/:id/chunks", func(c *gin.Context) {
			chunks, err := engine.Chunks(c.Request.Context(), c.Param("id"))
			if err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusOK, gin.H{"doc_id": c.Param("id"), "chunks": chunks, "count": len(chunks)})
		})
		api.DELETE("/documents/:id", func(c *gin.Context) {
			if err := engine.DeleteDocument(c.Request.Context(), c.Param("id")); err != nil {
				failLookup(c, err)
				return
			}
			c.JSON(http.StatusOK, gin.H{"deleted": c.Param("id")})
		})
	}
	return router
}

type ingestRequest struct {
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
		DocID:          r.DocID,
		Name:           r.Name,
		Strategy:       r.Strategy,
		ProcessOptions: r.ProcessOptions,
		ChunkTokenSize: r.ChunkTokenSize,
		ChunkOverlap:   r.ChunkOverlap,
		ChunkOptions:   r.ChunkOptions,
	}
}

func fail(c *gin.Context, status int, err error) {
	msg := "request failed"
	if err != nil {
		msg = err.Error()
	}
	c.JSON(status, gin.H{"error": msg})
}

func failLookup(c *gin.Context, err error) {
	if errors.Is(err, rag.ErrNotFound) {
		fail(c, http.StatusNotFound, err)
		return
	}
	fail(c, http.StatusInternalServerError, err)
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
				c.Header("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
				c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization")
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
