package chunking

import "context"

// Logical KV namespaces. Database adapters map these namespaces to tables,
// prefixes or collections.
const (
	NSFullDocs   = "full_docs"
	NSDocStatus  = "doc_status"
	NSTextChunks = "text_chunks"

	NSChunksVDB = "chunks_vdb"
	// Namespaces used by the downstream extraction/merge and retrieval phases.
	NSLLMCache       = "llm_response_cache"
	NSFullEntities   = "full_entities"
	NSFullRelations  = "full_relations"
	NSEntityChunks   = "entity_chunks"
	NSRelationChunks = "relation_chunks"
	NSEntitiesVDB    = "entities_vdb"
	NSRelationsVDB   = "relationships_vdb"

	// Knowledge compilation artifacts (dataset-level community summaries and
	// hierarchical summary tree).
	NSCommunitySummaries = "community_summaries"
	NSSummaryTree        = "summary_tree"
	NSCompilationMeta    = "knowledge_compilation_meta"
	NSSummariesVDB       = "knowledge_summaries_vdb"
)

// KVStore is the common interface for exact key/value records. Values are
// JSON-encoded domain records; backend drivers do not need to know Go types.
type KVStore interface {
	Get(ctx context.Context, ns, key string) ([]byte, bool, error)
	GetMany(ctx context.Context, ns string, keys []string) (map[string][]byte, error)
	Upsert(ctx context.Context, ns string, items map[string][]byte) error
	Delete(ctx context.Context, ns string, keys []string) error
	List(ctx context.Context, ns, prefix string) (map[string][]byte, error)
	Flush(ctx context.Context, ns string) error
	Drop(ctx context.Context, ns string) error
}

// VectorRecord is one vector stored in a vector store together with the
// payload needed for retrieval and provenance.
type VectorRecord struct {
	ID       string         `json:"id"`
	Vector   []float32      `json:"vector"`
	Content  string         `json:"content"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// VectorHit is one similarity-search result.
type VectorHit struct {
	ID       string         `json:"id"`
	Score    float64        `json:"score"`
	Content  string         `json:"content"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// VectorFilter matches records whose Metadata values equal the filter values
// for every supplied key.
type VectorFilter map[string]any

// VectorStore is the common interface for vector storage/search. Embeddings
// are produced by Embedder outside the store so swapping backends does not
// change embedding behavior.
type VectorStore interface {
	Upsert(ctx context.Context, ns string, records []VectorRecord) error
	Query(ctx context.Context, ns string, vector []float32, topK int, filter VectorFilter) ([]VectorHit, error)
	Delete(ctx context.Context, ns string, ids []string) error
	Flush(ctx context.Context, ns string) error
	Drop(ctx context.Context, ns string) error
}

// Embedder is the common interface for embedding providers (local Ollama /
// llama.cpp or hosted OpenAI-compatible endpoints).
type Embedder interface {
	ModelID() string
	Dimension() int
	MaxTokens() int
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// Tokenizer enables LLM-style token counting/splitting. Production should
// inject a tiktoken-compatible implementation; RuneTokenizer is provided as
// an approximate default that operates on runes.
type Tokenizer interface {
	Encode(text string) []int
	Decode(tokens []int) string
}

// tokenCount returns the number of tokens in text.
func tokenCount(tok Tokenizer, text string) int {
	if text == "" {
		return 0
	}
	return len(tok.Encode(text))
}

// tokenTail returns the last n tokens of text decoded back to a string.
func tokenTail(tok Tokenizer, text string, n int) string {
	if n <= 0 || text == "" {
		return ""
	}
	ids := tok.Encode(text)
	if len(ids) <= n {
		return text
	}
	return tok.Decode(ids[len(ids)-n:])
}

// bytesGetter is a small helper used by pipeline/full_docs loading.
func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}
