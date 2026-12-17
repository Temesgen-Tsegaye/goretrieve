package rag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"goretrieve/internal/app"
	"goretrieve/internal/chunking"
	"goretrieve/internal/chunking/adapters/httpembed"
	"goretrieve/internal/chunking/adapters/postgres"
	"goretrieve/internal/convert"
	"goretrieve/internal/embedding"
	"goretrieve/internal/ingest"
	"goretrieve/internal/llm"
	"goretrieve/internal/parser"
	"goretrieve/internal/retrieval"
)

// ErrNotFound reports a missing document.
var ErrNotFound = errors.New("rag: document not found")

// Engine is the document service: parsing, chunking, embedding, storage and
// retrieval share one set of stores and configuration.
type Engine struct {
	cfg        Config
	parserCfg  parser.Config
	registry   *parser.Registry
	kv         chunking.KVStore
	vector     chunking.VectorStore
	embedder   chunking.Embedder
	tokenizer  chunking.Tokenizer
	pipeline   *chunking.Pipeline
	retriever  *retrieval.Retriever
	chat       *llm.Client
	legacyConv ingest.LegacyConverter
	outputDir  string
	started    time.Time
	closers    []func()
}

// Entry statuses reported during ingestion progress.
const (
	IngestEntryPending    = "pending"
	IngestEntryProcessing = "processing"
	IngestEntryPassed     = "passed"
	IngestEntryFailed     = "failed"
	IngestEntrySkipped    = "skipped"
)

// IngestEntry is the status of one file or archive entry during ingestion.
type IngestEntry struct {
	File    string `json:"file"`
	Status  string `json:"status"`
	Parser  string `json:"parser,omitempty"`
	DocID   string `json:"doc_id,omitempty"`
	Chunks  int    `json:"chunks,omitempty"`
	Tokens  int    `json:"tokens,omitempty"`
	Error   string `json:"error,omitempty"`
	Message string `json:"message,omitempty"`
}

// IngestOptions are the per-document ingestion settings. Strategy and process
// options override rag.yaml defaults.
type IngestOptions struct {
	DocID          string         `json:"doc_id,omitempty"`
	Name           string         `json:"name,omitempty"`
	ProcessOptions string         `json:"process_options,omitempty"`
	Strategy       string         `json:"strategy,omitempty"`
	ChunkTokenSize *int           `json:"chunk_token_size,omitempty"`
	ChunkOverlap   *int           `json:"chunk_overlap_token_size,omitempty"`
	ChunkOptions   map[string]any `json:"chunk_options,omitempty"`
	// OnEntry, when set, receives per-entry progress updates (pending entries
	// are planned by the caller; processing/passed/failed/skipped come from here).
	OnEntry func(IngestEntry) `json:"-"`
}

// IngestResult summarizes a completed ingestion.
type IngestResult struct {
	DocID       string             `json:"doc_id"`
	FilePath    string             `json:"file_path"`
	Status      chunking.DocStatus `json:"status"`
	Chunks      int                `json:"chunks"`
	Tokens      int                `json:"tokens"`
	ChunkMethod string             `json:"chunk_method"`
	ChunkOpts   string             `json:"chunk_opts,omitempty"`
	MMChunks    int                `json:"mm_chunks,omitempty"`
	ParseEngine string             `json:"parse_engine,omitempty"`
	ParseFormat string             `json:"parse_format,omitempty"`
	SidecarPath string             `json:"sidecar_path,omitempty"`
	DurationMS  int64              `json:"duration_ms"`
}

// IngestIssue reports an archive entry or file that was not ingested.
type IngestIssue struct {
	File    string `json:"file"`
	Message string `json:"message"`
}

// IngestBatchResult summarizes an upload that may expand into multiple
// documents (for example a zip archive).
type IngestBatchResult struct {
	Results []IngestResult `json:"results"`
	Errors  []IngestIssue  `json:"errors,omitempty"`
	Skipped []IngestIssue  `json:"skipped,omitempty"`
}

// DocumentSummary is the list/detail view of a stored document.
type DocumentSummary struct {
	DocID             string             `json:"doc_id"`
	FilePath          string             `json:"file_path"`
	Status            chunking.DocStatus `json:"status"`
	ChunksCount       int                `json:"chunks_count"`
	ContentLength     int                `json:"content_length"`
	ContentSummary    string             `json:"content_summary,omitempty"`
	ErrorMsg          string             `json:"error_msg,omitempty"`
	ChunkMethod       string             `json:"chunk_method,omitempty"`
	ParseEngine       string             `json:"parse_engine,omitempty"`
	ParseFormat       string             `json:"parse_format,omitempty"`
	ProcessStartTime  int64              `json:"process_start_time,omitempty"`
	ProcessEndTime    int64              `json:"process_end_time,omitempty"`
	HardFallbackSplit string             `json:"hard_fallback_split,omitempty"`
	Metadata          map[string]any     `json:"metadata,omitempty"`
}

