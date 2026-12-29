// Package rag wires the parser, chunking pipeline, storage adapters, embedding
// provider and retriever into the document service used by the HTTP API.
package rag

import (
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"goretrieve/internal/llm"
)

// Config is the chunking/retrieval/server portion of rag.yaml. The parser
// sections in the same file are loaded separately by parser.Load; unknown keys
// are ignored here.
type Config struct {
	Server      ServerConfig      `yaml:"server" json:"server"`
	Storage     StorageConfig     `yaml:"storage" json:"storage"`
	Graph       GraphConfig       `yaml:"graph" json:"graph"`
	Embedding   EmbeddingConfig   `yaml:"embedding" json:"embedding"`
	Chunking    ChunkingConfig    `yaml:"chunking" json:"chunking"`
	Retrieval   RetrievalConfig   `yaml:"retrieval" json:"retrieval"`
	Compilation CompilationConfig `yaml:"compilation" json:"compilation"`
	Rerank      RerankConfig      `yaml:"rerank" json:"rerank"`
	LLM         LLMConfig         `yaml:"llm" json:"llm"`
	Ingest      IngestConfig      `yaml:"ingest" json:"ingest"`
}

// ServerConfig configures the Gin HTTP server.
type ServerConfig struct {
	Addr        string   `yaml:"addr" json:"addr"`
	CORSOrigins []string `yaml:"cors_origins" json:"cors_origins"`
}

// StorageConfig selects the KV and vector backends.
type StorageConfig struct {
	// Backend is "memory" (default) or "postgres" (PostgreSQL + pgvector).
	Backend string `yaml:"backend" json:"backend"`
	// PostgresDSNEnv names the environment variable holding the connection
	// string. Keeping the DSN out of rag.yaml avoids committing credentials.
	PostgresDSNEnv string `yaml:"postgres_dsn_env" json:"postgres_dsn_env"`
	// PostgresDSN optionally supplies the DSN directly.
	PostgresDSN string `yaml:"postgres_dsn" json:"-"`
	KVTable     string `yaml:"kv_table" json:"kv_table"`
	VectorTable string `yaml:"vector_table" json:"vector_table"`
}

// GraphConfig selects and configures the GraphRAG graph database and entity/
// relation extraction. Backend is "memory" (local/tests) or "neo4j".
type GraphConfig struct {
	Enabled           bool    `yaml:"enabled" json:"enabled"`
	Backend           string  `yaml:"backend" json:"backend"`
	URI               string  `yaml:"uri" json:"uri,omitempty"`
	URIEnv            string  `yaml:"uri_env" json:"uri_env"`
	Username          string  `yaml:"username" json:"username"`
	UsernameEnv       string  `yaml:"username_env" json:"username_env"`
	Password          string  `yaml:"password" json:"-"`
	PasswordEnv       string  `yaml:"password_env" json:"password_env"`
	Database          string  `yaml:"database" json:"database"`
	Extraction        string  `yaml:"extraction" json:"extraction"` // auto|llm|heuristic|off
	MaxHops           int     `yaml:"max_hops" json:"max_hops"`
	Weight            float64 `yaml:"weight" json:"weight"`
	EntityTopK        int     `yaml:"entity_top_k" json:"entity_top_k"`
	MaxChunksPerDoc   int     `yaml:"max_chunks_per_doc" json:"max_chunks_per_doc"`
	ExtractionWorkers int     `yaml:"extraction_workers" json:"extraction_workers"`
	// Gleaning is the number of follow-up extraction passes per chunk.
	MaxGleanings int `yaml:"max_gleanings" json:"max_gleanings"`
	// MergeSummary uses the extraction LLM to summarize descriptions when
	// merging an entity/relation across chunks/documents (falls back to
	// deterministic concatenation when disabled or unavailable).
	MergeSummary bool `yaml:"merge_summary" json:"merge_summary"`
	// SummaryLanguage asks the extractor/merger to write descriptions in the
	// given language (empty keeps the document language).
	SummaryLanguage string `yaml:"summary_language" json:"summary_language"`
	// EntityTypes optionally restricts the entity type vocabulary.
	EntityTypes []string `yaml:"entity_types" json:"entity_types,omitempty"`
}

