package rag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"goretrieve/internal/chunking"
	"goretrieve/internal/llm"
)

const compilationSystemPrompt = `You are a knowledge compilation engine for a RAG system.
Convert the supplied source material into a concise, factual, self-contained knowledge artifact.
Preserve key entities, facts, dates, numbers and relationships. Do not invent details.
Return ONLY a JSON object with this exact shape:
{"title": "short artifact title", "summary": "concise self-contained summary"}`

type summaryGenerator struct {
	chat         *llm.Client
	kv           chunking.KVStore
	cacheEnabled bool
	projectID    string
	usedLLM      bool
}

func (g *summaryGenerator) generate(ctx context.Context, kind, instruction, content, fallbackTitle, fallbackSummary string) (string, string) {
	fallbackTitle = truncateRunesString(strings.TrimSpace(fallbackTitle), 180)
	if fallbackTitle == "" {
		fallbackTitle = "Summary"
	}
	fallbackSummary = truncateRunesString(strings.TrimSpace(fallbackSummary), 2400)
	if fallbackSummary == "" {
		fallbackSummary = fallbackTitle
	}
	if g == nil || g.chat == nil || g.chat.Available() != nil {
		return fallbackTitle, fallbackSummary
	}
	prompt := strings.TrimSpace(instruction) + "\n\n" + strings.TrimSpace(content)
	type summaryOut struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	}
	model := g.chat.Model()
	cacheKey := ""
	if g.kv != nil && g.cacheEnabled {
		cacheKey = cacheStoreKey(g.projectID, "compile-"+kind, model, prompt)
		var cached summaryOut
		if cacheGetJSON(ctx, g.kv, cacheKey, &cached) {
			cached.Title = truncateRunesString(strings.TrimSpace(cached.Title), 180)
			cached.Summary = truncateRunesString(strings.TrimSpace(cached.Summary), 2400)
			if cached.Title != "" && cached.Summary != "" {
				return cached.Title, cached.Summary
			}
		}
	}
	raw, err := g.chat.Complete(ctx, compilationSystemPrompt, prompt)
	if err != nil {
		slog.Warn("knowledge compilation LLM summary failed; using deterministic fallback", "kind", kind, "error", err)
		return fallbackTitle, fallbackSummary
	}
	var out summaryOut
	text := strings.TrimSpace(raw)
	if idx := strings.Index(text, "{"); idx >= 0 {
		text = text[idx:]
	}
	if idx := strings.LastIndex(text, "}"); idx >= 0 {
		text = text[:idx+1]
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		slog.Warn("knowledge compilation LLM summary parse failed; using deterministic fallback", "kind", kind, "error", err)
		return fallbackTitle, fallbackSummary
	}
	out.Title = truncateRunesString(strings.TrimSpace(out.Title), 180)
	out.Summary = truncateRunesString(strings.TrimSpace(out.Summary), 2400)
	if out.Title == "" || out.Summary == "" {
		return fallbackTitle, fallbackSummary
	}
	g.usedLLM = true
	if g.kv != nil && g.cacheEnabled && cacheKey != "" {
		_ = cacheSetJSON(ctx, g.kv, cacheKey, out)
	}
	return out.Title, out.Summary
}