// DocumentDetail includes the ordered chunks of a document.
type DocumentDetail struct {
	DocumentSummary
	Chunks []chunking.Chunk `json:"chunks"`
}

// Stats is the dashboard summary.
type Stats struct {
	Documents          int    `json:"documents"`
	Processed          int    `json:"processed"`
	Failed             int    `json:"failed"`
	Chunks             int    `json:"chunks"`
	Tokens             int    `json:"tokens"`
	Storage            string `json:"storage"`
	EmbeddingProvider  string `json:"embedding_provider"`
	EmbeddingModel     string `json:"embedding_model"`
	EmbeddingDimension int    `json:"embedding_dimension"`
	LLMModel           string `json:"llm_model"`
	LLMAvailable       bool   `json:"llm_available"`
}

// Info is the public runtime configuration (no secrets).
type Info struct {
	StorageBackend          string   `json:"storage_backend"`
	EmbeddingProvider       string   `json:"embedding_provider"`
	EmbeddingModel          string   `json:"embedding_model"`
	EmbeddingDimension      int      `json:"embedding_dimension"`
	LLMModel                string   `json:"llm_model"`
	LLMAvailable            bool     `json:"llm_available"`
	LLMError                string   `json:"llm_error,omitempty"`
	DefaultStrategy         string   `json:"default_strategy"`
	ChunkTokenSize          int      `json:"chunk_token_size"`
	ChunkOverlap            int      `json:"chunk_overlap_token_size"`
	EmbeddingTokenLimit     int      `json:"embedding_token_limit"`
	EmbeddingBatchSize      int      `json:"embedding_batch_size"`
	DefaultMode             string   `json:"default_mode"`
	DefaultTopK             int      `json:"default_top_k"`
	MaxTopK                 int      `json:"max_top_k"`
	VectorWeight            float64  `json:"vector_weight"`
	KeywordWeight           float64  `json:"keyword_weight"`
	TokenBudget             int      `json:"token_budget"`
	OutputDir               string   `json:"output_dir"`
	SupportedStrategies     []string `json:"supported_strategies"`
	SupportedModes          []string `json:"supported_modes"`
	SupportedProcessOptions []string `json:"supported_process_options"`
}

