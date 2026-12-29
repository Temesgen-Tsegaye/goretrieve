package chunking

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const graphExtractionCachePrefix = "graph_extract:"

func graphExtractionCacheKey(chunkID string) string {
	return graphExtractionCachePrefix + chunkID
}

// normalizeRawExtraction clones extractor output, keeps only known chunk
// source ids and defaults empty provenance to all chunks (useful for simple
// extractors that do not track source ids per item).
func normalizeRawExtraction(entities []Entity, relations []Relation, chunks map[string]Chunk, filePath string) ([]Entity, []Relation) {
	chunkIDs := make([]string, 0, len(chunks))
	chunkIDSet := make(map[string]bool, len(chunks))
	for id := range chunks {
		chunkIDs = append(chunkIDs, id)
		chunkIDSet[id] = true
	}
	sort.Strings(chunkIDs)
	normalizeSources := func(ids []string) []string {
		out := make([]string, 0, len(ids))
		seen := map[string]bool{}
		for _, id := range ids {
			if chunkIDSet[id] && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		if len(out) == 0 {
			out = append(out, chunkIDs...)
		}
		return out
	}
	outEnts := make([]Entity, 0, len(entities))
	for _, e := range entities {
		name := strings.TrimSpace(e.Name)
		if NormalizeGraphName(name) == "" {
			continue
		}
		cp := e
		cp.Name = name
		cp.SourceIDs = normalizeSources(e.SourceIDs)
		if len(e.FilePaths) == 0 {
			cp.FilePaths = []string{filePath}
		} else {
			cp.FilePaths = mergeUniqueStrings(e.FilePaths, nil, true)
		}
		outEnts = append(outEnts, cp)
	}
	outRels := make([]Relation, 0, len(relations))
	for _, r := range relations {
		src := strings.TrimSpace(r.Source)
		dst := strings.TrimSpace(r.Target)
		srcKey, dstKey := NormalizeGraphName(src), NormalizeGraphName(dst)
		if srcKey == "" || dstKey == "" || srcKey == dstKey {
			continue
		}
		cp := r
		cp.Source, cp.Target = src, dst
		cp.SourceIDs = normalizeSources(r.SourceIDs)
		if len(r.FilePaths) == 0 {
			cp.FilePaths = []string{filePath}
		} else {
			cp.FilePaths = mergeUniqueStrings(r.FilePaths, nil, true)
		}
		outRels = append(outRels, cp)
	}
	return outEnts, outRels
}

func addDescriptionUnique(dst []string, d string) []string {
	d = strings.TrimSpace(d)
	if d == "" {
		return dst
	}
	for i, x := range dst {
		if x == d || strings.Contains(x, d) {
			return dst
		}
		if strings.Contains(d, x) {
			dst[i] = d
			return dst
		}
	}
	return append(dst, d)
}

func mergeDescriptionList(descs []string) string {
	out := ""
	for _, d := range descs {
		out = mergeGraphDescription(out, d)
	}
	return out
}

func (p *Pipeline) summarizeDescriptions(ctx context.Context, kind, name, source, target string, descs []string) string {
	clean := make([]string, 0, len(descs))
	seen := map[string]bool{}
	for _, d := range descs {
		d = strings.TrimSpace(d)
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		clean = append(clean, d)
	}
	if len(clean) == 0 {
		return ""
	}
	if len(clean) == 1 || p.cfg.GraphSummarizer == nil {
		return mergeDescriptionList(clean)
	}
	var (
		out string
		err error
	)
	if kind == "entity" {
		out, err = p.cfg.GraphSummarizer.SummarizeEntity(ctx, name, clean)
	} else {
		out, err = p.cfg.GraphSummarizer.SummarizeRelation(ctx, source, target, clean)
	}
	if err == nil && strings.TrimSpace(out) != "" {
		return strings.TrimSpace(out)
	}
	return mergeDescriptionList(clean)
}

// saveChunkExtractions persists per-chunk extraction records so deletions can
// rebuild affected entity/relation descriptions from the remaining chunks.
func (p *Pipeline) saveChunkExtractions(ctx context.Context, doc FullDoc, chunks map[string]Chunk, entities []Entity, relations []Relation) error {
	records := make(map[string]*ChunkExtractionRecord, len(chunks))
	for id := range chunks {
		records[id] = &ChunkExtractionRecord{DocID: doc.DocID, ChunkID: id, FilePath: doc.FilePath}
	}
	addEntity := func(rec *ChunkExtractionRecord, e Entity) {
		key := NormalizeGraphName(e.Name)
		if key == "" {
			return
		}
		for i := range rec.Entities {
			if NormalizeGraphName(rec.Entities[i].Name) == key {
				rec.Entities[i].Type = firstNonEmptyString(rec.Entities[i].Type, e.Type)
				rec.Entities[i].Description = mergeGraphDescription(rec.Entities[i].Description, e.Description)
				rec.Entities[i].SourceIDs = mergeUniqueStrings(rec.Entities[i].SourceIDs, e.SourceIDs, true)
				rec.Entities[i].FilePaths = mergeUniqueStrings(rec.Entities[i].FilePaths, e.FilePaths, true)
				return
			}
		}
		cp := e
		cp.SourceIDs = mergeUniqueStrings(e.SourceIDs, nil, true)
		cp.FilePaths = mergeUniqueStrings(e.FilePaths, nil, true)
		rec.Entities = append(rec.Entities, cp)
	}
	addRelation := func(rec *ChunkExtractionRecord, r Relation) {
		key := NormalizeGraphName(r.Source) + "\x00" + NormalizeGraphName(r.Target)
		for i := range rec.Relations {
			cur := &rec.Relations[i]
			if NormalizeGraphName(cur.Source)+"\x00"+NormalizeGraphName(cur.Target) == key {
				cur.Description = mergeGraphDescription(cur.Description, r.Description)
				cur.Keywords = mergeUniqueStrings(cur.Keywords, r.Keywords, false)
				cur.SourceIDs = mergeUniqueStrings(cur.SourceIDs, r.SourceIDs, true)
				cur.FilePaths = mergeUniqueStrings(cur.FilePaths, r.FilePaths, true)
				if r.Weight > cur.Weight {
					cur.Weight = r.Weight
				}
				return
			}
		}
		cp := r
		cp.SourceIDs = mergeUniqueStrings(r.SourceIDs, nil, true)
		cp.FilePaths = mergeUniqueStrings(r.FilePaths, nil, true)
		rec.Relations = append(rec.Relations, cp)
	}
	for _, e := range entities {
		for _, id := range e.SourceIDs {
			if rec := records[id]; rec != nil {
				addEntity(rec, e)
			}
		}
	}
	for _, r := range relations {
		for _, id := range r.SourceIDs {
			rec := records[id]
			if rec == nil {
				continue
			}
			addRelation(rec, r)
			// Keep relation endpoint entities available for later rebuilds,
			// including endpoints that the extractor did not list explicitly.
			for _, endpoint := range []string{r.Source, r.Target} {
				addEntity(rec, Entity{
					Name:      endpoint,
					SourceIDs: r.SourceIDs,
					FilePaths: r.FilePaths,
				})
			}
		}
	}
	if len(records) == 0 {
		return nil
	}
	items := make(map[string][]byte, len(records))
	for id, rec := range records {
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		items[graphExtractionCacheKey(id)] = data
	}
	if err := p.cfg.KV.Upsert(ctx, NSLLMCache, items); err != nil {
		return fmt.Errorf("chunking: cache graph extractions: %w", err)
	}
	if err := p.cfg.KV.Flush(ctx, NSLLMCache); err != nil {
		return fmt.Errorf("chunking: flush graph extraction cache: %w", err)
	}
	return nil
}

// indexGraph extracts entities/relations for the document's chunks, merges
// them with the existing project graph using LLM summaries when configured,
// writes them into the configured graph store and indexes embeddings.
func (p *Pipeline) indexGraph(ctx context.Context, doc FullDoc, chunks map[string]Chunk) error {
	entities, relations, err := p.cfg.GraphExtractor.Extract(ctx, doc, chunks)
	if err != nil {
		return fmt.Errorf("chunking: graph extraction: %w", err)
	}
	entities, relations = normalizeRawExtraction(entities, relations, chunks, doc.FilePath)

	// Aggregate new extraction contributions within this document.
	type entityAgg struct {
		name       string
		typ        string
		descs      []string
		sourceIDs  []string
		filePaths  []string
		hasExtract bool
	}
	type relationAgg struct {
		source, target string
		descs          []string
		keywords       []string
		weight         float64
		sourceIDs      []string
		filePaths      []string
		hasExtract     bool
	}
	entAggs := map[string]*entityAgg{}
	relAggs := map[string]*relationAgg{}
	ensureEntityAgg := func(name string, sourceIDs, filePaths []string) *entityAgg {
		key := NormalizeGraphName(name)
		if key == "" {
			return nil
		}
		agg := entAggs[key]
		if agg == nil {
			agg = &entityAgg{name: strings.TrimSpace(name)}
			entAggs[key] = agg
		}
		agg.sourceIDs = mergeUniqueStrings(agg.sourceIDs, sourceIDs, true)
		agg.filePaths = mergeUniqueStrings(agg.filePaths, filePaths, true)
		return agg
	}
	for _, e := range entities {
		agg := ensureEntityAgg(e.Name, e.SourceIDs, e.FilePaths)
		if agg == nil {
			continue
		}
		agg.hasExtract = true
		if agg.typ == "" {
			agg.typ = strings.TrimSpace(e.Type)
		}
		agg.descs = addDescriptionUnique(agg.descs, e.Description)
	}
	for _, r := range relations {
		srcKey, dstKey := NormalizeGraphName(r.Source), NormalizeGraphName(r.Target)
		key := srcKey + "\x00" + dstKey
		agg := relAggs[key]
		if agg == nil {
			agg = &relationAgg{source: strings.TrimSpace(r.Source), target: strings.TrimSpace(r.Target)}
			relAggs[key] = agg
		}
		agg.hasExtract = true
		agg.descs = addDescriptionUnique(agg.descs, r.Description)
		agg.keywords = mergeUniqueStrings(agg.keywords, r.Keywords, false)
		if r.Weight > agg.weight {
			agg.weight = r.Weight
		}
		agg.sourceIDs = mergeUniqueStrings(agg.sourceIDs, r.SourceIDs, true)
		agg.filePaths = mergeUniqueStrings(agg.filePaths, r.FilePaths, true)
		ensureEntityAgg(r.Source, r.SourceIDs, r.FilePaths)
		ensureEntityAgg(r.Target, r.SourceIDs, r.FilePaths)
	}

	// Load existing graph rows for touched keys so cross-document merges can
	// summarize instead of appending unbounded description blobs.
	names := make([]string, 0, len(entAggs))
	for _, agg := range entAggs {
		names = append(names, agg.name)
	}
	existingEntities, err := p.cfg.Graph.GetEntities(ctx, doc.ProjectID, names)
	if err != nil {
		return fmt.Errorf("chunking: load existing graph entities: %w", err)
	}
	existingEntityMap := make(map[string]Entity, len(existingEntities))
	for _, e := range existingEntities {
		existingEntityMap[NormalizeGraphName(e.Name)] = e
	}
	existingRelations, err := p.cfg.Graph.ListRelations(ctx, doc.ProjectID)
	if err != nil {
		return fmt.Errorf("chunking: load existing graph relations: %w", err)
	}
	existingRelationMap := make(map[string]Relation, len(existingRelations))
	for _, r := range existingRelations {
		existingRelationMap[NormalizeGraphName(r.Source)+"\x00"+NormalizeGraphName(r.Target)] = r
	}

	normalizedEntities := make([]Entity, 0, len(entAggs))
	touchedEntityKeys := make([]string, 0, len(entAggs))
	for key, agg := range entAggs {
		touchedEntityKeys = append(touchedEntityKeys, key)
		existing, hasExisting := existingEntityMap[key]
		name := agg.name
		if hasExisting && strings.TrimSpace(existing.Name) != "" {
			name = existing.Name
		}
		typ := agg.typ
		if typ == "" && hasExisting {
			typ = existing.Type
		}
		descs := make([]string, 0, len(agg.descs)+1)
		if hasExisting {
			descs = addDescriptionUnique(descs, existing.Description)
		}
		for _, d := range agg.descs {
			descs = addDescriptionUnique(descs, d)
		}
		desc := p.summarizeDescriptions(ctx, "entity", name, "", "", descs)
		sourceIDs := agg.sourceIDs
		filePaths := agg.filePaths
		if hasExisting {
			sourceIDs = mergeUniqueStrings(existing.SourceIDs, sourceIDs, true)
			filePaths = mergeUniqueStrings(existing.FilePaths, filePaths, true)
		}
		normalizedEntities = append(normalizedEntities, Entity{
			Name:        name,
			Type:        typ,
			Description: desc,
			SourceIDs:   mergeUniqueStrings(sourceIDs, nil, true),
			FilePaths:   mergeUniqueStrings(filePaths, nil, true),
		})
	}
	_ = touchedEntityKeys
	sort.Slice(normalizedEntities, func(i, j int) bool { return normalizedEntities[i].Name < normalizedEntities[j].Name })

	normalizedRelations := make([]Relation, 0, len(relAggs))
	for key, agg := range relAggs {
		existing, hasExisting := existingRelationMap[key]
		descs := make([]string, 0, len(agg.descs)+1)
		if hasExisting {
			descs = addDescriptionUnique(descs, existing.Description)
		}
		for _, d := range agg.descs {
			descs = addDescriptionUnique(descs, d)
		}
		desc := p.summarizeDescriptions(ctx, "relation", "", agg.source, agg.target, descs)
		keywords := agg.keywords
		weight := agg.weight
		sourceIDs := agg.sourceIDs
		filePaths := agg.filePaths
		if hasExisting {
			keywords = mergeUniqueStrings(existing.Keywords, keywords, false)
			if existing.Weight > weight {
				weight = existing.Weight
			}
			sourceIDs = mergeUniqueStrings(existing.SourceIDs, sourceIDs, true)
			filePaths = mergeUniqueStrings(existing.FilePaths, filePaths, true)
		}
		if weight <= 0 {
			weight = 1
		}
		normalizedRelations = append(normalizedRelations, Relation{
			Source:      agg.source,
			Target:      agg.target,
			Description: desc,
			Keywords:    mergeUniqueStrings(keywords, nil, false),
			Weight:      weight,
			SourceIDs:   mergeUniqueStrings(sourceIDs, nil, true),
			FilePaths:   mergeUniqueStrings(filePaths, nil, true),
		})
	}
	sort.Slice(normalizedRelations, func(i, j int) bool {
		if normalizedRelations[i].Source != normalizedRelations[j].Source {
			return normalizedRelations[i].Source < normalizedRelations[j].Source
		}
		return normalizedRelations[i].Target < normalizedRelations[j].Target
	})

	if err := p.cfg.Graph.PutGraph(ctx, doc.ProjectID, normalizedEntities, normalizedRelations); err != nil {
		return err
	}
	if err := p.saveChunkExtractions(ctx, doc, chunks, entities, relations); err != nil {
		return err
	}
	if err := p.upsertEntityVectors(ctx, normalizedEntities); err != nil {
		return fmt.Errorf("chunking: %w", err)
	}
	if err := p.upsertRelationVectors(ctx, normalizedRelations); err != nil {
		return fmt.Errorf("chunking: %w", err)
	}
	return nil
}

func entityVectorText(e Entity) string {
	parts := []string{e.Name}
	if e.Type != "" {
		parts = append(parts, e.Type)
	}
	if e.Description != "" {
		parts = append(parts, e.Description)
	}
	return strings.Join(parts, " — ")
}

func relationVectorText(r Relation) string {
	parts := []string{r.Source, "->", r.Target}
	if r.Description != "" {
		parts = append(parts, r.Description)
	}
	if len(r.Keywords) > 0 {
		parts = append(parts, strings.Join(r.Keywords, ", "))
	}
	return strings.Join(parts, " ")
}

func entityVectorID(name string) string {
	return "entity:" + NormalizeGraphName(name)
}

func relationVectorID(source, target string) string {
	return "relation:" + NormalizeGraphName(source) + "->" + NormalizeGraphName(target)
}

func (p *Pipeline) upsertEntityVectors(ctx context.Context, entities []Entity) error {
	if len(entities) == 0 {
		return nil
	}
	texts := make([]string, len(entities))
	for i, e := range entities {
		texts[i] = entityVectorText(e)
	}
	vectors, err := p.embedChunks(ctx, texts)
	if err != nil {
		return fmt.Errorf("embed entities: %w", err)
	}
	records := make([]VectorRecord, 0, len(entities))
	for i, e := range entities {
		if i >= len(vectors) {
			break
		}
		records = append(records, VectorRecord{
			ID:      entityVectorID(e.Name),
			Vector:  vectors[i],
			Content: texts[i],
			Metadata: map[string]any{
				"kind":        "entity",
				"name":        e.Name,
				"entity_type": e.Type,
				"description": e.Description,
				"source_ids":  e.SourceIDs,
				"file_paths":  e.FilePaths,
			},
		})
	}
	if err := p.cfg.Vector.Upsert(ctx, NSEntitiesVDB, records); err != nil {
		return fmt.Errorf("write entities_vdb: %w", err)
	}
	if err := p.cfg.Vector.Flush(ctx, NSEntitiesVDB); err != nil {
		return fmt.Errorf("flush entities_vdb: %w", err)
	}
	return nil
}

func (p *Pipeline) upsertRelationVectors(ctx context.Context, relations []Relation) error {
	if len(relations) == 0 {
		return nil
	}
	texts := make([]string, len(relations))
	for i, r := range relations {
		texts[i] = relationVectorText(r)
	}
	vectors, err := p.embedChunks(ctx, texts)
	if err != nil {
		return fmt.Errorf("embed relations: %w", err)
	}
	records := make([]VectorRecord, 0, len(relations))
	for i, r := range relations {
		if i >= len(vectors) {
			break
		}
		records = append(records, VectorRecord{
			ID:      relationVectorID(r.Source, r.Target),
			Vector:  vectors[i],
			Content: texts[i],
			Metadata: map[string]any{
				"kind":        "relation",
				"source":      r.Source,
				"target":      r.Target,
				"description": r.Description,
				"keywords":    r.Keywords,
				"weight":      r.Weight,
				"source_ids":  r.SourceIDs,
			},
		})
	}
	if err := p.cfg.Vector.Upsert(ctx, NSRelationsVDB, records); err != nil {
		return fmt.Errorf("write relationships_vdb: %w", err)
	}
	if err := p.cfg.Vector.Flush(ctx, NSRelationsVDB); err != nil {
		return fmt.Errorf("flush relationships_vdb: %w", err)
	}
	return nil
}

// RemoveGraphSources removes contributions of deleted/replaced chunk ids from
// the project graph, rebuilds surviving affected entity/relation descriptions
// from cached per-chunk extractions, and keeps entity/relation vector indexes
// in sync (including deleting vectors for orphaned graph rows).
func (p *Pipeline) RemoveGraphSources(ctx context.Context, projectID string, chunkIDs []string) error {
	if len(chunkIDs) == 0 {
		return nil
	}
	if p.cfg.Graph == nil {
		keys := make([]string, 0, len(chunkIDs))
		for _, id := range chunkIDs {
			keys = append(keys, graphExtractionCacheKey(id))
		}
		_ = p.cfg.KV.Delete(ctx, NSLLMCache, keys)
		return p.cfg.KV.Flush(ctx, NSLLMCache)
	}
	removeSet := make(map[string]bool, len(chunkIDs))
	for _, id := range chunkIDs {
		if id = strings.TrimSpace(id); id != "" {
			removeSet[id] = true
		}
	}
	if len(removeSet) == 0 {
		return nil
	}
	existingEntities, err := p.cfg.Graph.ListEntities(ctx, projectID)
	if err != nil {
		return fmt.Errorf("chunking: list graph entities: %w", err)
	}
	existingRelations, err := p.cfg.Graph.ListRelations(ctx, projectID)
	if err != nil {
		return fmt.Errorf("chunking: list graph relations: %w", err)
	}
	affectedEntities := map[string]bool{}
	for _, e := range existingEntities {
		if anySourceInSet(e.SourceIDs, removeSet) {
			affectedEntities[NormalizeGraphName(e.Name)] = true
		}
	}
	affectedRelations := map[string]bool{}
	for _, r := range existingRelations {
		if anySourceInSet(r.SourceIDs, removeSet) {
			affectedRelations[NormalizeGraphName(r.Source)+"\x00"+NormalizeGraphName(r.Target)] = true
		}
	}

	cacheKeys := make([]string, 0, len(removeSet))
	for id := range removeSet {
		cacheKeys = append(cacheKeys, graphExtractionCacheKey(id))
	}
	if err := p.cfg.KV.Delete(ctx, NSLLMCache, cacheKeys); err != nil {
		return fmt.Errorf("chunking: delete extraction cache: %w", err)
	}
	if err := p.cfg.Graph.DeleteSources(ctx, projectID, chunkIDs); err != nil {
		return err
	}

	// Remaining graph rows after source removal.
	remainingEntities, err := p.cfg.Graph.ListEntities(ctx, projectID)
	if err != nil {
		return fmt.Errorf("chunking: list remaining graph entities: %w", err)
	}
	remainingRelations, err := p.cfg.Graph.ListRelations(ctx, projectID)
	if err != nil {
		return fmt.Errorf("chunking: list remaining graph relations: %w", err)
	}
	remEntityMap := make(map[string]Entity, len(remainingEntities))
	for _, e := range remainingEntities {
		remEntityMap[NormalizeGraphName(e.Name)] = e
	}
	remRelationMap := make(map[string]Relation, len(remainingRelations))
	for _, r := range remainingRelations {
		remRelationMap[NormalizeGraphName(r.Source)+"\x00"+NormalizeGraphName(r.Target)] = r
	}

	// Rebuild aggregates from remaining cached per-chunk extractions.
	type entityAgg struct {
		name, typ string
		descs     []string
		sourceIDs []string
		filePaths []string
		found     bool
	}
	type relationAgg struct {
		source, target string
		descs          []string
		keywords       []string
		weight         float64
		sourceIDs      []string
		filePaths      []string
		found          bool
	}
	entAggs := map[string]*entityAgg{}
	relAggs := map[string]*relationAgg{}
	cacheItems, err := p.cfg.KV.List(ctx, NSLLMCache, graphExtractionCachePrefix)
	if err == nil {
		for key, raw := range cacheItems {
			if !strings.HasPrefix(key, graphExtractionCachePrefix) {
				continue
			}
			var rec ChunkExtractionRecord
			if json.Unmarshal(raw, &rec) != nil {
				continue
			}
			if removeSet[rec.ChunkID] {
				continue
			}
			// Only consider records still backed by an existing text chunk.
			if _, ok, cerr := p.cfg.KV.Get(ctx, NSTextChunks, rec.ChunkID); cerr != nil || !ok {
				continue
			}
			for _, e := range rec.Entities {
				key := NormalizeGraphName(e.Name)
				if !affectedEntities[key] {
					continue
				}
				agg := entAggs[key]
				if agg == nil {
					agg = &entityAgg{name: strings.TrimSpace(e.Name)}
					entAggs[key] = agg
				}
				if agg.name == "" {
					agg.name = strings.TrimSpace(e.Name)
				}
				if agg.typ == "" {
					agg.typ = strings.TrimSpace(e.Type)
				}
				agg.descs = addDescriptionUnique(agg.descs, e.Description)
				agg.sourceIDs = mergeUniqueStrings(agg.sourceIDs, e.SourceIDs, true)
				agg.filePaths = mergeUniqueStrings(agg.filePaths, e.FilePaths, true)
				agg.found = true
			}
			for _, r := range rec.Relations {
				key := NormalizeGraphName(r.Source) + "\x00" + NormalizeGraphName(r.Target)
				if !affectedRelations[key] {
					continue
				}
				agg := relAggs[key]
				if agg == nil {
					agg = &relationAgg{source: strings.TrimSpace(r.Source), target: strings.TrimSpace(r.Target)}
					relAggs[key] = agg
				}
				agg.descs = addDescriptionUnique(agg.descs, r.Description)
				agg.keywords = mergeUniqueStrings(agg.keywords, r.Keywords, false)
				if r.Weight > agg.weight {
					agg.weight = r.Weight
				}
				agg.sourceIDs = mergeUniqueStrings(agg.sourceIDs, r.SourceIDs, true)
				agg.filePaths = mergeUniqueStrings(agg.filePaths, r.FilePaths, true)
				agg.found = true
			}
		}
	}

	updatedEntities := make([]Entity, 0, len(affectedEntities))
	finalEntities := map[string]Entity{}
	for key := range affectedEntities {
		after, stillExists := remEntityMap[key]
		agg := entAggs[key]
		if !stillExists {
			continue
		}
		updated := after
		if agg != nil && agg.found {
			if agg.name != "" {
				updated.Name = agg.name
				if after.Name != "" {
					updated.Name = after.Name
				}
			}
			if agg.typ != "" {
				updated.Type = agg.typ
			}
			updated.Description = p.summarizeDescriptions(ctx, "entity", updated.Name, "", "", agg.descs)
			updated.FilePaths = mergeUniqueStrings(after.FilePaths, agg.filePaths, true)
		}
		updatedEntities = append(updatedEntities, updated)
		finalEntities[key] = updated
	}
	updatedRelations := make([]Relation, 0, len(affectedRelations))
	finalRelations := map[string]Relation{}
	for key := range affectedRelations {
		after, stillExists := remRelationMap[key]
		agg := relAggs[key]
		if !stillExists {
			continue
		}
		updated := after
		if agg != nil && agg.found {
			if agg.source != "" {
				updated.Source = agg.source
				if after.Source != "" {
					updated.Source = after.Source
				}
			}
			if agg.target != "" {
				updated.Target = agg.target
				if after.Target != "" {
					updated.Target = after.Target
				}
			}
			updated.Description = p.summarizeDescriptions(ctx, "relation", "", updated.Source, updated.Target, agg.descs)
			updated.Keywords = mergeUniqueStrings(agg.keywords, nil, false)
			if agg.weight > 0 {
				updated.Weight = agg.weight
			}
			updated.FilePaths = mergeUniqueStrings(after.FilePaths, agg.filePaths, true)
		}
		updatedRelations = append(updatedRelations, updated)
		finalRelations[key] = updated
	}
	if len(updatedEntities) > 0 || len(updatedRelations) > 0 {
		if err := p.cfg.Graph.PutGraph(ctx, projectID, updatedEntities, updatedRelations); err != nil {
			return err
		}
	}
	if err := p.cfg.KV.Flush(ctx, NSLLMCache); err != nil {
		return err
	}

	// Sync vectors: update survivors, delete orphaned entity/relation vectors.
	var updateEnts []Entity
	var deleteEntityIDs []string
	for key := range affectedEntities {
		if e, ok := finalEntities[key]; ok {
			updateEnts = append(updateEnts, e)
		} else {
			deleteEntityIDs = append(deleteEntityIDs, "entity:"+key)
		}
	}
	if err := p.upsertEntityVectors(ctx, updateEnts); err != nil {
		return err
	}
	if len(deleteEntityIDs) > 0 {
		if err := p.cfg.Vector.Delete(ctx, NSEntitiesVDB, deleteEntityIDs); err != nil {
			return err
		}
		if err := p.cfg.Vector.Flush(ctx, NSEntitiesVDB); err != nil {
			return err
		}
	}
	var updateRels []Relation
	var deleteRelationIDs []string
	for key := range affectedRelations {
		if r, ok := finalRelations[key]; ok {
			updateRels = append(updateRels, r)
		} else {
			parts := strings.SplitN(key, "\x00", 2)
			if len(parts) == 2 {
				deleteRelationIDs = append(deleteRelationIDs, "relation:"+parts[0]+"->"+parts[1])
			}
		}
	}
	if err := p.upsertRelationVectors(ctx, updateRels); err != nil {
		return err
	}
	if len(deleteRelationIDs) > 0 {
		if err := p.cfg.Vector.Delete(ctx, NSRelationsVDB, deleteRelationIDs); err != nil {
			return err
		}
		if err := p.cfg.Vector.Flush(ctx, NSRelationsVDB); err != nil {
			return err
		}
	}
	return nil
}

func anySourceInSet(ids []string, set map[string]bool) bool {
	for _, id := range ids {
		if set[id] {
			return true
		}
	}
	return false
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
