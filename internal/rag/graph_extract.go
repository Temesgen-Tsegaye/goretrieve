package rag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"goretrieve/internal/chunking"
	"goretrieve/internal/llm"
)

const graphExtractionSystemPrompt = `You are a precise GraphRAG information extraction engine.
Extract the entities and relationships that are explicitly supported by the supplied text.
Return ONLY a JSON object with this exact shape:
{
  "entities": [{"name": "Entity name", "type": "person|organization|location|concept|document|other", "description": "short description grounded in the text"}],
  "relationships": [{"source": "Entity name", "target": "Entity name", "description": "how they are related", "keywords": ["keyword"], "weight": 1.0}]
}
Rules:
- Entity names must be canonical, short, and consistent between entities and relationships.
- Do not invent facts or entities not present in the text.
- If nothing can be extracted, return {"entities":[],"relationships":[]}.`

const graphGleaningSystemPrompt = `You are a precise GraphRAG information extraction engine performing a gleaning pass.
A previous pass already extracted some entities and relationships from the text. Find ONLY additional entities and relationships that were missed.
Return ONLY a JSON object with this exact shape:
{
  "entities": [{"name": "Entity name", "type": "person|organization|location|concept|document|other", "description": "short description grounded in the text"}],
  "relationships": [{"source": "Entity name", "target": "Entity name", "description": "how they are related", "keywords": ["keyword"], "weight": 1.0}]
}
Rules:
- Do not repeat entities or relationships that are already listed.
- Only include facts explicitly supported by the text.
- If nothing new can be extracted, return {"entities":[],"relationships":[]}.`

type graphExtractor struct {
	chat            *llm.Client
	mode            string
	maxChunks       int
	workers         int
	gleanings       int
	summaryLanguage string
	entityTypes     []string
	mergeSummary    bool
	cache           chunking.KVStore
	cacheEnabled    bool
}

func newGraphExtractor(chat *llm.Client, cache chunking.KVStore, cacheEnabled bool, cfg GraphConfig) chunking.GraphExtractor {
	mode := strings.ToLower(strings.TrimSpace(cfg.Extraction))
	switch mode {
	case "", "auto":
		mode = "auto"
	case "llm", "heuristic":
	case "off", "none", "disabled":
		return nil
	default:
		mode = "auto"
	}
	maxChunks := cfg.MaxChunksPerDoc
	if maxChunks < 0 {
		maxChunks = 0
	}
	workers := cfg.ExtractionWorkers
	if workers <= 0 {
		workers = 4
	}
	gleanings := cfg.MaxGleanings
	if gleanings < 0 {
		gleanings = 0
	}
	return &graphExtractor{
		chat:            chat,
		mode:            mode,
		maxChunks:       maxChunks,
		workers:         workers,
		gleanings:       gleanings,
		summaryLanguage: strings.TrimSpace(cfg.SummaryLanguage),
		entityTypes:     cleanKeywords(cfg.EntityTypes),
		mergeSummary:    cfg.MergeSummary,
		cache:           cache,
		cacheEnabled:    cacheEnabled && cache != nil,
	}
}

func (g *graphExtractor) systemPrompt() string {
	p := graphExtractionSystemPrompt
	if len(g.entityTypes) > 0 {
		p += "\n- Allowed entity types: " + strings.Join(g.entityTypes, ", ") + ". Use only these types."
	}
	if g.summaryLanguage != "" {
		p += "\n- Write all entity and relationship descriptions in " + g.summaryLanguage + "."
	}
	return p
}

func (g *graphExtractor) gleaningSystemPrompt() string {
	p := graphGleaningSystemPrompt
	if len(g.entityTypes) > 0 {
		p += "\n- Allowed entity types: " + strings.Join(g.entityTypes, ", ") + ". Use only these types."
	}
	if g.summaryLanguage != "" {
		p += "\n- Write all entity and relationship descriptions in " + g.summaryLanguage + "."
	}
	return p
}

func (g *graphExtractor) cacheKey(projectID, role, system, user string) string {
	model := ""
	if g.chat != nil {
		model = g.chat.Model()
	}
	sum := sha256.Sum256([]byte(model + "\x00" + role + "\x00" + system + "\x00" + user))
	return "llm:" + projectID + ":" + role + ":" + hex.EncodeToString(sum[:])
}

