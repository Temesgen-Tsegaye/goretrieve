// Package retrieval implements chunk retrieval over the chunking stores:
// BM25 keyword search, vector similarity search, and a hybrid of both.
package retrieval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	Planner       ModePlanner `yaml:"-" json:"-"`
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
	case ModeAuto, ModeKeyword, ModeVector, ModeHybrid, ModeGraph, "naive":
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
	MatchedEntities []string             `json:"matched_entities,omitempty"`
	Tokens          int                  `json:"tokens"`
	Order           int                  `json:"order"`
	Heading         *chunking.HeadingRef `json:"heading,omitempty"`
	Sidecar         *chunking.SidecarRef `json:"sidecar,omitempty"`
}

// Result is the response of a retrieval query.
type Result struct {
	Query         string `json:"query"`
	Mode          string `json:"mode"`
	RequestedMode string `json:"requested_mode,omitempty"`
	ModeReason    string `json:"mode_reason,omitempty"`
	Hits          []Hit  `json:"hits"`
	Context       string `json:"context"`
	Tokens        int    `json:"tokens"`
	TookMS        int64  `json:"took_ms"`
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
	case ModeKeyword, ModeVector, ModeHybrid, ModeGraph:
	default:
		return nil, fmt.Errorf("retrieval: unsupported mode %q (use auto, keyword, vector, hybrid or graph)", opts.Mode)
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
		hits []Hit
		err  error
	)
	switch mode {
	case ModeKeyword:
		hits, err = r.keywordSearch(ctx, query, topK, docID)
	case ModeVector:
		hits, err = r.vectorSearch(ctx, query, topK, docID)
	case ModeHybrid:
		hits, err = r.hybridSearch(ctx, query, topK, docID, projectID)
	case ModeGraph:
		hits, err = r.graphSearch(ctx, query, topK, docID, projectID)
	}
	if err != nil {
		return nil, err
	}
	contextText, tokens := BuildContext(hits, r.cfg.TokenBudget, r.tokenizer)
	return &Result{
		Query:         query,
		Mode:          mode,
		RequestedMode: requestedMode,
		ModeReason:    modeReason,
		Hits:          hits,
		Context:       contextText,
		Tokens:        tokens,
		TookMS:        time.Since(start).Milliseconds(),
	}, nil
}

func validMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ModeKeyword, ModeVector, ModeHybrid, ModeGraph:
		return true
	default:
		return false
	}
}

