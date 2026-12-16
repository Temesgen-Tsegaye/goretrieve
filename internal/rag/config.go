// Package rag wires the parser, chunking pipeline, storage adapters and
// embedding provider into the document service used by the HTTP API.
package rag

import (
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config is the chunking/server portion of rag.yaml. The parser sections in
// the same file are loaded separately by parser.Load; unknown keys are ignored
// here.
type Config struct {
	Server    ServerConfig    `yaml:"server" json:"server"`
	Storage   StorageConfig   `yaml:"storage" json:"storage"`
	Embedding EmbeddingConfig `yaml:"embedding" json:"embedding"`
	Chunking  ChunkingConfig  `yaml:"chunking" json:"chunking"`
	Ingest    IngestConfig    `yaml:"ingest" json:"ingest"`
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

// IngestConfig configures parser output locations.
type IngestConfig struct {
	OutputDir string `yaml:"output_dir" json:"output_dir"`
	Workers   int    `yaml:"workers" json:"workers"`
}

// DefaultConfig returns the built-in configuration. Local settings work
// without any external service: hashing embeddings and in-memory storage.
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
		Ingest: IngestConfig{
			OutputDir: "data/extracted",
			Workers:   1,
		},
	}
}

// Load reads the chunking/server sections from path. When path is empty it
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

	if strings.TrimSpace(c.Ingest.OutputDir) == "" {
		c.Ingest.OutputDir = d.Ingest.OutputDir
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
}