func (g *graphExtractor) completeCached(ctx context.Context, projectID, role, system, user string) (string, error) {
	if g.cacheEnabled && g.cache != nil {
		key := g.cacheKey(projectID, role, system, user)
		if raw, ok, err := g.cache.Get(ctx, chunking.NSLLMCache, key); err == nil && ok {
			var cached string
			if json.Unmarshal(raw, &cached) == nil && strings.TrimSpace(cached) != "" {
				return cached, nil
			}
			if strings.TrimSpace(string(raw)) != "" {
				return string(raw), nil
			}
		}
		reply, err := g.chat.Complete(ctx, system, user)
		if err != nil {
			return "", err
		}
		if data, merr := json.Marshal(reply); merr == nil {
			if err := g.cache.Upsert(ctx, chunking.NSLLMCache, map[string][]byte{key: data}); err == nil {
				_ = g.cache.Flush(ctx, chunking.NSLLMCache)
			}
		}
		return reply, nil
	}
	return g.chat.Complete(ctx, system, user)
}

// sampleChunkIDs keeps an evenly distributed subset (including first and last
// chunk) when a document produces more chunks than maxChunks.
func sampleChunkIDs(ids []string, maxChunks int) []string {
	if maxChunks <= 0 || len(ids) <= maxChunks {
		return ids
	}
	if maxChunks == 1 {
		return []string{ids[0]}
	}
	out := make([]string, 0, maxChunks)
	for i := 0; i < maxChunks; i++ {
		idx := int(float64(i) * float64(len(ids)-1) / float64(maxChunks-1))
		if len(out) > 0 && out[len(out)-1] == ids[idx] {
			continue
		}
		out = append(out, ids[idx])
	}
	return out
}

func (g *graphExtractor) Extract(ctx context.Context, doc chunking.FullDoc, chunks map[string]chunking.Chunk) ([]chunking.Entity, []chunking.Relation, error) {
	ids := make([]string, 0, len(chunks))
	for id := range chunks {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := chunks[ids[i]], chunks[ids[j]]
		if a.ChunkOrderIndex != b.ChunkOrderIndex {
			return a.ChunkOrderIndex < b.ChunkOrderIndex
		}
		return ids[i] < ids[j]
	})
	nonEmpty := ids[:0]
	for _, id := range ids {
		if strings.TrimSpace(chunks[id].Content) != "" {
			nonEmpty = append(nonEmpty, id)
		}
	}
	ids = nonEmpty
	if g.maxChunks > 0 && len(ids) > g.maxChunks {
		slog.Warn("graph extraction sampling chunks for large document",
			"file", doc.FilePath,
			"chunks", len(ids),
			"max_chunks", g.maxChunks)
		ids = sampleChunkIDs(ids, g.maxChunks)
	}
	useLLM := g.mode == "llm" || (g.mode == "auto" && g.chat != nil && g.chat.Available() == nil)
	if !useLLM && g.mode == "llm" {
		return nil, nil, errors.New("graph extraction mode is llm but no LLM is available")
	}
	start := time.Now()
	workers := 1
	if useLLM {
		workers = g.workers
		if workers > len(ids) {
			workers = len(ids)
		}
		if workers < 1 {
			workers = 1
		}
	}
	slog.Info("graph extraction start",
		"file", doc.FilePath,
		"chunks_total", len(chunks),
		"chunks_selected", len(ids),
		"mode", g.mode,
		"llm", useLLM,
		"gleanings", g.gleanings,
		"workers", workers,
	)
	entities := make([][]chunking.Entity, len(ids))
	relations := make([][]chunking.Relation, len(ids))
	if workers == 1 {
		for i, id := range ids {
			es, rs, err := g.extractOne(ctx, doc, chunks[id], useLLM)
			if err != nil {
				return nil, nil, err
			}
			entities[i], relations[i] = es, rs
		}
	} else {
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		jobs := make(chan int)
		var wg sync.WaitGroup
		var errOnce sync.Once
		var firstErr error
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobs {
					if runCtx.Err() != nil {
						return
					}
					es, rs, err := g.extractOne(runCtx, doc, chunks[ids[i]], true)
					if err != nil {
						errOnce.Do(func() {
							firstErr = err
							cancel()
						})
						return
					}
					entities[i], relations[i] = es, rs
				}
			}()
		}
		for i := range ids {
			select {
			case jobs <- i:
			case <-runCtx.Done():
				break
			}
			if runCtx.Err() != nil {
				break
			}
		}
		close(jobs)
		wg.Wait()
		if firstErr != nil {
			return nil, nil, firstErr
		}
	}
	var allEntities []chunking.Entity
	var allRelations []chunking.Relation
	for i := range ids {
		allEntities = append(allEntities, entities[i]...)
		allRelations = append(allRelations, relations[i]...)
	}
	slog.Info("graph extraction complete",
		"file", doc.FilePath,
		"entities", len(allEntities),
		"relations", len(allRelations),
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return allEntities, allRelations, nil
}

