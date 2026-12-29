// Package retrieval implements chunk retrieval over the chunking stores:
// BM25 keyword search, vector similarity search, and a hybrid of both.
package retrieval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"goretrieve/internal/chunking"
	"goretrieve/internal/embedding"
)

// Retrieval modes.
const (
	ModeAuto    = "auto"
	ModeKeyword = "keyword"
	ModeVector  = "vector"
	ModeHybrid  = "hybrid"
	ModeGraph   = "graph"
	ModeGlobal  = "global"
)

// ModeDecision is the retrieval strategy chosen for one query.
type ModeDecision struct {
	Mode   string `json:"mode"`
	Reason string `json:"reason,omitempty"`
}

// ModePlanner chooses the best retrieval mode for a question. Implementations
// may use an LLM; the retriever falls back to a deterministic heuristic when
// the planner is unavailable or returns an invalid decision.
type ModePlanner interface {
	Plan(ctx context.Context, query string) (ModeDecision, error)
}

// Config tunes retrieval behaviour.
type Config struct {
	DefaultMode   string      `yaml:"default_mode" json:"default_mode"`
	DefaultTopK   int         `yaml:"default_top_k" json:"default_top_k"`
	MaxTopK       int         `yaml:"max_top_k" json:"max_top_k"`
	VectorWeight  float64     `yaml:"vector_weight" json:"vector_weight"`
	KeywordWeight float64     `yaml:"keyword_weight" json:"keyword_weight"`
	TokenBudget   int         `yaml:"token_budget" json:"token_budget"`
	GraphWeight   float64     `yaml:"graph_weight" json:"graph_weight"`
	GraphMaxHops  int         `yaml:"graph_max_hops" json:"graph_max_hops"`
	GraphTopK     int         `yaml:"graph_top_k" json:"graph_top_k"`
	SummaryTopK   int         `yaml:"summary_top_k" json:"summary_top_k"`
	Planner       ModePlanner `yaml:"-" json:"-"`
	// KeywordExtractor extracts low/high-level query keywords (LightRAG's
	// KEYWORD LLM role). It is optional; graph search falls back to lexical
	// query terms and vector similarity when nil or when it fails.
	KeywordExtractor KeywordExtractor `yaml:"-" json:"-"`
	// Reranker optionally reorders retrieved hits with a cross-encoder rerank
	// endpoint. Failures fall back to the original retrieval order.
	Reranker Reranker `yaml:"-" json:"-"`
	// SummaryRefresher lazily compiles dataset-level community summaries and
	// the hierarchical summary tree before global retrieval runs.
	SummaryRefresher SummaryRefresher `yaml:"-" json:"-"`
}

// SummaryRefresher ensures compiled dataset summary artifacts exist for a
// project (typically triggering lazy knowledge compilation).
type SummaryRefresher interface {
	EnsureSummaryArtifacts(ctx context.Context, projectID string) error
}

// QueryKeywords mirrors LightRAG's dual-level keyword extraction.
type QueryKeywords struct {
	LowLevel  []string `json:"low_level,omitempty"`
	HighLevel []string `json:"high_level,omitempty"`
}

// Empty reports whether no keyword was extracted.
func (k QueryKeywords) Empty() bool {
	return len(k.LowLevel) == 0 && len(k.HighLevel) == 0
}

// All returns the deduplicated low+high keyword list.
func (k QueryKeywords) All() []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(k.LowLevel)+len(k.HighLevel))
	for _, list := range [][]string{k.LowLevel, k.HighLevel} {
		for _, kw := range list {
			kw = strings.TrimSpace(kw)
			if kw == "" || seen[strings.ToLower(kw)] {
				continue
			}
			seen[strings.ToLower(kw)] = true
			out = append(out, kw)
		}
	}
	return out
}

// KeywordExtractor extracts low-level (entities, facts) and high-level
// (themes, concepts) keywords for a query.
type KeywordExtractor interface {
	ExtractKeywords(ctx context.Context, query string) (QueryKeywords, error)
}

// RerankResult is one reranked document index with its relevance score.
type RerankResult struct {
	Index int     `json:"index"`
	Score float64 `json:"score"`
}

// Reranker reorders candidate documents for a query.
type Reranker interface {
	Rerank(ctx context.Context, query string, documents []string) ([]RerankResult, error)
}

// SummaryHit is one compiled dataset-level summary (community report or
// hierarchical summary tree node) selected for a global query.
type SummaryHit struct {
	SummaryID string   `json:"summary_id"`
	Kind      string   `json:"kind"`
	Level     int      `json:"level"`
	Title     string   `json:"title"`
	Summary   string   `json:"summary"`
	Score     float64  `json:"score"`
	SourceIDs []string `json:"source_ids,omitempty"`
	FilePaths []string `json:"file_paths,omitempty"`
}

// GraphContext is the graph evidence used to retrieve chunks for a query. It
// is also rendered into the answer prompt so the LLM sees entity/relation
// descriptions rather than only supporting chunks.
type GraphContext struct {
	Entities  []chunking.Entity   `json:"entities"`
	Relations []chunking.Relation `json:"relations"`
}

// DefaultConfig returns sensible retrieval defaults.
func DefaultConfig() Config {
	return Config{
		DefaultMode:   ModeAuto,
		DefaultTopK:   8,
		MaxTopK:       50,
		VectorWeight:  0.6,
		KeywordWeight: 0.4,
		TokenBudget:   4000,
		GraphWeight:   0.3,
		GraphMaxHops:  1,
		GraphTopK:     8,
		SummaryTopK:   6,
	}
}

// Normalize validates and fills in defaults.
func (c Config) Normalize() Config {
	d := DefaultConfig()
	if c.DefaultMode == "" {
		c.DefaultMode = d.DefaultMode
	}
	c.DefaultMode = strings.ToLower(strings.TrimSpace(c.DefaultMode))
	switch c.DefaultMode {
	case ModeAuto, ModeKeyword, ModeVector, ModeHybrid, ModeGraph, ModeGlobal, "naive":
	default:
		c.DefaultMode = d.DefaultMode
	}
	if c.DefaultTopK <= 0 {
		c.DefaultTopK = d.DefaultTopK
	}
	if c.MaxTopK <= 0 {
		c.MaxTopK = d.MaxTopK
	}
	if c.MaxTopK < c.DefaultTopK {
		c.MaxTopK = c.DefaultTopK
	}
	if c.VectorWeight < 0 {
		c.VectorWeight = 0
	}
	if c.KeywordWeight < 0 {
		c.KeywordWeight = 0
	}
	if c.VectorWeight == 0 && c.KeywordWeight == 0 {
		c.VectorWeight, c.KeywordWeight = d.VectorWeight, d.KeywordWeight
	}
	if c.TokenBudget <= 0 {
		c.TokenBudget = d.TokenBudget
	}
	if c.GraphWeight < 0 {
		c.GraphWeight = d.GraphWeight
	}
	if c.GraphMaxHops <= 0 {
		c.GraphMaxHops = d.GraphMaxHops
	}
	if c.GraphTopK <= 0 {
		c.GraphTopK = d.GraphTopK
	}
	if c.SummaryTopK <= 0 {
		c.SummaryTopK = d.SummaryTopK
	}
	return c
}

