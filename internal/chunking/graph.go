package chunking

import (
	"context"
	"sort"
	"strings"
	"sync"
)

// Entity is a graph node extracted from document chunks. SourceIDs are chunk
// ids so graph deletions can remove contributions from replaced documents.
type Entity struct {
	Name        string   `json:"name"`
	Type        string   `json:"entity_type,omitempty"`
	Description string   `json:"description,omitempty"`
	SourceIDs   []string `json:"source_ids,omitempty"`
	FilePaths   []string `json:"file_paths,omitempty"`
}

// Relation is a directed graph edge between two entities.
type Relation struct {
	Source      string   `json:"source"`
	Target      string   `json:"target"`
	Description string   `json:"description,omitempty"`
	Keywords    []string `json:"keywords,omitempty"`
	Weight      float64  `json:"weight,omitempty"`
	SourceIDs   []string `json:"source_ids,omitempty"`
	FilePaths   []string `json:"file_paths,omitempty"`
}

// GraphExtractor turns document chunks into entities and relations.
type GraphExtractor interface {
	Extract(ctx context.Context, doc FullDoc, chunks map[string]Chunk) ([]Entity, []Relation, error)
}

// GraphSummarizer condenses multiple descriptions of the same entity or
// relation into one coherent summary. LightRAG calls an LLM during the merge
// phase; deterministic concatenation is used when no summarizer is configured
// or the call fails.
type GraphSummarizer interface {
	SummarizeEntity(ctx context.Context, name string, descriptions []string) (string, error)
	SummarizeRelation(ctx context.Context, source, target string, descriptions []string) (string, error)
}

// ChunkExtractionRecord is the cached per-chunk extraction result. It is
// persisted in the llm_response_cache namespace so deletion can rebuild
// affected graph descriptions from the remaining chunks without re-calling
// the LLM for the whole corpus.
type ChunkExtractionRecord struct {
	DocID     string     `json:"doc_id"`
	ChunkID   string     `json:"chunk_id"`
	FilePath  string     `json:"file_path,omitempty"`
	Entities  []Entity   `json:"entities,omitempty"`
	Relations []Relation `json:"relations,omitempty"`
}

// GraphStore is the graph database abstraction used by the chunking pipeline
// and graph-aware retrieval. Implementations include Neo4j and an in-memory
// store for tests/local development.
type GraphStore interface {
	UpsertGraph(ctx context.Context, projectID string, entities []Entity, relations []Relation) error
	// PutGraph writes entities/relations with authoritative descriptions while
	// unioning provenance (source ids and file paths). Callers that merge
	// contributions from multiple documents use PutGraph after summarizing;
	// UpsertGraph keeps its historical append/merge semantics.
	PutGraph(ctx context.Context, projectID string, entities []Entity, relations []Relation) error
	GetEntities(ctx context.Context, projectID string, names []string) ([]Entity, error)
	ListEntities(ctx context.Context, projectID string) ([]Entity, error)
	ListRelations(ctx context.Context, projectID string) ([]Relation, error)
	GetNeighbors(ctx context.Context, projectID string, names []string, depth int) ([]Entity, []Relation, error)
	DeleteSources(ctx context.Context, projectID string, sourceIDs []string) error
	DropProject(ctx context.Context, projectID string) error
}