func (g *graphExtractor) extractOne(ctx context.Context, doc chunking.FullDoc, ch chunking.Chunk, useLLM bool) ([]chunking.Entity, []chunking.Relation, error) {
	if !useLLM {
		es, rs := extractGraphHeuristic(doc, ch)
		return es, rs, nil
	}
	es, rs, err := g.extractLLM(ctx, doc, ch)
	if err != nil {
		if g.mode == "llm" {
			return nil, nil, err
		}
		slog.Warn("graph LLM extraction failed; falling back to heuristic", "file", doc.FilePath, "chunk_id", ch.ChunkID, "error", err)
		es, rs = extractGraphHeuristic(doc, ch)
		return es, rs, nil
	}
	if g.gleanings > 0 {
		for pass := 0; pass < g.gleanings; pass++ {
			addE, addR, gerr := g.gleanLLM(ctx, doc, ch, es, rs)
			if gerr != nil {
				if g.mode == "llm" {
					return nil, nil, gerr
				}
				slog.Warn("graph gleaning pass failed; keeping first pass", "file", doc.FilePath, "chunk_id", ch.ChunkID, "pass", pass+1, "error", gerr)
				break
			}
			if len(addE) == 0 && len(addR) == 0 {
				break
			}
			es, rs = mergeChunkExtraction(es, rs, addE, addR)
		}
	}
	return es, rs, nil
}

type llmEntity struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	EntityType  string `json:"entity_type"`
	Description string `json:"description"`
}

type llmRelationship struct {
	Source      string   `json:"source"`
	Target      string   `json:"target"`
	Description string   `json:"description"`
	Keywords    []string `json:"keywords"`
	Weight      float64  `json:"weight"`
}

type llmGraphResponse struct {
	Entities      []llmEntity       `json:"entities"`
	Relationships []llmRelationship `json:"relationships"`
	Relations     []llmRelationship `json:"relations"`
}

func (g *graphExtractor) extractLLM(ctx context.Context, doc chunking.FullDoc, ch chunking.Chunk) ([]chunking.Entity, []chunking.Relation, error) {
	content := truncateGraphRunes(ch.Content, 6000)
	prompt := fmt.Sprintf("File: %s\nChunk: %s\n\nText:\n%s", doc.FilePath, ch.ChunkID, content)
	raw, err := g.completeCached(ctx, doc.ProjectID, "extract", g.systemPrompt(), prompt)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := parseGraphResponse(raw)
	if err != nil {
		return nil, nil, err
	}
	es, rs := g.convertGraphResponse(parsed, doc, ch)
	return es, rs, nil
}

func (g *graphExtractor) gleanLLM(ctx context.Context, doc chunking.FullDoc, ch chunking.Chunk, existingE []chunking.Entity, existingR []chunking.Relation) ([]chunking.Entity, []chunking.Relation, error) {
	content := truncateGraphRunes(ch.Content, 6000)
	foundEntities := make([]string, 0, len(existingE))
	for _, e := range existingE {
		foundEntities = append(foundEntities, e.Name)
	}
	foundRelations := make([]map[string]string, 0, len(existingR))
	for _, r := range existingR {
		foundRelations = append(foundRelations, map[string]string{"source": r.Source, "target": r.Target})
	}
	foundJSON, _ := json.Marshal(map[string]any{
		"entities":      foundEntities,
		"relationships": foundRelations,
	})
	prompt := fmt.Sprintf("File: %s\nChunk: %s\n\nAlready extracted:\n%s\n\nText:\n%s", doc.FilePath, ch.ChunkID, string(foundJSON), content)
	raw, err := g.completeCached(ctx, doc.ProjectID, fmt.Sprintf("glean-%d", len(existingE)+len(existingR)), g.gleaningSystemPrompt(), prompt)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := parseGraphResponse(raw)
	if err != nil {
		return nil, nil, err
	}
	es, rs := g.convertGraphResponse(parsed, doc, ch)
	return es, rs, nil
}

