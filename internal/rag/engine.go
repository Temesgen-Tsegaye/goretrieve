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
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"goretrieve/internal/app"
	"goretrieve/internal/chunking"
	"goretrieve/internal/chunking/adapters/httpembed"
	neo4jgraph "goretrieve/internal/chunking/adapters/neo4j"
	"goretrieve/internal/chunking/adapters/postgres"
	"goretrieve/internal/convert"
	"goretrieve/internal/embedding"
	"goretrieve/internal/ingest"
	"goretrieve/internal/llm"
	"goretrieve/internal/parser"
	"goretrieve/internal/rerank"
	"goretrieve/internal/retrieval"
)

// ErrNotFound reports a missing document.
var ErrNotFound = errors.New("rag: document not found")

// Engine is the document service: parsing, chunking, embedding, storage and
// retrieval share one set of stores and configuration.
type Engine struct {
	cfg                Config
	parserCfg          parser.Config
	registry           *parser.Registry
	kv                 chunking.KVStore
	vector             chunking.VectorStore
	graph              chunking.GraphStore
	embedder           chunking.Embedder
	tokenizer          chunking.Tokenizer
	pipeline           *chunking.Pipeline
	retriever          *retrieval.Retriever
	graphExtractor     chunking.GraphExtractor
	graphSummarizer    chunking.GraphSummarizer
	multimodalAnalyzer chunking.MultimodalAnalyzer
	chat               *llm.Client
	keywordChat        *llm.Client
	extractChat        *llm.Client
	vlmChat            *llm.Client
	keywordExtractor   retrieval.KeywordExtractor
	reranker           retrieval.Reranker
	legacyConv         ingest.LegacyConverter
	outputDir          string
	originalDir        string
	started            time.Time
	closers            []func()

	defaultRouting parser.RoutingConfig
	routingMu      sync.Mutex

	runtimeMu sync.Mutex
	runtimes  map[string]*projectRuntime

	compileMu sync.Mutex
}

// Entry statuses reported during ingestion progress.
const (
	IngestEntryPending    = "pending"
	IngestEntryProcessing = "processing"
	IngestEntryParsed     = "parsed"
	IngestEntryPassed     = "passed"
	IngestEntryFailed     = "failed"
	IngestEntrySkipped    = "skipped"
)

// Ingest phases used to track parse/ingest and chunking outcomes
// independently.
const (
	IngestPhaseParse = "parse"
	IngestPhaseChunk = "chunk"
)

