package retrieval

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"

	"goretrieve/internal/chunking"
	"goretrieve/internal/embedding"
)

// globalSearch answers dataset-wide questions from compiled community reports
// and hierarchical summary tree nodes, then attaches supporting source chunks
// for citation-grounded answers.
func (r *Retriever) globalSearch(ctx context.Context, query string, topK int, docID, projectID string) ([]Hit, []SummaryHit, error) {
	if r.cfg.SummaryRefresher != nil {
		if err := r.cfg.SummaryRefresher.EnsureSummaryArtifacts(ctx, projectID); err != nil {
			slog.Warn("knowledge compilation refresh failed; using existing summaries", "project_id", projectID, "error", err)
		}
	}
	records := r.loadSummaryRecords(ctx, projectID)
	if docID != "" {
		filtered := records[:0]
		for _, rec := range records {
			if summaryMatchesDoc(rec, docID) {
				filtered = append(filtered, rec)
			}
		}
		records = filtered
	}
	if len(records) == 0 {
		return []Hit{}, nil, nil
	}
	byID := make(map[string]chunking.SummaryRecord, len(records))
	for _, rec := range records {
		byID[rec.ID] = rec
	}

	// Lexical summary scoring.
	queryTerms := embedding.QueryTerms(query)
	lexScores := make(map[string]float64, len(records))
	maxLex := 0.0
	if len(queryTerms) > 0 {
		for _, rec := range records {
			words := embedding.Words(rec.Title + " " + rec.Summary + " " + strings.Join(rec.EntityNames, " "))
			tf := map[string]int{}
			for _, w := range words {
				tf[w]++
			}
			score := 0.0
			for _, term := range queryTerms {
				if c := tf[term]; c > 0 {
					score += 1 + math.Log(1+float64(c))
				}
			}
			if score > 0 {
				lexScores[rec.ID] = score
				if score > maxLex {
					maxLex = score
				}
			}
		}
	}

	// Vector summary scoring from the compiled summary vector namespace.
	vecScores := map[string]float64{}
	if r.embedder != nil && r.vector != nil {
		vecs, err := r.embedder.Embed(ctx, []string{query})
		if err == nil && len(vecs) == 1 {
			limit := r.cfg.SummaryTopK * 4
			if limit < 24 {
				limit = 24
			}
			if limit > 100 {
				limit = 100
			}
			if hits, qerr := r.vector.Query(ctx, chunking.NSSummariesVDB, vecs[0], limit, nil); qerr == nil {
				maxVec := 0.0
				for _, h := range hits {
					if h.Score > maxVec {
						maxVec = h.Score
					}
				}
				for _, h := range hits {
					id := metaString(h.Metadata, "summary_id")
					if id == "" && strings.HasPrefix(h.ID, "summary:") {
						id = strings.TrimPrefix(h.ID, "summary:")
					}
					if _, ok := byID[id]; !ok {
						continue
					}
					score := math.Max(0, h.Score)
					if maxVec > 0 {
						score = score / maxVec
					}
					if score > vecScores[id] {
						vecScores[id] = score
					}
				}
			}
		}
	}

	type scoredSummary struct {
		rec   chunking.SummaryRecord
		score float64
	}
	all := make([]scoredSummary, 0, len(records))
	for _, rec := range records {
		vec := vecScores[rec.ID]
		lex := 0.0
		if maxLex > 0 {
			lex = lexScores[rec.ID] / maxLex
		}
		var score float64
		switch {
		case r.embedder != nil && r.vector != nil:
			score = 0.65*vec + 0.35*lex
		default:
			score = lex
		}
		if rec.ParentID == "" && (score > 0 || rec.Level > 0) {
			// Dataset root summaries are strong global-query evidence.
			score += 0.05
		}
		if score <= 0 {
			continue
		}
		all = append(all, scoredSummary{rec: rec, score: score})
	}
	if len(all) == 0 {
		// No signal: still surface dataset root summaries so global mode can
		// answer overview questions from compiled knowledge.
		for _, rec := range records {
			if rec.ParentID == "" {
				all = append(all, scoredSummary{rec: rec, score: 0.01})
			}
		}
	}
	if len(all) == 0 {
		return []Hit{}, nil, nil
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		if all[i].rec.Level != all[j].rec.Level {
			return all[i].rec.Level > all[j].rec.Level
		}
		return all[i].rec.ID < all[j].rec.ID
	})
	maxSelected := r.cfg.SummaryTopK
	if maxSelected <= 0 {
		maxSelected = r.cfg.DefaultTopK
		if maxSelected <= 0 {
			maxSelected = 6
		}
	}
	if len(all) > maxSelected {
		all = all[:maxSelected]
	}
	summaries := make([]SummaryHit, 0, len(all))
	for _, s := range all {
		summaries = append(summaries, SummaryHit{
			SummaryID: s.rec.ID,
			Kind:      s.rec.Kind,
			Level:     s.rec.Level,
			Title:     s.rec.Title,
			Summary:   s.rec.Summary,
			Score:     s.score,
			SourceIDs: s.rec.SourceIDs,
			FilePaths: s.rec.FilePaths,
		})
	}

	// Gather supporting source chunks across selected summaries for citations.
	if topK <= 0 {
		topK = r.cfg.DefaultTopK
	}
	if topK <= 0 {
		topK = 8
	}
	maxPer := topK / len(summaries)
	if maxPer < 1 {
		maxPer = 1
	}
	chunkScore := map[string]float64{}
	chunkOrder := make([]string, 0, topK)
	addChunkID := func(id string, score float64, limit int) {
		if id == "" || len(chunkOrder) >= topK {
			return
		}
		if _, exists := chunkScore[id]; exists {
			return
		}
		if limit > 0 && len(chunkOrder) >= limit {
			return
		}
		chunkScore[id] = score
		chunkOrder = append(chunkOrder, id)
	}
	for _, s := range all {
		count := 0
		for _, id := range s.rec.SourceIDs {
			if chunkScore[id] > 0 {
				continue
			}
			addChunkID(id, s.score, 0)
			count++
			if count >= maxPer || len(chunkOrder) >= topK {
				break
			}
		}
	}
	if len(chunkOrder) < topK {
		for _, s := range all {
			for _, id := range s.rec.SourceIDs {
				addChunkID(id, s.score, topK)
				if len(chunkOrder) >= topK {
					break
				}
			}
			if len(chunkOrder) >= topK {
				break
			}
		}
	}
	if len(chunkOrder) == 0 {
		return []Hit{}, summaries, nil
	}
	chunks, err := r.loadChunks(ctx, chunkOrder)
	if err != nil {
		return nil, nil, err
	}
	hits := make([]Hit, 0, len(chunkOrder))
	for _, id := range chunkOrder {
		ch, ok := chunks[id]
		if !ok {
			continue
		}
		if docID != "" && ch.FullDocID != docID {
			continue
		}
		h := hitFromChunk(ch)
		h.Score = chunkScore[id]
		hits = append(hits, h)
	}
	if len(hits) > topK {
		hits = hits[:topK]
	}
	return hits, summaries, nil
}