// compileCommunities builds hierarchical graph community summaries at the
// dataset level. The graph is partitioned with hierarchical Louvain; each
// community gets an LLM (or deterministic fallback) summary and child links,
// and multiple top-level communities are rolled up into a dataset overview.
func compileCommunities(ctx context.Context, gen *summaryGenerator, entities []chunking.Entity, relations []chunking.Relation, cfg CompilationConfig) []chunking.SummaryRecord {
	if ctx.Err() != nil || len(entities) == 0 && len(relations) == 0 {
		return nil
	}
	nodeMap := map[string]chunking.Entity{}
	for _, e := range entities {
		name := strings.TrimSpace(e.Name)
		key := chunking.NormalizeGraphName(name)
		if key == "" {
			continue
		}
		if _, ok := nodeMap[key]; !ok {
			e.Name = name
			nodeMap[key] = e
		}
	}
	type relEntry struct {
		srcKey, dstKey string
		rel            chunking.Relation
	}
	var rels []relEntry
	for _, r := range relations {
		sk := chunking.NormalizeGraphName(r.Source)
		dk := chunking.NormalizeGraphName(r.Target)
		if sk == "" || dk == "" || sk == dk {
			continue
		}
		if _, ok := nodeMap[sk]; !ok {
			nodeMap[sk] = chunking.Entity{Name: strings.TrimSpace(r.Source), SourceIDs: r.SourceIDs, FilePaths: r.FilePaths}
		}
		if _, ok := nodeMap[dk]; !ok {
			nodeMap[dk] = chunking.Entity{Name: strings.TrimSpace(r.Target), SourceIDs: r.SourceIDs, FilePaths: r.FilePaths}
		}
		rels = append(rels, relEntry{srcKey: sk, dstKey: dk, rel: r})
	}
	if len(nodeMap) == 0 {
		return nil
	}
	keys := make([]string, 0, len(nodeMap))
	for k := range nodeMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	idxByKey := make(map[string]int, len(keys))
	for i, k := range keys {
		idxByKey[k] = i
	}
	deg := make([]int, len(keys))
	for _, re := range rels {
		if a, ok := idxByKey[re.srcKey]; ok {
			deg[a]++
		}
		if b, ok := idxByKey[re.dstKey]; ok {
			deg[b]++
		}
	}
	activeIdx := make([]int, 0, len(keys))
	activePos := make(map[int]int, len(keys))
	for i := range keys {
		if deg[i] > 0 {
			activePos[i] = len(activeIdx)
			activeIdx = append(activeIdx, i)
		}
	}
	var levels []communityLevel
	if len(activeIdx) == 0 {
		levels = []communityLevel{{Assign: make([]int, len(keys)), Count: 1}}
		activeIdx = make([]int, len(keys))
		activePos = make(map[int]int, len(keys))
		for i := range keys {
			activeIdx[i] = i
			activePos[i] = i
		}
	} else {
		activeEdges := make([]communityEdge, 0, len(rels))
		for _, re := range rels {
			ia, oka := activePos[idxByKey[re.srcKey]]
			ib, okb := activePos[idxByKey[re.dstKey]]
			if !oka || !okb || ia == ib {
				continue
			}
			w := re.rel.Weight
			if w <= 0 {
				w = 1
			}
			activeEdges = append(activeEdges, communityEdge{a: ia, b: ib, weight: w})
		}
		maxLevels := cfg.MaxLevels
		if maxLevels < 1 {
			maxLevels = 1
		}
		levels = hierarchicalCommunities(len(activeIdx), activeEdges, maxLevels)
		if len(levels) == 0 {
			levels = []communityLevel{{Assign: make([]int, len(activeIdx)), Count: 1}}
		}
	}

	recordsByLevel := make([][]chunking.SummaryRecord, len(levels))
	for li, lv := range levels {
		k := lv.Count
		if k <= 0 {
			continue
		}
		members := make([][]int, k)
		for ai, c := range lv.Assign {
			if c >= 0 && c < k {
				members[c] = append(members[c], activeIdx[ai])
			}
		}
		prevParent := map[int]int{}
		if li > 0 {
			prev := levels[li-1]
			for ai, prevC := range prev.Assign {
				curC := lv.Assign[ai]
				if curC >= 0 && curC < k {
					if _, ok := prevParent[prevC]; !ok {
						prevParent[prevC] = curC
					}
				}
			}
		}
		curRecords := make([]chunking.SummaryRecord, k)
		for c := 0; c < k; c++ {
			if len(members[c]) == 0 {
				continue
			}
			memberSet := make(map[string]bool, len(members[c]))
			entityNames := make([]string, 0, len(members[c]))
			sourceSet := map[string]bool{}
			fileSet := map[string]bool{}
			for _, ni := range members[c] {
				key := keys[ni]
				memberSet[key] = true
				e := nodeMap[key]
				entityNames = append(entityNames, e.Name)
				for _, id := range e.SourceIDs {
					sourceSet[id] = true
				}
				for _, fp := range e.FilePaths {
					fileSet[fp] = true
				}
			}
			sort.Strings(entityNames)
			var internal []chunking.Relation
			for _, re := range rels {
				if memberSet[re.srcKey] && memberSet[re.dstKey] {
					internal = append(internal, re.rel)
					for _, id := range re.rel.SourceIDs {
						sourceSet[id] = true
					}
					for _, fp := range re.rel.FilePaths {
						fileSet[fp] = true
					}
				}
			}
			var prompt strings.Builder
			if li == 0 {
				fmt.Fprintf(&prompt, "Community at level %d with %d entities and %d internal relationships.\nEntities:\n", li+1, len(entityNames), len(internal))
				for i, ni := range members[c] {
					if i >= 80 {
						break
					}
					e := nodeMap[keys[ni]]
					fmt.Fprintf(&prompt, "- %s", e.Name)
					if strings.TrimSpace(e.Type) != "" {
						fmt.Fprintf(&prompt, " (%s)", strings.TrimSpace(e.Type))
					}
					if strings.TrimSpace(e.Description) != "" {
						fmt.Fprintf(&prompt, ": %s", truncateRunesString(strings.TrimSpace(e.Description), 300))
					}
					prompt.WriteByte('\n')
				}
				if len(internal) > 0 {
					prompt.WriteString("Internal relationships:\n")
					for i, r := range internal {
						if i >= 120 {
							break
						}
						fmt.Fprintf(&prompt, "- %s -> %s", r.Source, r.Target)
						if strings.TrimSpace(r.Description) != "" {
							fmt.Fprintf(&prompt, ": %s", truncateRunesString(strings.TrimSpace(r.Description), 240))
						}
						if len(r.Keywords) > 0 {
							fmt.Fprintf(&prompt, " [%s]", strings.Join(r.Keywords, ", "))
						}
						prompt.WriteByte('\n')
					}
				}
			} else {
				prompt.WriteString("Child community summaries:\n")
				if li-1 < len(recordsByLevel) {
					for pc := range recordsByLevel[li-1] {
						if prevParent[pc] != c {
							continue
						}
						cr := recordsByLevel[li-1][pc]
						if cr.ID == "" {
							continue
						}
						fmt.Fprintf(&prompt, "## %s\n%s\n\n", cr.Title, cr.Summary)
						if prompt.Len() > 10000 {
							break
						}
					}
				}
				if len(entityNames) > 0 {
					fmt.Fprintf(&prompt, "Key entities: %s\n", strings.Join(firstNStrings(entityNames, 24), ", "))
				}
			}
			fallbackTitle := communityFallbackTitle(entityNames)
			fallbackSummary := communityFallbackSummary(entityNames, internal)
			if li > 0 && li-1 < len(recordsByLevel) {
				var childSummaries []string
				for pc := range recordsByLevel[li-1] {
					if prevParent[pc] == c && recordsByLevel[li-1][pc].ID != "" {
						childSummaries = append(childSummaries, recordsByLevel[li-1][pc].Summary)
					}
				}
				if len(childSummaries) > 0 {
					fallbackSummary = truncateRunesString(strings.Join(childSummaries, "\n"), 2000)
					fallbackTitle = fmt.Sprintf("Community synthesis (%d topics)", len(childSummaries))
				}
			}
			instruction := "Create a concise GraphRAG community report summarizing the key entities, relationships and themes in this community. Keep it factual and self-contained."
			title, summary := gen.generate(ctx, "community", instruction, truncateRunesString(strings.TrimSpace(prompt.String()), 11000), fallbackTitle, fallbackSummary)
			curRecords[c] = chunking.SummaryRecord{
				ID:            fmt.Sprintf("community-l%d-%03d", li+1, c),
				Kind:          chunking.SummaryKindCommunity,
				Level:         li + 1,
				Title:         title,
				Summary:       summary,
				EntityNames:   entityNames,
				RelationCount: len(internal),
				SourceIDs:     sortedSetKeys(sourceSet),
				FilePaths:     sortedSetKeys(fileSet),
			}
		}
		if li > 0 {
			for pc := range recordsByLevel[li-1] {
				child := &recordsByLevel[li-1][pc]
				if child.ID == "" {
					continue
				}
				parentC, ok := prevParent[pc]
				if !ok || parentC < 0 || parentC >= len(curRecords) || curRecords[parentC].ID == "" {
					continue
				}
				child.ParentID = curRecords[parentC].ID
				curRecords[parentC].ChildIDs = append(curRecords[parentC].ChildIDs, child.ID)
			}
		}
		recordsByLevel[li] = curRecords
	}

	topNonEmpty := []int{}
	if len(recordsByLevel) > 0 {
		last := recordsByLevel[len(recordsByLevel)-1]
		for i := range last {
			if last[i].ID != "" {
				topNonEmpty = append(topNonEmpty, i)
			}
		}
	}
	if len(topNonEmpty) == 0 {
		return nil
	}
	flatten := func(extra *chunking.SummaryRecord) []chunking.SummaryRecord {
		var all []chunking.SummaryRecord
		for _, lvl := range recordsByLevel {
			for _, r := range lvl {
				if r.ID != "" {
					all = append(all, r)
				}
			}
		}
		if extra != nil {
			all = append(all, *extra)
		}
		sort.SliceStable(all, func(i, j int) bool {
			if all[i].Level != all[j].Level {
				return all[i].Level < all[j].Level
			}
			return all[i].ID < all[j].ID
		})
		return all
	}
	if len(topNonEmpty) == 1 {
		return flatten(nil)
	}

	// Multiple top-level communities: roll them up into a dataset overview.
	allEntityNames := make([]string, 0, len(keys))
	sourceSet := map[string]bool{}
	fileSet := map[string]bool{}
	for _, key := range keys {
		e := nodeMap[key]
		allEntityNames = append(allEntityNames, e.Name)
		for _, id := range e.SourceIDs {
			sourceSet[id] = true
		}
		for _, fp := range e.FilePaths {
			fileSet[fp] = true
		}
	}
	for _, re := range rels {
		for _, id := range re.rel.SourceIDs {
			sourceSet[id] = true
		}
		for _, fp := range re.rel.FilePaths {
			fileSet[fp] = true
		}
	}
	sort.Strings(allEntityNames)
	topLevel := recordsByLevel[len(recordsByLevel)-1]
	var prompt strings.Builder
	prompt.WriteString("Dataset-level overview built from the top-level community summaries below.\n\n")
	root := chunking.SummaryRecord{
		ID:            "community-root",
		Kind:          chunking.SummaryKindCommunity,
		Level:         len(levels) + 1,
		EntityNames:   allEntityNames,
		RelationCount: len(rels),
		SourceIDs:     sortedSetKeys(sourceSet),
		FilePaths:     sortedSetKeys(fileSet),
	}
	fallbackParts := make([]string, 0, len(topNonEmpty))
	for _, i := range topNonEmpty {
		cr := topLevel[i]
		fmt.Fprintf(&prompt, "## %s\n%s\n\n", cr.Title, cr.Summary)
		fallbackParts = append(fallbackParts, cr.Summary)
		topLevel[i].ParentID = root.ID
		root.ChildIDs = append(root.ChildIDs, cr.ID)
	}
	title, summary := gen.generate(ctx, "community",
		"Create a dataset-level overview synthesizing the top-level theme communities. Highlight the main themes, major entities and cross-community relationships.",
		truncateRunesString(strings.TrimSpace(prompt.String()), 11000),
		"Dataset overview",
		truncateRunesString(strings.Join(fallbackParts, "\n"), 2200))
	root.Title = title
	root.Summary = summary
	recordsByLevel[len(recordsByLevel)-1] = topLevel
	return flatten(&root)
}