func (g *graphExtractor) convertGraphResponse(parsed llmGraphResponse, doc chunking.FullDoc, ch chunking.Chunk) ([]chunking.Entity, []chunking.Relation) {
	rels := parsed.Relationships
	if len(rels) == 0 {
		rels = parsed.Relations
	}
	entities := make([]chunking.Entity, 0, len(parsed.Entities))
	entityNames := map[string]string{}
	addEntity := func(name, typ, desc string) string {
		name = strings.TrimSpace(name)
		key := chunking.NormalizeGraphName(name)
		if key == "" {
			return ""
		}
		if existing, ok := entityNames[key]; ok {
			return existing
		}
		entityNames[key] = name
		entities = append(entities, chunking.Entity{
			Name:        name,
			Type:        strings.TrimSpace(typ),
			Description: truncateGraphRunes(strings.TrimSpace(desc), 600),
			SourceIDs:   []string{ch.ChunkID},
			FilePaths:   []string{doc.FilePath},
		})
		return name
	}
	for _, e := range parsed.Entities {
		typ := strings.TrimSpace(e.Type)
		if typ == "" {
			typ = strings.TrimSpace(e.EntityType)
		}
		addEntity(e.Name, typ, e.Description)
	}
	relations := make([]chunking.Relation, 0, len(rels))
	for _, r := range rels {
		sourceName := strings.TrimSpace(r.Source)
		targetName := strings.TrimSpace(r.Target)
		if sourceName == "" || targetName == "" || chunking.NormalizeGraphName(sourceName) == chunking.NormalizeGraphName(targetName) {
			continue
		}
		srcKey := chunking.NormalizeGraphName(sourceName)
		dstKey := chunking.NormalizeGraphName(targetName)
		if canonical, ok := entityNames[srcKey]; ok {
			sourceName = canonical
		} else {
			sourceName = addEntity(sourceName, "", "")
		}
		if canonical, ok := entityNames[dstKey]; ok {
			targetName = canonical
		} else {
			targetName = addEntity(targetName, "", "")
		}
		weight := r.Weight
		if weight <= 0 {
			weight = 1
		}
		relations = append(relations, chunking.Relation{
			Source:      sourceName,
			Target:      targetName,
			Description: truncateGraphRunes(strings.TrimSpace(r.Description), 600),
			Keywords:    cleanKeywords(r.Keywords),
			Weight:      weight,
			SourceIDs:   []string{ch.ChunkID},
			FilePaths:   []string{doc.FilePath},
		})
	}
	return entities, relations
}

func mergeChunkExtraction(baseE []chunking.Entity, baseR []chunking.Relation, addE []chunking.Entity, addR []chunking.Relation) ([]chunking.Entity, []chunking.Relation) {
	entIndex := map[string]int{}
	for i, e := range baseE {
		entIndex[chunking.NormalizeGraphName(e.Name)] = i
	}
	for _, e := range addE {
		key := chunking.NormalizeGraphName(e.Name)
		if idx, ok := entIndex[key]; ok {
			cur := &baseE[idx]
			if cur.Type == "" {
				cur.Type = e.Type
			}
			if e.Description != "" && !strings.Contains(cur.Description, e.Description) {
				if cur.Description == "" {
					cur.Description = e.Description
				} else {
					cur.Description += "\n" + e.Description
				}
			}
			if !containsStringSlice(cur.SourceIDs, e.SourceIDs) {
				cur.SourceIDs = mergeStringSlices(cur.SourceIDs, e.SourceIDs)
			}
			cur.FilePaths = mergeStringSlices(cur.FilePaths, e.FilePaths)
			continue
		}
		entIndex[key] = len(baseE)
		baseE = append(baseE, e)
	}
	relIndex := map[string]int{}
	for i, r := range baseR {
		relIndex[chunking.NormalizeGraphName(r.Source)+"\x00"+chunking.NormalizeGraphName(r.Target)] = i
	}
	for _, r := range addR {
		key := chunking.NormalizeGraphName(r.Source) + "\x00" + chunking.NormalizeGraphName(r.Target)
		if idx, ok := relIndex[key]; ok {
			cur := &baseR[idx]
			if r.Description != "" && !strings.Contains(cur.Description, r.Description) {
				if cur.Description == "" {
					cur.Description = r.Description
				} else {
					cur.Description += "\n" + r.Description
				}
			}
			cur.Keywords = appendUniqueStrings(cur.Keywords, r.Keywords...)
			cur.Keywords = cleanKeywords(cur.Keywords)
			if r.Weight > cur.Weight {
				cur.Weight = r.Weight
			}
			cur.FilePaths = mergeStringSlices(cur.FilePaths, r.FilePaths)
			continue
		}
		relIndex[key] = len(baseR)
		baseR = append(baseR, r)
	}
	return baseE, baseR
}