// EmbeddingConfig configures the embedding provider. provider is one of
// "local" (lexical hashing, no dependencies), "ollama", "openai" (any
// OpenAI-compatible /v1/embeddings endpoint) or "fake" (tests).
type EmbeddingConfig struct {
	Provider       string `yaml:"provider" json:"provider"`
	BaseURL        string `yaml:"base_url" json:"base_url"`
	Model          string `yaml:"model" json:"model"`
	Dimension      int    `yaml:"dimension" json:"dimension"`
	MaxTokens      int    `yaml:"max_tokens" json:"max_tokens"`
	BatchSize      int    `yaml:"batch_size" json:"batch_size"`
	TimeoutSeconds int    `yaml:"timeout_seconds" json:"timeout_seconds"`
	APIKey         string `yaml:"api_key" json:"-"`
	APIKeyEnv      string `yaml:"api_key_env" json:"api_key_env"`
}

// ChunkingConfig holds default chunking parameters.
type ChunkingConfig struct {
	DefaultStrategy        string         `yaml:"default_strategy" json:"default_strategy"`
	ChunkTokenSize         int            `yaml:"chunk_token_size" json:"chunk_token_size"`
	ChunkOverlap           int            `yaml:"chunk_overlap_token_size" json:"chunk_overlap_token_size"`
	EmbeddingTokenLimit    int            `yaml:"embedding_token_limit" json:"embedding_token_limit"`
	EmbeddingBatchSize     int            `yaml:"embedding_batch_size" json:"embedding_batch_size"`
	MaxExtractInputTokens  int            `yaml:"max_extract_input_tokens" json:"max_extract_input_tokens"`
	MinMMDescriptionTokens int            `yaml:"min_mm_description_tokens" json:"min_mm_description_tokens"`
	ChunkOptions           map[string]any `yaml:"chunk_options" json:"chunk_options,omitempty"`
}

// RetrievalConfig holds retrieval defaults.
type RetrievalConfig struct {
	DefaultMode   string  `yaml:"default_mode" json:"default_mode"`
	DefaultTopK   int     `yaml:"default_top_k" json:"default_top_k"`
	MaxTopK       int     `yaml:"max_top_k" json:"max_top_k"`
	VectorWeight  float64 `yaml:"vector_weight" json:"vector_weight"`
	KeywordWeight float64 `yaml:"keyword_weight" json:"keyword_weight"`
	TokenBudget   int     `yaml:"token_budget" json:"token_budget"`
	SummaryTopK   int     `yaml:"summary_top_k" json:"summary_top_k"`
}

// CompilationConfig tunes dataset-level knowledge compilation (community
// summaries and hierarchical summary tree).
type CompilationConfig struct {
	// TreeFanout is the target maximum number of child nodes merged into one
	// summary tree parent.
	TreeFanout int `yaml:"tree_fanout" json:"tree_fanout"`
	// MaxLevels caps summary tree depth / hierarchical community levels.
	MaxLevels int `yaml:"max_levels" json:"max_levels"`
}

// RerankConfig configures an optional HTTP cross-encoder reranker.
type RerankConfig struct {
	Enabled        bool   `yaml:"enabled" json:"enabled"`
	BaseURL        string `yaml:"base_url" json:"base_url"`
	Model          string `yaml:"model" json:"model"`
	APIKey         string `yaml:"api_key" json:"-"`
	APIKeyEnv      string `yaml:"api_key_env" json:"api_key_env"`
	TimeoutSeconds int    `yaml:"timeout_seconds" json:"timeout_seconds"`
	TopN           int    `yaml:"top_n" json:"top_n"`
}