func communityFallbackTitle(entityNames []string) string {
	if len(entityNames) == 0 {
		return "Community summary"
	}
	if len(entityNames) <= 3 {
		return strings.Join(entityNames, ", ")
	}
	return strings.Join(entityNames[:3], ", ") + fmt.Sprintf(" +%d more", len(entityNames)-3)
}

func communityFallbackSummary(entityNames []string, internal []chunking.Relation) string {
	var b strings.Builder
	if len(entityNames) > 0 {
		b.WriteString("Community covering ")
		b.WriteString(strings.Join(firstNStrings(entityNames, 10), ", "))
		if len(entityNames) > 10 {
			fmt.Fprintf(&b, " and %d more entities", len(entityNames)-10)
		}
		b.WriteString(".")
	}
	if len(internal) > 0 {
		b.WriteString(" Relationships: ")
		for i, r := range internal {
			if i >= 8 {
				fmt.Fprintf(&b, " (+%d more)", len(internal)-8)
				break
			}
			if i > 0 {
				b.WriteString("; ")
			}
			fmt.Fprintf(&b, "%s -> %s", r.Source, r.Target)
			if strings.TrimSpace(r.Description) != "" {
				fmt.Fprintf(&b, " (%s)", truncateRunesString(strings.TrimSpace(r.Description), 120))
			}
		}
		b.WriteString(".")
	}
	if b.Len() == 0 {
		return "Community summary"
	}
	return truncateRunesString(b.String(), 1800)
}