// New builds the engine and validates its dependencies.
func New(ctx context.Context, cfg Config, parserCfg parser.Config) (*Engine, error) {
	cfg.Normalize()

	reg, err := app.Build(parserCfg)
	if err != nil {
		return nil, fmt.Errorf("rag: build parser registry: %w", err)
	}
	embedder, err := buildEmbedder(cfg.Embedding)
	if err != nil {
		return nil, err
	}

	e := &Engine{
		cfg:       cfg,
		parserCfg: parserCfg,
		registry:  reg,
		embedder:  embedder,
		tokenizer: chunking.RuneTokenizer{},
		started:   time.Now(),
	}

	switch cfg.Storage.Backend {
	case "memory", "":
		e.kv = chunking.NewMemoryKVStore()
		e.vector = chunking.NewMemoryVectorStore()
	case "postgres":
		dsn := strings.TrimSpace(cfg.Storage.PostgresDSN)
		if dsn == "" {
			dsn = strings.TrimSpace(os.Getenv(cfg.Storage.PostgresDSNEnv))
		}
		if dsn == "" {
			return nil, fmt.Errorf("rag: postgres storage requires %s or storage.postgres_dsn", cfg.Storage.PostgresDSNEnv)
		}
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return nil, fmt.Errorf("rag: postgres pool: %w", err)
		}
		e.closers = append(e.closers, pool.Close)
		pingCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = pool.Ping(pingCtx)
		cancel()
		if err != nil {
			e.Close()
			return nil, fmt.Errorf("rag: connect postgres: %w", err)
		}
		kv, err := postgres.NewKV(ctx, pool, cfg.Storage.KVTable)
		if err != nil {
			e.Close()
			return nil, fmt.Errorf("rag: postgres kv: %w", err)
		}
		vec, err := postgres.NewVectorStore(ctx, pool, cfg.Storage.VectorTable, embedder.Dimension())
		if err != nil {
			e.Close()
			return nil, fmt.Errorf("rag: postgres vector: %w", err)
		}
		e.kv, e.vector = kv, vec
	default:
		return nil, fmt.Errorf("rag: unsupported storage backend %q (use memory or postgres)", cfg.Storage.Backend)
	}

	chunker := &chunking.Chunker{
		Tokenizer:              e.tokenizer,
		Embedder:               e.embedder,
		MaxExtractInputTokens:  cfg.Chunking.MaxExtractInputTokens,
		MinMMDescriptionTokens: cfg.Chunking.MinMMDescriptionTokens,
	}
	pipe, err := chunking.NewPipeline(chunking.PipelineConfig{
		KV:                     e.kv,
		Vector:                 e.vector,
		Embedder:               e.embedder,
		Tokenizer:              e.tokenizer,
		Chunker:                chunker,
		EmbeddingTokenLimit:    cfg.Chunking.EmbeddingTokenLimit,
		EmbeddingBatchSize:     cfg.Chunking.EmbeddingBatchSize,
		MaxExtractInputTokens:  cfg.Chunking.MaxExtractInputTokens,
		MinMMDescriptionTokens: cfg.Chunking.MinMMDescriptionTokens,
	})
	if err != nil {
		e.Close()
		return nil, err
	}
	e.pipeline = pipe
	e.retriever = retrieval.New(e.kv, e.vector, e.embedder, e.tokenizer, retrieval.Config{
		DefaultMode:   cfg.Retrieval.DefaultMode,
		DefaultTopK:   cfg.Retrieval.DefaultTopK,
		MaxTopK:       cfg.Retrieval.MaxTopK,
		VectorWeight:  cfg.Retrieval.VectorWeight,
		KeywordWeight: cfg.Retrieval.KeywordWeight,
		TokenBudget:   cfg.Retrieval.TokenBudget,
	})
	e.chat = llm.New(cfg.toLLMConfig())

	if parserCfg.Converter.Enabled {
		conv, err := convert.New(parserCfg.Converter.Path, time.Duration(parserCfg.Converter.TimeoutSeconds)*time.Second)
		if err != nil {
			e.Close()
			return nil, fmt.Errorf("rag: legacy converter: %w", err)
		}
		e.legacyConv = conv
	}

	outAbs, err := filepath.Abs(cfg.Ingest.OutputDir)
	if err != nil {
		e.Close()
		return nil, err
	}
	if err := os.MkdirAll(outAbs, 0o755); err != nil {
		e.Close()
		return nil, fmt.Errorf("rag: create output dir: %w", err)
	}
	e.outputDir = outAbs
	return e, nil
}

// Close releases backend resources (for example the PostgreSQL pool).
func (e *Engine) Close() {
	if e == nil {
		return
	}
	for i := len(e.closers) - 1; i >= 0; i-- {
		e.closers[i]()
	}
	e.closers = nil
}

// Uptime returns how long the engine has been running.
func (e *Engine) Uptime() time.Duration { return time.Since(e.started) }

// Config returns a copy of the resolved configuration.
func (e *Engine) Config() Config { return e.cfg }

// Retriever exposes the configured retriever (used by tests).
func (e *Engine) Retriever() *retrieval.Retriever { return e.retriever }

// Info returns public configuration and capabilities.
func (e *Engine) Info() Info {
	llmErr := e.chat.Available()
	llmAvailable := llmErr == nil
	llmErrMsg := ""
	if llmErr != nil {
		llmErrMsg = llmErr.Error()
	}
	return Info{
		StorageBackend:          e.cfg.Storage.Backend,
		EmbeddingProvider:       e.cfg.Embedding.Provider,
		EmbeddingModel:          e.embedder.ModelID(),
		EmbeddingDimension:      e.embedder.Dimension(),
		LLMModel:                e.chat.Model(),
		LLMAvailable:            llmAvailable,
		LLMError:                llmErrMsg,
		DefaultStrategy:         e.cfg.Chunking.DefaultStrategy,
		ChunkTokenSize:          e.cfg.Chunking.ChunkTokenSize,
		ChunkOverlap:            e.cfg.Chunking.ChunkOverlap,
		EmbeddingTokenLimit:     e.cfg.Chunking.EmbeddingTokenLimit,
		EmbeddingBatchSize:      e.cfg.Chunking.EmbeddingBatchSize,
		DefaultMode:             e.cfg.Retrieval.DefaultMode,
		DefaultTopK:             e.cfg.Retrieval.DefaultTopK,
		MaxTopK:                 e.cfg.Retrieval.MaxTopK,
		VectorWeight:            e.cfg.Retrieval.VectorWeight,
		KeywordWeight:           e.cfg.Retrieval.KeywordWeight,
		TokenBudget:             e.cfg.Retrieval.TokenBudget,
		OutputDir:               e.outputDir,
		SupportedStrategies:     []string{"F", "R", "V", "P", "C"},
		SupportedModes:          []string{"hybrid", "keyword", "vector"},
		SupportedProcessOptions: []string{"i", "t", "e", "!"},
	}
}