// LLMConfig configures answer generation and extraction over an
// OpenAI-compatible chat completion endpoint.
type LLMConfig struct {
	Enabled        bool   `yaml:"enabled" json:"enabled"`
	BaseURL        string `yaml:"base_url" json:"base_url"`
	Model          string `yaml:"model" json:"model"`
	APIKey         string `yaml:"api_key" json:"-"`
	APIKeyEnv      string `yaml:"api_key_env" json:"api_key_env"`
	TimeoutSeconds int    `yaml:"timeout_seconds" json:"timeout_seconds"`
	SystemPrompt   string `yaml:"system_prompt" json:"-"`
	// CacheEnabled caches query answers and extraction/keyword LLM responses
	// in the KV store (llm_response_cache namespace).
	CacheEnabled bool `yaml:"cache_enabled" json:"cache_enabled"`
	// Roles optionally overrides the default model per LightRAG role. Empty
	// fields inherit from the top-level LLM config.
	Roles LLMRolesConfig `yaml:"roles" json:"roles"`
}

// LLMRolesConfig holds role-specific LLM overrides.
type LLMRolesConfig struct {
	Extract LLMRoleConfig `yaml:"extract" json:"extract"`
	Query   LLMRoleConfig `yaml:"query" json:"query"`
	Keyword LLMRoleConfig `yaml:"keyword" json:"keyword"`
	VLM     LLMRoleConfig `yaml:"vlm" json:"vlm"`
}

// LLMRoleConfig is one role-specific override.
type LLMRoleConfig struct {
	BaseURL        string `yaml:"base_url" json:"base_url"`
	Model          string `yaml:"model" json:"model"`
	APIKey         string `yaml:"api_key" json:"-"`
	APIKeyEnv      string `yaml:"api_key_env" json:"api_key_env"`
	TimeoutSeconds int    `yaml:"timeout_seconds" json:"timeout_seconds"`
	SystemPrompt   string `yaml:"system_prompt" json:"-"`
}

// IngestConfig configures parser output and original-upload locations.
type IngestConfig struct {
	OutputDir   string `yaml:"output_dir" json:"output_dir"`
	OriginalDir string `yaml:"original_dir" json:"original_dir"`
	Workers     int    `yaml:"workers" json:"workers"`
}

// DefaultConfig returns the built-in configuration. Local settings work
// without any external service: hashing embeddings, BM25/vector retrieval and
// in-memory storage.
func DefaultConfig() Config {
	return Config{
		Server: ServerConfig{
			Addr:        ":8080",
			CORSOrigins: []string{"http://localhost:3000", "http://127.0.0.1:3000"},
		},
		Storage: StorageConfig{
			Backend:        "memory",
			PostgresDSNEnv: "GORETRIEVE_POSTGRES_DSN",
			KVTable:        "goretrieve_kv",
			VectorTable:    "goretrieve_chunks_vdb",
		},
		Graph: GraphConfig{
			Enabled:           true,
			Backend:           "memory",
			URI:               "bolt://localhost:7687",
			URIEnv:            "NEO4J_URI",
			Username:          "neo4j",
			UsernameEnv:       "NEO4J_USERNAME",
			Password:          "goretrieve-dev-password",
			PasswordEnv:       "NEO4J_PASSWORD",
			Database:          "neo4j",
			Extraction:        "auto",
			MaxHops:           1,
			Weight:            0.3,
			EntityTopK:        8,
			MaxChunksPerDoc:   0,
			ExtractionWorkers: 8,
			MaxGleanings:      1,
			MergeSummary:      true,
		},
		Embedding: EmbeddingConfig{
			Provider:       "local",
			BaseURL:        "http://localhost:11434",
			Model:          "qwen3-embedding:0.6b",
			BatchSize:      64,
			TimeoutSeconds: 60,
			APIKeyEnv:      "EMBEDDING_API_KEY",
		},
		Chunking: ChunkingConfig{
			DefaultStrategy:        "R",
			ChunkTokenSize:         1200,
			ChunkOverlap:           100,
			EmbeddingBatchSize:     64,
			MaxExtractInputTokens:  20480,
			MinMMDescriptionTokens: 100,
		},
		Retrieval: RetrievalConfig{
			DefaultMode:   "auto",
			DefaultTopK:   8,
			MaxTopK:       50,
			VectorWeight:  0.6,
			KeywordWeight: 0.4,
			TokenBudget:   4000,
			SummaryTopK:   6,
		},
		Compilation: CompilationConfig{
			TreeFanout: 8,
			MaxLevels:  4,
		},
		Rerank: RerankConfig{
			TimeoutSeconds: 30,
			APIKeyEnv:      "RERANK_API_KEY",
		},
		LLM: LLMConfig{
			Enabled:        true,
			BaseURL:        "https://api.deepseek.com",
			Model:          "deepseek-chat",
			APIKeyEnv:      "DEEPSEEK_API_KEY",
			TimeoutSeconds: 120,
			CacheEnabled:   true,
		},
		Ingest: IngestConfig{
			OutputDir: "data/extracted",
			Workers:   1,
		},
	}
}

