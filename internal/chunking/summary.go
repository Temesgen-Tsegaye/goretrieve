package chunking

// Summary artifact kinds stored by knowledge compilation.
const (
	SummaryKindCommunity = "community"
	SummaryKindTree      = "tree"
)

// SummaryRecord is one compiled knowledge artifact node. Community records
// come from hierarchical graph community detection; tree records form a
// RAPTOR-style hierarchical summary tree over document chunks. Level 0 tree
// records are leaves referencing source chunks; Level >= 1 records are
// generated summaries.
type SummaryRecord struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`
	Level         int      `json:"level"`
	Title         string   `json:"title"`
	Summary       string   `json:"summary"`
	ParentID      string   `json:"parent_id,omitempty"`
	ChildIDs      []string `json:"child_ids,omitempty"`
	EntityNames   []string `json:"entity_names,omitempty"`
	RelationCount int      `json:"relation_count,omitempty"`
	SourceIDs     []string `json:"source_ids,omitempty"`
	FilePaths     []string `json:"file_paths,omitempty"`
}

// CompilationMeta summarizes the last knowledge compilation run for a project.
type CompilationMeta struct {
	ProjectID      string `json:"project_id,omitempty"`
	CompiledAt     int64  `json:"compiled_at"`
	ChunkCount     int    `json:"chunk_count"`
	DocumentCount  int    `json:"document_count"`
	EntityCount    int    `json:"entity_count"`
	RelationCount  int    `json:"relation_count"`
	CommunityCount int    `json:"community_count"`
	TreeNodeCount  int    `json:"tree_node_count"`
	TreeLevels     int    `json:"tree_levels"`
	Fingerprint    string `json:"fingerprint"`
	LLMUsed        bool   `json:"llm_used"`
}

// CompilationResult is the API view of compiled knowledge artifacts.
type CompilationResult struct {
	Meta        CompilationMeta `json:"meta"`
	Communities []SummaryRecord `json:"communities"`
	Tree        []SummaryRecord `json:"tree"`
}
