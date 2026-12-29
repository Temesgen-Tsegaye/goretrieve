package rag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"goretrieve/internal/chunking"
	"goretrieve/internal/parser"
	"goretrieve/internal/retrieval"
)

// DefaultProjectID is the implicit project used when no project_id is
// supplied by an API/CLI caller.
const DefaultProjectID = "default"

const projectsNamespace = "projects"

var (
	// ErrProjectNotFound reports a missing project.
	ErrProjectNotFound = errors.New("rag: project not found")
	// ErrProjectExists reports a duplicate project id.
	ErrProjectExists = errors.New("rag: project already exists")
	// ErrProjectInvalid reports an invalid project id/name/request.
	ErrProjectInvalid = errors.New("rag: invalid project")
	projectIDPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// Project is a workspace boundary for documents, chunks, vectors, parser
// routing and retrieval.
type Project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

// CreateProjectInput creates a project. ID is optional and derived from Name
// when omitted.
type CreateProjectInput struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// UpdateProjectInput updates project metadata.
type UpdateProjectInput struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
}

// NormalizeProjectID lowercases/trims a project id and maps empty to the
// default project.
func NormalizeProjectID(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "" {
		return DefaultProjectID
	}
	return id
}

// ValidateProjectID checks the slug format for a normalized project id.
func ValidateProjectID(id string) error {
	if !projectIDPattern.MatchString(id) {
		return fmt.Errorf("%w: project id %q must match [a-z0-9][a-z0-9_-]{0,63}", ErrProjectInvalid, id)
	}
	return nil
}

func projectNamespace(projectID, ns string) string {
	projectID = NormalizeProjectID(projectID)
	if projectID == DefaultProjectID {
		return ns
	}
	return "project:" + projectID + ":" + ns
}

// projectKV wraps a KVStore to isolate a custom project's namespaces. The
// default project keeps the original unprefixed namespaces for compatibility.
type projectKV struct {
	inner     chunking.KVStore
	projectID string
}

func projectKVFor(base chunking.KVStore, projectID string) chunking.KVStore {
	projectID = NormalizeProjectID(projectID)
	if projectID == DefaultProjectID {
		return base
	}
	return &projectKV{inner: base, projectID: projectID}
}

func (k *projectKV) Get(ctx context.Context, ns, key string) ([]byte, bool, error) {
	return k.inner.Get(ctx, projectNamespace(k.projectID, ns), key)
}

func (k *projectKV) GetMany(ctx context.Context, ns string, keys []string) (map[string][]byte, error) {
	return k.inner.GetMany(ctx, projectNamespace(k.projectID, ns), keys)
}

func (k *projectKV) Upsert(ctx context.Context, ns string, items map[string][]byte) error {
	return k.inner.Upsert(ctx, projectNamespace(k.projectID, ns), items)
}

func (k *projectKV) Delete(ctx context.Context, ns string, keys []string) error {
	return k.inner.Delete(ctx, projectNamespace(k.projectID, ns), keys)
}

func (k *projectKV) List(ctx context.Context, ns, prefix string) (map[string][]byte, error) {
	return k.inner.List(ctx, projectNamespace(k.projectID, ns), prefix)
}

func (k *projectKV) Flush(ctx context.Context, ns string) error {
	return k.inner.Flush(ctx, projectNamespace(k.projectID, ns))
}

func (k *projectKV) Drop(ctx context.Context, ns string) error {
	return k.inner.Drop(ctx, projectNamespace(k.projectID, ns))
}

type projectVectorStore struct {
	inner     chunking.VectorStore
	projectID string
}

func projectVectorFor(base chunking.VectorStore, projectID string) chunking.VectorStore {
	projectID = NormalizeProjectID(projectID)
	if projectID == DefaultProjectID {
		return base
	}
	return &projectVectorStore{inner: base, projectID: projectID}
}