func buildEmbedder(cfg EmbeddingConfig) (chunking.Embedder, error) {
	switch cfg.Provider {
	case "local":
		return embedding.NewLocal(cfg.Dimension), nil
	case "fake":
		return &chunking.FakeEmbedder{Model: "fake", Dim: cfg.Dimension, MaxTok: 8192}, nil
	case "ollama", "openai":
		apiKey := strings.TrimSpace(cfg.APIKey)
		if apiKey == "" && cfg.APIKeyEnv != "" {
			apiKey = strings.TrimSpace(os.Getenv(cfg.APIKeyEnv))
		}
		client, err := httpembed.New(httpembed.Config{
			Provider:  cfg.Provider,
			BaseURL:   cfg.BaseURL,
			APIKey:    apiKey,
			Model:     cfg.Model,
			Dimension: cfg.Dimension,
			MaxTokens: cfg.MaxTokens,
			BatchSize: cfg.BatchSize,
			Timeout:   time.Duration(cfg.TimeoutSeconds) * time.Second,
		})
		if err != nil {
			return nil, fmt.Errorf("rag: embedding provider: %w", err)
		}
		return client, nil
	default:
		return nil, fmt.Errorf("rag: unsupported embedding provider %q (use local, ollama, openai or fake)", cfg.Provider)
	}
}

// ResolveIngestOptions merges request options with configuration defaults and
// returns the process_options string plus chunk options map.
func (e *Engine) ResolveIngestOptions(opts IngestOptions) (string, map[string]any, error) {
	strategy := strings.ToUpper(strings.TrimSpace(opts.Strategy))
	if strategy == "" {
		strategy = e.cfg.Chunking.DefaultStrategy
	}
	switch strategy {
	case "F", "R", "V", "P", "C":
	default:
		return "", nil, fmt.Errorf("unsupported chunking strategy %q (use F, R, V, P or C)", opts.Strategy)
	}
	proc := strings.TrimSpace(opts.ProcessOptions)
	parsed, err := chunking.ParseProcessOptions(proc)
	if err != nil {
		return "", nil, err
	}
	if !parsed.ChunkingExplicit {
		proc += strategy
	}
	chunkOpts := map[string]any{}
	for k, v := range e.cfg.Chunking.ChunkOptions {
		chunkOpts[k] = v
	}
	for k, v := range opts.ChunkOptions {
		chunkOpts[k] = v
	}
	size := e.cfg.Chunking.ChunkTokenSize
	if opts.ChunkTokenSize != nil {
		size = *opts.ChunkTokenSize
	}
	overlap := e.cfg.Chunking.ChunkOverlap
	if opts.ChunkOverlap != nil {
		overlap = *opts.ChunkOverlap
	}
	if _, ok := chunkOpts["chunk_token_size"]; !ok {
		chunkOpts["chunk_token_size"] = size
	}
	if _, ok := chunkOpts["chunk_overlap_token_size"]; !ok {
		chunkOpts["chunk_overlap_token_size"] = overlap
	}
	if size < 1 {
		return "", nil, errors.New("chunk_token_size must be >= 1")
	}
	if overlap < 0 {
		return "", nil, errors.New("chunk_overlap_token_size must be >= 0")
	}
	return proc, chunkOpts, nil
}

// IngestText chunks and indexes a document from raw text.
func (e *Engine) IngestText(ctx context.Context, content string, opts IngestOptions) (*IngestResult, error) {
	if strings.TrimSpace(content) == "" {
		return nil, errors.New("rag: content is required")
	}
	start := time.Now()
	proc, chunkOpts, err := e.ResolveIngestOptions(opts)
	if err != nil {
		return nil, err
	}
	docID := strings.TrimSpace(opts.DocID)
	if docID == "" {
		docID = documentID(content)
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = "pasted-text.txt"
	}
	slog.Info("text ingest start", "name", name, "chars", len(content), "process_options", proc, "doc_id", docID)
	res, err := e.pipeline.ProcessDocument(ctx, chunking.DocumentInput{
		DocID:          docID,
		FilePath:       name,
		ParseFormat:    chunking.ParseFormatRaw,
		Content:        content,
		ContentHash:    sha256Hex(content),
		ProcessOptions: proc,
		ChunkOptions:   chunkOpts,
	})
	if err != nil {
		slog.Warn("text ingest failed", "name", name, "doc_id", docID, "error", err)
		return nil, err
	}
	e.retriever.Invalidate()
	out := ingestResultFrom(docID, name, res, chunking.ParseFormatRaw, "", "", time.Since(start))
	slog.Info("text ingest complete", "name", name, "doc_id", docID, "chunks", out.Chunks, "tokens", out.Tokens, "duration_ms", out.DurationMS)
	return out, nil
}