// NormalizeGraphName canonicalizes entity names for case-insensitive matching.
func NormalizeGraphName(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

func graphProject(projectID string) string {
	projectID = strings.ToLower(strings.TrimSpace(projectID))
	if projectID == "" {
		return "default"
	}
	return projectID
}

type memoryProjectGraph struct {
	entities  map[string]*Entity
	relations map[string]*Relation
}

// MemoryGraphStore is a concurrency-safe in-memory GraphStore.
type MemoryGraphStore struct {
	mu       sync.RWMutex
	projects map[string]*memoryProjectGraph
}

// NewMemoryGraphStore returns an empty in-memory graph store.
func NewMemoryGraphStore() *MemoryGraphStore {
	return &MemoryGraphStore{projects: map[string]*memoryProjectGraph{}}
}

func (s *MemoryGraphStore) projectLocked(projectID string) *memoryProjectGraph {
	pid := graphProject(projectID)
	g := s.projects[pid]
	if g == nil {
		g = &memoryProjectGraph{
			entities:  map[string]*Entity{},
			relations: map[string]*Relation{},
		}
		s.projects[pid] = g
	}
	return g
}

func cloneEntity(e Entity) Entity {
	out := e
	out.SourceIDs = append([]string(nil), e.SourceIDs...)
	out.FilePaths = append([]string(nil), e.FilePaths...)
	return out
}

func cloneRelation(r Relation) Relation {
	out := r
	out.Keywords = append([]string(nil), r.Keywords...)
	out.SourceIDs = append([]string(nil), r.SourceIDs...)
	out.FilePaths = append([]string(nil), r.FilePaths...)
	return out
}

func mergeUniqueStrings(a, b []string, sortResult bool) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, v := range list {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	if sortResult {
		sort.Strings(out)
	}
	return out
}

func mergeGraphDescription(a, b string) string {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	switch {
	case a == "":
		return b
	case b == "":
		return a
	case a == b || strings.Contains(a, b):
		return a
	case strings.Contains(b, a):
		return b
	default:
		return a + "\n" + b
	}
}

func mergeEntities(cur *Entity, upd Entity) {
	if cur.Type == "" {
		cur.Type = upd.Type
	}
	cur.Description = mergeGraphDescription(cur.Description, upd.Description)
	cur.SourceIDs = mergeUniqueStrings(cur.SourceIDs, upd.SourceIDs, true)
	cur.FilePaths = mergeUniqueStrings(cur.FilePaths, upd.FilePaths, true)
}

func mergeRelations(cur *Relation, upd Relation) {
	cur.Description = mergeGraphDescription(cur.Description, upd.Description)
	cur.Keywords = mergeUniqueStrings(cur.Keywords, upd.Keywords, false)
	cur.SourceIDs = mergeUniqueStrings(cur.SourceIDs, upd.SourceIDs, true)
	cur.FilePaths = mergeUniqueStrings(cur.FilePaths, upd.FilePaths, true)
	if upd.Weight > cur.Weight {
		cur.Weight = upd.Weight
	}
}

// UpsertGraph implements GraphStore.
func (s *MemoryGraphStore) UpsertGraph(ctx context.Context, projectID string, entities []Entity, relations []Relation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(entities) == 0 && len(relations) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.projectLocked(projectID)

	ensureEntity := func(name string, sourceIDs, filePaths []string) {
		key := NormalizeGraphName(name)
		if key == "" {
			return
		}
		cur, ok := g.entities[key]
		if !ok {
			cur = &Entity{Name: strings.TrimSpace(name)}
			g.entities[key] = cur
		}
		if cur.Name == "" {
			cur.Name = strings.TrimSpace(name)
		}
		cur.SourceIDs = mergeUniqueStrings(cur.SourceIDs, sourceIDs, true)
		cur.FilePaths = mergeUniqueStrings(cur.FilePaths, filePaths, true)
	}

	for _, in := range entities {
		name := strings.TrimSpace(in.Name)
		key := NormalizeGraphName(name)
		if key == "" {
			continue
		}
		in.Name = name
		cur, ok := g.entities[key]
		if !ok {
			cp := cloneEntity(in)
			cp.SourceIDs = mergeUniqueStrings(cp.SourceIDs, nil, true)
			cp.FilePaths = mergeUniqueStrings(cp.FilePaths, nil, true)
			g.entities[key] = &cp
			continue
		}
		mergeEntities(cur, in)
	}

	for _, in := range relations {
		src := strings.TrimSpace(in.Source)
		dst := strings.TrimSpace(in.Target)
		srcKey := NormalizeGraphName(src)
		dstKey := NormalizeGraphName(dst)
		if srcKey == "" || dstKey == "" || srcKey == dstKey {
			continue
		}
		ensureEntity(src, in.SourceIDs, in.FilePaths)
		ensureEntity(dst, in.SourceIDs, in.FilePaths)
		key := srcKey + "\x00" + dstKey
		in.Source = src
		in.Target = dst
		cur, ok := g.relations[key]
		if !ok {
			cp := cloneRelation(in)
			cp.SourceIDs = mergeUniqueStrings(cp.SourceIDs, nil, true)
			cp.FilePaths = mergeUniqueStrings(cp.FilePaths, nil, true)
			g.relations[key] = &cp
			continue
		}
		mergeRelations(cur, in)
	}
	return nil
}

// PutGraph implements GraphStore with authoritative description replacement
// and additive provenance.
func (s *MemoryGraphStore) PutGraph(ctx context.Context, projectID string, entities []Entity, relations []Relation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(entities) == 0 && len(relations) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.projectLocked(projectID)

	ensureEndpoint := func(name string, sourceIDs, filePaths []string) {
		key := NormalizeGraphName(name)
		if key == "" {
			return
		}
		cur, ok := g.entities[key]
		if !ok {
			g.entities[key] = &Entity{
				Name:      strings.TrimSpace(name),
				SourceIDs: mergeUniqueStrings(sourceIDs, nil, true),
				FilePaths: mergeUniqueStrings(filePaths, nil, true),
			}
			return
		}
		cur.SourceIDs = mergeUniqueStrings(cur.SourceIDs, sourceIDs, true)
		cur.FilePaths = mergeUniqueStrings(cur.FilePaths, filePaths, true)
	}

	for _, in := range entities {
		name := strings.TrimSpace(in.Name)
		key := NormalizeGraphName(name)
		if key == "" {
			continue
		}
		in.Name = name
		cur, ok := g.entities[key]
		if !ok {
			cp := cloneEntity(in)
			cp.SourceIDs = mergeUniqueStrings(cp.SourceIDs, nil, true)
			cp.FilePaths = mergeUniqueStrings(cp.FilePaths, nil, true)
			g.entities[key] = &cp
			continue
		}
		if cur.Name == "" {
			cur.Name = name
		}
		if strings.TrimSpace(in.Type) != "" {
			cur.Type = strings.TrimSpace(in.Type)
		}
		cur.Description = strings.TrimSpace(in.Description)
		cur.SourceIDs = mergeUniqueStrings(cur.SourceIDs, in.SourceIDs, true)
		cur.FilePaths = mergeUniqueStrings(cur.FilePaths, in.FilePaths, true)
	}

	for _, in := range relations {
		src := strings.TrimSpace(in.Source)
		dst := strings.TrimSpace(in.Target)
		srcKey := NormalizeGraphName(src)
		dstKey := NormalizeGraphName(dst)
		if srcKey == "" || dstKey == "" || srcKey == dstKey {
			continue
		}
		ensureEndpoint(src, in.SourceIDs, in.FilePaths)
		ensureEndpoint(dst, in.SourceIDs, in.FilePaths)
		key := srcKey + "\x00" + dstKey
		in.Source = src
		in.Target = dst
		cur, ok := g.relations[key]
		if !ok {
			cp := cloneRelation(in)
			cp.SourceIDs = mergeUniqueStrings(cp.SourceIDs, nil, true)
			cp.FilePaths = mergeUniqueStrings(cp.FilePaths, nil, true)
			g.relations[key] = &cp
			continue
		}
		cur.Description = strings.TrimSpace(in.Description)
		cur.Keywords = mergeUniqueStrings(nil, in.Keywords, false)
		cur.Weight = in.Weight
		cur.SourceIDs = mergeUniqueStrings(cur.SourceIDs, in.SourceIDs, true)
		cur.FilePaths = mergeUniqueStrings(cur.FilePaths, in.FilePaths, true)
	}
	return nil
}

// GetEntities implements GraphStore.
func (s *MemoryGraphStore) GetEntities(ctx context.Context, projectID string, names []string) ([]Entity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	g := s.projects[graphProject(projectID)]
	if g == nil {
		return []Entity{}, nil
	}
	seen := map[string]bool{}
	out := make([]Entity, 0, len(names))
	for _, name := range names {
		key := NormalizeGraphName(name)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		if e, ok := g.entities[key]; ok {
			out = append(out, cloneEntity(*e))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ListEntities implements GraphStore.
func (s *MemoryGraphStore) ListEntities(ctx context.Context, projectID string) ([]Entity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	g := s.projects[graphProject(projectID)]
	if g == nil {
		return []Entity{}, nil
	}
	out := make([]Entity, 0, len(g.entities))
	for _, e := range g.entities {
		out = append(out, cloneEntity(*e))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Type < out[j].Type
	})
	return out, nil
}

// ListRelations implements GraphStore.
func (s *MemoryGraphStore) ListRelations(ctx context.Context, projectID string) ([]Relation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	g := s.projects[graphProject(projectID)]
	if g == nil {
		return []Relation{}, nil
	}
	out := make([]Relation, 0, len(g.relations))
	for _, r := range g.relations {
		out = append(out, cloneRelation(*r))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].Target < out[j].Target
	})
	return out, nil
}

// GetNeighbors implements GraphStore using breadth-first traversal.
func (s *MemoryGraphStore) GetNeighbors(ctx context.Context, projectID string, names []string, depth int) ([]Entity, []Relation, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if depth < 1 {
		depth = 1
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	g := s.projects[graphProject(projectID)]
	if g == nil {
		return []Entity{}, []Relation{}, nil
	}
	frontier := map[string]bool{}
	for _, name := range names {
		if key := NormalizeGraphName(name); key != "" {
			if _, ok := g.entities[key]; ok {
				frontier[key] = true
			}
		}
	}
	visitedEntities := map[string]bool{}
	visitedRelations := map[string]bool{}
	for hop := 0; hop < depth && len(frontier) > 0; hop++ {
		next := map[string]bool{}
		for key := range frontier {
			visitedEntities[key] = true
		}
		for relKey, rel := range g.relations {
			srcKey := NormalizeGraphName(rel.Source)
			dstKey := NormalizeGraphName(rel.Target)
			if !frontier[srcKey] && !frontier[dstKey] {
				continue
			}
			visitedRelations[relKey] = true
			if g.entities[srcKey] != nil {
				visitedEntities[srcKey] = true
				if !frontier[srcKey] {
					next[srcKey] = true
				}
			}
			if g.entities[dstKey] != nil {
				visitedEntities[dstKey] = true
				if !frontier[dstKey] {
					next[dstKey] = true
				}
			}
		}
		frontier = next
	}
	entities := make([]Entity, 0, len(visitedEntities))
	for key := range visitedEntities {
		if e := g.entities[key]; e != nil {
			entities = append(entities, cloneEntity(*e))
		}
	}
	sort.Slice(entities, func(i, j int) bool { return entities[i].Name < entities[j].Name })
	relations := make([]Relation, 0, len(visitedRelations))
	for key := range visitedRelations {
		if r := g.relations[key]; r != nil {
			relations = append(relations, cloneRelation(*r))
		}
	}
	sort.Slice(relations, func(i, j int) bool {
		if relations[i].Source != relations[j].Source {
			return relations[i].Source < relations[j].Source
		}
		return relations[i].Target < relations[j].Target
	})
	return entities, relations, nil
}

// DeleteSources implements GraphStore by removing chunk contributions from
// entities/relations and deleting records with no remaining sources.
func (s *MemoryGraphStore) DeleteSources(ctx context.Context, projectID string, sourceIDs []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(sourceIDs) == 0 {
		return nil
	}
	remove := make(map[string]bool, len(sourceIDs))
	for _, id := range sourceIDs {
		if id = strings.TrimSpace(id); id != "" {
			remove[id] = true
		}
	}
	if len(remove) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.projects[graphProject(projectID)]
	if g == nil {
		return nil
	}
	filterSources := func(ids []string) []string {
		out := make([]string, 0, len(ids))
		for _, id := range ids {
			if !remove[id] {
				out = append(out, id)
			}
		}
		return out
	}
	for key, e := range g.entities {
		e.SourceIDs = filterSources(e.SourceIDs)
		if len(e.SourceIDs) == 0 {
			delete(g.entities, key)
		}
	}
	for key, r := range g.relations {
		r.SourceIDs = filterSources(r.SourceIDs)
		srcKey := NormalizeGraphName(r.Source)
		dstKey := NormalizeGraphName(r.Target)
		if len(r.SourceIDs) == 0 || g.entities[srcKey] == nil || g.entities[dstKey] == nil {
			delete(g.relations, key)
		}
	}
	return nil
}

// DropProject implements GraphStore.
func (s *MemoryGraphStore) DropProject(ctx context.Context, projectID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.projects, graphProject(projectID))
	return nil
}

var _ GraphStore = (*MemoryGraphStore)(nil)