func (v *projectVectorStore) Upsert(ctx context.Context, ns string, records []chunking.VectorRecord) error {
	return v.inner.Upsert(ctx, projectNamespace(v.projectID, ns), records)
}

func (v *projectVectorStore) Query(ctx context.Context, ns string, vector []float32, topK int, filter chunking.VectorFilter) ([]chunking.VectorHit, error) {
	return v.inner.Query(ctx, projectNamespace(v.projectID, ns), vector, topK, filter)
}

func (v *projectVectorStore) Delete(ctx context.Context, ns string, ids []string) error {
	return v.inner.Delete(ctx, projectNamespace(v.projectID, ns), ids)
}

func (v *projectVectorStore) Flush(ctx context.Context, ns string) error {
	return v.inner.Flush(ctx, projectNamespace(v.projectID, ns))
}

func (v *projectVectorStore) Drop(ctx context.Context, ns string) error {
	return v.inner.Drop(ctx, projectNamespace(v.projectID, ns))
}

func loadProjectRecord(ctx context.Context, kv chunking.KVStore, id string) (Project, bool, error) {
	raw, ok, err := kv.Get(ctx, projectsNamespace, id)
	if err != nil {
		return Project{}, false, err
	}
	if !ok {
		return Project{}, false, nil
	}
	var p Project
	if err := json.Unmarshal(raw, &p); err != nil {
		return Project{}, false, fmt.Errorf("rag: decode project %q: %w", id, err)
	}
	if p.ID == "" {
		p.ID = id
	}
	return p, true, nil
}

func saveProjectRecord(ctx context.Context, kv chunking.KVStore, p Project) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := kv.Upsert(ctx, projectsNamespace, map[string][]byte{p.ID: data}); err != nil {
		return fmt.Errorf("rag: save project %q: %w", p.ID, err)
	}
	return nil
}

// EnsureDefaultProject creates the default project record when absent.
func EnsureDefaultProject(ctx context.Context, kv chunking.KVStore) error {
	if kv == nil {
		return errors.New("rag: nil kv store")
	}
	if _, ok, err := loadProjectRecord(ctx, kv, DefaultProjectID); err != nil {
		return err
	} else if ok {
		return nil
	}
	now := time.Now().Unix()
	return saveProjectRecord(ctx, kv, Project{
		ID:          DefaultProjectID,
		Name:        "Default project",
		Description: "Default workspace created automatically",
		CreatedAt:   now,
		UpdatedAt:   now,
	})
}

// ProjectExists reports whether id exists in the project store.
func ProjectExists(ctx context.Context, kv chunking.KVStore, id string) (bool, error) {
	id = NormalizeProjectID(id)
	if err := ValidateProjectID(id); err != nil {
		return false, err
	}
	_, ok, err := loadProjectRecord(ctx, kv, id)
	return ok, err
}

func slugifyProjectID(name string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 64 {
			break
		}
	}
	id := strings.Trim(b.String(), "-")
	if id == "" {
		id = "project"
	}
	return id
}

func nextAvailableProjectID(ctx context.Context, kv chunking.KVStore, base string) (string, error) {
	id := base
	for i := 2; i < 10000; i++ {
		ok, err := ProjectExists(ctx, kv, id)
		if err != nil {
			return "", err
		}
		if !ok {
			return id, nil
		}
		id = fmt.Sprintf("%s-%d", base, i)
		if len(id) > 64 {
			id = fmt.Sprintf("%s-%d", base[:56], i)
		}
	}
	return "", errors.New("rag: unable to allocate project id")
}