func containsStringSlice(haystack, needles []string) bool {
	if len(needles) == 0 {
		return true
	}
	for _, want := range needles {
		found := false
		for _, got := range haystack {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func mergeStringSlices(a, b []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, v := range list {
			v = strings.TrimSpace(v)
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func appendUniqueStrings(base []string, extra ...string) []string {
	return mergeStringSlices(base, extra)
}

// SummarizeEntity implements chunking.GraphSummarizer with the extraction
// LLM role.
func (g *graphExtractor) SummarizeEntity(ctx context.Context, name string, descriptions []string) (string, error) {
	if g == nil || !g.mergeSummary || g.chat == nil || g.chat.Available() != nil {
		return "", errors.New("graph summarizer unavailable")
	}
	system := "You merge multiple GraphRAG descriptions of the same entity into one concise, factual description. Preserve distinct facts, do not invent details, and return only the merged description text."
	if g.summaryLanguage != "" {
		system += " Write the merged description in " + g.summaryLanguage + "."
	}
	var b strings.Builder
	b.WriteString("Entity: " + name + "\nDescriptions:\n")
	for _, d := range descriptions {
		b.WriteString("- " + d + "\n")
	}
	out, err := g.completeCached(ctx, "", "merge-entity", system, b.String())
	if err != nil {
		return "", err
	}
	out = truncateGraphRunes(strings.TrimSpace(out), 1200)
	if out == "" {
		return "", errors.New("graph summarizer returned an empty summary")
	}
	return out, nil
}

// SummarizeRelation implements chunking.GraphSummarizer with the extraction
// LLM role.
func (g *graphExtractor) SummarizeRelation(ctx context.Context, source, target string, descriptions []string) (string, error) {
	if g == nil || !g.mergeSummary || g.chat == nil || g.chat.Available() != nil {
		return "", errors.New("graph summarizer unavailable")
	}
	system := "You merge multiple GraphRAG descriptions of the same relationship into one concise, factual description. Preserve distinct facts, do not invent details, and return only the merged description text."
	if g.summaryLanguage != "" {
		system += " Write the merged description in " + g.summaryLanguage + "."
	}
	var b strings.Builder
	b.WriteString("Relationship: " + source + " -> " + target + "\nDescriptions:\n")
	for _, d := range descriptions {
		b.WriteString("- " + d + "\n")
	}
	out, err := g.completeCached(ctx, "", "merge-relation", system, b.String())
	if err != nil {
		return "", err
	}
	out = truncateGraphRunes(strings.TrimSpace(out), 1200)
	if out == "" {
		return "", errors.New("graph summarizer returned an empty summary")
	}
	return out, nil
}

func parseGraphResponse(raw string) (llmGraphResponse, error) {
	var out llmGraphResponse
	text := strings.TrimSpace(raw)
	if idx := strings.Index(text, "{"); idx >= 0 {
		text = text[idx:]
	}
	if idx := strings.LastIndex(text, "}"); idx >= 0 {
		text = text[:idx+1]
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return llmGraphResponse{}, fmt.Errorf("parse graph extraction JSON: %w", err)
	}
	return out, nil
}

func cleanKeywords(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, kw := range in {
		kw = strings.TrimSpace(kw)
		if kw == "" {
			continue
		}
		key := strings.ToLower(kw)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, kw)
	}
	return out
}

func truncateGraphRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

var graphWordRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_'-]{2,}`)
var graphSentenceRE = regexp.MustCompile(`[.!?]+\s+|\n+`)

var graphStopwords = map[string]bool{
	"about": true, "above": true, "after": true, "again": true, "against": true, "also": true,
	"because": true, "been": true, "before": true, "being": true, "below": true, "between": true,
	"both": true, "cannot": true, "could": true, "does": true, "doing": true, "down": true,
	"during": true, "each": true, "from": true, "further": true, "have": true, "having": true,
	"here": true, "into": true, "itself": true, "just": true, "more": true, "most": true,
	"must": true, "only": true, "other": true, "ourselves": true, "over": true, "same": true,
	"should": true, "some": true, "such": true, "than": true, "that": true, "their": true,
	"theirs": true, "them": true, "themselves": true, "then": true, "there": true, "these": true,
	"they": true, "this": true, "those": true, "through": true, "under": true, "until": true,
	"very": true, "were": true, "what": true, "when": true, "where": true, "which": true,
	"while": true, "will": true, "with": true, "within": true, "would": true, "your": true,
	"yours": true, "yourself": true, "yourselves": true, "document": true, "documents": true,
	"content": true, "text": true, "section": true, "page": true, "chapter": true,
}

// extractGraphHeuristic provides a deterministic offline fallback for local
// development and tests when no LLM is configured. It extracts salient terms
// and co-occurrence relations from each chunk.
func extractGraphHeuristic(doc chunking.FullDoc, ch chunking.Chunk) ([]chunking.Entity, []chunking.Relation) {
	content := strings.TrimSpace(ch.Content)
	if content == "" {
		return nil, nil
	}
	type candidate struct {
		key       string
		display   string
		count     int
		firstPos  int
		firstSent string
	}
	candidates := map[string]*candidate{}
	sentences := graphSentenceRE.Split(content, -1)
	if len(sentences) == 0 {
		sentences = []string{content}
	}
	pos := 0
	for _, sentence := range sentences {
		sentence = strings.TrimSpace(sentence)
		if sentence == "" {
			continue
		}
		for _, word := range graphWordRE.FindAllString(sentence, -1) {
			key := strings.ToLower(word)
			if len(key) < 4 || graphStopwords[key] {
				pos++
				continue
			}
			cur := candidates[key]
			if cur == nil {
				cur = &candidate{key: key, display: key, firstPos: pos, firstSent: truncateGraphRunes(sentence, 260)}
				candidates[key] = cur
			}
			cur.count++
			pos++
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	list := make([]*candidate, 0, len(candidates))
	for _, c := range candidates {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		if list[i].firstPos != list[j].firstPos {
			return list[i].firstPos < list[j].firstPos
		}
		return list[i].key < list[j].key
	})
	maxEntities := 12
	if len(list) > maxEntities {
		list = list[:maxEntities]
	}
	entities := make([]chunking.Entity, 0, len(list))
	selected := map[string]bool{}
	for _, c := range list {
		selected[c.key] = true
		entities = append(entities, chunking.Entity{
			Name:        c.display,
			Type:        "concept",
			Description: c.firstSent,
			SourceIDs:   []string{ch.ChunkID},
			FilePaths:   []string{doc.FilePath},
		})
	}
	relations := make([]chunking.Relation, 0)
	relSeen := map[string]bool{}
	addRelation := func(a, b, description string) {
		if a == b || a == "" || b == "" {
			return
		}
		key := a + "\x00" + b
		if relSeen[key] {
			return
		}
		relSeen[key] = true
		relations = append(relations, chunking.Relation{
			Source:      a,
			Target:      b,
			Description: truncateGraphRunes(description, 260),
			Keywords:    []string{a, b},
			Weight:      1,
			SourceIDs:   []string{ch.ChunkID},
			FilePaths:   []string{doc.FilePath},
		})
	}
	for _, sentence := range sentences {
		sentence = strings.TrimSpace(sentence)
		if sentence == "" {
			continue
		}
		seen := map[string]bool{}
		terms := make([]string, 0, 4)
		for _, word := range graphWordRE.FindAllString(sentence, -1) {
			key := strings.ToLower(word)
			if !selected[key] || seen[key] {
				continue
			}
			seen[key] = true
			terms = append(terms, key)
			if len(terms) >= 4 {
				break
			}
		}
		for i := 0; i < len(terms); i++ {
			for j := i + 1; j < len(terms); j++ {
				addRelation(terms[i], terms[j], sentence)
			}
		}
	}
	if len(relations) == 0 && len(entities) >= 2 {
		addRelation(entities[0].Name, entities[1].Name, entities[0].Description)
	}
	return entities, relations
}