func (r *Retriever) loadSummaryRecords(ctx context.Context, projectID string) []chunking.SummaryRecord {
	var out []chunking.SummaryRecord
	read := func(ns string, include func(chunking.SummaryRecord) bool) {
		items, err := r.kv.List(ctx, ns, "")
		if err != nil {
			slog.Warn("load summary artifacts failed", "namespace", ns, "error", err)
			return
		}
		for _, raw := range items {
			var rec chunking.SummaryRecord
			if json.Unmarshal(raw, &rec) != nil || rec.ID == "" {
				continue
			}
			if include == nil || include(rec) {
				out = append(out, rec)
			}
		}
	}
	read(chunking.NSCommunitySummaries, nil)
	read(chunking.NSSummaryTree, func(rec chunking.SummaryRecord) bool { return rec.Level >= 1 })
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].Level != out[j].Level {
			return out[i].Level < out[j].Level
		}
		return out[i].ID < out[j].ID
	})
	_ = projectID
	return out
}

func summaryMatchesDoc(rec chunking.SummaryRecord, docID string) bool {
	docID = strings.TrimSpace(docID)
	if docID == "" {
		return true
	}
	if len(rec.SourceIDs) == 0 {
		return false
	}
	// Require every source chunk to belong to the filtered document so a
	// dataset-level root summary cannot leak other documents' content.
	for _, id := range rec.SourceIDs {
		if id == docID || strings.HasPrefix(id, docID+"-") || strings.HasPrefix(id, docID+":") {
			continue
		}
		return false
	}
	return true
}

// BuildContextFull renders graph evidence, compiled summaries and chunks into
// a token-budgeted prompt context.
func BuildContextFull(hits []Hit, budget int, tok chunking.Tokenizer, graph *GraphContext, summaries []SummaryHit) (string, int) {
	if budget <= 0 {
		budget = 4000
	}
	if tok == nil {
		tok = chunking.RuneTokenizer{}
	}
	var b strings.Builder
	used := 0
	if graph != nil {
		if gtext := formatGraphContext(graph); gtext != "" {
			maxGraph := budget / 3
			if len(hits) == 0 && len(summaries) == 0 {
				maxGraph = budget
			}
			if maxGraph > 0 {
				trimmed, cost := fitBody(tok, "", gtext, maxGraph)
				trimmed = strings.TrimSpace(trimmed)
				if trimmed != "" && cost > 0 {
					b.WriteString(trimmed)
					used += cost
				}
			}
		}
	}
	if len(summaries) > 0 && used < budget {
		if stext := formatSummaries(summaries); stext != "" {
			available := budget - used
			maxSummary := available
			if len(hits) > 0 {
				maxSummary = available / 2
			}
			if maxSummary > 0 {
				trimmed, cost := fitBody(tok, "", stext, maxSummary)
				trimmed = strings.TrimSpace(trimmed)
				if trimmed != "" && cost > 0 {
					if b.Len() > 0 {
						b.WriteString("\n\n")
					}
					b.WriteString(trimmed)
					used += cost
				}
			}
		}
	}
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

func formatSummaries(summaries []SummaryHit) string {
	if len(summaries) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Dataset knowledge summaries:\n")
	for _, s := range summaries {
		title := strings.TrimSpace(s.Title)
		if title == "" {
			title = s.SummaryID
		}
		fmt.Fprintf(&b, "### %s (%s, level %d)\n%s\n", title, s.Kind, s.Level, strings.TrimSpace(s.Summary))
	}
	return strings.TrimSpace(b.String())
}