// CreateProjectRecord validates and stores a new project.
func CreateProjectRecord(ctx context.Context, kv chunking.KVStore, input CreateProjectInput) (*Project, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: project name is required", ErrProjectInvalid)
	}
	explicit := strings.TrimSpace(input.ID) != ""
	id := NormalizeProjectID(input.ID)
	if !explicit {
		var err error
		id, err = nextAvailableProjectID(ctx, kv, slugifyProjectID(name))
		if err != nil {
			return nil, err
		}
	}
	if err := ValidateProjectID(id); err != nil {
		return nil, err
	}
	if _, ok, err := loadProjectRecord(ctx, kv, id); err != nil {
		return nil, err
	} else if ok {
		return nil, fmt.Errorf("%w: %q", ErrProjectExists, id)
	}
	now := time.Now().Unix()
	p := Project{
		ID:          id,
		Name:        name,
		Description: strings.TrimSpace(input.Description),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := saveProjectRecord(ctx, kv, p); err != nil {
		return nil, err
	}
	return &p, nil
}

// ListProjectRecords returns all projects ordered by creation time/id.
func ListProjectRecords(ctx context.Context, kv chunking.KVStore) ([]Project, error) {
	items, err := kv.List(ctx, projectsNamespace, "")
	if err != nil {
		return nil, err
	}
	out := make([]Project, 0, len(items))
	for key, raw := range items {
		var p Project
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, fmt.Errorf("rag: decode project %q: %w", key, err)
		}
		if p.ID == "" {
			p.ID = key
		}
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// UpdateProjectRecord renames/updates a project.
func UpdateProjectRecord(ctx context.Context, kv chunking.KVStore, id string, input UpdateProjectInput) (*Project, error) {
	id = NormalizeProjectID(id)
	if err := ValidateProjectID(id); err != nil {
		return nil, err
	}
	p, ok, err := loadProjectRecord(ctx, kv, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrProjectNotFound, id)
	}
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if name == "" {
			return nil, fmt.Errorf("%w: project name is required", ErrProjectInvalid)
		}
		p.Name = name
	}
	if input.Description != nil {
		p.Description = strings.TrimSpace(*input.Description)
	}
	p.UpdatedAt = time.Now().Unix()
	if err := saveProjectRecord(ctx, kv, p); err != nil {
		return nil, err
	}
	return &p, nil
}

// DeleteProjectRecord removes only the project metadata record.
func DeleteProjectRecord(ctx context.Context, kv chunking.KVStore, id string) error {
	id = NormalizeProjectID(id)
	if id == DefaultProjectID {
		return fmt.Errorf("%w: the default project cannot be deleted", ErrProjectInvalid)
	}
	if err := ValidateProjectID(id); err != nil {
		return err
	}
	if _, ok, err := loadProjectRecord(ctx, kv, id); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("%w: %q", ErrProjectNotFound, id)
	}
	return kv.Delete(ctx, projectsNamespace, []string{id})
}

// LoadProjectParserRouting loads persisted parser routing for a project.
func LoadProjectParserRouting(ctx context.Context, baseKV chunking.KVStore, projectID string) (parser.RoutingConfig, bool, error) {
	return LoadParserRouting(ctx, projectKVFor(baseKV, projectID))
}

// SaveProjectParserRouting stores parser routing for a project.
func SaveProjectParserRouting(ctx context.Context, baseKV chunking.KVStore, projectID string, rc parser.RoutingConfig) error {
	return SaveParserRouting(ctx, projectKVFor(baseKV, projectID), rc)
}

// DeleteProjectParserRouting removes persisted parser routing for a project.
func DeleteProjectParserRouting(ctx context.Context, baseKV chunking.KVStore, projectID string) error {
	return DeleteParserRouting(ctx, projectKVFor(baseKV, projectID))
}

// projectOutputDir returns the output directory for a project's parsed files.
func projectOutputDir(base, projectID string) string {
	return joinPath(base, NormalizeProjectID(projectID))
}

func joinPath(base, child string) string {
	return filepath.Join(base, child)
}

func removeOutputDir(base, projectID string) error {
	if strings.TrimSpace(base) == "" {
		return nil
	}
	return os.RemoveAll(projectOutputDir(base, projectID))
}

// Engine project APIs.

// ListProjects returns all projects.
func (e *Engine) ListProjects(ctx context.Context) ([]Project, error) {
	if err := EnsureDefaultProject(ctx, e.kv); err != nil {
		return nil, err
	}
	return ListProjectRecords(ctx, e.kv)
}

