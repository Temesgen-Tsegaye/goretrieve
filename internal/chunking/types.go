// Package chunking implements the post-extraction chunking phase of the
// retrieval pipeline.
//
// It is deliberately isolated from the parser engines and from concrete
// databases: storage is accessed through the KVStore and VectorStore
// interfaces, embeddings through Embedder, and tokenization through
// Tokenizer. Backends can therefore be mixed freely (for example Postgres
// for KV, pgvector or Qdrant for vectors, and an embedded store for tests).
package chunking

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Parse formats stored in full_docs.
const (
	ParseFormatRaw      = "raw"
	ParseFormatLightRAG = "lightrag"
)

// Chunking strategy names recorded in doc_status metadata.
const (
	ChunkMethodFixed              = "fixed_token"
	ChunkMethodRecursive          = "recursive_character"
	ChunkMethodSemanticVector     = "semantic_vector"
	ChunkMethodParagraphSemantic  = "paragraph_semantic"
	ChunkMethodCustom             = "custom_chunking_func"
	ChunkMethodCustomFallback     = "custom_chunking_func_fallback"
	ChunkMethodLegacyChunkingFunc = "legacy_chunking_func"
)

// Default token/window settings aligned with LightRAG defaults.
const (
	DefaultChunkTokenSize          = 1200
	DefaultChunkOverlapTokenSize   = 100
	DefaultParagraphChunkTokenSize = 2000
	DefaultMaxExtractInputTokens   = 20480
	DefaultMMDescriptionMinTokens  = 100
	DefaultEmbeddingBatchSize      = 64
)

// SidecarItem identifies a source object in a sidecar file.
type SidecarItem struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// SidecarRef links a chunk back to one or more sidecar items. Type is
// "block" for text chunks and "drawing"/"table"/"equation" for multimodal
// chunks.
type SidecarRef struct {
	Type string        `json:"type"`
	ID   string        `json:"id"`
	Refs []SidecarItem `json:"refs"`
}

// HeadingRef is the heading breadcrumb attached to a chunk.
type HeadingRef struct {
	Level          int      `json:"level"`
	Heading        string   `json:"heading"`
	ParentHeadings []string `json:"parent_headings,omitempty"`
}

// Chunk is one unit stored in text_chunks (KV) and chunks_vdb (vector).
type Chunk struct {
	ChunkID         string      `json:"chunk_id,omitempty"`
	Tokens          int         `json:"tokens"`
	Content         string      `json:"content"`
	FullDocID       string      `json:"full_doc_id"`
	ChunkOrderIndex int         `json:"chunk_order_index"`
	FilePath        string      `json:"file_path"`
	Sidecar         *SidecarRef `json:"sidecar,omitempty"`
	Heading         *HeadingRef `json:"heading,omitempty"`
	LLMCacheList    []string    `json:"llm_cache_list,omitempty"`
}

// Clone returns a deep copy of the chunk.
func (c Chunk) Clone() Chunk {
	out := c
	if c.Sidecar != nil {
		sc := *c.Sidecar
		if c.Sidecar.Refs != nil {
			sc.Refs = append([]SidecarItem(nil), c.Sidecar.Refs...)
		}
		out.Sidecar = &sc
	}
	if c.Heading != nil {
		h := *c.Heading
		if c.Heading.ParentHeadings != nil {
			h.ParentHeadings = append([]string(nil), c.Heading.ParentHeadings...)
		}
		out.Heading = &h
	}
	if c.LLMCacheList != nil {
		out.LLMCacheList = append([]string(nil), c.LLMCacheList...)
	}
	return out
}

// Block is a content line from a LightRAG-compatible blocks.jsonl sidecar.
type Block struct {
	Type           string           `json:"type"`
	BlockID        string           `json:"blockid"`
	Format         string           `json:"format"`
	Content        string           `json:"content"`
	Heading        string           `json:"heading"`
	ParentHeadings []string         `json:"parent_headings"`
	Level          int              `json:"level"`
	SessionType    string           `json:"session_type"`
	TableSlice     string           `json:"table_slice"`
	Positions      []map[string]any `json:"positions,omitempty"`
}

// FullDoc is the full_docs record consumed by the chunking phase. It mirrors
// the LightRAG logical fields needed after extraction.
type FullDoc struct {
	DocID                string         `json:"doc_id"`
	ProjectID            string         `json:"project_id,omitempty"`
	FilePath             string         `json:"file_path"`
	CanonicalBasename    string         `json:"canonical_basename,omitempty"`
	SourcePath           string         `json:"source_path,omitempty"`
	ParseFormat          string         `json:"parse_format"`
	Content              string         `json:"content,omitempty"`
	LightRAGDocumentPath string         `json:"lightrag_document_path,omitempty"`
	ContentHash          string         `json:"content_hash,omitempty"`
	ParseEngine          string         `json:"parse_engine,omitempty"`
	ProcessOptions       string         `json:"process_options,omitempty"`
	ChunkOptions         map[string]any `json:"chunk_options,omitempty"`
}

