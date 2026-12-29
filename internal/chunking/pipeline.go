package chunking

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// PipelineConfig wires the storage/embedding interfaces used by the chunking
// phase. Database adapters and embedding providers live outside this package.
type PipelineConfig struct {
	KV        KVStore
	Vector    VectorStore
	Embedder  Embedder
	Tokenizer Tokenizer
	Chunker   *Chunker

	// Graph enables GraphRAG indexing. When both Graph and GraphExtractor are
	// set, every processed document is extracted into entities/relations,
	// stored in the graph database and indexed in entities_vdb/relationships_vdb.
	Graph           GraphStore
	GraphExtractor  GraphExtractor
	GraphSummarizer GraphSummarizer
	// MultimodalAnalyzer populates llm_analyze_result for sidecar modality
	// items when process_options request i/t/e analysis.
	MultimodalAnalyzer MultimodalAnalyzer

	EmbeddingTokenLimit    int
	EmbeddingChunkOverlap  int
	MaxExtractInputTokens  int
	MinMMDescriptionTokens int
	EmbeddingBatchSize     int
}

// Pipeline orchestrates the chunking phase for documents: chunking (including
// multimodal chunks and sidecar backfill), embedding, persistence of
// text_chunks/chunks_vdb, and doc_status transitions.
type Pipeline struct {
	cfg     PipelineConfig
	chunker *Chunker
}

// NewPipeline validates config and returns a chunking pipeline.
func NewPipeline(cfg PipelineConfig) (*Pipeline, error) {
	if cfg.KV == nil {
		return nil, errors.New("chunking: KVStore is required")
	}
	if cfg.Vector == nil {
		return nil, errors.New("chunking: VectorStore is required")
	}
	if cfg.Embedder == nil {
		return nil, errors.New("chunking: Embedder is required")
	}
	if cfg.Tokenizer == nil {
		cfg.Tokenizer = RuneTokenizer{}
	}
	if cfg.EmbeddingBatchSize <= 0 {
		cfg.EmbeddingBatchSize = DefaultEmbeddingBatchSize
	}
	chunker := cfg.Chunker
	if chunker == nil {
		chunker = &Chunker{
			Tokenizer:              cfg.Tokenizer,
			Embedder:               cfg.Embedder,
			MaxExtractInputTokens:  cfg.MaxExtractInputTokens,
			MinMMDescriptionTokens: cfg.MinMMDescriptionTokens,
		}
	} else {
		if chunker.Tokenizer == nil {
			chunker.Tokenizer = cfg.Tokenizer
		}
		if chunker.Embedder == nil {
			chunker.Embedder = cfg.Embedder
		}
		if chunker.MaxExtractInputTokens == 0 {
			chunker.MaxExtractInputTokens = cfg.MaxExtractInputTokens
		}
		if chunker.MinMMDescriptionTokens == 0 {
			chunker.MinMMDescriptionTokens = cfg.MinMMDescriptionTokens
		}
	}
	return &Pipeline{cfg: cfg, chunker: chunker}, nil
}

// ProcessDocument stores the document in full_docs and runs the chunking
// phase.
func (p *Pipeline) ProcessDocument(ctx context.Context, in DocumentInput) (*ProcessResult, error) {
	if strings.TrimSpace(in.DocID) == "" {
		return nil, errors.New("chunking: document id is required")
	}
	parseFormat := in.ParseFormat
	if parseFormat == "" {
		if in.BlocksPath != "" {
			parseFormat = ParseFormatLightRAG
		} else {
			parseFormat = ParseFormatRaw
		}
	}
	doc := FullDoc{
		DocID:                in.DocID,
		ProjectID:            in.ProjectID,
		FilePath:             in.FilePath,
		CanonicalBasename:    in.CanonicalBasename,
		SourcePath:           in.SourcePath,
		ParseFormat:          parseFormat,
		Content:              in.Content,
		LightRAGDocumentPath: in.BlocksPath,
		ContentHash:          in.ContentHash,
		ParseEngine:          in.ParseEngine,
		ProcessOptions:       in.ProcessOptions,
		ChunkOptions:         cloneMap(in.ChunkOptions),
	}
	if doc.ContentHash == "" && doc.Content != "" {
		doc.ContentHash = md5Hex(doc.Content)
	}
	if err := p.putFullDoc(ctx, doc); err != nil {
		return nil, err
	}
	return p.process(ctx, doc)
}