// GetProject returns one project.
func (e *Engine) GetProject(ctx context.Context, id string) (*Project, error) {
	id = NormalizeProjectID(id)
	if err := ValidateProjectID(id); err != nil {
		return nil, err
	}
	p, ok, err := loadProjectRecord(ctx, e.kv, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrProjectNotFound, id)
	}
	return &p, nil
}

// CreateProject creates a project record and seeds its parser routing.
func (e *Engine) CreateProject(ctx context.Context, input CreateProjectInput) (*Project, error) {
	p, err := CreateProjectRecord(ctx, e.kv, input)
	if err != nil {
		return nil, err
	}
	if err := SaveProjectParserRouting(ctx, e.kv, p.ID, e.defaultRouting); err != nil {
		_ = DeleteProjectRecord(ctx, e.kv, p.ID)
		return nil, err
	}
	return p, nil
}

// UpdateProject updates project metadata.
func (e *Engine) UpdateProject(ctx context.Context, id string, input UpdateProjectInput) (*Project, error) {
	return UpdateProjectRecord(ctx, e.kv, id, input)
}

var projectKVNamespaces = []string{
	chunking.NSFullDocs,
	chunking.NSDocStatus,
	chunking.NSTextChunks,
	chunking.NSLLMCache,
	chunking.NSFullEntities,
	chunking.NSFullRelations,
	chunking.NSEntityChunks,
	chunking.NSRelationChunks,
	chunking.NSEntitiesVDB,
	chunking.NSRelationsVDB,
	chunking.NSCommunitySummaries,
	chunking.NSSummaryTree,
	chunking.NSCompilationMeta,
	parserRoutingNamespace,
	nsIngestBatches,
	nsIngestEntries,
	nsIngestEvents,
}

var projectVectorNamespaces = []string{
	chunking.NSChunksVDB,
	chunking.NSEntitiesVDB,
	chunking.NSRelationsVDB,
	chunking.NSSummariesVDB,
}

// DeleteProject removes a project's metadata, namespaced KV/vector records,
// cached runtime and output folder. The default project cannot be deleted.
func (e *Engine) DeleteProject(ctx context.Context, id string) error {
	id = NormalizeProjectID(id)
	if id == DefaultProjectID {
		return fmt.Errorf("%w: the default project cannot be deleted", ErrProjectInvalid)
	}
	if err := ValidateProjectID(id); err != nil {
		return err
	}
	if _, ok, err := loadProjectRecord(ctx, e.kv, id); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("%w: %q", ErrProjectNotFound, id)
	}

	kv := projectKVFor(e.kv, id)
	vec := projectVectorFor(e.vector, id)
	for _, ns := range projectKVNamespaces {
		if err := kv.Drop(ctx, ns); err != nil {
			return fmt.Errorf("rag: delete project %q kv %s: %w", id, ns, err)
		}
	}
	for _, ns := range projectVectorNamespaces {
		if err := vec.Drop(ctx, ns); err != nil {
			return fmt.Errorf("rag: delete project %q vector %s: %w", id, ns, err)
		}
	}
	if e.graph != nil {
		if err := e.graph.DropProject(ctx, id); err != nil {
			return fmt.Errorf("rag: delete project %q graph: %w", id, err)
		}
	}
	if err := DeleteProjectRecord(ctx, e.kv, id); err != nil {
		return err
	}
	e.runtimeMu.Lock()
	delete(e.runtimes, id)
	e.runtimeMu.Unlock()
	_ = removeOutputDir(e.outputDir, id)
	_ = removeOutputDir(e.originalDir, id)
	return nil
}