// Load reads the retrieval/server sections from path. When path is empty it
// uses rag.yaml if present, otherwise the built-in defaults.
func Load(path string) (Config, error) {
	cfg := DefaultConfig()
	if path == "" {
		if _, err := os.Stat("rag.yaml"); err == nil {
			path = "rag.yaml"
		}
	}
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return cfg, err
		}
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return cfg, err
		}
	}
	cfg.Normalize()
	return cfg, nil
}

// Normalize fills in defaults for zero values and uppercase strategies.
func (c *Config) Normalize() {
	d := DefaultConfig()
	if strings.TrimSpace(c.Server.Addr) == "" {
		c.Server.Addr = d.Server.Addr
	}
	if len(c.Server.CORSOrigins) == 0 {
		c.Server.CORSOrigins = d.Server.CORSOrigins
	}
	c.Storage.Backend = strings.ToLower(strings.TrimSpace(c.Storage.Backend))
	if c.Storage.Backend == "" {
		c.Storage.Backend = d.Storage.Backend
	}
	if strings.TrimSpace(c.Storage.PostgresDSNEnv) == "" {
		c.Storage.PostgresDSNEnv = d.Storage.PostgresDSNEnv
	}
	if strings.TrimSpace(c.Storage.KVTable) == "" {
		c.Storage.KVTable = d.Storage.KVTable
	}
	if strings.TrimSpace(c.Storage.VectorTable) == "" {
		c.Storage.VectorTable = d.Storage.VectorTable
	}

	c.Graph.Backend = strings.ToLower(strings.TrimSpace(c.Graph.Backend))
	if c.Graph.Backend == "" {
		c.Graph.Backend = d.Graph.Backend
	}
	if strings.TrimSpace(c.Graph.URI) == "" {
		c.Graph.URI = d.Graph.URI
	}
	if strings.TrimSpace(c.Graph.URIEnv) == "" {
		c.Graph.URIEnv = d.Graph.URIEnv
	}
	if strings.TrimSpace(c.Graph.Username) == "" {
		c.Graph.Username = d.Graph.Username
	}
	if strings.TrimSpace(c.Graph.UsernameEnv) == "" {
		c.Graph.UsernameEnv = d.Graph.UsernameEnv
	}
	if strings.TrimSpace(c.Graph.PasswordEnv) == "" {
		c.Graph.PasswordEnv = d.Graph.PasswordEnv
	}
	if strings.TrimSpace(c.Graph.Database) == "" {
		c.Graph.Database = d.Graph.Database
	}
	c.Graph.Extraction = strings.ToLower(strings.TrimSpace(c.Graph.Extraction))
	switch c.Graph.Extraction {
	case "", "auto":
		c.Graph.Extraction = d.Graph.Extraction
	case "llm", "heuristic", "off", "none", "disabled":
	default:
		c.Graph.Extraction = d.Graph.Extraction
	}
	if c.Graph.MaxHops <= 0 {
		c.Graph.MaxHops = d.Graph.MaxHops
	}
	if c.Graph.Weight < 0 {
		c.Graph.Weight = d.Graph.Weight
	}
	if c.Graph.EntityTopK <= 0 {
		c.Graph.EntityTopK = d.Graph.EntityTopK
	}
	if c.Graph.MaxChunksPerDoc < 0 {
		c.Graph.MaxChunksPerDoc = 0
	}
	if c.Graph.MaxGleanings < 0 {
		c.Graph.MaxGleanings = 0
	}
	if c.Graph.ExtractionWorkers <= 0 {
		c.Graph.ExtractionWorkers = d.Graph.ExtractionWorkers
	}

	c.Embedding.Provider = strings.ToLower(strings.TrimSpace(c.Embedding.Provider))
	if c.Embedding.Provider == "" {
		c.Embedding.Provider = d.Embedding.Provider
	}
	if c.Embedding.Provider == "openai-compatible" {
		c.Embedding.Provider = "openai"
	}
	if strings.TrimSpace(c.Embedding.APIKeyEnv) == "" {
		c.Embedding.APIKeyEnv = d.Embedding.APIKeyEnv
	}
	if c.Embedding.BatchSize <= 0 {
		c.Embedding.BatchSize = d.Embedding.BatchSize
	}
	if c.Embedding.TimeoutSeconds <= 0 {
		c.Embedding.TimeoutSeconds = d.Embedding.TimeoutSeconds
	}
	if c.Embedding.Dimension <= 0 {
		switch c.Embedding.Provider {
		case "local":
			c.Embedding.Dimension = 512
		case "fake":
			c.Embedding.Dimension = 64
		case "ollama", "openai":
			c.Embedding.Dimension = 1024
		default:
			c.Embedding.Dimension = 512
		}
	}

	c.Chunking.DefaultStrategy = strings.ToUpper(strings.TrimSpace(c.Chunking.DefaultStrategy))
	switch c.Chunking.DefaultStrategy {
	case "F", "R", "V", "P", "C":
	default:
		c.Chunking.DefaultStrategy = "R"
	}
	if c.Chunking.ChunkTokenSize <= 0 {
		c.Chunking.ChunkTokenSize = d.Chunking.ChunkTokenSize
	}
	if c.Chunking.ChunkOverlap < 0 {
		c.Chunking.ChunkOverlap = 0
	}
	if c.Chunking.EmbeddingBatchSize <= 0 {
		c.Chunking.EmbeddingBatchSize = d.Chunking.EmbeddingBatchSize
	}
	if c.Chunking.MaxExtractInputTokens <= 0 {
		c.Chunking.MaxExtractInputTokens = d.Chunking.MaxExtractInputTokens
	}
	if c.Chunking.MinMMDescriptionTokens <= 0 {
		c.Chunking.MinMMDescriptionTokens = d.Chunking.MinMMDescriptionTokens
	}

	c.Retrieval.DefaultMode = strings.ToLower(strings.TrimSpace(c.Retrieval.DefaultMode))
	if c.Retrieval.DefaultMode == "naive" {
		c.Retrieval.DefaultMode = "keyword"
	}
	switch c.Retrieval.DefaultMode {
	case "auto", "keyword", "vector", "hybrid", "graph", "global":
	default:
		c.Retrieval.DefaultMode = d.Retrieval.DefaultMode
	}
	if c.Retrieval.DefaultTopK <= 0 {
		c.Retrieval.DefaultTopK = d.Retrieval.DefaultTopK
	}
	if c.Retrieval.MaxTopK <= 0 {
		c.Retrieval.MaxTopK = d.Retrieval.MaxTopK
	}
	if c.Retrieval.MaxTopK < c.Retrieval.DefaultTopK {
		c.Retrieval.MaxTopK = c.Retrieval.DefaultTopK
	}
	if c.Retrieval.VectorWeight < 0 {
		c.Retrieval.VectorWeight = 0
	}
	if c.Retrieval.KeywordWeight < 0 {
		c.Retrieval.KeywordWeight = 0
	}
	if c.Retrieval.VectorWeight == 0 && c.Retrieval.KeywordWeight == 0 {
		c.Retrieval.VectorWeight = d.Retrieval.VectorWeight
		c.Retrieval.KeywordWeight = d.Retrieval.KeywordWeight
	}
	if c.Retrieval.TokenBudget <= 0 {
		c.Retrieval.TokenBudget = d.Retrieval.TokenBudget
	}
	if c.Retrieval.SummaryTopK <= 0 {
		c.Retrieval.SummaryTopK = d.Retrieval.SummaryTopK
	}
	if c.Compilation.TreeFanout <= 0 {
		c.Compilation.TreeFanout = d.Compilation.TreeFanout
	}
	if c.Compilation.MaxLevels <= 0 {
		c.Compilation.MaxLevels = d.Compilation.MaxLevels
	}

	if strings.TrimSpace(c.LLM.BaseURL) == "" {
		c.LLM.BaseURL = d.LLM.BaseURL
	}
	if strings.TrimSpace(c.LLM.Model) == "" {
		c.LLM.Model = d.LLM.Model
	}
	if strings.TrimSpace(c.LLM.APIKeyEnv) == "" {
		c.LLM.APIKeyEnv = d.LLM.APIKeyEnv
	}
	if c.LLM.TimeoutSeconds <= 0 {
		c.LLM.TimeoutSeconds = d.LLM.TimeoutSeconds
	}
	if strings.TrimSpace(c.Rerank.APIKeyEnv) == "" {
		c.Rerank.APIKeyEnv = d.Rerank.APIKeyEnv
	}
	if c.Rerank.TimeoutSeconds <= 0 {
		c.Rerank.TimeoutSeconds = d.Rerank.TimeoutSeconds
	}

	if strings.TrimSpace(c.Ingest.OutputDir) == "" {
		c.Ingest.OutputDir = d.Ingest.OutputDir
	}
	if strings.TrimSpace(c.Ingest.OriginalDir) == "" {
		// Default to a sibling of the extracted-output directory: data/extracted
		// -> data/originals, keeping test/temp output directories isolated.
		c.Ingest.OriginalDir = filepath.Join(filepath.Dir(filepath.Clean(c.Ingest.OutputDir)), "originals")
	}
	if c.Ingest.Workers < 1 {
		c.Ingest.Workers = 1
	}
}