// DocumentInput is accepted by Pipeline.ProcessDocument for direct callers
// (CLI/tests). Stored documents can be processed with ProcessStoredDocument.
type DocumentInput struct {
	DocID             string         `json:"doc_id"`
	ProjectID         string         `json:"project_id,omitempty"`
	FilePath          string         `json:"file_path"`
	CanonicalBasename string         `json:"canonical_basename,omitempty"`
	SourcePath        string         `json:"source_path,omitempty"`
	ParseFormat       string         `json:"parse_format"`
	Content           string         `json:"content,omitempty"`
	BlocksPath        string         `json:"blocks_path,omitempty"`
	ContentHash       string         `json:"content_hash,omitempty"`
	ParseEngine       string         `json:"parse_engine,omitempty"`
	ProcessOptions    string         `json:"process_options,omitempty"`
	ChunkOptions      map[string]any `json:"chunk_options,omitempty"`
}

// DocStatus is the document pipeline status.
type DocStatus string

const (
	StatusPending    DocStatus = "pending"
	StatusParsing    DocStatus = "parsing"
	StatusAnalyzing  DocStatus = "analyzing"
	StatusProcessing DocStatus = "processing"
	StatusProcessed  DocStatus = "processed"
	StatusFailed     DocStatus = "failed"
)

// DocStatusRecord is the doc_status KV record.
type DocStatusRecord struct {
	TrackID        string         `json:"track_id,omitempty"`
	Status         DocStatus      `json:"status"`
	FilePath       string         `json:"file_path"`
	ContentSummary string         `json:"content_summary,omitempty"`
	ContentLength  int            `json:"content_length,omitempty"`
	ChunksCount    int            `json:"chunks_count,omitempty"`
	ChunksList     []string       `json:"chunks_list,omitempty"`
	ErrorMsg       string         `json:"error_msg,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
}

// ProcessResult is returned after a document reaches PROCESSED. The doc_status
// record itself stays database-level and is not returned to callers.
type ProcessResult struct {
	DocID             string           `json:"doc_id"`
	Chunks            map[string]Chunk `json:"chunks"`
	ChunkMethod       string           `json:"chunk_method"`
	ChunkOpts         string           `json:"chunk_opts,omitempty"`
	MMChunks          int              `json:"mm_chunks,omitempty"`
	HardFallbackSplit string           `json:"hard_fallback_split,omitempty"`
}

// AnalyzeResult is the llm_analyze_result object written into sidecar items
// by the multimodal analysis stage.
type AnalyzeResult struct {
	Status      string `json:"status"`
	Message     string `json:"message,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Type        string `json:"type,omitempty"`
	Equation    string `json:"equation,omitempty"`
}

// MultimodalAnalyzeInput describes one sidecar modality item to analyze with
// a VLM (images) or LLM (tables/equations).
type MultimodalAnalyzeInput struct {
	DocID     string   `json:"doc_id"`
	FilePath  string   `json:"file_path"`
	Kind      string   `json:"kind"` // drawing | table | equation
	ID        string   `json:"id"`
	Content   string   `json:"content,omitempty"`
	Caption   string   `json:"caption,omitempty"`
	Headings  []string `json:"headings,omitempty"`
	ImagePath string   `json:"image_path,omitempty"`
	MimeType  string   `json:"mime_type,omitempty"`
}

// MultimodalAnalyzer populates llm_analyze_result for sidecar modality items
// before chunking so BuildMMChunks can materialize them as chunks.
type MultimodalAnalyzer interface {
	Analyze(ctx context.Context, in MultimodalAnalyzeInput) (*AnalyzeResult, error)
}

// BlocksSidecarCorruptError reports a malformed sidecar file. Callers must
// fail the document rather than silently dropping rows.
type BlocksSidecarCorruptError struct {
	Path string
	Line int
	Err  error
}

func (e *BlocksSidecarCorruptError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("chunking: corrupt blocks sidecar %s line %d: %v", e.Path, e.Line, e.Err)
	}
	return fmt.Sprintf("chunking: corrupt blocks sidecar %s: %v", e.Path, e.Err)
}

func (e *BlocksSidecarCorruptError) Unwrap() error { return e.Err }

// ChunkBlockMatchError reports that a chunk could not be mapped back to a
// source block during sidecar backfill.
type ChunkBlockMatchError struct {
	ChunkOrderIndex int
	Preview         string
}

func (e *ChunkBlockMatchError) Error() string {
	return fmt.Sprintf("chunking: chunk %d (%q) could not be matched to a source block", e.ChunkOrderIndex, e.Preview)
}

// MultimodalAnalysisError reports a failed multimodal sidecar item or a
// multimodal chunk that cannot be built.
type MultimodalAnalysisError struct {
	Message string
}

func (e *MultimodalAnalysisError) Error() string {
	return fmt.Sprintf("chunking: multimodal analysis: %s", e.Message)
}

var (
	// ErrMissingEmbedder is returned when an operation that needs vectors is
	// used without an Embedder.
	ErrMissingEmbedder = errors.New("chunking: embedder is not configured")
	// ErrChunkOptions indicates invalid chunk options.
	ErrChunkOptions = errors.New("chunking: invalid chunk options")
)

// Now is overridable by tests; defaults to time.Now.
var Now = time.Now