// Options are per-query retrieval options.
type Options struct {
	TopK      int    `json:"top_k"`
	Mode      string `json:"mode"`
	DocID     string `json:"doc_id,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
}

// Hit is one retrieved chunk with its component scores.
type Hit struct {
	ChunkID         string               `json:"chunk_id"`
	DocID           string               `json:"doc_id"`
	FilePath        string               `json:"file_path"`
	Content         string               `json:"content"`
	Snippet         string               `json:"snippet"`
	Score           float64              `json:"score"`
	VectorScore     float64              `json:"vector_score"`
	KeywordScore    float64              `json:"keyword_score"`
	GraphScore      float64              `json:"graph_score,omitempty"`
	RerankScore     float64              `json:"rerank_score,omitempty"`
	MatchedEntities []string             `json:"matched_entities,omitempty"`
	Tokens          int                  `json:"tokens"`
	Order           int                  `json:"order"`
	Heading         *chunking.HeadingRef `json:"heading,omitempty"`
	Sidecar         *chunking.SidecarRef `json:"sidecar,omitempty"`
}

// Result is the response of a retrieval query.
type Result struct {
	Query         string         `json:"query"`
	Mode          string         `json:"mode"`
	RequestedMode string         `json:"requested_mode,omitempty"`
	ModeReason    string         `json:"mode_reason,omitempty"`
	Hits          []Hit          `json:"hits"`
	GraphContext  *GraphContext  `json:"graph_context,omitempty"`
	Summaries     []SummaryHit   `json:"summaries,omitempty"`
	QueryKeywords *QueryKeywords `json:"query_keywords,omitempty"`
	Context       string         `json:"context"`
	Tokens        int            `json:"tokens"`
	TookMS        int64          `json:"took_ms"`
}

// Retriever searches text chunks. The BM25 index is built lazily from the KV
// store and cached until Invalidate is called after an ingest or delete.
type Retriever struct {
	kv        chunking.KVStore
	vector    chunking.VectorStore
	graph     chunking.GraphStore
	embedder  chunking.Embedder
	tokenizer chunking.Tokenizer
	cfg       Config

	mu  sync.Mutex
	idx *bm25Index
}

// New returns a retriever. Embedder may be nil; vector/hybrid modes then fail
// with a clear error. When graph is provided, graph mode and hybrid graph
// expansion are enabled.
func New(kv chunking.KVStore, vector chunking.VectorStore, embedder chunking.Embedder, tokenizer chunking.Tokenizer, cfg Config, graph ...chunking.GraphStore) *Retriever {
	if tokenizer == nil {
		tokenizer = chunking.RuneTokenizer{}
	}
	r := &Retriever{
		kv:        kv,
		vector:    vector,
		embedder:  embedder,
		tokenizer: tokenizer,
		cfg:       cfg.Normalize(),
	}
	if len(graph) > 0 {
		r.graph = graph[0]
	}
	return r
}

// Config returns the normalized configuration.
func (r *Retriever) Config() Config { return r.cfg }

// Invalidate drops the cached keyword index.
func (r *Retriever) Invalidate() {
	r.mu.Lock()
	r.idx = nil
	r.mu.Unlock()
}

// IndexStats returns the number of indexed chunks and distinct documents.
func (r *Retriever) IndexStats(ctx context.Context) (chunks, docs int, err error) {
	idx, err := r.index(ctx)
	if err != nil {
		return 0, 0, err
	}
	return len(idx.docs), len(idx.docSet), nil
}

// Search runs a query using the requested mode.
func (r *Retriever) Search(ctx context.Context, query string, opts Options) (*Result, error) {
	start := time.Now()
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("retrieval: query is required")
	}
	requestedMode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if requestedMode == "" {
		requestedMode = r.cfg.DefaultMode
	}
	if requestedMode == "naive" {
		requestedMode = ModeKeyword
	}
	mode := requestedMode
	modeReason := ""
	if requestedMode == ModeAuto {
		decision := HeuristicModePlan(query)
		if r.cfg.Planner != nil {
			if planned, perr := r.cfg.Planner.Plan(ctx, query); perr == nil {
				planned.Mode = strings.ToLower(strings.TrimSpace(planned.Mode))
				if validMode(planned.Mode) {
					decision = planned
				}
			}
		}
		mode = decision.Mode
		modeReason = decision.Reason
		if !r.modeAvailable(mode) {
			fallback := ModeHybrid
			if !r.modeAvailable(fallback) {
				fallback = ModeKeyword
			}
			modeReason = strings.TrimSpace(modeReason + "; " + mode + " unavailable, using " + fallback)
			mode = fallback
		}
	}
	switch mode {
	case ModeKeyword, ModeVector, ModeHybrid, ModeGraph, ModeGlobal:
	default:
		return nil, fmt.Errorf("retrieval: unsupported mode %q (use auto, keyword, vector, hybrid, graph or global)", opts.Mode)
	}
	topK := opts.TopK
	if topK <= 0 {
		topK = r.cfg.DefaultTopK
	}
	if topK > r.cfg.MaxTopK {
		topK = r.cfg.MaxTopK
	}
	docID := strings.TrimSpace(opts.DocID)

	projectID := strings.TrimSpace(opts.ProjectID)
	if projectID == "" {
		projectID = "default"
	}
	var (
		hits      []Hit
		graphCtx  *GraphContext
		summaries []SummaryHit
		err       error
	)
	var keywords QueryKeywords
	if r.cfg.KeywordExtractor != nil && (mode == ModeGraph || mode == ModeHybrid) {
		if kw, kerr := r.cfg.KeywordExtractor.ExtractKeywords(ctx, query); kerr == nil {
			keywords = kw
		} else {
			slog.Warn("retrieval keyword extraction failed", "error", kerr)
		}
	}
	switch mode {
	case ModeKeyword:
		hits, err = r.keywordSearch(ctx, query, topK, docID)
	case ModeVector:
		hits, err = r.vectorSearch(ctx, query, topK, docID)
	case ModeHybrid:
		hits, graphCtx, err = r.hybridSearch(ctx, query, keywords, topK, docID, projectID)
	case ModeGraph:
		hits, graphCtx, err = r.graphSearch(ctx, query, keywords, topK, docID, projectID)
	case ModeGlobal:
		hits, summaries, err = r.globalSearch(ctx, query, topK, docID, projectID)
	}
	if err != nil {
		return nil, err
	}
	hits = r.applyRerank(ctx, query, hits)
	contextText, tokens := BuildContextFull(hits, r.cfg.TokenBudget, r.tokenizer, graphCtx, summaries)
	kwPtr := (*QueryKeywords)(nil)
	if !keywords.Empty() {
		kwPtr = &keywords
	}
	return &Result{
		Query:         query,
		Mode:          mode,
		RequestedMode: requestedMode,
		ModeReason:    modeReason,
		Hits:          hits,
		GraphContext:  graphCtx,
		Summaries:     summaries,
		QueryKeywords: kwPtr,
		Context:       contextText,
		Tokens:        tokens,
		TookMS:        time.Since(start).Milliseconds(),
	}, nil
}

// applyRerank reorders hits using the configured reranker. A reranker failure
// is logged and the original order is preserved so retrieval stays available.
func (r *Retriever) applyRerank(ctx context.Context, query string, hits []Hit) []Hit {
	if r.cfg.Reranker == nil || len(hits) < 2 {
		return hits
	}
	docs := make([]string, len(hits))
	for i := range hits {
		docs[i] = hits[i].Content
	}
	results, err := r.cfg.Reranker.Rerank(ctx, query, docs)
	if err != nil {
		slog.Warn("retrieval rerank failed; keeping original order", "error", err)
		return hits
	}
	if len(results) == 0 {
		return hits
	}
	valid := make([]RerankResult, 0, len(results))
	seen := make([]bool, len(hits))
	for _, res := range results {
		if res.Index < 0 || res.Index >= len(hits) || seen[res.Index] {
			continue
		}
		seen[res.Index] = true
		valid = append(valid, res)
	}
	if len(valid) == 0 {
		return hits
	}
	sort.SliceStable(valid, func(i, j int) bool {
		if valid[i].Score != valid[j].Score {
			return valid[i].Score > valid[j].Score
		}
		return valid[i].Index < valid[j].Index
	})
	out := make([]Hit, 0, len(hits))
	for _, res := range valid {
		h := hits[res.Index]
		h.RerankScore = res.Score
		out = append(out, h)
	}
	for i, h := range hits {
		if !seen[i] {
			out = append(out, h)
		}
	}
	return out
}

func validMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ModeKeyword, ModeVector, ModeHybrid, ModeGraph, ModeGlobal:
		return true
	default:
		return false
	}
}

func (r *Retriever) modeAvailable(mode string) bool {
	switch mode {
	case ModeKeyword, ModeGlobal:
		return true
	case ModeGraph:
		return r.graph != nil
	case ModeVector:
		return r.embedder != nil
	case ModeHybrid:
		return r.embedder != nil
	default:
		return false
	}
}

// HeuristicModePlan is the deterministic fallback strategy selector used when
// no LLM planner is configured or the planner fails.
func HeuristicModePlan(query string) ModeDecision {
	lower := strings.ToLower(strings.TrimSpace(query))
	hasAny := func(cues ...string) bool {
		for _, cue := range cues {
			if strings.Contains(lower, cue) {
				return true
			}
		}
		return false
	}
	if hasAny(
		"across all documents", "across the dataset", "across the corpus", "all documents",
		"entire dataset", "whole dataset", "whole corpus", "entire corpus",
		"main themes", "key themes", "common themes", "major themes",
		"overall summary", "dataset summary", "summarize the dataset", "summarize all",
		"summary of all", "what are the main", "high-level overview", "global overview",
		"trends across", "compare across documents", "timeline across",
	) {
		return ModeDecision{Mode: ModeGlobal, Reason: "dataset-wide question routed to compiled community/tree summaries"}
	}
	if hasAny(
		"relationship", "related to", "connected", "connection", "between ",
		"reports to", "report to", "who reports", "who works", "works at", "works for",
		"who leads", "leads ", "leader of", "owner of", "owns ", "sponsor", "replaces",
		"replaced", "successor", "predecessor", "founder", "founded", "who is the current",
		"current fleet", "who is the fleet", "manager of", "head of", "supplier", "supplies",
	) {
		return ModeDecision{Mode: ModeGraph, Reason: "entity/relationship question routed to graph traversal"}
	}
	trimmed := strings.TrimSpace(query)
	quoted := strings.Contains(trimmed, "\"") || strings.Contains(trimmed, "'")
	hasDigit := false
	for _, r := range trimmed {
		if r >= '0' && r <= '9' {
			hasDigit = true
			break
		}
	}
	if quoted || hasDigit || hasAny(
		"exact", "ticket", "id ", "code", "invoice", "receipt", "how much", "how many",
		"when was", "what date", "which date", "email address", "phone",
	) {
		return ModeDecision{Mode: ModeKeyword, Reason: "exact/named lookup routed to BM25 keyword search"}
	}
	if hasAny(
		"explain", "meaning", "why ", "describe", "summarize", "summary", "similar",
		"concept", "overview", "compare", "difference", "how does", "what does",
	) {
		return ModeDecision{Mode: ModeHybrid, Reason: "conceptual question routed to hybrid retrieval"}
	}
	return ModeDecision{Mode: ModeHybrid, Reason: "general question routed to hybrid retrieval"}
}

func (r *Retriever) keywordSearch(ctx context.Context, query string, topK int, docID string) ([]Hit, error) {
	idx, err := r.index(ctx)
	if err != nil {
		return nil, err
	}
	scored := idx.score(query, docID)
	if len(scored) == 0 {
		return []Hit{}, nil
	}
	maxScore := scored[0].score
	out := make([]Hit, 0, min(topK, len(scored)))
	for _, s := range scored {
		if len(out) >= topK {
			break
		}
		h := hitFromChunk(s.chunk)
		h.KeywordScore = s.score
		if maxScore > 0 {
			h.KeywordScore = s.score / maxScore
		}
		h.Score = h.KeywordScore
		out = append(out, h)
	}
	return out, nil
}

func (r *Retriever) vectorSearch(ctx context.Context, query string, topK int, docID string) ([]Hit, error) {
	if r.embedder == nil {
		return nil, errors.New("retrieval: vector mode requires an embedder")
	}
	vecs, err := r.embedder.Embed(ctx, []string{query})
	if err != nil {
		return nil, fmt.Errorf("retrieval: embed query: %w", err)
	}
	if len(vecs) != 1 {
		return nil, errors.New("retrieval: embedder returned no query vector")
	}
	var filter chunking.VectorFilter
	if docID != "" {
		filter = chunking.VectorFilter{"full_doc_id": docID}
	}
	limit := topK * 4
	if limit < topK {
		limit = topK
	}
	if limit > 200 {
		limit = 200
	}
	vhits, err := r.vector.Query(ctx, chunking.NSChunksVDB, vecs[0], limit, filter)
	if err != nil {
		return nil, fmt.Errorf("retrieval: vector query: %w", err)
	}
	if len(vhits) == 0 {
		return []Hit{}, nil
	}
	ids := make([]string, 0, len(vhits))
	for _, h := range vhits {
		ids = append(ids, h.ID)
	}
	chunks, err := r.loadChunks(ctx, ids)
	if err != nil {
		return nil, err
	}
	maxScore := 0.0
	for _, h := range vhits {
		if h.Score > maxScore {
			maxScore = h.Score
		}
	}
	out := make([]Hit, 0, min(topK, len(vhits)))
	for _, vh := range vhits {
		if len(out) >= topK {
			break
		}
		ch, ok := chunks[vh.ID]
		if !ok {
			ch = chunking.Chunk{
				ChunkID:   vh.ID,
				Content:   vh.Content,
				FullDocID: metaString(vh.Metadata, "full_doc_id"),
				FilePath:  metaString(vh.Metadata, "file_path"),
			}
		}
		h := hitFromChunk(ch)
		h.VectorScore = math.Max(0, vh.Score)
		if maxScore > 0 {
			h.VectorScore = math.Max(0, vh.Score) / maxScore
		}
		h.Score = h.VectorScore
		out = append(out, h)
	}
	return out, nil
}

func (r *Retriever) hybridSearch(ctx context.Context, query string, kw QueryKeywords, topK int, docID, projectID string) ([]Hit, *GraphContext, error) {
	idx, err := r.index(ctx)
	if err != nil {
		return nil, nil, err
	}
	kwHits := idx.score(query, docID)
	vecHits, err := r.vectorCandidates(ctx, query, topK*4, docID)
	if err != nil {
		return nil, nil, err
	}

	maxKW := 0.0
	if len(kwHits) > 0 {
		maxKW = kwHits[0].score
	}
	maxVec := 0.0
	for _, v := range vecHits {
		if v.score > maxVec {
			maxVec = v.score
		}
	}

	merged := make(map[string]*Hit, len(kwHits)+len(vecHits))
	kwNorm := make(map[string]float64, len(kwHits))
	vecNorm := make(map[string]float64, len(vecHits))
	for _, sc := range kwHits {
		h := hitFromChunk(sc.chunk)
		if maxKW > 0 {
			h.KeywordScore = sc.score / maxKW
		}
		kwNorm[h.ChunkID] = h.KeywordScore
		merged[h.ChunkID] = &h
	}
	for _, v := range vecHits {
		h, ok := merged[v.id]
		if !ok {
			ch, found := idx.byID[v.id]
			if !found {
				ch = chunking.Chunk{
					ChunkID:   v.id,
					Content:   v.content,
					FullDocID: v.docID,
					FilePath:  v.filePath,
				}
			}
			nh := hitFromChunk(ch)
			h = &nh
			merged[v.id] = h
		}
		h.VectorScore = math.Max(0, v.score)
		if maxVec > 0 {
			h.VectorScore = math.Max(0, v.score) / maxVec
		}
		vecNorm[v.id] = h.VectorScore
	}

	out := make([]Hit, 0, len(merged))
	for _, h := range merged {
		h.Score = r.cfg.VectorWeight*h.VectorScore + r.cfg.KeywordWeight*h.KeywordScore
		out = append(out, *h)
	}
	var graphHits []Hit
	var graphCtx *GraphContext
	if r.graph != nil && r.cfg.GraphWeight > 0 {
		if gh, gctx, gerr := r.graphSearch(ctx, query, kw, topK, docID, projectID); gerr == nil {
			graphCtx = gctx
			if len(gh) > 0 {
				graphHits = gh
				byChunk := make(map[string]int, len(out))
				for i := range out {
					byChunk[out[i].ChunkID] = i
				}
				for _, gh := range graphHits {
					if idx, ok := byChunk[gh.ChunkID]; ok {
						out[idx].GraphScore = gh.GraphScore
						out[idx].MatchedEntities = gh.MatchedEntities
						out[idx].Score += r.cfg.GraphWeight * gh.GraphScore
						continue
					}
					// Preserve keyword/vector scores for graph-expanded chunks
					// that were present in either candidate list, then add the
					// graph boost.
					gh.KeywordScore = kwNorm[gh.ChunkID]
					gh.VectorScore = vecNorm[gh.ChunkID]
					gh.Score = r.cfg.VectorWeight*gh.VectorScore +
						r.cfg.KeywordWeight*gh.KeywordScore +
						r.cfg.GraphWeight*gh.GraphScore
					byChunk[gh.ChunkID] = len(out)
					out = append(out, gh)
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if out[i].DocID != out[j].DocID {
			return out[i].DocID < out[j].DocID
		}
		return out[i].Order < out[j].Order
	})
	if len(out) > topK {
		out = out[:topK]
	}
	// Graph-expanded chunks can have lower keyword/vector scores than a noisy
	// document with many near-duplicate chunks. Reserve room for the strongest
	// graph hits so hybrid mode still benefits from GraphRAG.
	if len(graphHits) > 0 && topK > 0 {
		slots := topK / 2
		if slots < 1 {
			slots = 1
		}
		if slots > len(graphHits) {
			slots = len(graphHits)
		}
		inOut := make(map[string]bool, len(out))
		for _, h := range out {
			inOut[h.ChunkID] = true
		}
		inserted := 0
		for _, gh := range graphHits {
			if inserted >= slots {
				break
			}
			if inOut[gh.ChunkID] {
				inserted++
				continue
			}
			// Replace the lowest-scoring non-graph hit.
			for i := len(out) - 1; i >= 0; i-- {
				if out[i].GraphScore == 0 {
					out[i] = gh
					inOut[gh.ChunkID] = true
					inserted++
					break
				}
			}
			if inserted == 0 {
				break
			}
		}
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].Score != out[j].Score {
				return out[i].Score > out[j].Score
			}
			if out[i].DocID != out[j].DocID {
				return out[i].DocID < out[j].DocID
			}
			return out[i].Order < out[j].Order
		})
	}
	return out, graphCtx, nil
}

type graphEntityCandidate struct {
	entity chunking.Entity
	score  float64
}

type graphRelationCandidate struct {
	relation chunking.Relation
	score    float64
}

// graphSearch finds query-related entities and relations (via entity and
// relationship vectors plus lexical graph lookup), traverses the graph store
// and returns chunks supporting the matched entities/relations together with
// the graph context rendered into the answer prompt.
func (r *Retriever) graphSearch(ctx context.Context, query string, kw QueryKeywords, topK int, docID, projectID string) ([]Hit, *GraphContext, error) {
	emptyCtx := &GraphContext{Entities: []chunking.Entity{}, Relations: []chunking.Relation{}}
	if r.graph == nil {
		return []Hit{}, emptyCtx, nil
	}
	seedNames := make([]string, 0)
	seenSeeds := map[string]bool{}
	addSeed := func(name string) {
		name = strings.TrimSpace(name)
		key := chunking.NormalizeGraphName(name)
		if key == "" || seenSeeds[key] {
			return
		}
		seenSeeds[key] = true
		seedNames = append(seedNames, name)
	}
	entities, err := r.graph.ListEntities(ctx, projectID)
	if err != nil {
		return nil, nil, fmt.Errorf("retrieval: list graph entities: %w", err)
	}
	allKeywords := kw.All()
	keywordLower := strings.ToLower(strings.Join(allKeywords, " "))
	queryLower := strings.ToLower(query)
	vectorText := query
	if keywordLower != "" {
		vectorText = keywordLower + " " + query
	}
	queryTokens := queryTokenSet(query + " " + keywordLower)

	// Vector-first seeding (LightRAG-style) over both entity and relationship
	// vector stores.
	vectorScores := map[string]float64{}
	vectorOrder := make([]string, 0)
	relationVecScores := map[string]float64{}
	relationVecOrder := make([]string, 0)
	relationVecMeta := map[string]chunking.Relation{}
	if r.embedder != nil && r.vector != nil {
		vecs, err := r.embedder.Embed(ctx, []string{vectorText})
		if err == nil && len(vecs) == 1 {
			limit := r.cfg.GraphTopK * 4
			if limit < 24 {
				limit = 24
			}
			if limit > 100 {
				limit = 100
			}
			if hits, qerr := r.vector.Query(ctx, chunking.NSEntitiesVDB, vecs[0], limit, nil); qerr == nil {
				maxVecScore := 0.0
				for _, h := range hits {
					if h.Score > maxVecScore {
						maxVecScore = h.Score
					}
				}
				for _, h := range hits {
					name := metaString(h.Metadata, "name")
					if name == "" && strings.HasPrefix(h.ID, "entity:") {
						name = strings.TrimPrefix(h.ID, "entity:")
					}
					key := chunking.NormalizeGraphName(name)
					if key == "" {
						continue
					}
					score := math.Max(0, h.Score)
					if maxVecScore > 0 {
						score = score / maxVecScore
					}
					if _, ok := vectorScores[key]; !ok {
						vectorOrder = append(vectorOrder, name)
						vectorScores[key] = score
						continue
					}
					if score > vectorScores[key] {
						vectorScores[key] = score
					}
				}
			}
			if hits, qerr := r.vector.Query(ctx, chunking.NSRelationsVDB, vecs[0], limit, nil); qerr == nil {
				maxRelScore := 0.0
				for _, h := range hits {
					if h.Score > maxRelScore {
						maxRelScore = h.Score
					}
				}
				for _, h := range hits {
					src := metaString(h.Metadata, "source")
					dst := metaString(h.Metadata, "target")
					if (src == "" || dst == "") && strings.HasPrefix(h.ID, "relation:") {
						parts := strings.SplitN(strings.TrimPrefix(h.ID, "relation:"), "->", 2)
						if len(parts) == 2 {
							if src == "" {
								src = parts[0]
							}
							if dst == "" {
								dst = parts[1]
							}
						}
					}
					srcKey, dstKey := chunking.NormalizeGraphName(src), chunking.NormalizeGraphName(dst)
					if srcKey == "" || dstKey == "" {
						continue
					}
					key := srcKey + "\x00" + dstKey
					score := math.Max(0, h.Score)
					if maxRelScore > 0 {
						score = score / maxRelScore
					}
					rel := chunking.Relation{
						Source:      src,
						Target:      dst,
						Description: metaString(h.Metadata, "description"),
						Keywords:    metaStrings(h.Metadata, "keywords"),
						Weight:      metaFloat(h.Metadata, "weight"),
						SourceIDs:   metaStrings(h.Metadata, "source_ids"),
					}
					if cur, ok := relationVecScores[key]; !ok || score > cur {
						if !ok {
							relationVecOrder = append(relationVecOrder, key)
						}
						relationVecScores[key] = score
						relationVecMeta[key] = rel
					}
				}
			}
		}
	}
	// Enrich relation vector metadata with full graph rows when available.
	var allGraphRelations []chunking.Relation
	if len(relationVecOrder) > 0 {
		if rels, lerr := r.graph.ListRelations(ctx, projectID); lerr == nil {
			allGraphRelations = rels
			byKey := make(map[string]chunking.Relation, len(rels))
			for _, rel := range rels {
				byKey[chunking.NormalizeGraphName(rel.Source)+"\x00"+chunking.NormalizeGraphName(rel.Target)] = rel
			}
			for key, metaRel := range relationVecMeta {
				if full, ok := byKey[key]; ok {
					rel := full
					if rel.Description == "" {
						rel.Description = metaRel.Description
					}
					if len(rel.Keywords) == 0 {
						rel.Keywords = metaRel.Keywords
					}
					if rel.Weight <= 0 {
						rel.Weight = metaRel.Weight
					}
					if len(rel.SourceIDs) == 0 {
						rel.SourceIDs = metaRel.SourceIDs
					}
					relationVecMeta[key] = rel
				}
			}
		}
	}
	_ = allGraphRelations

	type seedCandidate struct {
		name      string
		key       string
		score     float64
		tokens    map[string]bool
		phraseHit bool
	}
	candidates := make([]seedCandidate, 0)
	candidateSeen := map[string]bool{}
	addCandidate := func(name string, score float64, tokens map[string]bool, phraseHit bool) {
		norm := chunking.NormalizeGraphName(name)
		if norm == "" || candidateSeen[norm] {
			return
		}
		if len(tokens) == 0 {
			tokens = nameTokens(norm)
		}
		candidateSeen[norm] = true
		candidates = append(candidates, seedCandidate{name: name, key: norm, score: score, tokens: tokens, phraseHit: phraseHit})
	}
	for _, e := range entities {
		norm := chunking.NormalizeGraphName(e.Name)
		if norm == "" {
			continue
		}
		nameTokens := nameTokens(norm)
		if len(nameTokens) == 0 {
			continue
		}
		phraseHit := strings.Contains(queryLower, norm) || (keywordLower != "" && strings.Contains(keywordLower, norm))
		matched := 0
		exactToken := false
		for tok := range nameTokens {
			if queryTokens[tok] {
				matched++
				exactToken = true
				continue
			}
			if len(tok) >= 3 {
				for qt := range queryTokens {
					if strings.Contains(tok, qt) || strings.Contains(qt, tok) {
						matched++
						break
					}
				}
			}
		}
		if matched == 0 {
			continue
		}
		coverage := float64(matched) / float64(len(nameTokens))
		lexScore := coverage * 0.5
		if exactToken {
			lexScore += 0.2
		}
		if phraseHit {
			lexScore += 1 + float64(len(norm))*0.001
		}
		if coverage < 1 && !phraseHit && len(nameTokens) > 1 {
			continue
		}
		score := vectorScores[norm]*0.5 + lexScore
		addCandidate(e.Name, score, nameTokens, phraseHit)
	}
	// Add semantic entity vector candidates even when lexical matches exist.
	for _, name := range vectorOrder {
		norm := chunking.NormalizeGraphName(name)
		if norm == "" || candidateSeen[norm] {
			continue
		}
		score := vectorScores[norm] * 0.6
		addCandidate(name, score, nameTokens(norm), false)
	}
	// Add endpoints of top relationship vector hits as graph entry points.
	for _, key := range relationVecOrder {
		rel := relationVecMeta[key]
		score := relationVecScores[key]
		for _, name := range []string{rel.Source, rel.Target} {
			norm := chunking.NormalizeGraphName(name)
			if norm == "" || candidateSeen[norm] {
				continue
			}
			addCandidate(name, score*0.5, nameTokens(norm), false)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return len(candidates[i].key) > len(candidates[j].key)
	})
	selectedTokens := make([]map[string]bool, 0, r.cfg.GraphTopK)
	maxSeeds := r.cfg.GraphTopK
	if maxSeeds < 1 {
		maxSeeds = 1
	}
	for _, c := range candidates {
		if len(seedNames) >= maxSeeds {
			break
		}
		// Skip a shorter entity that is just a token subset of a stronger
		// selected phrase (for example skip "Bale" after "Project Bale").
		subset := false
		for _, sel := range selectedTokens {
			if len(c.tokens) == 0 {
				continue
			}
			if len(c.tokens) <= len(sel) {
				all := true
				for tok := range c.tokens {
					if !sel[tok] {
						all = false
						break
					}
				}
				if all {
					subset = true
					break
				}
			}
		}
		if subset {
			continue
		}
		addSeed(c.name)
		selectedTokens = append(selectedTokens, c.tokens)
	}
	if len(seedNames) > r.cfg.GraphTopK*2 {
		seedNames = seedNames[:r.cfg.GraphTopK*2]
	}
	var neighborEntities []chunking.Entity
	var relations []chunking.Relation
	if len(seedNames) > 0 {
		neighborEntities, relations, err = r.graph.GetNeighbors(ctx, projectID, seedNames, r.cfg.GraphMaxHops)
		if err != nil {
			return nil, nil, fmt.Errorf("retrieval: graph neighbors: %w", err)
		}
	}
	if len(seedNames) == 0 && len(relationVecOrder) == 0 {
		return []Hit{}, emptyCtx, nil
	}
	seedSet := map[string]bool{}
	for _, sname := range seedNames {
		seedSet[chunking.NormalizeGraphName(sname)] = true
	}
	chunkScores := map[string]float64{}
	chunkEntities := map[string]map[string]bool{}
	addSources := func(sourceIDs []string, score float64, entityName string) {
		if len(sourceIDs) == 0 {
			return
		}
		// Distribute contribution across provenance chunks so entities or
		// relations with huge source lists cannot dominate every chunk of a
		// large document.
		share := score / float64(len(sourceIDs))
		for _, id := range sourceIDs {
			if id == "" {
				continue
			}
			chunkScores[id] += share
			if entityName != "" {
				if chunkEntities[id] == nil {
					chunkEntities[id] = map[string]bool{}
				}
				chunkEntities[id][entityName] = true
			}
		}
	}

	ctxEntities := map[string]graphEntityCandidate{}
	ctxRelations := map[string]graphRelationCandidate{}
	addCtxEntity := func(e chunking.Entity, score float64) {
		key := chunking.NormalizeGraphName(e.Name)
		if key == "" {
			return
		}
		if cur, ok := ctxEntities[key]; !ok || score > cur.score {
			ctxEntities[key] = graphEntityCandidate{entity: e, score: score}
		}
	}
	addCtxRelation := func(rel chunking.Relation, score float64) {
		key := chunking.NormalizeGraphName(rel.Source) + "\x00" + chunking.NormalizeGraphName(rel.Target)
		if cur, ok := ctxRelations[key]; !ok || score > cur.score {
			ctxRelations[key] = graphRelationCandidate{relation: rel, score: score}
		}
	}
	for _, e := range neighborEntities {
		score := 1.0
		if seedSet[chunking.NormalizeGraphName(e.Name)] {
			score = 2.0
		}
		addSources(e.SourceIDs, score, e.Name)
		addCtxEntity(e, score)
	}
	for _, rel := range relations {
		weight := rel.Weight
		if weight <= 0 {
			weight = 1
		}
		addSources(rel.SourceIDs, weight, rel.Source)
		addSources(rel.SourceIDs, weight, rel.Target)
		addCtxRelation(rel, weight)
	}
	for _, key := range relationVecOrder {
		rel := relationVecMeta[key]
		score := relationVecScores[key]
		weight := rel.Weight
		if weight <= 0 {
			weight = 1
		}
		relScore := score * weight
		addSources(rel.SourceIDs, relScore, rel.Source)
		addSources(rel.SourceIDs, relScore, rel.Target)
		addCtxRelation(rel, relScore)
	}
	if len(chunkScores) == 0 {
		// Still return matched graph context when no supporting chunks exist.
		gctx := buildGraphContext(ctxEntities, ctxRelations, r.cfg.GraphTopK*2)
		return []Hit{}, gctx, nil
	}
	ids := make([]string, 0, len(chunkScores))
	for id := range chunkScores {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	chunks, err := r.loadChunks(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	maxScore := 0.0
	for _, score := range chunkScores {
		if score > maxScore {
			maxScore = score
		}
	}
	out := make([]Hit, 0, len(ids))
	for _, id := range ids {
		ch, ok := chunks[id]
		if !ok {
			continue
		}
		if docID != "" && ch.FullDocID != docID {
			continue
		}
		h := hitFromChunk(ch)
		h.GraphScore = chunkScores[id]
		if maxScore > 0 {
			h.GraphScore = h.GraphScore / maxScore
		}
		h.Score = h.GraphScore
		names := make([]string, 0, len(chunkEntities[id]))
		for name := range chunkEntities[id] {
			names = append(names, name)
		}
		sort.Strings(names)
		h.MatchedEntities = names
		out = append(out, h)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].GraphScore != out[j].GraphScore {
			return out[i].GraphScore > out[j].GraphScore
		}
		if out[i].DocID != out[j].DocID {
			return out[i].DocID < out[j].DocID
		}
		return out[i].Order < out[j].Order
	})
	if len(out) > topK {
		out = out[:topK]
	}
	return out, buildGraphContext(ctxEntities, ctxRelations, r.cfg.GraphTopK*2), nil
}

func buildGraphContext(entities map[string]graphEntityCandidate, relations map[string]graphRelationCandidate, limit int) *GraphContext {
	if limit <= 0 {
		limit = 16
	}
	if limit < 8 {
		limit = 8
	}
	entList := make([]graphEntityCandidate, 0, len(entities))
	for _, e := range entities {
		if strings.TrimSpace(e.entity.Name) == "" {
			continue
		}
		entList = append(entList, e)
	}
	sort.SliceStable(entList, func(i, j int) bool {
		if entList[i].score != entList[j].score {
			return entList[i].score > entList[j].score
		}
		return entList[i].entity.Name < entList[j].entity.Name
	})
	if len(entList) > limit {
		entList = entList[:limit]
	}
	relList := make([]graphRelationCandidate, 0, len(relations))
	for _, r := range relations {
		if strings.TrimSpace(r.relation.Source) == "" || strings.TrimSpace(r.relation.Target) == "" {
			continue
		}
		relList = append(relList, r)
	}
	sort.SliceStable(relList, func(i, j int) bool {
		if relList[i].score != relList[j].score {
			return relList[i].score > relList[j].score
		}
		if relList[i].relation.Source != relList[j].relation.Source {
			return relList[i].relation.Source < relList[j].relation.Source
		}
		return relList[i].relation.Target < relList[j].relation.Target
	})
	if len(relList) > limit {
		relList = relList[:limit]
	}
	out := &GraphContext{Entities: make([]chunking.Entity, 0, len(entList)), Relations: make([]chunking.Relation, 0, len(relList))}
	for _, e := range entList {
		out.Entities = append(out.Entities, e.entity)
	}
	for _, r := range relList {
		out.Relations = append(out.Relations, r.relation)
	}
	return out
}

func queryTokenSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, tok := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) {
		if len(tok) >= 3 {
			out[tok] = true
		}
	}
	return out
}

func nameTokens(norm string) map[string]bool {
	out := map[string]bool{}
	for _, tok := range strings.FieldsFunc(norm, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) {
		if tok != "" {
			out[tok] = true
		}
	}
	return out
}

func metaStrings(meta map[string]any, key string) []string {
	if meta == nil {
		return nil
	}
	switch v := meta[key].(type) {
	case []string:
		return append([]string(nil), v...)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return []string{v}
	default:
		return nil
	}
}

func metaFloat(meta map[string]any, key string) float64 {
	if meta == nil {
		return 0
	}
	switch v := meta[key].(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case json.Number:
		f, _ := v.Float64()
		return f
	default:
		return 0
	}
}

type vectorCandidate struct {
	id       string
	score    float64
	content  string
	docID    string
	filePath string
}

func (r *Retriever) vectorCandidates(ctx context.Context, query string, limit int, docID string) ([]vectorCandidate, error) {
	if r.embedder == nil {
		return nil, errors.New("retrieval: hybrid mode requires an embedder")
	}
	if limit > 200 {
		limit = 200
	}
	if limit < 1 {
		limit = 1
	}
	vecs, err := r.embedder.Embed(ctx, []string{query})
	if err != nil {
		return nil, fmt.Errorf("retrieval: embed query: %w", err)
	}
	if len(vecs) != 1 {
		return nil, errors.New("retrieval: embedder returned no query vector")
	}
	var filter chunking.VectorFilter
	if docID != "" {
		filter = chunking.VectorFilter{"full_doc_id": docID}
	}
	hits, err := r.vector.Query(ctx, chunking.NSChunksVDB, vecs[0], limit, filter)
	if err != nil {
		return nil, fmt.Errorf("retrieval: vector query: %w", err)
	}
	out := make([]vectorCandidate, 0, len(hits))
	for _, h := range hits {
		out = append(out, vectorCandidate{
			id:       h.ID,
			score:    h.Score,
			content:  h.Content,
			docID:    metaString(h.Metadata, "full_doc_id"),
			filePath: metaString(h.Metadata, "file_path"),
		})
	}
	return out, nil
}

func (r *Retriever) loadChunks(ctx context.Context, ids []string) (map[string]chunking.Chunk, error) {
	out := make(map[string]chunking.Chunk, len(ids))
	items, err := r.kv.GetMany(ctx, chunking.NSTextChunks, ids)
	if err != nil {
		return nil, err
	}
	for id, raw := range items {
		var ch chunking.Chunk
		if err := json.Unmarshal(raw, &ch); err != nil {
			continue
		}
		if ch.ChunkID == "" {
			ch.ChunkID = id
		}
		out[id] = ch
	}
	return out, nil
}

func (r *Retriever) index(ctx context.Context) (*bm25Index, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.idx != nil {
		return r.idx, nil
	}
	items, err := r.kv.List(ctx, chunking.NSTextChunks, "")
	if err != nil {
		return nil, fmt.Errorf("retrieval: load chunks: %w", err)
	}
	idx := newBM25Index()
	for id, raw := range items {
		var ch chunking.Chunk
		if err := json.Unmarshal(raw, &ch); err != nil {
			continue
		}
		if strings.TrimSpace(ch.Content) == "" {
			continue
		}
		if ch.ChunkID == "" {
			ch.ChunkID = id
		}
		idx.add(id, ch)
	}
	idx.finish()
	r.idx = idx
	return idx, nil
}

// bm25Index is an in-memory inverted index over text chunks.
type bm25Index struct {
	docs   []indexedChunk
	byID   map[string]chunking.Chunk
	docSet map[string]struct{}
	df     map[string]int
	avgLen float64
}

type indexedChunk struct {
	id     string
	chunk  chunking.Chunk
	tf     map[string]int
	length int
}

type scoredChunk struct {
	chunk chunking.Chunk
	score float64
}

func newBM25Index() *bm25Index {
	return &bm25Index{
		byID:   map[string]chunking.Chunk{},
		docSet: map[string]struct{}{},
		df:     map[string]int{},
	}
}

func (idx *bm25Index) add(id string, ch chunking.Chunk) {
	words := embedding.Words(ch.Content)
	if len(words) == 0 {
		return
	}
	tf := make(map[string]int, len(words))
	for _, w := range words {
		tf[w]++
	}
	idx.docs = append(idx.docs, indexedChunk{id: id, chunk: ch, tf: tf, length: len(words)})
	idx.byID[id] = ch
	if ch.FullDocID != "" {
		idx.docSet[ch.FullDocID] = struct{}{}
	}
}

func (idx *bm25Index) finish() {
	sort.Slice(idx.docs, func(i, j int) bool {
		a, b := idx.docs[i].chunk, idx.docs[j].chunk
		if a.FullDocID != b.FullDocID {
			return a.FullDocID < b.FullDocID
		}
		if a.ChunkOrderIndex != b.ChunkOrderIndex {
			return a.ChunkOrderIndex < b.ChunkOrderIndex
		}
		return idx.docs[i].id < idx.docs[j].id
	})
	total := 0
	for _, d := range idx.docs {
		total += d.length
		for term := range d.tf {
			idx.df[term]++
		}
	}
	if len(idx.docs) > 0 {
		idx.avgLen = float64(total) / float64(len(idx.docs))
	}
}

func (idx *bm25Index) score(query, docID string) []scoredChunk {
	terms := embedding.QueryTerms(query)
	if len(terms) == 0 || len(idx.docs) == 0 {
		return nil
	}
	const k1, b = 1.2, 0.75
	n := float64(len(idx.docs))
	idf := make(map[string]float64, len(terms))
	for _, term := range terms {
		df := float64(idx.df[term])
		idf[term] = math.Log(1 + (n-df+0.5)/(df+0.5))
	}
	out := make([]scoredChunk, 0, len(idx.docs))
	for _, d := range idx.docs {
		if docID != "" && d.chunk.FullDocID != docID {
			continue
		}
		score := 0.0
		for _, term := range terms {
			tf := float64(d.tf[term])
			if tf == 0 {
				continue
			}
			denom := tf + k1*(1-b+b*float64(d.length)/math.Max(idx.avgLen, 1))
			score += idf[term] * tf * (k1 + 1) / denom
		}
		if score <= 0 {
			continue
		}
		out = append(out, scoredChunk{chunk: d.chunk, score: score})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		if out[i].chunk.FullDocID != out[j].chunk.FullDocID {
			return out[i].chunk.FullDocID < out[j].chunk.FullDocID
		}
		return out[i].chunk.ChunkOrderIndex < out[j].chunk.ChunkOrderIndex
	})
	return out
}

// BuildContext renders retrieved chunks (and optional graph evidence) into a
// token-budgeted prompt context. It is kept as a convenience wrapper around
// BuildContextFull for callers without compiled dataset summaries.
func BuildContext(hits []Hit, budget int, tok chunking.Tokenizer, graph ...*GraphContext) (string, int) {
	var g *GraphContext
	if len(graph) > 0 {
		g = graph[0]
	}
	return BuildContextFull(hits, budget, tok, g, nil)
}

func formatGraphContext(g *GraphContext) string {
	if g == nil || (len(g.Entities) == 0 && len(g.Relations) == 0) {
		return ""
	}
	var b strings.Builder
	if len(g.Entities) > 0 {
		b.WriteString("Knowledge graph entities:\n")
		for _, e := range g.Entities {
			name := strings.TrimSpace(e.Name)
			if name == "" {
				continue
			}
			line := "- " + name
			if typ := strings.TrimSpace(e.Type); typ != "" {
				line += " (" + typ + ")"
			}
			if desc := strings.TrimSpace(e.Description); desc != "" {
				line += ": " + desc
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	if len(g.Relations) > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("Knowledge graph relationships:\n")
		for _, r := range g.Relations {
			src, dst := strings.TrimSpace(r.Source), strings.TrimSpace(r.Target)
			if src == "" || dst == "" {
				continue
			}
			line := "- " + src + " -> " + dst
			if desc := strings.TrimSpace(r.Description); desc != "" {
				line += ": " + desc
			}
			if len(r.Keywords) > 0 {
				line += " [keywords: " + strings.Join(r.Keywords, ", ") + "]"
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return strings.TrimSpace(b.String())
}

// fitBody returns the longest rune prefix of body such that header+prefix fits
// within budget tokens, plus its token count.
func fitBody(tok chunking.Tokenizer, header, body string, budget int) (string, int) {
	headerCost := len(tok.Encode(header))
	if headerCost > budget {
		return "", 0
	}
	runes := []rune(body)
	lo, hi, best := 0, len(runes), 0
	for lo <= hi {
		mid := (lo + hi) / 2
		cost := len(tok.Encode(header + string(runes[:mid])))
		if cost <= budget {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	trimmed := strings.TrimRight(string(runes[:best]), " \n\t")
	return trimmed, len(tok.Encode(header + trimmed))
}

func hitFromChunk(ch chunking.Chunk) Hit {
	return Hit{
		ChunkID:  ch.ChunkID,
		DocID:    ch.FullDocID,
		FilePath: ch.FilePath,
		Content:  ch.Content,
		Snippet:  snippet(ch.Content),
		Tokens:   ch.Tokens,
		Order:    ch.ChunkOrderIndex,
		Heading:  ch.Heading,
		Sidecar:  ch.Sidecar,
	}
}

func snippet(content string) string {
	s := strings.Join(strings.Fields(content), " ")
	return truncateRunes(s, 280)
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

func displayPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "document"
	}
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

func metaString(meta map[string]any, key string) string {
	if meta == nil {
		return ""
	}
	if v, ok := meta[key].(string); ok {
		return v
	}
	return ""
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