// ProcessStoredDocument runs the chunking phase for a document already stored
// in full_docs.
func (p *Pipeline) ProcessStoredDocument(ctx context.Context, docID string) (*ProcessResult, error) {
	data, ok, err := p.cfg.KV.Get(ctx, NSFullDocs, docID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("chunking: full_docs record not found for %q", docID)
	}
	var doc FullDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("chunking: decode full_docs %q: %w", docID, err)
	}
	if doc.DocID == "" {
		doc.DocID = docID
	}
	return p.process(ctx, doc)
}

func (p *Pipeline) putFullDoc(ctx context.Context, doc FullDoc) error {
	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if err := p.cfg.KV.Upsert(ctx, NSFullDocs, map[string][]byte{doc.DocID: data}); err != nil {
		return err
	}
	return p.cfg.KV.Flush(ctx, NSFullDocs)
}

func (p *Pipeline) process(ctx context.Context, doc FullDoc) (result *ProcessResult, retErr error) {
	now := Now()
	startTS := now.Unix()

	var priorStatus DocStatusRecord
	statusFound := false
	if data, ok, err := p.cfg.KV.Get(ctx, NSDocStatus, doc.DocID); err != nil {
		return nil, err
	} else if ok {
		if err := json.Unmarshal(data, &priorStatus); err == nil {
			statusFound = true
		}
	}

	var loadedSidecar *Sidecar
	var err error
	if strings.TrimSpace(doc.LightRAGDocumentPath) != "" {
		loadedSidecar, err = ReadSidecar(doc.LightRAGDocumentPath)
		if err != nil {
			return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "chunking", err)
		}
	}
	if err := p.analyzeMultimodal(ctx, doc, loadedSidecar); err != nil {
		return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "analysis", err)
	}

	// Resume/retry guard: remove previously written chunks and vectors before
	// rebuilding.
	if statusFound && len(priorStatus.ChunksList) > 0 {
		if err := p.purgeChunks(ctx, priorStatus.ChunksList); err != nil {
			return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "purge", err)
		}
		if err := p.RemoveGraphSources(ctx, doc.ProjectID, priorStatus.ChunksList); err != nil {
			return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "graph", err)
		}
		priorStatus.ChunksList = nil
		priorStatus.ChunksCount = 0
	}

	content := doc.Content
	if content == "" && loadedSidecar != nil {
		content = loadedSidecar.MergedContent()
	}

	chunkOut, err := p.chunker.Chunk(ctx, ChunkInput{
		DocID:                 doc.DocID,
		FilePath:              doc.FilePath,
		Content:               content,
		BlocksPath:            doc.LightRAGDocumentPath,
		ParseFormat:           doc.ParseFormat,
		ParseEngine:           doc.ParseEngine,
		ProcessOptions:        doc.ProcessOptions,
		ChunkOptions:          doc.ChunkOptions,
		Sidecar:               loadedSidecar,
		EmbeddingTokenLimit:   p.cfg.EmbeddingTokenLimit,
		EmbeddingChunkOverlap: p.cfg.EmbeddingChunkOverlap,
	})
	if err != nil {
		return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "chunking", err)
	}

	chunkMap := BuildChunkMap(chunkOut.Ordered, doc.DocID, doc.FilePath, p.cfg.Tokenizer)
	keys := sortedChunkKeys(chunkMap)

	procOpts, optErr := ParseProcessOptions(doc.ProcessOptions)
	if optErr != nil {
		return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "chunking", optErr)
	}
	if p.cfg.Graph != nil && p.cfg.GraphExtractor != nil && !procOpts.SkipKG {
		if err := p.indexGraph(ctx, doc, chunkMap); err != nil {
			return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "graph", err)
		}
	}

	// Compute embeddings in deterministic chunk order.
	texts := make([]string, 0, len(keys))
	for _, k := range keys {
		texts = append(texts, chunkMap[k].Content)
	}
	vectors, err := p.embedChunks(ctx, texts)
	if err != nil {
		return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "embedding", err)
	}
	if len(vectors) != len(keys) {
		err := fmt.Errorf("chunking: embedder returned %d vectors for %d chunks", len(vectors), len(keys))
		return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "embedding", err)
	}
	dim := p.cfg.Embedder.Dimension()
	records := make([]VectorRecord, 0, len(keys))
	for i, key := range keys {
		if dim > 0 && len(vectors[i]) != dim {
			err := fmt.Errorf("chunking: embedding dimension mismatch for %s: got %d want %d", key, len(vectors[i]), dim)
			return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "embedding", err)
		}
		ch := chunkMap[key]
		records = append(records, VectorRecord{
			ID:      key,
			Vector:  vectors[i],
			Content: ch.Content,
			Metadata: map[string]any{
				"full_doc_id":       doc.DocID,
				"file_path":         doc.FilePath,
				"chunk_order_index": ch.ChunkOrderIndex,
				"tokens":            ch.Tokens,
			},
		})
	}

	metadata := map[string]any{
		"parse_format":       doc.ParseFormat,
		"parse_engine":       doc.ParseEngine,
		"chunk_method":       chunkOut.ChunkMethod,
		"chunk_opts":         chunkOut.ChunkOpts,
		"process_start_time": startTS,
	}
	if chunkOut.MMChunks > 0 {
		metadata["mm_chunks"] = chunkOut.MMChunks
	}
	if chunkOut.HardFallbackSplit != "" {
		metadata["hard_fallback_split"] = chunkOut.HardFallbackSplit
	}

	status := DocStatusRecord{
		TrackID:        doc.DocID,
		Status:         StatusProcessing,
		FilePath:       doc.FilePath,
		ContentSummary: contentSummary(content),
		ContentLength:  utf8.RuneCountInString(content),
		ChunksCount:    len(chunkMap),
		ChunksList:     keys,
		Metadata:       metadata,
	}
	statusBytes, err := json.Marshal(status)
	if err != nil {
		return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "chunking", err)
	}
	chunkBytes := make(map[string][]byte, len(chunkMap))
	for k, ch := range chunkMap {
		b, merr := json.Marshal(ch)
		if merr != nil {
			return nil, p.failStatus(ctx, doc, priorStatus, statusFound, startTS, "chunking", merr)
		}
		chunkBytes[k] = b
	}

	// Stage 1: persist doc_status PROCESSING, text_chunks and chunks_vdb
	// concurrently.
	err = runParallel(
		func() error {
			return p.cfg.KV.Upsert(ctx, NSDocStatus, map[string][]byte{doc.DocID: statusBytes})
		},
		func() error {
			return p.cfg.KV.Upsert(ctx, NSTextChunks, chunkBytes)
		},
		func() error {
			if len(records) == 0 {
				return nil
			}
			return p.cfg.Vector.Upsert(ctx, NSChunksVDB, records)
		},
	)
	if err != nil {
		return nil, p.failStatus(ctx, doc, status, true, startTS, "write", err)
	}

	if err := p.flushChunkStores(ctx); err != nil {
		return nil, p.failStatus(ctx, doc, status, true, startTS, "flush", err)
	}

	endTS := Now().Unix()
	status.Status = StatusProcessed
	status.ErrorMsg = ""
	if status.Metadata == nil {
		status.Metadata = map[string]any{}
	}
	status.Metadata["process_end_time"] = endTS
	if _, ok := status.Metadata["parse_engine"]; ok && status.Metadata["parse_engine"] == "" {
		delete(status.Metadata, "parse_engine")
	}
	finalBytes, err := json.Marshal(status)
	if err != nil {
		return nil, err
	}
	if err := p.cfg.KV.Upsert(ctx, NSDocStatus, map[string][]byte{doc.DocID: finalBytes}); err != nil {
		return nil, p.failStatus(ctx, doc, status, true, startTS, "status", err)
	}
	if err := p.cfg.KV.Flush(ctx, NSDocStatus); err != nil {
		return nil, p.failStatus(ctx, doc, status, true, startTS, "flush", err)
	}
	return &ProcessResult{
		DocID:             doc.DocID,
		Chunks:            chunkMap,
		ChunkMethod:       chunkOut.ChunkMethod,
		ChunkOpts:         chunkOut.ChunkOpts,
		MMChunks:          chunkOut.MMChunks,
		HardFallbackSplit: chunkOut.HardFallbackSplit,
	}, nil
}