// IngestFile parses srcPath with the parser registry and runs the chunking
// pipeline over its sidecar(s). Zip archives are expanded into one document
// per entry. displayName is used for routing hints and as the stored file path.
func (e *Engine) IngestFile(ctx context.Context, srcPath, displayName string, opts IngestOptions) (*IngestBatchResult, error) {
	start := time.Now()
	proc, chunkOpts, err := e.ResolveIngestOptions(opts)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(displayName) == "" {
		displayName = filepath.Base(srcPath)
	}

	srcAbs, err := filepath.Abs(srcPath)
	if err != nil {
		srcAbs = filepath.Clean(srcPath)
	}
	contentHash, err := sha256File(srcPath)
	if err != nil {
		return nil, fmt.Errorf("rag: hash file: %w", err)
	}
	sizeBytes := int64(0)
	if st, statErr := os.Stat(srcPath); statErr == nil {
		sizeBytes = st.Size()
	}
	slog.Info("ingest start",
		"file", displayName,
		"bytes", sizeBytes,
		"process_options", proc,
		"chunk_options", chunkOpts,
		"doc_id", strings.TrimSpace(opts.DocID),
	)
	baseDocID := strings.TrimSpace(opts.DocID)
	emit := func(entry IngestEntry) {
		if opts.OnEntry != nil {
			opts.OnEntry(entry)
		}
	}
	docIDFor := func(abs string) string {
		suffix := strings.TrimPrefix(abs, srcAbs)
		if strings.HasPrefix(suffix, "!") {
			// Archive entry: derive a stable id from the archive content hash
			// and the logical path inside the archive (not the temp workspace).
			if baseDocID != "" {
				return baseDocID + "_" + sha256Hex(suffix)[:8]
			}
			return "doc_" + sha256Hex(contentHash + "|" + suffix)[:16]
		}
		if baseDocID != "" {
			return baseDocID
		}
		return "doc_" + contentHash[:16]
	}

	orch, err := ingest.New(ingest.Options{
		Registry:        e.registry,
		OutputDir:       e.outputDir,
		Overwrite:       true,
		Workers:         1,
		DocID:           docIDFor,
		LegacyConverter: e.legacyConv,
		OnStart: func(file string) {
			label := uploadLabel(file, srcPath, srcAbs, displayName)
			emit(IngestEntry{File: label, Status: IngestEntryProcessing})
		},
		OnResult: func(r ingest.Result) {
			label := uploadLabel(r.File, srcPath, srcAbs, displayName)
			attrs := []any{
				"file", label,
				"parser", r.Parser,
				"duration_ms", r.Duration.Milliseconds(),
			}
			switch {
			case r.Err != nil:
				slog.Warn("ingest entry parse failed", append(attrs, "error", r.Err.Error())...)
				emit(IngestEntry{File: label, Status: IngestEntryFailed, Parser: r.Parser, Error: r.Err.Error()})
			case r.DuplicateOf != "":
				dup := uploadLabel(r.DuplicateOf, srcPath, srcAbs, displayName)
				msg := "duplicate content of " + dup
				slog.Info("ingest entry skipped", append(attrs, "reason", msg)...)
				emit(IngestEntry{File: label, Status: IngestEntrySkipped, Message: msg})
			default:
				slog.Info("ingest entry parsed", append(attrs, "blocks", r.Blocks, "chars", r.CharCount)...)
				emit(IngestEntry{File: label, Status: IngestEntryProcessing, Parser: r.Parser})
			}
		},
	})
	if err != nil {
		return nil, err
	}
	results, err := orch.Run(ctx, []string{srcPath})
	if err != nil {
		slog.Error("ingest orchestration failed", "file", displayName, "error", err)
		return nil, err
	}

	batch := &IngestBatchResult{}
	for _, r := range results {
		label := uploadLabel(r.File, srcPath, srcAbs, displayName)
		if r.Err != nil {
			batch.Errors = append(batch.Errors, IngestIssue{File: label, Message: r.Err.Error()})
			continue
		}
		if r.DuplicateOf != "" {
			dup := uploadLabel(r.DuplicateOf, srcPath, srcAbs, displayName)
			batch.Skipped = append(batch.Skipped, IngestIssue{File: label, Message: "duplicate content of " + dup})
			continue
		}
		if r.SidecarPath == "" {
			slog.Warn("ingest entry missing sidecar", "file", label, "parser", r.Parser)
			msg := "parser produced no sidecar"
			emit(IngestEntry{File: label, Status: IngestEntryFailed, Parser: r.Parser, Error: msg})
			batch.Errors = append(batch.Errors, IngestIssue{File: label, Message: msg})
			continue
		}
		docID := r.DocID
		if docID == "" {
			slog.Warn("ingest entry missing doc id", "file", label, "parser", r.Parser)
			msg := "parser produced no document id"
			emit(IngestEntry{File: label, Status: IngestEntryFailed, Parser: r.Parser, Error: msg})
			batch.Errors = append(batch.Errors, IngestIssue{File: label, Message: msg})
			continue
		}
		blocksPath := filepath.Join(r.SidecarPath, "blocks.jsonl")
		slog.Debug("ingest entry indexing", "file", label, "doc_id", docID, "blocks_path", blocksPath, "parser", r.Parser)
		emit(IngestEntry{File: label, Status: IngestEntryProcessing, Parser: r.Parser, DocID: docID})
		res, perr := e.pipeline.ProcessDocument(ctx, chunking.DocumentInput{
			DocID:          docID,
			FilePath:       label,
			SourcePath:     label,
			ParseFormat:    chunking.ParseFormatLightRAG,
			BlocksPath:     blocksPath,
			ParseEngine:    r.Parser,
			ProcessOptions: proc,
			ChunkOptions:   chunkOpts,
		})
		if perr != nil {
			slog.Warn("ingest entry chunk/embed failed", "file", label, "doc_id", docID, "parser", r.Parser, "error", perr)
			emit(IngestEntry{File: label, Status: IngestEntryFailed, Parser: r.Parser, DocID: docID, Error: perr.Error()})
			batch.Errors = append(batch.Errors, IngestIssue{File: label, Message: perr.Error()})
			continue
		}
		item := ingestResultFrom(docID, label, res, chunking.ParseFormatLightRAG, r.Parser, blocksPath, time.Since(start))
		slog.Info("ingest entry indexed", "file", label, "doc_id", docID, "chunks", item.Chunks, "tokens", item.Tokens, "parser", r.Parser)
		emit(IngestEntry{File: label, Status: IngestEntryPassed, Parser: r.Parser, DocID: docID, Chunks: item.Chunks, Tokens: item.Tokens})
		batch.Results = append(batch.Results, *item)
	}

	if len(batch.Results) > 0 {
		e.retriever.Invalidate()
		slog.Info("ingest complete",
			"file", displayName,
			"documents", len(batch.Results),
			"errors", len(batch.Errors),
			"skipped", len(batch.Skipped),
			"duration_ms", time.Since(start).Milliseconds(),
		)
		return batch, nil
	}
	if len(batch.Errors) > 0 {
		err := fmt.Errorf("rag: parse %s: %s", displayName, batch.Errors[0].Message)
		slog.Error("ingest failed", "file", displayName, "errors", len(batch.Errors), "error", err)
		return nil, err
	}
	if len(batch.Skipped) > 0 {
		err := fmt.Errorf("rag: no new documents ingested from %s (duplicate content)", displayName)
		slog.Warn("ingest skipped all entries", "file", displayName, "skipped", len(batch.Skipped))
		return nil, err
	}
	err = errors.New("rag: parser produced no result")
	slog.Error("ingest failed", "file", displayName, "error", err)
	return nil, err
}