// ApplyEnv applies environment overrides for deployment convenience. Callers
// should invoke it after Load and before overriding fields with CLI flags.
func (c *Config) ApplyEnv() {
	if v := strings.TrimSpace(os.Getenv("GORETRIEVE_ADDR")); v != "" {
		c.Server.Addr = v
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("GORETRIEVE_STORAGE"))); v != "" {
		c.Storage.Backend = v
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("GORETRIEVE_GRAPH_BACKEND"))); v != "" {
		c.Graph.Backend = v
	}
}

func (c Config) toLLMConfig() llm.Config {
	return llm.Config{
		Enabled:        c.LLM.Enabled,
		BaseURL:        c.LLM.BaseURL,
		Model:          c.LLM.Model,
		APIKey:         c.LLM.APIKey,
		APIKeyEnv:      c.LLM.APIKeyEnv,
		TimeoutSeconds: c.LLM.TimeoutSeconds,
		SystemPrompt:   c.LLM.SystemPrompt,
	}
}

// toLLMConfigForRole resolves the effective LLM config for one role
// (query, extract, keyword or vlm), falling back to the top-level llm config
// for any unset role fields.
func (c Config) toLLMConfigForRole(role string) llm.Config {
	base := c.toLLMConfig()
	var override LLMRoleConfig
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "extract":
		override = c.LLM.Roles.Extract
	case "query":
		override = c.LLM.Roles.Query
	case "keyword":
		override = c.LLM.Roles.Keyword
	case "vlm":
		override = c.LLM.Roles.VLM
	default:
		return base
	}
	if strings.TrimSpace(override.BaseURL) != "" {
		base.BaseURL = override.BaseURL
	}
	if strings.TrimSpace(override.Model) != "" {
		base.Model = override.Model
	}
	if strings.TrimSpace(override.APIKey) != "" {
		base.APIKey = override.APIKey
	}
	if strings.TrimSpace(override.APIKeyEnv) != "" {
		base.APIKeyEnv = override.APIKeyEnv
	}
	if override.TimeoutSeconds > 0 {
		base.TimeoutSeconds = override.TimeoutSeconds
	}
	if strings.TrimSpace(override.SystemPrompt) != "" {
		base.SystemPrompt = override.SystemPrompt
	}
	return base
}