func (p *Pipeline) embedChunks(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	batch := p.cfg.EmbeddingBatchSize
	if batch <= 0 {
		batch = DefaultEmbeddingBatchSize
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += batch {
		end := start + batch
		if end > len(texts) {
			end = len(texts)
		}
		part, err := p.cfg.Embedder.Embed(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	return out, nil
}

func (p *Pipeline) flushChunkStores(ctx context.Context) error {
	return runParallel(
		func() error { return p.cfg.KV.Flush(ctx, NSDocStatus) },
		func() error { return p.cfg.KV.Flush(ctx, NSTextChunks) },
		func() error { return p.cfg.Vector.Flush(ctx, NSChunksVDB) },
	)
}

func (p *Pipeline) purgeChunks(ctx context.Context, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	return runParallel(
		func() error { return p.cfg.KV.Delete(ctx, NSTextChunks, keys) },
		func() error { return p.cfg.Vector.Delete(ctx, NSChunksVDB, keys) },
	)
}

func (p *Pipeline) failStatus(ctx context.Context, doc FullDoc, prior DocStatusRecord, hasPrior bool, startTS int64, stage string, cause error) error {
	rec := DocStatusRecord{
		TrackID:  doc.DocID,
		Status:   StatusFailed,
		FilePath: doc.FilePath,
		ErrorMsg: cause.Error(),
		Metadata: map[string]any{
			"error_stage":        stage,
			"process_start_time": startTS,
			"parse_format":       doc.ParseFormat,
		},
	}
	if doc.ParseEngine != "" {
		rec.Metadata["parse_engine"] = doc.ParseEngine
	}
	if hasPrior {
		rec.ContentSummary = prior.ContentSummary
		rec.ContentLength = prior.ContentLength
		rec.ChunksCount = prior.ChunksCount
		rec.ChunksList = prior.ChunksList
	}
	if b, err := json.Marshal(rec); err == nil {
		if err := p.cfg.KV.Upsert(ctx, NSDocStatus, map[string][]byte{doc.DocID: b}); err == nil {
			_ = p.cfg.KV.Flush(ctx, NSDocStatus)
		}
	}
	return cause
}

func sortedChunkKeys(chunks map[string]Chunk) []string {
	keys := make([]string, 0, len(chunks))
	for k := range chunks {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := chunks[keys[i]], chunks[keys[j]]
		if a.ChunkOrderIndex != b.ChunkOrderIndex {
			return a.ChunkOrderIndex < b.ChunkOrderIndex
		}
		return keys[i] < keys[j]
	})
	return keys
}

func runParallel(fns ...func() error) error {
	errs := make(chan error, len(fns))
	for _, fn := range fns {
		go func(f func() error) {
			errs <- f()
		}(fn)
	}
	var firstErr error
	for range fns {
		if err := <-errs; err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func contentSummary(content string) string {
	const max = 100
	r := []rune(content)
	if len(r) <= max {
		return content
	}
	return string(r[:max])
}

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