// IngestEntry is the status of one file or archive entry during ingestion.
// ID and the trace fields are persisted in the ingest trace store.
type IngestEntry struct {
	ID              string         `json:"id,omitempty"`
	ParentID        string         `json:"parent_id,omitempty"`
	File            string         `json:"file"`
	Name            string         `json:"name,omitempty"`
	RelativePath    string         `json:"relative_path,omitempty"`
	Kind            string         `json:"kind,omitempty"`
	Depth           int            `json:"depth,omitempty"`
	Status          string         `json:"status"`
	Parser          string         `json:"parser,omitempty"`
	DocID           string         `json:"doc_id,omitempty"`
	Chunks          int            `json:"chunks,omitempty"`
	Tokens          int            `json:"tokens,omitempty"`
	Error           string         `json:"error,omitempty"`
	Message         string         `json:"message,omitempty"`
	StoragePath     string         `json:"storage_path,omitempty"`
	ExtractedPath   string         `json:"extracted_path,omitempty"`
	ReplacementPath string         `json:"replacement_path,omitempty"`
	SizeBytes       int64          `json:"size_bytes,omitempty"`
	FailedPhase     string         `json:"failed_phase,omitempty"`
	Paused          bool           `json:"paused,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
	CreatedAt       int64          `json:"created_at,omitempty"`
	UpdatedAt       int64          `json:"updated_at,omitempty"`
}

// IngestOptions are the per-document ingestion settings. Strategy and process
// options override rag.yaml defaults.
type IngestOptions struct {
	ProjectID      string         `json:"project_id,omitempty"`
	DocID          string         `json:"doc_id,omitempty"`
	Name           string         `json:"name,omitempty"`
	ProcessOptions string         `json:"process_options,omitempty"`
	Strategy       string         `json:"strategy,omitempty"`
	ChunkTokenSize *int           `json:"chunk_token_size,omitempty"`
	ChunkOverlap   *int           `json:"chunk_overlap_token_size,omitempty"`
	ChunkOptions   map[string]any `json:"chunk_options,omitempty"`
	// OutputRelPath and SourceLabel are internal replacement overrides.
	OutputRelPath string `json:"-"`
	SourceLabel   string `json:"-"`
	SkipOriginal  bool   `json:"-"`
	// OnEntry, when set, receives per-entry progress updates (pending entries
	// are planned by the caller; processing/passed/failed/skipped come from here).
	OnEntry func(IngestEntry) `json:"-"`
	// ShouldPause reports whether an entry should be skipped/paused before or
	// during chunking. OnDocStart receives a cancel function for an in-flight
	// document so pausing an actively processing entry cancels it gracefully.
	ShouldPause func(file string) bool                       `json:"-"`
	OnDocStart  func(file string, cancel context.CancelFunc) `json:"-"`
}

// IngestResult summarizes a completed ingestion.
type IngestResult struct {
	ProjectID     string `json:"project_id,omitempty"`
	DocID         string `json:"doc_id"`
	FilePath      string `json:"file_path"`
	Chunks        int    `json:"chunks"`
	Tokens        int    `json:"tokens"`
	ChunkMethod   string `json:"chunk_method"`
	ChunkOpts     string `json:"chunk_opts,omitempty"`
	MMChunks      int    `json:"mm_chunks,omitempty"`
	ParseEngine   string `json:"parse_engine,omitempty"`
	ParseFormat   string `json:"parse_format,omitempty"`
	SidecarPath   string `json:"sidecar_path,omitempty"`
	ExtractedPath string `json:"extracted_path,omitempty"`
	DurationMS    int64  `json:"duration_ms"`
	IngestID      string `json:"ingest_id,omitempty"`
}

// IngestIssue reports an archive entry or file that was not ingested.
type IngestIssue struct {
	File    string `json:"file"`
	Message string `json:"message"`
	Phase   string `json:"phase,omitempty"`
}

// IngestBatchResult summarizes an upload that may expand into multiple
// documents (for example a zip archive).
type IngestBatchResult struct {
	Results  []IngestResult `json:"results"`
	Errors   []IngestIssue  `json:"errors,omitempty"`
	Paused   []IngestIssue  `json:"paused,omitempty"`
	Skipped  []IngestIssue  `json:"skipped,omitempty"`
	IngestID string         `json:"ingest_id,omitempty"`
}

// ParsedDocument is a parsed archive entry or file whose LightRAG sidecar is
// ready to be chunked in a separate step. BlocksPath is intentionally omitted
// from JSON; it is server-local state.
type ParsedDocument struct {
	ProjectID  string `json:"project_id,omitempty"`
	File       string `json:"file"`
	DocID      string `json:"doc_id"`
	Parser     string `json:"parser,omitempty"`
	BlocksPath string `json:"-"`
}

// ParseBatchResult summarizes a parse-only run over a file or archive.
type ParseBatchResult struct {
	Documents []ParsedDocument `json:"documents"`
	Errors    []IngestIssue    `json:"errors,omitempty"`
	Skipped   []IngestIssue    `json:"skipped,omitempty"`
}

// DocumentSummary is the list/detail view of a stored document.
type DocumentSummary struct {
	ProjectID         string         `json:"project_id,omitempty"`
	DocID             string         `json:"doc_id"`
	FilePath          string         `json:"file_path"`
	ChunksCount       int            `json:"chunks_count"`
	ContentLength     int            `json:"content_length"`
	ContentSummary    string         `json:"content_summary,omitempty"`
	ErrorMsg          string         `json:"error_msg,omitempty"`
	ChunkMethod       string         `json:"chunk_method,omitempty"`
	ParseEngine       string         `json:"parse_engine,omitempty"`
	ParseFormat       string         `json:"parse_format,omitempty"`
	ProcessStartTime  int64          `json:"process_start_time,omitempty"`
	ProcessEndTime    int64          `json:"process_end_time,omitempty"`
	HardFallbackSplit string         `json:"hard_fallback_split,omitempty"`
	Metadata          map[string]any `json:"metadata,omitempty"`
}

// DocumentDetail includes the ordered chunks of a document.
type DocumentDetail struct {
	DocumentSummary
	Chunks []chunking.Chunk `json:"chunks"`
}

// Stats is the dashboard summary.
type Stats struct {
	ProjectID          string `json:"project_id,omitempty"`
	Documents          int    `json:"documents"`
	Chunks             int    `json:"chunks"`
	Entities           int    `json:"entities"`
	Relations          int    `json:"relations"`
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
	StorageBackend          string            `json:"storage_backend"`
	GraphEnabled            bool              `json:"graph_enabled"`
	GraphBackend            string            `json:"graph_backend"`
	GraphExtraction         string            `json:"graph_extraction"`
	EmbeddingProvider       string            `json:"embedding_provider"`
	EmbeddingModel          string            `json:"embedding_model"`
	EmbeddingDimension      int               `json:"embedding_dimension"`
	LLMModel                string            `json:"llm_model"`
	LLMRoleModels           map[string]string `json:"llm_role_models,omitempty"`
	LLMAvailable            bool              `json:"llm_available"`
	LLMError                string            `json:"llm_error,omitempty"`
	LLMCacheEnabled         bool              `json:"llm_cache_enabled"`
	RerankEnabled           bool              `json:"rerank_enabled"`
	RerankModel             string            `json:"rerank_model,omitempty"`
	MultimodalEnabled       bool              `json:"multimodal_enabled"`
	DefaultStrategy         string            `json:"default_strategy"`
	ChunkTokenSize          int               `json:"chunk_token_size"`
	ChunkOverlap            int               `json:"chunk_overlap_token_size"`
	EmbeddingTokenLimit     int               `json:"embedding_token_limit"`
	EmbeddingBatchSize      int               `json:"embedding_batch_size"`
	DefaultMode             string            `json:"default_mode"`
	DefaultTopK             int               `json:"default_top_k"`
	MaxTopK                 int               `json:"max_top_k"`
	VectorWeight            float64           `json:"vector_weight"`
	KeywordWeight           float64           `json:"keyword_weight"`
	TokenBudget             int               `json:"token_budget"`
	OutputDir               string            `json:"output_dir"`
	OriginalsDir            string            `json:"originals_dir"`
	SupportedStrategies     []string          `json:"supported_strategies"`
	SupportedModes          []string          `json:"supported_modes"`
	SupportedProcessOptions []string          `json:"supported_process_options"`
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
		cfg:            cfg,
		parserCfg:      parserCfg,
		registry:       reg,
		embedder:       embedder,
		tokenizer:      chunking.RuneTokenizer{},
		started:        time.Now(),
		defaultRouting: reg.RoutingConfig(),
		runtimes:       map[string]*projectRuntime{},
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

	if cfg.Graph.Enabled {
		switch cfg.Graph.Backend {
		case "memory", "":
			e.graph = chunking.NewMemoryGraphStore()
		case "neo4j":
			uri := firstNonEmpty(os.Getenv(cfg.Graph.URIEnv), cfg.Graph.URI)
			username := firstNonEmpty(os.Getenv(cfg.Graph.UsernameEnv), cfg.Graph.Username)
			password := firstNonEmpty(os.Getenv(cfg.Graph.PasswordEnv), cfg.Graph.Password)
			if strings.TrimSpace(password) == "" {
				e.Close()
				return nil, fmt.Errorf("rag: neo4j graph backend requires %s or graph.password", cfg.Graph.PasswordEnv)
			}
			graphStore, err := neo4jgraph.New(ctx, neo4jgraph.Config{
				URI:      uri,
				Username: username,
				Password: password,
				Database: cfg.Graph.Database,
			})
			if err != nil {
				e.Close()
				return nil, fmt.Errorf("rag: neo4j graph: %w", err)
			}
			e.graph = graphStore
			e.closers = append(e.closers, func() {
				_ = graphStore.Close(context.Background())
			})
		default:
			e.Close()
			return nil, fmt.Errorf("rag: unsupported graph backend %q (use memory or neo4j)", cfg.Graph.Backend)
		}
	}

	if err := EnsureDefaultProject(ctx, e.kv); err != nil {
		e.Close()
		return nil, err
	}

	// The KV database is the source of truth for parser routing and fallback
	// settings once seeded from rag.yaml. This makes changes made through the
	// HTTP API or CLI apply to subsequent ingests (and restarts with postgres).
	storedRouting, hasStoredRouting, err := LoadParserRouting(ctx, e.kv)
	if err != nil {
		e.Close()
		return nil, err
	}
	if hasStoredRouting {
		if err := e.registry.SetRoutingConfig(storedRouting); err != nil {
			e.Close()
			return nil, fmt.Errorf("rag: load stored parser routing: %w", err)
		}
	} else if err := SaveParserRouting(ctx, e.kv, e.defaultRouting); err != nil {
		e.Close()
		return nil, err
	}

	e.chat = llm.New(cfg.toLLMConfigForRole("query"))
	e.keywordChat = llm.New(cfg.toLLMConfigForRole("keyword"))
	e.extractChat = llm.New(cfg.toLLMConfigForRole("extract"))
	e.vlmChat = llm.New(cfg.toLLMConfigForRole("vlm"))
	e.keywordExtractor = newLLMKeywordExtractor(e.keywordChat, e.kv, cfg.LLM.CacheEnabled)
	e.graphExtractor = newGraphExtractor(e.extractChat, e.kv, cfg.LLM.CacheEnabled, cfg.Graph)
	if gs, ok := e.graphExtractor.(chunking.GraphSummarizer); ok {
		e.graphSummarizer = gs
	}
	if e.vlmChat != nil && e.vlmChat.Available() == nil {
		e.multimodalAnalyzer = newMultimodalAnalyzer(e.vlmChat)
	}
	if cfg.Rerank.Enabled {
		apiKey := strings.TrimSpace(cfg.Rerank.APIKey)
		if apiKey == "" && cfg.Rerank.APIKeyEnv != "" {
			apiKey = strings.TrimSpace(os.Getenv(cfg.Rerank.APIKeyEnv))
		}
		rr, rerr := rerank.New(rerank.Config{
			BaseURL: cfg.Rerank.BaseURL,
			Model:   cfg.Rerank.Model,
			APIKey:  apiKey,
			Timeout: time.Duration(cfg.Rerank.TimeoutSeconds) * time.Second,
			TopN:    cfg.Rerank.TopN,
		})
		if rerr != nil {
			e.Close()
			return nil, fmt.Errorf("rag: reranker: %w", rerr)
		}
		e.reranker = rr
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
		Graph:                  e.graph,
		GraphExtractor:         e.graphExtractor,
		GraphSummarizer:        e.graphSummarizer,
		MultimodalAnalyzer:     e.multimodalAnalyzer,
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
		DefaultMode:      cfg.Retrieval.DefaultMode,
		DefaultTopK:      cfg.Retrieval.DefaultTopK,
		MaxTopK:          cfg.Retrieval.MaxTopK,
		VectorWeight:     cfg.Retrieval.VectorWeight,
		KeywordWeight:    cfg.Retrieval.KeywordWeight,
		TokenBudget:      cfg.Retrieval.TokenBudget,
		GraphMaxHops:     cfg.Graph.MaxHops,
		GraphWeight:      cfg.Graph.Weight,
		GraphTopK:        cfg.Graph.EntityTopK,
		SummaryTopK:      cfg.Retrieval.SummaryTopK,
		Planner:          newRetrievalModePlanner(e.keywordChat),
		KeywordExtractor: e.keywordExtractor,
		Reranker:         e.reranker,
		SummaryRefresher: e,
	}, e.graph)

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
	origAbs, err := filepath.Abs(cfg.Ingest.OriginalDir)
	if err != nil {
		e.Close()
		return nil, err
	}
	if err := os.MkdirAll(origAbs, 0o755); err != nil {
		e.Close()
		return nil, fmt.Errorf("rag: create originals dir: %w", err)
	}
	e.originalDir = origAbs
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
	graphBackend := ""
	if e.cfg.Graph.Enabled {
		graphBackend = e.cfg.Graph.Backend
	}
	roleModels := map[string]string{
		"query":   e.chat.Model(),
		"extract": e.extractChat.Model(),
		"keyword": e.keywordChat.Model(),
		"vlm":     e.vlmChat.Model(),
	}
	return Info{
		StorageBackend:          e.cfg.Storage.Backend,
		GraphEnabled:            e.cfg.Graph.Enabled,
		GraphBackend:            graphBackend,
		GraphExtraction:         e.cfg.Graph.Extraction,
		EmbeddingProvider:       e.cfg.Embedding.Provider,
		EmbeddingModel:          e.embedder.ModelID(),
		EmbeddingDimension:      e.embedder.Dimension(),
		LLMModel:                e.chat.Model(),
		LLMRoleModels:           roleModels,
		LLMAvailable:            llmAvailable,
		LLMError:                llmErrMsg,
		LLMCacheEnabled:         e.cfg.LLM.CacheEnabled,
		RerankEnabled:           e.reranker != nil,
		RerankModel:             e.cfg.Rerank.Model,
		MultimodalEnabled:       e.multimodalAnalyzer != nil,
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
		OriginalsDir:            e.originalDir,
		SupportedStrategies:     []string{"F", "R", "V", "P", "C"},
		SupportedModes:          []string{"auto", "hybrid", "keyword", "vector", "graph", "global"},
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
	projectID, err := e.requireProject(ctx, opts.ProjectID)
	if err != nil {
		return nil, err
	}
	rt, err := e.runtimeFor(projectID)
	if err != nil {
		return nil, err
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
	slog.Info("text ingest start", "project_id", projectID, "name", name, "chars", len(content), "process_options", proc, "doc_id", docID)
	res, err := rt.pipeline.ProcessDocument(ctx, chunking.DocumentInput{
		DocID:          docID,
		ProjectID:      projectID,
		FilePath:       name,
		ParseFormat:    chunking.ParseFormatRaw,
		Content:        content,
		ContentHash:    sha256Hex(content),
		ProcessOptions: proc,
		ChunkOptions:   chunkOpts,
	})
	if err != nil {
		slog.Warn("text ingest failed", "project_id", projectID, "name", name, "doc_id", docID, "error", err)
		return nil, err
	}
	rt.retriever.Invalidate()
	e.invalidateAnswerCache(ctx, projectID)
	e.invalidateKnowledgeCompilation(ctx, rt)
	out := ingestResultFrom(docID, name, projectID, res, chunking.ParseFormatRaw, "", "", time.Since(start))
	slog.Info("text ingest complete", "project_id", projectID, "name", name, "doc_id", docID, "chunks", out.Chunks, "tokens", out.Tokens, "duration_ms", out.DurationMS)
	return out, nil
}

// IngestFile parses srcPath with the parser registry and runs the chunking
// pipeline over its sidecar(s). Zip archives are expanded into one document
// per entry. displayName is used for routing hints and as the stored file path.
func (e *Engine) IngestFile(ctx context.Context, srcPath, displayName string, opts IngestOptions) (*IngestBatchResult, error) {
	start := time.Now()
	if strings.TrimSpace(displayName) == "" {
		displayName = filepath.Base(srcPath)
	}
	// Validate chunk options up front so a bad request fails before parsing
	// writes sidecars.
	if _, _, err := e.ResolveIngestOptions(opts); err != nil {
		return nil, err
	}
	parsed, parseErr := e.ParseFile(ctx, srcPath, displayName, opts)
	if parsed == nil || len(parsed.Documents) == 0 {
		if parseErr != nil {
			return nil, parseErr
		}
		return nil, errors.New("rag: parser produced no result")
	}
	chunked, chunkErr := e.ChunkParsedDocuments(ctx, parsed.Documents, opts)
	if chunked == nil {
		chunked = &IngestBatchResult{}
	}
	batch := &IngestBatchResult{
		Results: chunked.Results,
		Errors:  append(append([]IngestIssue(nil), parsed.Errors...), chunked.Errors...),
		Skipped: append(append([]IngestIssue(nil), parsed.Skipped...), chunked.Skipped...),
	}
	if len(batch.Results) > 0 {
		slog.Info("ingest complete",
			"file", displayName,
			"documents", len(batch.Results),
			"errors", len(batch.Errors),
			"skipped", len(batch.Skipped),
			"duration_ms", time.Since(start).Milliseconds(),
		)
		return batch, nil
	}
	if len(batch.Errors) > 0 || len(batch.Skipped) > 0 {
		err := ingestBatchError(displayName, batch.Errors, batch.Skipped)
		slog.Error("ingest failed", "file", displayName, "errors", len(batch.Errors), "skipped", len(batch.Skipped), "error", err)
		return nil, err
	}
	if chunkErr != nil {
		return nil, chunkErr
	}
	return nil, errors.New("rag: parser produced no result")
}

func ingestBatchError(displayName string, issues, skipped []IngestIssue) error {
	if len(issues) > 0 {
		first := issues[0]
		msg := fmt.Sprintf("rag: %s: %s", first.File, first.Message)
		if len(issues) > 1 {
			msg += fmt.Sprintf(" (+%d more failed entries)", len(issues)-1)
		}
		return errors.New(msg)
	}
	if len(skipped) > 0 {
		return fmt.Errorf("rag: no new documents ingested from %s (duplicate content)", displayName)
	}
	return errors.New("rag: parser produced no result")
}

// ParseFile runs only the parsing stage: it routes each file/archive entry to
// a parser and writes LightRAG sidecars (blocks + metadata) to disk. The
// returned ParsedDocuments can later be passed to ChunkParsedDocuments.
func (e *Engine) ParseFile(ctx context.Context, srcPath, displayName string, opts IngestOptions) (*ParseBatchResult, error) {
	start := time.Now()
	if strings.TrimSpace(displayName) == "" {
		displayName = filepath.Base(srcPath)
	}
	projectID, err := e.requireProject(ctx, opts.ProjectID)
	if err != nil {
		return nil, err
	}
	routingCfg, err := e.routingForProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	opts.ProjectID = projectID

	// Preserve the original upload before parsing so it remains available even
	// if parsing fails, and parse through the preserved path so metadata points
	// at a persistent file instead of a temporary upload workspace.
	if !opts.SkipOriginal {
		srcPath, err = e.preserveOriginal(projectID, srcPath, displayName)
		if err != nil {
			return nil, fmt.Errorf("rag: preserve original: %w", err)
		}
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
	slog.Info("parse start",
		"project_id", projectID,
		"file", displayName,
		"bytes", sizeBytes,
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
		OutputDir:       projectOutputDir(e.outputDir, projectID),
		Overwrite:       true,
		Workers:         1,
		DocID:           docIDFor,
		ProjectID:       projectID,
		Routing:         &routingCfg,
		LegacyConverter: e.legacyConv,
		OutputRelPath:   opts.OutputRelPath,
		SourceLabel:     opts.SourceLabel,
		OnStart: func(file string) {
			label := uploadLabel(file, srcPath, srcAbs, displayName)
			entry := makeTraceEntry(label, displayName, srcPath, "", "", IngestEntryProcessing, "", "")
			emit(entry)
		},
		OnResult: func(r ingest.Result) {
			label := uploadLabel(r.File, srcPath, srcAbs, displayName)
			errMsg := uploadErrorMessage(r.Err, srcPath, srcAbs, displayName)
			extracted := r.OutputDir
			if extracted == "" && r.SidecarPath != "" {
				extracted = filepath.Dir(r.SidecarPath)
			}
			attrs := []any{
				"file", label,
				"parser", r.Parser,
				"duration_ms", r.Duration.Milliseconds(),
			}
			switch {
			case r.Err != nil:
				slog.Warn("parse entry failed", append(attrs, "error", errMsg)...)
				entry := makeTraceEntry(label, displayName, srcPath, extracted, r.Parser, IngestEntryFailed, "", "")
				entry.Error = errMsg
				entry.FailedPhase = IngestPhaseParse
				emit(entry)
			case r.DuplicateOf != "":
				dup := uploadLabel(r.DuplicateOf, srcPath, srcAbs, displayName)
				msg := "duplicate content of " + dup
				slog.Info("parse entry skipped", append(attrs, "reason", msg)...)
				entry := makeTraceEntry(label, displayName, srcPath, extracted, r.Parser, IngestEntrySkipped, "", "")
				entry.Message = msg
				emit(entry)
			default:
				slog.Info("parse entry parsed", append(attrs, "blocks", r.Blocks, "chars", r.CharCount)...)
				entry := makeTraceEntry(label, displayName, srcPath, extracted, r.Parser, IngestEntryParsed, r.DocID, "parsed; ready to chunk")
				emit(entry)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	results, err := orch.Run(ctx, []string{srcPath})
	if err != nil {
		slog.Error("parse orchestration failed", "file", displayName, "error", err)
		return nil, err
	}

	batch := &ParseBatchResult{}
	for _, r := range results {
		label := uploadLabel(r.File, srcPath, srcAbs, displayName)
		if r.Err != nil {
			msg := uploadErrorMessage(r.Err, srcPath, srcAbs, displayName)
			batch.Errors = append(batch.Errors, IngestIssue{File: label, Message: msg, Phase: IngestPhaseParse})
			continue
		}
		if r.DuplicateOf != "" {
			dup := uploadLabel(r.DuplicateOf, srcPath, srcAbs, displayName)
			batch.Skipped = append(batch.Skipped, IngestIssue{File: label, Message: "duplicate content of " + dup})
			continue
		}
		if r.SidecarPath == "" {
			slog.Warn("parse entry missing sidecar", "file", label, "parser", r.Parser)
			msg := "parser produced no sidecar"
			entry := makeTraceEntry(label, displayName, srcPath, "", r.Parser, IngestEntryFailed, "", "")
			entry.Error = msg
			entry.FailedPhase = IngestPhaseParse
			emit(entry)
			batch.Errors = append(batch.Errors, IngestIssue{File: label, Message: msg, Phase: IngestPhaseParse})
			continue
		}
		docID := r.DocID
		if docID == "" {
			slog.Warn("parse entry missing doc id", "file", label, "parser", r.Parser)
			msg := "parser produced no document id"
			entry := makeTraceEntry(label, displayName, srcPath, "", r.Parser, IngestEntryFailed, "", "")
			entry.Error = msg
			entry.FailedPhase = IngestPhaseParse
			emit(entry)
			batch.Errors = append(batch.Errors, IngestIssue{File: label, Message: msg, Phase: IngestPhaseParse})
			continue
		}
		blocksPath := filepath.Join(r.SidecarPath, "blocks.jsonl")
		batch.Documents = append(batch.Documents, ParsedDocument{
			ProjectID:  projectID,
			File:       label,
			DocID:      docID,
			Parser:     r.Parser,
			BlocksPath: blocksPath,
		})
	}
	slog.Info("parse complete",
		"file", displayName,
		"documents", len(batch.Documents),
		"errors", len(batch.Errors),
		"skipped", len(batch.Skipped),
		"duration_ms", time.Since(start).Milliseconds(),
	)
	if len(batch.Documents) > 0 {
		return batch, nil
	}
	err = ingestBatchError(displayName, batch.Errors, batch.Skipped)
	if len(batch.Errors) > 0 {
		slog.Error("parse failed", "file", displayName, "errors", len(batch.Errors), "error", err)
	} else if len(batch.Skipped) > 0 {
		slog.Warn("parse skipped all entries", "file", displayName, "skipped", len(batch.Skipped))
	} else {
		slog.Error("parse failed", "file", displayName, "error", err)
	}
	return batch, err
}

// ChunkParsedDocuments runs chunking, embedding and indexing over documents
// produced by ParseFile. It does not parse source files again.
func (e *Engine) ChunkParsedDocuments(ctx context.Context, docs []ParsedDocument, opts IngestOptions) (*IngestBatchResult, error) {
	start := time.Now()
	rawProject := opts.ProjectID
	if strings.TrimSpace(rawProject) == "" && len(docs) > 0 {
		rawProject = docs[0].ProjectID
	}
	projectID, err := e.requireProject(ctx, rawProject)
	if err != nil {
		return nil, err
	}
	rt, err := e.runtimeFor(projectID)
	if err != nil {
		return nil, err
	}
	proc, chunkOpts, err := e.ResolveIngestOptions(opts)
	if err != nil {
		return nil, err
	}
	emit := func(entry IngestEntry) {
		if opts.OnEntry != nil {
			opts.OnEntry(entry)
		}
	}
	batch := &IngestBatchResult{}
	if len(docs) == 0 {
		return batch, errors.New("rag: no parsed documents to chunk")
	}
	for _, doc := range docs {
		label := doc.File
		docID := doc.DocID
		parser := doc.Parser
		blocksPath := doc.BlocksPath
		if strings.TrimSpace(docID) == "" || strings.TrimSpace(blocksPath) == "" {
			slog.Warn("chunk entry missing sidecar", "file", label, "doc_id", docID)
			msg := "parsed document is missing sidecar content"
			emit(IngestEntry{File: label, Status: IngestEntryFailed, Parser: parser, DocID: docID, Error: msg, FailedPhase: IngestPhaseChunk})
			batch.Errors = append(batch.Errors, IngestIssue{File: label, Message: msg, Phase: IngestPhaseChunk})
			continue
		}
		emitPaused := func() {
			emit(IngestEntry{File: label, Status: IngestEntryParsed, Parser: parser, DocID: docID, Message: "paused; ready to chunk", Paused: true})
			batch.Paused = append(batch.Paused, IngestIssue{File: label, Message: "paused", Phase: IngestPhaseChunk})
		}
		if opts.ShouldPause != nil && opts.ShouldPause(label) {
			slog.Info("chunk entry paused", "file", label, "doc_id", docID, "parser", parser)
			emitPaused()
			continue
		}
		slog.Info("chunk entry start", "file", label, "doc_id", docID, "parser", parser)
		emit(IngestEntry{File: label, Status: IngestEntryProcessing, Parser: parser, DocID: docID})
		docStart := time.Now()
		docCtx := ctx
		var cancel context.CancelFunc
		if opts.OnDocStart != nil || opts.ShouldPause != nil {
			docCtx, cancel = context.WithCancel(ctx)
			if opts.OnDocStart != nil {
				opts.OnDocStart(label, cancel)
			}
		}
		if opts.ShouldPause != nil && opts.ShouldPause(label) {
			if cancel != nil {
				cancel()
			}
			slog.Info("chunk entry paused", "file", label, "doc_id", docID, "parser", parser)
			emitPaused()
			continue
		}
		res, perr := processDocumentSafely(docCtx, rt.pipeline, chunking.DocumentInput{
			DocID:          docID,
			ProjectID:      projectID,
			FilePath:       label,
			SourcePath:     label,
			ParseFormat:    chunking.ParseFormatLightRAG,
			BlocksPath:     blocksPath,
			ParseEngine:    parser,
			ProcessOptions: proc,
			ChunkOptions:   chunkOpts,
		}, label)
		if cancel != nil {
			cancel()
		}
		if perr != nil {
			if opts.ShouldPause != nil && opts.ShouldPause(label) && errors.Is(perr, context.Canceled) {
				slog.Info("chunk entry paused", "file", label, "doc_id", docID, "parser", parser)
				emitPaused()
				continue
			}
			errMsg := strings.ReplaceAll(perr.Error(), blocksPath, label)
			slog.Warn("chunk entry failed", "file", label, "doc_id", docID, "parser", parser, "error", errMsg)
			emit(IngestEntry{File: label, Status: IngestEntryFailed, Parser: parser, DocID: docID, Error: errMsg, FailedPhase: IngestPhaseChunk})
			batch.Errors = append(batch.Errors, IngestIssue{File: label, Message: errMsg, Phase: IngestPhaseChunk})
			continue
		}
		item := ingestResultFrom(docID, label, projectID, res, chunking.ParseFormatLightRAG, parser, blocksPath, time.Since(docStart))
		slog.Info("chunk entry indexed", "file", label, "doc_id", docID, "chunks", item.Chunks, "tokens", item.Tokens, "parser", parser)
		emit(IngestEntry{File: label, Status: IngestEntryPassed, Parser: parser, DocID: docID, Chunks: item.Chunks, Tokens: item.Tokens})
		batch.Results = append(batch.Results, *item)
	}
	if len(batch.Results) > 0 || len(batch.Paused) > 0 {
		if len(batch.Results) > 0 {
			rt.retriever.Invalidate()
			e.invalidateAnswerCache(ctx, projectID)
			e.invalidateKnowledgeCompilation(ctx, rt)
		}
		slog.Info("chunk complete",
			"documents", len(batch.Results),
			"errors", len(batch.Errors),
			"paused", len(batch.Paused),
			"duration_ms", time.Since(start).Milliseconds(),
		)
		return batch, nil
	}
	if len(batch.Errors) > 0 {
		err := ingestBatchError("", batch.Errors, nil)
		slog.Error("chunk failed", "errors", len(batch.Errors), "error", err)
		return batch, err
	}
	return batch, errors.New("rag: chunking produced no result")
}

// processDocumentSafely isolates panics from one document so a single bad
// archive entry is reported as failed instead of crashing the whole upload or
// server process.
func processDocumentSafely(ctx context.Context, pipeline *chunking.Pipeline, in chunking.DocumentInput, label string) (res *chunking.ProcessResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("chunking panic",
				"file", label,
				"doc_id", in.DocID,
				"panic", fmt.Sprint(r),
				"stack", string(debug.Stack()),
			)
			res = nil
			err = fmt.Errorf("internal panic while chunking %s: %v", label, r)
		}
	}()
	return pipeline.ProcessDocument(ctx, in)
}

// uploadErrorMessage replaces temporary upload/extraction paths in error text
// with the original upload name so failures identify the user's file.
func uploadErrorMessage(err error, srcPath, srcAbs, displayName string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if srcAbs != "" {
		msg = strings.ReplaceAll(msg, srcAbs, displayName)
	}
	if srcPath != "" {
		msg = strings.ReplaceAll(msg, srcPath, displayName)
	}
	return msg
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

func ingestResultFrom(docID, filePath, projectID string, res *chunking.ProcessResult, parseFormat, parseEngine, blocksPath string, dur time.Duration) *IngestResult {
	tokens := 0
	for _, ch := range res.Chunks {
		tokens += ch.Tokens
	}
	sidecarPath := ""
	extractedPath := ""
	if blocksPath != "" {
		sidecarPath = filepath.Dir(blocksPath)
		extractedPath = filepath.Dir(sidecarPath)
	}
	return &IngestResult{
		ProjectID:     projectID,
		DocID:         docID,
		FilePath:      filePath,
		Chunks:        len(res.Chunks),
		Tokens:        tokens,
		ChunkMethod:   res.ChunkMethod,
		ChunkOpts:     res.ChunkOpts,
		MMChunks:      res.MMChunks,
		ParseEngine:   parseEngine,
		ParseFormat:   parseFormat,
		SidecarPath:   sidecarPath,
		ExtractedPath: extractedPath,
		DurationMS:    dur.Milliseconds(),
	}
}

// Retrieve runs a retrieval query.
func (e *Engine) Retrieve(ctx context.Context, query string, opts retrieval.Options) (*retrieval.Result, error) {
	projectID, err := e.requireProject(ctx, opts.ProjectID)
	if err != nil {
		return nil, err
	}
	rt, err := e.runtimeFor(projectID)
	if err != nil {
		return nil, err
	}
	opts.ProjectID = projectID
	return rt.retriever.Search(ctx, query, opts)
}

// Answer retrieves context for query and asks the configured LLM to answer.
// It returns the retrieval result even when answer generation fails. Query
// answers are cached in llm_response_cache when llm.cache_enabled is true and
// the cache is invalidated after document mutations.
func (e *Engine) Answer(ctx context.Context, query string, opts retrieval.Options) (*retrieval.Result, *llm.Answer, error) {
	projectID, err := e.requireProject(ctx, opts.ProjectID)
	if err != nil {
		return nil, nil, err
	}
	rt, err := e.runtimeFor(projectID)
	if err != nil {
		return nil, nil, err
	}
	opts.ProjectID = projectID
	res, err := rt.retriever.Search(ctx, query, opts)
	if err != nil {
		return nil, nil, err
	}
	ans, err := e.answerForResult(ctx, projectID, query, res)
	if err != nil {
		return res, nil, err
	}
	return res, ans, nil
}

func (e *Engine) answerCacheKey(projectID, query string, res *retrieval.Result) string {
	return cacheStoreKey(projectID, "answer", e.chat.Model(), query, res.Mode, res.RequestedMode, res.Context)
}

func (e *Engine) answerForResult(ctx context.Context, projectID, query string, res *retrieval.Result) (*llm.Answer, error) {
	if res == nil || (len(res.Hits) == 0 && len(res.Summaries) == 0) {
		return nil, errors.New("rag: no relevant chunks found")
	}
	if err := e.chat.Available(); err != nil {
		return nil, err
	}
	cacheKey := e.answerCacheKey(projectID, query, res)
	if e.cfg.LLM.CacheEnabled {
		var cached llm.Answer
		if cacheGetJSON(ctx, e.kv, cacheKey, &cached) && strings.TrimSpace(cached.Answer) != "" {
			return &cached, nil
		}
	}
	ans, err := e.chat.Answer(ctx, query, res.Context)
	if err != nil {
		return nil, err
	}
	if e.cfg.LLM.CacheEnabled {
		_ = cacheSetJSON(ctx, e.kv, cacheKey, ans)
	}
	return ans, nil
}

// StreamAnswer generates an answer for a previously retrieved result, invoking
// onDelta for each streamed token. Cached answers are delivered as one delta.
func (e *Engine) StreamAnswer(ctx context.Context, projectID, query string, res *retrieval.Result, onDelta func(string) error) (*llm.Answer, error) {
	if res == nil || (len(res.Hits) == 0 && len(res.Summaries) == 0) {
		return nil, errors.New("rag: no relevant chunks found")
	}
	if err := e.chat.Available(); err != nil {
		return nil, err
	}
	projectID = NormalizeProjectID(projectID)
	cacheKey := e.answerCacheKey(projectID, query, res)
	if e.cfg.LLM.CacheEnabled {
		var cached llm.Answer
		if cacheGetJSON(ctx, e.kv, cacheKey, &cached) && strings.TrimSpace(cached.Answer) != "" {
			if onDelta != nil {
				if err := onDelta(cached.Answer); err != nil {
					return nil, err
				}
			}
			return &cached, nil
		}
	}
	ans, err := e.chat.AnswerStream(ctx, query, res.Context, onDelta)
	if err != nil {
		return nil, err
	}
	if e.cfg.LLM.CacheEnabled {
		_ = cacheSetJSON(ctx, e.kv, cacheKey, ans)
	}
	return ans, nil
}

// Documents lists all stored documents, newest first.
func (e *Engine) Documents(ctx context.Context, projectID ...string) ([]DocumentSummary, error) {
	id, err := e.requireProject(ctx, optionalProjectID(projectID))
	if err != nil {
		return nil, err
	}
	rt, err := e.runtimeFor(id)
	if err != nil {
		return nil, err
	}
	items, err := rt.kv.List(ctx, chunking.NSDocStatus, "")
	if err != nil {
		return nil, err
	}
	out := make([]DocumentSummary, 0, len(items))
	for key, raw := range items {
		var rec chunking.DocStatusRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			continue
		}
		out = append(out, summarize(key, rec, id))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ProcessStartTime != out[j].ProcessStartTime {
			return out[i].ProcessStartTime > out[j].ProcessStartTime
		}
		return out[i].DocID < out[j].DocID
	})
	return out, nil
}

func summarize(key string, rec chunking.DocStatusRecord, projectID string) DocumentSummary {
	id := rec.TrackID
	if id == "" {
		id = key
	}
	s := DocumentSummary{
		ProjectID:      projectID,
		DocID:          id,
		FilePath:       rec.FilePath,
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
func (e *Engine) GetDocument(ctx context.Context, docID string, projectID ...string) (*DocumentDetail, error) {
	id, err := e.requireProject(ctx, optionalProjectID(projectID))
	if err != nil {
		return nil, err
	}
	rt, err := e.runtimeFor(id)
	if err != nil {
		return nil, err
	}
	raw, ok, err := rt.kv.Get(ctx, chunking.NSDocStatus, docID)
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
	chunks, err := e.chunksForDoc(ctx, rt, docID, rec.ChunksList)
	if err != nil {
		return nil, err
	}
	return &DocumentDetail{DocumentSummary: summarize(docID, rec, id), Chunks: chunks}, nil
}

// Chunks returns the ordered chunks of a document.
func (e *Engine) Chunks(ctx context.Context, docID string, projectID ...string) ([]chunking.Chunk, error) {
	id, err := e.requireProject(ctx, optionalProjectID(projectID))
	if err != nil {
		return nil, err
	}
	rt, err := e.runtimeFor(id)
	if err != nil {
		return nil, err
	}
	raw, ok, err := rt.kv.Get(ctx, chunking.NSDocStatus, docID)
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
	return e.chunksForDoc(ctx, rt, docID, rec.ChunksList)
}

func (e *Engine) chunksForDoc(ctx context.Context, rt *projectRuntime, docID string, keys []string) ([]chunking.Chunk, error) {
	items := map[string][]byte{}
	if len(keys) > 0 {
		got, err := rt.kv.GetMany(ctx, chunking.NSTextChunks, keys)
		if err != nil {
			return nil, err
		}
		items = got
	}
	all, err := rt.kv.List(ctx, chunking.NSTextChunks, "")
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
func (e *Engine) DeleteDocument(ctx context.Context, docID string, projectID ...string) error {
	id, err := e.requireProject(ctx, optionalProjectID(projectID))
	if err != nil {
		return err
	}
	rt, err := e.runtimeFor(id)
	if err != nil {
		return err
	}
	raw, statusOK, err := rt.kv.Get(ctx, chunking.NSDocStatus, docID)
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
	all, err := rt.kv.List(ctx, chunking.NSTextChunks, "")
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
		if err := rt.kv.Delete(ctx, chunking.NSTextChunks, keys); err != nil {
			return err
		}
		if err := rt.vector.Delete(ctx, chunking.NSChunksVDB, keys); err != nil {
			return err
		}
		if err := rt.pipeline.RemoveGraphSources(ctx, id, keys); err != nil {
			return err
		}
	}
	if err := rt.kv.Delete(ctx, chunking.NSFullDocs, []string{docID}); err != nil {
		return err
	}
	if err := rt.kv.Delete(ctx, chunking.NSDocStatus, []string{docID}); err != nil {
		return err
	}
	if !statusOK && len(keys) == 0 {
		return ErrNotFound
	}
	rt.retriever.Invalidate()
	e.invalidateAnswerCache(ctx, id)
	e.invalidateKnowledgeCompilation(ctx, rt)
	return nil
}

// Stats aggregates document and chunk counts.
func (e *Engine) Stats(ctx context.Context, projectID ...string) (*Stats, error) {
	id, err := e.requireProject(ctx, optionalProjectID(projectID))
	if err != nil {
		return nil, err
	}
	rt, err := e.runtimeFor(id)
	if err != nil {
		return nil, err
	}
	docRecords, err := rt.kv.List(ctx, chunking.NSDocStatus, "")
	if err != nil {
		return nil, err
	}
	st := &Stats{
		ProjectID:          id,
		Documents:          len(docRecords),
		Storage:            e.cfg.Storage.Backend,
		EmbeddingProvider:  e.cfg.Embedding.Provider,
		EmbeddingModel:     e.embedder.ModelID(),
		EmbeddingDimension: e.embedder.Dimension(),
		LLMModel:           e.chat.Model(),
		LLMAvailable:       e.chat.Available() == nil,
	}
	all, err := rt.kv.List(ctx, chunking.NSTextChunks, "")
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
	if e.graph != nil {
		if entities, gerr := e.graph.ListEntities(ctx, id); gerr == nil {
			st.Entities = len(entities)
		}
		if relations, gerr := e.graph.ListRelations(ctx, id); gerr == nil {
			st.Relations = len(relations)
		}
	}
	return st, nil
}

// GraphView is the graph explorer payload for a project.
type GraphView struct {
	ProjectID string              `json:"project_id"`
	Entities  []chunking.Entity   `json:"entities"`
	Relations []chunking.Relation `json:"relations"`
}

// Graph returns the project's stored graph entities and relations.
func (e *Engine) Graph(ctx context.Context, projectID ...string) (*GraphView, error) {
	id, err := e.requireProject(ctx, optionalProjectID(projectID))
	if err != nil {
		return nil, err
	}
	view := &GraphView{ProjectID: id, Entities: []chunking.Entity{}, Relations: []chunking.Relation{}}
	if e.graph == nil {
		return view, nil
	}
	entities, err := e.graph.ListEntities(ctx, id)
	if err != nil {
		return nil, err
	}
	relations, err := e.graph.ListRelations(ctx, id)
	if err != nil {
		return nil, err
	}
	view.Entities = entities
	view.Relations = relations
	return view, nil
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