func (r *Retriever) modeAvailable(mode string) bool {
	switch mode {
	case ModeKeyword:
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

func (r *Retriever) hybridSearch(ctx context.Context, query string, topK int, docID, projectID string) ([]Hit, error) {
	idx, err := r.index(ctx)
	if err != nil {
		return nil, err
	}
	kw := idx.score(query, docID)
	vecHits, err := r.vectorCandidates(ctx, query, topK*4, docID)
	if err != nil {
		return nil, err
	}

	maxKW := 0.0
	if len(kw) > 0 {
		maxKW = kw[0].score
	}
	maxVec := 0.0
	for _, v := range vecHits {
		if v.score > maxVec {
			maxVec = v.score
		}
	}

	merged := make(map[string]*Hit, len(kw)+len(vecHits))
	for _, s := range kw {
		h := hitFromChunk(s.chunk)
		if maxKW > 0 {
			h.KeywordScore = s.score / maxKW
		}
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
	}

	out := make([]Hit, 0, len(merged))
	for _, h := range merged {
		h.Score = r.cfg.VectorWeight*h.VectorScore + r.cfg.KeywordWeight*h.KeywordScore
		out = append(out, *h)
	}
	if r.graph != nil && r.cfg.GraphWeight > 0 {
		graphHits, gerr := r.graphSearch(ctx, query, topK, docID, projectID)
		if gerr == nil && len(graphHits) > 0 {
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
				gh.Score = r.cfg.GraphWeight * gh.GraphScore
				byChunk[gh.ChunkID] = len(out)
				out = append(out, gh)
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
	return out, nil
}

// graphSearch finds query-related entities (via entity vectors and lexical
// graph lookup), traverses the graph store and returns chunks supporting the
// matched entities/relations.
func (r *Retriever) graphSearch(ctx context.Context, query string, topK int, docID, projectID string) ([]Hit, error) {
	if r.graph == nil {
		return []Hit{}, nil
	}
	seedNames := make([]string, 0)
	seen := map[string]bool{}
	addSeed := func(name string) {
		name = strings.TrimSpace(name)
		key := chunking.NormalizeGraphName(name)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		seedNames = append(seedNames, name)
	}
	entities, err := r.graph.ListEntities(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("retrieval: list graph entities: %w", err)
	}
	queryLower := strings.ToLower(query)
	queryTokens := map[string]bool{}
	for _, tok := range strings.FieldsFunc(queryLower, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) {
		if len(tok) >= 3 {
			queryTokens[tok] = true
		}
	}
	// Prefer exact/lexical entity-name matches over semantic vector hits.
	// Otherwise unrelated top-K entity vectors can crowd out the entity
	// explicitly named in the question (for example "Fleet Manager").
	for _, e := range entities {
		if len(seedNames) >= r.cfg.GraphTopK*2 {
			break
		}
		norm := chunking.NormalizeGraphName(e.Name)
		if norm == "" {
			continue
		}
		if strings.Contains(queryLower, norm) || queryTokens[norm] {
			addSeed(e.Name)
			continue
		}
		for tok := range queryTokens {
			if strings.Contains(norm, tok) || strings.Contains(tok, norm) {
				addSeed(e.Name)
				break
			}
		}
	}
	// Use semantic entity-vector seeds only when no entity name matched the
	// query lexically.
	if len(seedNames) == 0 && r.embedder != nil && r.vector != nil {
		vecs, err := r.embedder.Embed(ctx, []string{query})
		if err == nil && len(vecs) == 1 {
			limit := r.cfg.GraphTopK * 2
			if limit < r.cfg.GraphTopK {
				limit = r.cfg.GraphTopK
			}
			if hits, qerr := r.vector.Query(ctx, chunking.NSEntitiesVDB, vecs[0], limit, nil); qerr == nil {
				for _, h := range hits {
					if name := metaString(h.Metadata, "name"); name != "" {
						addSeed(name)
					} else if strings.HasPrefix(h.ID, "entity:") {
						addSeed(strings.TrimPrefix(h.ID, "entity:"))
					}
				}
			}
		}
	}
	if len(seedNames) == 0 {
		return []Hit{}, nil
	}
	if len(seedNames) > r.cfg.GraphTopK*2 {
		seedNames = seedNames[:r.cfg.GraphTopK*2]
	}
	neighborEntities, relations, err := r.graph.GetNeighbors(ctx, projectID, seedNames, r.cfg.GraphMaxHops)
	if err != nil {
		return nil, fmt.Errorf("retrieval: graph neighbors: %w", err)
	}
	seedSet := map[string]bool{}
	for _, s := range seedNames {
		seedSet[chunking.NormalizeGraphName(s)] = true
	}
	chunkScores := map[string]float64{}
	chunkEntities := map[string]map[string]bool{}
	addSources := func(sourceIDs []string, score float64, entityName string) {
		for _, id := range sourceIDs {
			if id == "" {
				continue
			}
			chunkScores[id] += score
			if entityName != "" {
				if chunkEntities[id] == nil {
					chunkEntities[id] = map[string]bool{}
				}
				chunkEntities[id][entityName] = true
			}
		}
	}
	for _, e := range neighborEntities {
		score := 1.0
		if seedSet[chunking.NormalizeGraphName(e.Name)] {
			score = 2.0
		}
		addSources(e.SourceIDs, score, e.Name)
	}
	for _, rel := range relations {
		weight := rel.Weight
		if weight <= 0 {
			weight = 1
		}
		addSources(rel.SourceIDs, weight, rel.Source)
		addSources(rel.SourceIDs, weight, rel.Target)
	}
	if len(chunkScores) == 0 {
		return []Hit{}, nil
	}
	ids := make([]string, 0, len(chunkScores))
	for id := range chunkScores {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	chunks, err := r.loadChunks(ctx, ids)
	if err != nil {
		return nil, err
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
	return out, nil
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

// BuildContext renders retrieved chunks into a token-budgeted prompt context.
func BuildContext(hits []Hit, budget int, tok chunking.Tokenizer) (string, int) {
	if budget <= 0 {
		budget = 4000
	}
	if tok == nil {
		tok = chunking.RuneTokenizer{}
	}
	var b strings.Builder
	used := 0
	for i, h := range hits {
		header := fmt.Sprintf("[%d] %s (%s)\n", i+1, displayPath(h.FilePath), h.ChunkID)
		body := strings.TrimSpace(h.Content)
		cost := len(tok.Encode(header + body))
		if used+cost > budget {
			if used > 0 {
				break
			}
			// Always include a truncated first hit rather than nothing.
			body, cost = fitBody(tok, header, body, budget-used)
			if cost == 0 {
				break
			}
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(header)
		b.WriteString(body)
		used += cost
	}
	return b.String(), used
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