// requireProject validates that a project exists (creating/accepting default).
func (e *Engine) requireProject(ctx context.Context, raw string) (string, error) {
	id := NormalizeProjectID(raw)
	if err := ValidateProjectID(id); err != nil {
		return "", err
	}
	if id == DefaultProjectID {
		if err := EnsureDefaultProject(ctx, e.kv); err != nil {
			return "", err
		}
		return id, nil
	}
	if _, ok, err := loadProjectRecord(ctx, e.kv, id); err != nil {
		return "", err
	} else if !ok {
		return "", fmt.Errorf("%w: %q", ErrProjectNotFound, id)
	}
	return id, nil
}

func optionalProjectID(projectID []string) string {
	if len(projectID) > 0 {
		return NormalizeProjectID(projectID[0])
	}
	return DefaultProjectID
}

type projectRuntime struct {
	kv        chunking.KVStore
	vector    chunking.VectorStore
	pipeline  *chunking.Pipeline
	retriever *retrieval.Retriever
}

func (e *Engine) runtimeFor(projectID string) (*projectRuntime, error) {
	projectID = NormalizeProjectID(projectID)
	if projectID == DefaultProjectID {
		return &projectRuntime{
			kv:        e.kv,
			vector:    e.vector,
			pipeline:  e.pipeline,
			retriever: e.retriever,
		}, nil
	}
	e.runtimeMu.Lock()
	defer e.runtimeMu.Unlock()
	if rt, ok := e.runtimes[projectID]; ok {
		return rt, nil
	}
	kv := projectKVFor(e.kv, projectID)
	vec := projectVectorFor(e.vector, projectID)
	chunker := &chunking.Chunker{
		Tokenizer:              e.tokenizer,
		Embedder:               e.embedder,
		MaxExtractInputTokens:  e.cfg.Chunking.MaxExtractInputTokens,
		MinMMDescriptionTokens: e.cfg.Chunking.MinMMDescriptionTokens,
	}
	pipe, err := chunking.NewPipeline(chunking.PipelineConfig{
		KV:                     kv,
		Vector:                 vec,
		Embedder:               e.embedder,
		Tokenizer:              e.tokenizer,
		Chunker:                chunker,
		Graph:                  e.graph,
		GraphExtractor:         e.graphExtractor,
		GraphSummarizer:        e.graphSummarizer,
		MultimodalAnalyzer:     e.multimodalAnalyzer,
		EmbeddingTokenLimit:    e.cfg.Chunking.EmbeddingTokenLimit,
		EmbeddingBatchSize:     e.cfg.Chunking.EmbeddingBatchSize,
		MaxExtractInputTokens:  e.cfg.Chunking.MaxExtractInputTokens,
		MinMMDescriptionTokens: e.cfg.Chunking.MinMMDescriptionTokens,
	})
	if err != nil {
		return nil, err
	}
	rt := &projectRuntime{
		kv:       kv,
		vector:   vec,
		pipeline: pipe,
		retriever: retrieval.New(kv, vec, e.embedder, e.tokenizer, retrieval.Config{
			DefaultMode:      e.cfg.Retrieval.DefaultMode,
			DefaultTopK:      e.cfg.Retrieval.DefaultTopK,
			MaxTopK:          e.cfg.Retrieval.MaxTopK,
			VectorWeight:     e.cfg.Retrieval.VectorWeight,
			KeywordWeight:    e.cfg.Retrieval.KeywordWeight,
			TokenBudget:      e.cfg.Retrieval.TokenBudget,
			GraphMaxHops:     e.cfg.Graph.MaxHops,
			GraphWeight:      e.cfg.Graph.Weight,
			GraphTopK:        e.cfg.Graph.EntityTopK,
			SummaryTopK:      e.cfg.Retrieval.SummaryTopK,
			Planner:          newRetrievalModePlanner(e.keywordChat),
			KeywordExtractor: e.keywordExtractor,
			Reranker:         e.reranker,
			SummaryRefresher: e,
		}, e.graph),
	}
	if e.runtimes == nil {
		e.runtimes = map[string]*projectRuntime{}
	}
	e.runtimes[projectID] = rt
	return rt, nil
}