func firstNStrings(in []string, n int) []string {
	if n <= 0 || len(in) <= n {
		return append([]string(nil), in...)
	}
	return append([]string(nil), in[:n]...)
}

func sortedSetKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		if strings.TrimSpace(k) != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// ---- Hierarchical summary tree (RAPTOR-style) ----

type treeBuildNode struct {
	recIdx int
	text   string
	embed  []float32
}

func chunkTitle(ch chunking.Chunk, idx int) string {
	if ch.Heading != nil && strings.TrimSpace(ch.Heading.Heading) != "" {
		return strings.TrimSpace(ch.Heading.Heading)
	}
	base := filepath.Base(strings.TrimSpace(ch.FilePath))
	if base == "" || base == "." || base == "/" {
		base = "document"
	}
	return fmt.Sprintf("%s · chunk %d", base, ch.ChunkOrderIndex+1)
}

func (e *Engine) embedCompileTexts(ctx context.Context, texts []string) ([][]float32, error) {
	if e.embedder == nil {
		return nil, errors.New("rag: embedder is not configured")
	}
	if len(texts) == 0 {
		return nil, nil
	}
	batch := e.cfg.Embedding.BatchSize
	if batch <= 0 {
		batch = 64
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += batch {
		end := start + batch
		if end > len(texts) {
			end = len(texts)
		}
		part, err := e.embedder.Embed(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	if len(out) != len(texts) {
		return nil, fmt.Errorf("rag: embedder returned %d vectors for %d texts", len(out), len(texts))
	}
	return out, nil
}

type treeClusteringNode struct {
	text  string // leaf chunk content or internal summary text
	embed []float32
}

// clusterTreeNodes groups nodes into at most ceil(n/fanout) clusters using
// deterministic spherical k-means on node embeddings, falling back to
// contiguous balanced grouping when embeddings are unavailable.
func clusterTreeNodes(nodes []treeClusteringNode, fanout int) [][]int {
	n := len(nodes)
	if n == 0 {
		return nil
	}
	if n == 1 {
		return [][]int{{0}}
	}
	if fanout < 2 {
		fanout = 2
	}
	targetK := (n + fanout - 1) / fanout
	if targetK < 1 {
		targetK = 1
	}
	if targetK >= n {
		targetK = n
	}
	fallback := func() [][]int {
		out := make([][]int, 0, targetK)
		base := n / targetK
		rem := n % targetK
		idx := 0
		for c := 0; c < targetK; c++ {
			size := base
			if c < rem {
				size++
			}
			if size == 0 {
				continue
			}
			group := make([]int, 0, size)
			for j := 0; j < size && idx < n; j++ {
				group = append(group, idx)
				idx++
			}
			if len(group) > 0 {
				out = append(out, group)
			}
		}
		return out
	}
	dim := 0
	vecs := make([][]float32, n)
	for i := range nodes {
		if len(nodes[i].embed) == 0 {
			return fallback()
		}
		if dim == 0 {
			dim = len(nodes[i].embed)
		}
		if len(nodes[i].embed) != dim {
			return fallback()
		}
		vecs[i] = nodes[i].embed
	}
	// Deterministic farthest-first initialization.
	centers := make([][]float32, 0, targetK)
	centers = append(centers, append([]float32(nil), vecs[0]...))
	for len(centers) < targetK {
		bestIdx := 0
		bestDist := -1.0
		for i := 0; i < n; i++ {
			minDist := math.Inf(1)
			for _, c := range centers {
				d := 1 - cosineF32(vecs[i], c)
				if d < minDist {
					minDist = d
				}
			}
			if minDist > bestDist+1e-12 {
				bestDist = minDist
				bestIdx = i
			}
		}
		centers = append(centers, append([]float32(nil), vecs[bestIdx]...))
	}
	assign := make([]int, n)
	for i := range assign {
		assign[i] = -1
	}
	for iter := 0; iter < 12; iter++ {
		changed := false
		for i := 0; i < n; i++ {
			bestC := 0
			bestSim := math.Inf(-1)
			for c := range centers {
				s := cosineF32(vecs[i], centers[c])
				if s > bestSim+1e-12 {
					bestSim = s
					bestC = c
				}
			}
			if assign[i] != bestC {
				assign[i] = bestC
				changed = true
			}
		}
		sums := make([][]float64, len(centers))
		counts := make([]int, len(centers))
		for c := range centers {
			sums[c] = make([]float64, dim)
		}
		for i, c := range assign {
			counts[c]++
			for d, v := range vecs[i] {
				sums[c][d] += float64(v)
			}
		}
		for c := range centers {
			if counts[c] == 0 {
				continue
			}
			for d := range centers[c] {
				centers[c][d] = float32(sums[c][d] / float64(counts[c]))
			}
		}
		if !changed {
			break
		}
	}
	groups := make([][]int, len(centers))
	for i, c := range assign {
		if c >= 0 && c < len(groups) {
			groups[c] = append(groups[c], i)
		}
	}
	out := make([][]int, 0, len(groups))
	for _, g := range groups {
		if len(g) > 0 {
			out = append(out, g)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i]) == 0 || len(out[j]) == 0 {
			return len(out[i]) > len(out[j])
		}
		return out[i][0] < out[j][0]
	})
	if len(out) == 0 {
		return fallback()
	}
	return out
}

func cosineF32(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// buildSummaryTree builds a RAPTOR-style hierarchical summary tree over all
// chunks of a project. Leaves reference chunks; internal nodes summarize
// clustered children; the final node summarizes the whole dataset.
func (e *Engine) buildSummaryTree(ctx context.Context, gen *summaryGenerator, chunks []chunking.Chunk, cfg CompilationConfig) []chunking.SummaryRecord {
	if len(chunks) == 0 {
		return nil
	}
	fanout := cfg.TreeFanout
	if fanout < 2 {
		fanout = 2
	}
	maxLevels := cfg.MaxLevels
	if maxLevels < 1 {
		maxLevels = 1
	}

	records := make([]chunking.SummaryRecord, 0, len(chunks)*2)
	nodes := make([]*treeBuildNode, 0, len(chunks))
	for i, ch := range chunks {
		content := strings.TrimSpace(ch.Content)
		if content == "" {
			continue
		}
		rec := chunking.SummaryRecord{
			ID:        fmt.Sprintf("tree-l00-%04d", i),
			Kind:      chunking.SummaryKindTree,
			Level:     0,
			Title:     chunkTitle(ch, i),
			Summary:   truncateRunesString(content, 1200),
			SourceIDs: []string{ch.ChunkID},
			FilePaths: []string{ch.FilePath},
		}
		if strings.TrimSpace(ch.FilePath) == "" {
			rec.FilePaths = nil
		}
		records = append(records, rec)
		nodes = append(nodes, &treeBuildNode{recIdx: len(records) - 1, text: content})
	}
	if len(nodes) == 0 {
		return nil
	}
	embedNodes := func(targets []*treeBuildNode) {
		if e.embedder == nil || len(targets) == 0 {
			return
		}
		texts := make([]string, len(targets))
		for i, n := range targets {
			texts[i] = n.text
		}
		vecs, err := e.embedCompileTexts(ctx, texts)
		if err != nil {
			slog.Warn("summary tree embedding failed; using contiguous grouping", "error", err)
			return
		}
		for i, n := range targets {
			if i < len(vecs) {
				n.embed = vecs[i]
			}
		}
	}
	embedNodes(nodes)

	createParent := func(parentID string, level int, children []*treeBuildNode) *treeBuildNode {
		childIDs := make([]string, 0, len(children))
		sourceSet := map[string]bool{}
		fileSet := map[string]bool{}
		var prompt strings.Builder
		var fallbackParts []string
		for _, child := range children {
			rec := records[child.recIdx]
			childIDs = append(childIDs, rec.ID)
			for _, id := range rec.SourceIDs {
				sourceSet[id] = true
			}
			for _, fp := range rec.FilePaths {
				fileSet[fp] = true
			}
			if rec.Level == 0 {
				fmt.Fprintf(&prompt, "## Source chunk: %s\n%s\n\n", rec.Title, truncateRunesString(strings.TrimSpace(child.text), 1800))
				fallbackParts = append(fallbackParts, truncateRunesString(strings.TrimSpace(child.text), 500))
			} else {
				fmt.Fprintf(&prompt, "## Summary node: %s\n%s\n\n", rec.Title, rec.Summary)
				fallbackParts = append(fallbackParts, rec.Summary)
			}
			if prompt.Len() > 11000 {
				break
			}
		}
		fallbackTitle := fmt.Sprintf("Summary of %d sections", len(children))
		if len(children) == 1 {
			fallbackTitle = records[children[0].recIdx].Title
			if strings.TrimSpace(fallbackTitle) == "" {
				fallbackTitle = "Section summary"
			}
		}
		fallbackSummary := truncateRunesString(strings.Join(fallbackParts, "\n"), 2200)
		title, summary := gen.generate(ctx, "tree",
			"Create a concise hierarchical summary node that synthesizes the supplied child chunks/summary nodes. Preserve key facts and topics.",
			truncateRunesString(strings.TrimSpace(prompt.String()), 11000),
			fallbackTitle, fallbackSummary)
		rec := chunking.SummaryRecord{
			ID:        parentID,
			Kind:      chunking.SummaryKindTree,
			Level:     level,
			Title:     title,
			Summary:   summary,
			ChildIDs:  childIDs,
			SourceIDs: sortedSetKeys(sourceSet),
			FilePaths: sortedSetKeys(fileSet),
		}
		records = append(records, rec)
		newIdx := len(records) - 1
		for _, child := range children {
			records[child.recIdx].ParentID = parentID
		}
		return &treeBuildNode{recIdx: newIdx, text: title + "\n" + summary}
	}

	level := 1
	for len(nodes) > 1 && level <= maxLevels {
		clusteringNodes := make([]treeClusteringNode, len(nodes))
		for i, n := range nodes {
			clusteringNodes[i] = treeClusteringNode{text: n.text, embed: n.embed}
		}
		clusters := clusterTreeNodes(clusteringNodes, fanout)
		newNodes := make([]*treeBuildNode, 0, len(clusters))
		for ci, idxs := range clusters {
			children := make([]*treeBuildNode, 0, len(idxs))
			for _, idx := range idxs {
				if idx >= 0 && idx < len(nodes) {
					children = append(children, nodes[idx])
				}
			}
			if len(children) == 0 {
				continue
			}
			parentID := fmt.Sprintf("tree-l%02d-%04d", level, ci)
			newNodes = append(newNodes, createParent(parentID, level, children))
		}
		if len(newNodes) == 0 {
			break
		}
		embedNodes(newNodes)
		nodes = newNodes
		level++
	}
	if len(nodes) == 1 && records[nodes[0].recIdx].Level == 0 {
		// Single chunk dataset: create a root summary above the leaf.
		rootLevel := 1
		root := createParent("tree-l01-0000", rootLevel, nodes)
		embedNodes([]*treeBuildNode{root})
		nodes = []*treeBuildNode{root}
	} else if len(nodes) > 1 {
		// Hit max level cap: roll all remaining nodes into one root.
		rootID := fmt.Sprintf("tree-root-l%02d", level)
		root := createParent(rootID, level, nodes)
		nodes = []*treeBuildNode{root}
	}
	sort.SliceStable(records, func(i, j int) bool {
		if records[i].Level != records[j].Level {
			return records[i].Level < records[j].Level
		}
		return records[i].ID < records[j].ID
	})
	return records
}

func compilationFingerprint(chunks []chunking.Chunk, entities []chunking.Entity, relations []chunking.Relation) string {
	h := sha256.New()
	for _, ch := range chunks {
		_, _ = h.Write([]byte(ch.ChunkID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(ch.Content))
		_, _ = h.Write([]byte{0})
	}
	ents := append([]chunking.Entity(nil), entities...)
	sort.Slice(ents, func(i, j int) bool {
		return chunking.NormalizeGraphName(ents[i].Name) < chunking.NormalizeGraphName(ents[j].Name)
	})
	for _, e := range ents {
		_, _ = h.Write([]byte(e.Name))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(e.Description))
		_, _ = h.Write([]byte{0})
	}
	rels := append([]chunking.Relation(nil), relations...)
	sort.Slice(rels, func(i, j int) bool {
		a := chunking.NormalizeGraphName(rels[i].Source) + "\x00" + chunking.NormalizeGraphName(rels[i].Target)
		b := chunking.NormalizeGraphName(rels[j].Source) + "\x00" + chunking.NormalizeGraphName(rels[j].Target)
		return a < b
	})
	for _, r := range rels {
		_, _ = h.Write([]byte(chunking.NormalizeGraphName(r.Source)))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(chunking.NormalizeGraphName(r.Target)))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(r.Description))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// compileProject builds and persists community summaries and the hierarchical
// summary tree for one project. Callers hold e.compileMu.
func (e *Engine) compileProject(ctx context.Context, projectID string, rt *projectRuntime) (*chunking.CompilationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rawChunks, err := rt.kv.List(ctx, chunking.NSTextChunks, "")
	if err != nil {
		return nil, fmt.Errorf("rag: compile list chunks: %w", err)
	}
	chunks := make([]chunking.Chunk, 0, len(rawChunks))
	docSet := map[string]bool{}
	for key, raw := range rawChunks {
		var ch chunking.Chunk
		if json.Unmarshal(raw, &ch) != nil {
			continue
		}
		if ch.ChunkID == "" {
			ch.ChunkID = key
		}
		if strings.TrimSpace(ch.Content) == "" {
			continue
		}
		chunks = append(chunks, ch)
		if ch.FullDocID != "" {
			docSet[ch.FullDocID] = true
		}
	}
	sort.SliceStable(chunks, func(i, j int) bool {
		if chunks[i].FullDocID != chunks[j].FullDocID {
			return chunks[i].FullDocID < chunks[j].FullDocID
		}
		if chunks[i].ChunkOrderIndex != chunks[j].ChunkOrderIndex {
			return chunks[i].ChunkOrderIndex < chunks[j].ChunkOrderIndex
		}
		return chunks[i].ChunkID < chunks[j].ChunkID
	})

	var entities []chunking.Entity
	var relations []chunking.Relation
	if e.graph != nil {
		if entities, err = e.graph.ListEntities(ctx, projectID); err != nil {
			return nil, fmt.Errorf("rag: compile list entities: %w", err)
		}
		if relations, err = e.graph.ListRelations(ctx, projectID); err != nil {
			return nil, fmt.Errorf("rag: compile list relations: %w", err)
		}
	}

	gen := &summaryGenerator{
		chat:         e.extractChat,
		kv:           rt.kv,
		cacheEnabled: e.cfg.LLM.CacheEnabled,
		projectID:    projectID,
	}
	communities := compileCommunities(ctx, gen, entities, relations, e.cfg.Compilation)
	tree := e.buildSummaryTree(ctx, gen, chunks, e.cfg.Compilation)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	treeLevels := 0
	for _, rec := range tree {
		if rec.Level > treeLevels {
			treeLevels = rec.Level
		}
	}
	meta := chunking.CompilationMeta{
		ProjectID:      projectID,
		CompiledAt:     time.Now().Unix(),
		ChunkCount:     len(chunks),
		DocumentCount:  len(docSet),
		EntityCount:    len(entities),
		RelationCount:  len(relations),
		CommunityCount: len(communities),
		TreeNodeCount:  len(tree),
		TreeLevels:     treeLevels,
		Fingerprint:    compilationFingerprint(chunks, entities, relations),
		LLMUsed:        gen.usedLLM,
	}

	// Persist artifacts (replace any previous compilation atomically per
	// namespace after all summaries were generated successfully).
	for _, ns := range []string{chunking.NSCommunitySummaries, chunking.NSSummaryTree, chunking.NSCompilationMeta} {
		if err := rt.kv.Drop(ctx, ns); err != nil {
			return nil, fmt.Errorf("rag: compile drop %s: %w", ns, err)
		}
	}
	if err := rt.vector.Drop(ctx, chunking.NSSummariesVDB); err != nil {
		return nil, fmt.Errorf("rag: compile drop summary vectors: %w", err)
	}
	communityItems := make(map[string][]byte, len(communities))
	for _, rec := range communities {
		data, merr := json.Marshal(rec)
		if merr != nil {
			return nil, merr
		}
		communityItems[rec.ID] = data
	}
	treeItems := make(map[string][]byte, len(tree))
	for _, rec := range tree {
		data, merr := json.Marshal(rec)
		if merr != nil {
			return nil, merr
		}
		treeItems[rec.ID] = data
	}
	metaData, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	if err := rt.kv.Upsert(ctx, chunking.NSCommunitySummaries, communityItems); err != nil {
		return nil, fmt.Errorf("rag: compile write communities: %w", err)
	}
	if err := rt.kv.Upsert(ctx, chunking.NSSummaryTree, treeItems); err != nil {
		return nil, fmt.Errorf("rag: compile write summary tree: %w", err)
	}
	if err := rt.kv.Upsert(ctx, chunking.NSCompilationMeta, map[string][]byte{"meta": metaData}); err != nil {
		return nil, fmt.Errorf("rag: compile write meta: %w", err)
	}
	for _, ns := range []string{chunking.NSCommunitySummaries, chunking.NSSummaryTree, chunking.NSCompilationMeta} {
		if err := rt.kv.Flush(ctx, ns); err != nil {
			return nil, fmt.Errorf("rag: compile flush %s: %w", ns, err)
		}
	}

	// Embed all retrieval-indexed summaries: every community summary and every
	// internal tree summary node (leaves are already represented by chunks).
	type vectorSource struct {
		rec  chunking.SummaryRecord
		text string
	}
	sources := make([]vectorSource, 0, len(communities)+len(tree))
	for _, rec := range communities {
		sources = append(sources, vectorSource{rec: rec, text: rec.Title + "\n" + rec.Summary})
	}
	for _, rec := range tree {
		if rec.Level < 1 {
			continue
		}
		sources = append(sources, vectorSource{rec: rec, text: rec.Title + "\n" + rec.Summary})
	}
	if len(sources) > 0 {
		texts := make([]string, len(sources))
		for i := range sources {
			texts[i] = sources[i].text
		}
		vecs, verr := e.embedCompileTexts(ctx, texts)
		if verr != nil {
			slog.Warn("knowledge compilation summary embedding failed; summaries remain lexically searchable", "error", verr)
		} else {
			records := make([]chunking.VectorRecord, 0, len(sources))
			for i, src := range sources {
				if i >= len(vecs) {
					break
				}
				records = append(records, chunking.VectorRecord{
					ID:      "summary:" + src.rec.ID,
					Vector:  vecs[i],
					Content: src.text,
					Metadata: map[string]any{
						"summary_id": src.rec.ID,
						"kind":       src.rec.Kind,
						"level":      src.rec.Level,
						"title":      src.rec.Title,
						"source_ids": src.rec.SourceIDs,
					},
				})
			}
			if err := rt.vector.Upsert(ctx, chunking.NSSummariesVDB, records); err != nil {
				return nil, fmt.Errorf("rag: compile write summary vectors: %w", err)
			}
			if err := rt.vector.Flush(ctx, chunking.NSSummariesVDB); err != nil {
				return nil, fmt.Errorf("rag: compile flush summary vectors: %w", err)
			}
		}
	}
	return &chunking.CompilationResult{Meta: meta, Communities: communities, Tree: tree}, nil
}

// EnsureKnowledgeCompiled compiles dataset knowledge artifacts lazily when
// no fresh compilation metadata exists. It is safe to call repeatedly.
func (e *Engine) EnsureKnowledgeCompiled(ctx context.Context, projectID string) error {
	id, err := e.requireProject(ctx, projectID)
	if err != nil {
		return err
	}
	rt, err := e.runtimeFor(id)
	if err != nil {
		return err
	}
	e.compileMu.Lock()
	defer e.compileMu.Unlock()
	if _, ok, err := rt.kv.Get(ctx, chunking.NSCompilationMeta, "meta"); err != nil {
		return err
	} else if ok {
		return nil
	}
	_, err = e.compileProject(ctx, id, rt)
	return err
}

// EnsureSummaryArtifacts implements retrieval.SummaryRefresher.
func (e *Engine) EnsureSummaryArtifacts(ctx context.Context, projectID string) error {
	return e.EnsureKnowledgeCompiled(ctx, projectID)
}

// CompileKnowledge forces a fresh dataset-level knowledge compilation.
func (e *Engine) CompileKnowledge(ctx context.Context, projectID string) (*chunking.CompilationResult, error) {
	id, err := e.requireProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	rt, err := e.runtimeFor(id)
	if err != nil {
		return nil, err
	}
	e.compileMu.Lock()
	defer e.compileMu.Unlock()
	return e.compileProject(ctx, id, rt)
}

// KnowledgeSummaries returns the stored knowledge compilation artifacts without
// recompiling.
func (e *Engine) KnowledgeSummaries(ctx context.Context, projectID string) (*chunking.CompilationResult, error) {
	id, err := e.requireProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	rt, err := e.runtimeFor(id)
	if err != nil {
		return nil, err
	}
	out := &chunking.CompilationResult{Communities: []chunking.SummaryRecord{}, Tree: []chunking.SummaryRecord{}}
	if raw, ok, err := rt.kv.Get(ctx, chunking.NSCompilationMeta, "meta"); err != nil {
		return nil, err
	} else if ok {
		_ = json.Unmarshal(raw, &out.Meta)
	}
	readAll := func(ns string) ([]chunking.SummaryRecord, error) {
		items, err := rt.kv.List(ctx, ns, "")
		if err != nil {
			return nil, err
		}
		recs := make([]chunking.SummaryRecord, 0, len(items))
		for _, raw := range items {
			var rec chunking.SummaryRecord
			if json.Unmarshal(raw, &rec) == nil && rec.ID != "" {
				recs = append(recs, rec)
			}
		}
		sort.SliceStable(recs, func(i, j int) bool {
			if recs[i].Level != recs[j].Level {
				return recs[i].Level < recs[j].Level
			}
			return recs[i].ID < recs[j].ID
		})
		return recs, nil
	}
	if out.Communities, err = readAll(chunking.NSCommunitySummaries); err != nil {
		return nil, err
	}
	if out.Tree, err = readAll(chunking.NSSummaryTree); err != nil {
		return nil, err
	}
	return out, nil
}

// invalidateKnowledgeCompilation clears compiled artifacts after corpus
// mutations; the next global retrieval lazily recompiles.
func (e *Engine) invalidateKnowledgeCompilation(ctx context.Context, rt *projectRuntime) {
	if e == nil || rt == nil {
		return
	}
	_ = rt.kv.Drop(ctx, chunking.NSCommunitySummaries)
	_ = rt.kv.Drop(ctx, chunking.NSSummaryTree)
	_ = rt.kv.Drop(ctx, chunking.NSCompilationMeta)
	_ = rt.vector.Drop(ctx, chunking.NSSummariesVDB)
}