// uploadLabel rewrites temp-path provenance (e.g. /tmp/upload-123/bundle.zip!a.txt)
// to the original upload name (bundle.zip!a.txt).
func uploadLabel(file, srcPath, srcAbs, displayName string) string {
	if strings.HasPrefix(file, srcPath) {
		return displayName + strings.TrimPrefix(file, srcPath)
	}
	if strings.HasPrefix(file, srcAbs) {
		return displayName + strings.TrimPrefix(file, srcAbs)
	}
	if file == srcPath || file == srcAbs {
		return displayName
	}
	return file
}

// IngestUpload streams an uploaded file to a temporary path (keeping its
// original filename for routing hints) and ingests it.
func (e *Engine) IngestUpload(ctx context.Context, r io.Reader, filename string, opts IngestOptions) (*IngestBatchResult, error) {
	displayName := sanitizeFilename(filename)
	dir, err := os.MkdirTemp("", "goretrieve-upload-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	tmpPath := filepath.Join(dir, displayName)
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return e.IngestFile(ctx, tmpPath, displayName, opts)
}

func ingestResultFrom(docID, filePath string, res *chunking.ProcessResult, parseFormat, parseEngine, blocksPath string, dur time.Duration) *IngestResult {
	tokens := 0
	for _, ch := range res.Chunks {
		tokens += ch.Tokens
	}
	sidecarPath := ""
	if blocksPath != "" {
		sidecarPath = filepath.Dir(blocksPath)
	}
	return &IngestResult{
		DocID:       docID,
		FilePath:    filePath,
		Status:      res.Status.Status,
		Chunks:      len(res.Chunks),
		Tokens:      tokens,
		ChunkMethod: res.ChunkMethod,
		ChunkOpts:   res.ChunkOpts,
		MMChunks:    res.MMChunks,
		ParseEngine: parseEngine,
		ParseFormat: parseFormat,
		SidecarPath: sidecarPath,
		DurationMS:  dur.Milliseconds(),
	}
}

// Retrieve runs a retrieval query.
func (e *Engine) Retrieve(ctx context.Context, query string, opts retrieval.Options) (*retrieval.Result, error) {
	return e.retriever.Search(ctx, query, opts)
}

// Answer retrieves context for query and asks the configured LLM to answer.
// It returns the retrieval result even when answer generation fails.
func (e *Engine) Answer(ctx context.Context, query string, opts retrieval.Options) (*retrieval.Result, *llm.Answer, error) {
	res, err := e.retriever.Search(ctx, query, opts)
	if err != nil {
		return nil, nil, err
	}
	if len(res.Hits) == 0 {
		return res, nil, errors.New("rag: no relevant chunks found")
	}
	if err := e.chat.Available(); err != nil {
		return res, nil, err
	}
	ans, err := e.chat.Answer(ctx, query, res.Context)
	if err != nil {
		return res, nil, err
	}
	return res, ans, nil
}

// Documents lists all stored documents, newest first.
func (e *Engine) Documents(ctx context.Context) ([]DocumentSummary, error) {
	items, err := e.kv.List(ctx, chunking.NSDocStatus, "")
	if err != nil {
		return nil, err
	}
	out := make([]DocumentSummary, 0, len(items))
	for key, raw := range items {
		var rec chunking.DocStatusRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			continue
		}
		out = append(out, summarize(key, rec))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ProcessStartTime != out[j].ProcessStartTime {
			return out[i].ProcessStartTime > out[j].ProcessStartTime
		}
		return out[i].DocID < out[j].DocID
	})
	return out, nil
}

func summarize(key string, rec chunking.DocStatusRecord) DocumentSummary {
	id := rec.TrackID
	if id == "" {
		id = key
	}
	s := DocumentSummary{
		DocID:          id,
		FilePath:       rec.FilePath,
		Status:         rec.Status,
		ChunksCount:    rec.ChunksCount,
		ContentLength:  rec.ContentLength,
		ContentSummary: rec.ContentSummary,
		ErrorMsg:       rec.ErrorMsg,
		Metadata:       rec.Metadata,
	}
	if s.ChunksCount == 0 {
		s.ChunksCount = len(rec.ChunksList)
	}
	if rec.Metadata != nil {
		s.ChunkMethod, _ = rec.Metadata["chunk_method"].(string)
		s.ParseEngine, _ = rec.Metadata["parse_engine"].(string)
		s.ParseFormat, _ = rec.Metadata["parse_format"].(string)
		s.HardFallbackSplit, _ = rec.Metadata["hard_fallback_split"].(string)
		s.ProcessStartTime = metaInt64(rec.Metadata, "process_start_time")
		s.ProcessEndTime = metaInt64(rec.Metadata, "process_end_time")
	}
	return s
}

// GetDocument returns a document summary and its ordered chunks.
func (e *Engine) GetDocument(ctx context.Context, docID string) (*DocumentDetail, error) {
	raw, ok, err := e.kv.Get(ctx, chunking.NSDocStatus, docID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	var rec chunking.DocStatusRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("rag: decode doc_status %q: %w", docID, err)
	}
	chunks, err := e.chunksForDoc(ctx, docID, rec.ChunksList)
	if err != nil {
		return nil, err
	}
	return &DocumentDetail{DocumentSummary: summarize(docID, rec), Chunks: chunks}, nil
}

// Chunks returns the ordered chunks of a document.
func (e *Engine) Chunks(ctx context.Context, docID string) ([]chunking.Chunk, error) {
	raw, ok, err := e.kv.Get(ctx, chunking.NSDocStatus, docID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	var rec chunking.DocStatusRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("rag: decode doc_status %q: %w", docID, err)
	}
	return e.chunksForDoc(ctx, docID, rec.ChunksList)
}

func (e *Engine) chunksForDoc(ctx context.Context, docID string, keys []string) ([]chunking.Chunk, error) {
	items := map[string][]byte{}
	if len(keys) > 0 {
		got, err := e.kv.GetMany(ctx, chunking.NSTextChunks, keys)
		if err != nil {
			return nil, err
		}
		items = got
	}
	all, err := e.kv.List(ctx, chunking.NSTextChunks, "")
	if err != nil {
		return nil, err
	}
	for k, v := range all {
		if _, ok := items[k]; ok {
			continue
		}
		var ch chunking.Chunk
		if json.Unmarshal(v, &ch) == nil && ch.FullDocID == docID {
			items[k] = v
		}
	}
	out := make([]chunking.Chunk, 0, len(items))
	for key, raw := range items {
		var ch chunking.Chunk
		if err := json.Unmarshal(raw, &ch); err != nil {
			continue
		}
		ch.ChunkID = key
		if ch.FullDocID == "" {
			ch.FullDocID = docID
		}
		if ch.FullDocID != docID {
			continue
		}
		out = append(out, ch)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ChunkOrderIndex != out[j].ChunkOrderIndex {
			return out[i].ChunkOrderIndex < out[j].ChunkOrderIndex
		}
		return out[i].ChunkID < out[j].ChunkID
	})
	return out, nil
}

// DeleteDocument removes a document, its chunks and its vectors.
func (e *Engine) DeleteDocument(ctx context.Context, docID string) error {
	raw, statusOK, err := e.kv.Get(ctx, chunking.NSDocStatus, docID)
	if err != nil {
		return err
	}
	var rec chunking.DocStatusRecord
	if statusOK {
		_ = json.Unmarshal(raw, &rec)
	}
	keySet := map[string]struct{}{}
	for _, k := range rec.ChunksList {
		keySet[k] = struct{}{}
	}
	all, err := e.kv.List(ctx, chunking.NSTextChunks, "")
	if err != nil {
		return err
	}
	for key, val := range all {
		var ch chunking.Chunk
		if json.Unmarshal(val, &ch) == nil && ch.FullDocID == docID {
			keySet[key] = struct{}{}
		}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	if len(keys) > 0 {
		if err := e.kv.Delete(ctx, chunking.NSTextChunks, keys); err != nil {
			return err
		}
		if err := e.vector.Delete(ctx, chunking.NSChunksVDB, keys); err != nil {
			return err
		}
	}
	if err := e.kv.Delete(ctx, chunking.NSFullDocs, []string{docID}); err != nil {
		return err
	}
	if err := e.kv.Delete(ctx, chunking.NSDocStatus, []string{docID}); err != nil {
		return err
	}
	if !statusOK && len(keys) == 0 {
		return ErrNotFound
	}
	e.retriever.Invalidate()
	return nil
}

// Stats aggregates document and chunk counts.
func (e *Engine) Stats(ctx context.Context) (*Stats, error) {
	docs, err := e.Documents(ctx)
	if err != nil {
		return nil, err
	}
	st := &Stats{
		Documents:          len(docs),
		Storage:            e.cfg.Storage.Backend,
		EmbeddingProvider:  e.cfg.Embedding.Provider,
		EmbeddingModel:     e.embedder.ModelID(),
		EmbeddingDimension: e.embedder.Dimension(),
		LLMModel:           e.chat.Model(),
		LLMAvailable:       e.chat.Available() == nil,
	}
	for _, d := range docs {
		switch d.Status {
		case chunking.StatusProcessed:
			st.Processed++
		case chunking.StatusFailed:
			st.Failed++
		}
	}
	all, err := e.kv.List(ctx, chunking.NSTextChunks, "")
	if err != nil {
		return nil, err
	}
	for _, raw := range all {
		var ch chunking.Chunk
		if json.Unmarshal(raw, &ch) == nil {
			st.Chunks++
			st.Tokens += ch.Tokens
		}
	}
	return st, nil
}

func documentID(content string) string {
	return "doc_" + sha256Hex(content)[:16]
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == "/" || name == ".." {
		name = "upload.bin"
	}
	clean := make([]rune, 0, len(name))
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f:
			continue
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			clean = append(clean, '_')
		default:
			clean = append(clean, r)
		}
	}
	name = strings.TrimSpace(string(clean))
	if name == "" || name == "." || name == ".." {
		name = "upload.bin"
	}
	if len([]rune(name)) > 180 {
		r := []rune(name)
		ext := filepath.Ext(name)
		baseLen := 180 - len([]rune(ext))
		if baseLen < 1 {
			baseLen = 1
		}
		name = string(r[:baseLen]) + ext
	}
	return name
}

// SanitizeFilename returns a safe basename for an uploaded file.
func SanitizeFilename(name string) string { return sanitizeFilename(name) }

func metaInt64(meta map[string]any, key string) int64 {
	if meta == nil {
		return 0
	}
	switch v := meta[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}
