// Package neo4j provides a Neo4j-backed GraphStore for the chunking graph
// layer. Entities are stored as :Entity nodes and relations as :RELATION edges,
// scoped by project_id.
package neo4j

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"goretrieve/internal/chunking"
)

// Config configures the Neo4j graph adapter.
type Config struct {
	URI      string
	Username string
	Password string
	Database string
}

// GraphStore implements chunking.GraphStore on Neo4j.
type GraphStore struct {
	driver   neo4jdriver.DriverWithContext
	database string
}

// New connects to Neo4j, verifies connectivity and ensures graph constraints.
func New(ctx context.Context, cfg Config) (*GraphStore, error) {
	cfg.URI = strings.TrimSpace(cfg.URI)
	if cfg.URI == "" {
		return nil, errors.New("neo4j: URI is required")
	}
	if strings.TrimSpace(cfg.Username) == "" {
		cfg.Username = "neo4j"
	}
	if cfg.Database == "" {
		cfg.Database = "neo4j"
	}
	driver, err := neo4jdriver.NewDriverWithContext(cfg.URI, neo4jdriver.BasicAuth(cfg.Username, cfg.Password, ""))
	if err != nil {
		return nil, fmt.Errorf("neo4j: create driver: %w", err)
	}
	store := &GraphStore{driver: driver, database: cfg.Database}
	verifyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := driver.VerifyConnectivity(verifyCtx); err != nil {
		_ = driver.Close(context.Background())
		return nil, fmt.Errorf("neo4j: connect %s: %w", cfg.URI, err)
	}
	if err := store.ensureSchema(ctx); err != nil {
		_ = driver.Close(context.Background())
		return nil, err
	}
	return store, nil
}

func (g *GraphStore) ensureSchema(ctx context.Context) error {
	session := g.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: g.database})
	defer session.Close(ctx)
	work := func(tx neo4jdriver.ManagedTransaction) (any, error) {
		queries := []string{
			`CREATE CONSTRAINT goretrieve_entity_key IF NOT EXISTS
			 FOR (e:Entity) REQUIRE (e.project_id, e.key) IS UNIQUE`,
		}
		for _, q := range queries {
			res, err := tx.Run(ctx, q, nil)
			if err != nil {
				return nil, err
			}
			if _, err := res.Consume(ctx); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	if _, err := session.ExecuteWrite(ctx, work); err != nil {
		return fmt.Errorf("neo4j: ensure schema: %w", err)
	}
	return nil
}

// Close releases the driver.
func (g *GraphStore) Close(ctx context.Context) error {
	if g == nil || g.driver == nil {
		return nil
	}
	return g.driver.Close(ctx)
}

func projectID(projectID string) string {
	projectID = strings.ToLower(strings.TrimSpace(projectID))
	if projectID == "" {
		return "default"
	}
	return projectID
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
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
	return out
}

func stringSlice(value any) []string {
	switch v := value.(type) {
	case []string:
		return append([]string(nil), v...)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return []string{}
	}
}

func floatValue(value any) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int64:
		return float64(v)
	case int:
		return float64(v)
	default:
		return 0
	}
}

// UpsertGraph implements chunking.GraphStore.
func (g *GraphStore) UpsertGraph(ctx context.Context, project string, entities []chunking.Entity, relations []chunking.Relation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(entities) == 0 && len(relations) == 0 {
		return nil
	}
	project = projectID(project)

	type entityRow struct {
		Key         string   `json:"key"`
		Name        string   `json:"name"`
		Type        string   `json:"type"`
		Description string   `json:"description"`
		SourceIDs   []string `json:"source_ids"`
		FilePaths   []string `json:"file_paths"`
	}
	entityMap := map[string]entityRow{}
	addEntity := func(name, typ, desc string, sourceIDs, filePaths []string) {
		name = strings.TrimSpace(name)
		key := chunking.NormalizeGraphName(name)
		if key == "" {
			return
		}
		if cur, ok := entityMap[key]; ok {
			if cur.Type == "" {
				cur.Type = typ
			}
			if desc != "" && !strings.Contains(cur.Description, desc) {
				if cur.Description == "" {
					cur.Description = desc
				} else {
					cur.Description += "\n" + desc
				}
			}
			cur.SourceIDs = uniqueStrings(append(cur.SourceIDs, sourceIDs...))
			cur.FilePaths = uniqueStrings(append(cur.FilePaths, filePaths...))
			entityMap[key] = cur
			return
		}
		entityMap[key] = entityRow{
			Key:         key,
			Name:        name,
			Type:        typ,
			Description: strings.TrimSpace(desc),
			SourceIDs:   uniqueStrings(sourceIDs),
			FilePaths:   uniqueStrings(filePaths),
		}
	}
	for _, e := range entities {
		addEntity(e.Name, strings.TrimSpace(e.Type), strings.TrimSpace(e.Description), e.SourceIDs, e.FilePaths)
	}
	type relationRow struct {
		SourceKey   string   `json:"source_key"`
		TargetKey   string   `json:"target_key"`
		Description string   `json:"description"`
		Keywords    []string `json:"keywords"`
		Weight      float64  `json:"weight"`
		SourceIDs   []string `json:"source_ids"`
		FilePaths   []string `json:"file_paths"`
	}
	relRows := make([]relationRow, 0, len(relations))
	relSeen := map[string]int{}
	for _, r := range relations {
		srcName := strings.TrimSpace(r.Source)
		dstName := strings.TrimSpace(r.Target)
		srcKey := chunking.NormalizeGraphName(srcName)
		dstKey := chunking.NormalizeGraphName(dstName)
		if srcKey == "" || dstKey == "" || srcKey == dstKey {
			continue
		}
		if _, ok := entityMap[srcKey]; !ok {
			addEntity(srcName, "", "", r.SourceIDs, r.FilePaths)
		}
		if _, ok := entityMap[dstKey]; !ok {
			addEntity(dstName, "", "", r.SourceIDs, r.FilePaths)
		}
		row := relationRow{
			SourceKey:   srcKey,
			TargetKey:   dstKey,
			Description: strings.TrimSpace(r.Description),
			Keywords:    uniqueStrings(r.Keywords),
			Weight:      r.Weight,
			SourceIDs:   uniqueStrings(r.SourceIDs),
			FilePaths:   uniqueStrings(r.FilePaths),
		}
		key := srcKey + "\x00" + dstKey
		if idx, ok := relSeen[key]; ok {
			cur := &relRows[idx]
			if row.Description != "" && !strings.Contains(cur.Description, row.Description) {
				if cur.Description == "" {
					cur.Description = row.Description
				} else {
					cur.Description += "\n" + row.Description
				}
			}
			cur.Keywords = uniqueStrings(append(cur.Keywords, row.Keywords...))
			cur.SourceIDs = uniqueStrings(append(cur.SourceIDs, row.SourceIDs...))
			cur.FilePaths = uniqueStrings(append(cur.FilePaths, row.FilePaths...))
			if row.Weight > cur.Weight {
				cur.Weight = row.Weight
			}
			continue
		}
		relSeen[key] = len(relRows)
		relRows = append(relRows, row)
	}
	paramEntities := make([]map[string]any, 0, len(entityMap))
	for _, e := range entityMap {
		paramEntities = append(paramEntities, map[string]any{
			"key":         e.Key,
			"name":        e.Name,
			"type":        e.Type,
			"description": e.Description,
			"source_ids":  e.SourceIDs,
			"file_paths":  e.FilePaths,
		})
	}
	paramRelations := make([]map[string]any, 0, len(relRows))
	for _, r := range relRows {
		paramRelations = append(paramRelations, map[string]any{
			"source_key":  r.SourceKey,
			"target_key":  r.TargetKey,
			"description": r.Description,
			"keywords":    r.Keywords,
			"weight":      r.Weight,
			"source_ids":  r.SourceIDs,
			"file_paths":  r.FilePaths,
		})
	}

	session := g.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: g.database})
	defer session.Close(ctx)
	work := func(tx neo4jdriver.ManagedTransaction) (any, error) {
		if len(paramEntities) > 0 {
			res, err := tx.Run(ctx, `
UNWIND $entities AS row
MERGE (e:Entity {project_id: $project, key: row.key})
ON CREATE SET
  e.name = row.name,
  e.type = row.type,
  e.description = row.description,
  e.source_ids = row.source_ids,
  e.file_paths = row.file_paths
ON MATCH SET
  e.name = CASE WHEN coalesce(e.name, '') = '' THEN row.name ELSE e.name END,
  e.type = CASE WHEN coalesce(e.type, '') = '' THEN row.type ELSE e.type END,
  e.description = CASE
    WHEN row.description = '' OR coalesce(e.description, '') CONTAINS row.description THEN coalesce(e.description, '')
    WHEN coalesce(e.description, '') = '' THEN row.description
    ELSE e.description + '\n' + row.description
  END,
  e.source_ids = reduce(acc = coalesce(e.source_ids, []), s IN row.source_ids | CASE WHEN s IN acc THEN acc ELSE acc + s END),
  e.file_paths = reduce(acc = coalesce(e.file_paths, []), p IN row.file_paths | CASE WHEN p IN acc THEN acc ELSE acc + p END)
`, map[string]any{"project": project, "entities": paramEntities})
			if err != nil {
				return nil, err
			}
			if _, err := res.Consume(ctx); err != nil {
				return nil, err
			}
		}
		if len(paramRelations) > 0 {
			res, err := tx.Run(ctx, `
UNWIND $relations AS row
MATCH (a:Entity {project_id: $project, key: row.source_key})
MATCH (b:Entity {project_id: $project, key: row.target_key})
MERGE (a)-[r:RELATION {project_id: $project}]->(b)
ON CREATE SET
  r.description = row.description,
  r.keywords = row.keywords,
  r.weight = row.weight,
  r.source_ids = row.source_ids,
  r.file_paths = row.file_paths
ON MATCH SET
  r.description = CASE
    WHEN row.description = '' OR coalesce(r.description, '') CONTAINS row.description THEN coalesce(r.description, '')
    WHEN coalesce(r.description, '') = '' THEN row.description
    ELSE r.description + '\n' + row.description
  END,
  r.keywords = reduce(acc = coalesce(r.keywords, []), k IN row.keywords | CASE WHEN k IN acc THEN acc ELSE acc + k END),
  r.source_ids = reduce(acc = coalesce(r.source_ids, []), s IN row.source_ids | CASE WHEN s IN acc THEN acc ELSE acc + s END),
  r.file_paths = reduce(acc = coalesce(r.file_paths, []), p IN row.file_paths | CASE WHEN p IN acc THEN acc ELSE acc + p END),
  r.weight = CASE WHEN row.weight > coalesce(r.weight, 0.0) THEN row.weight ELSE coalesce(r.weight, 0.0) END
`, map[string]any{"project": project, "relations": paramRelations})
			if err != nil {
				return nil, err
			}
			if _, err := res.Consume(ctx); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	if _, err := session.ExecuteWrite(ctx, work); err != nil {
		return fmt.Errorf("neo4j: upsert graph: %w", err)
	}
	return nil
}

// PutGraph implements chunking.GraphStore with authoritative description
// replacement and additive provenance.
func (g *GraphStore) PutGraph(ctx context.Context, project string, entities []chunking.Entity, relations []chunking.Relation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(entities) == 0 && len(relations) == 0 {
		return nil
	}
	project = projectID(project)

	type entityRow struct {
		Key         string   `json:"key"`
		Name        string   `json:"name"`
		Type        string   `json:"type"`
		Description string   `json:"description"`
		SourceIDs   []string `json:"source_ids"`
		FilePaths   []string `json:"file_paths"`
	}
	entityMap := map[string]entityRow{}
	for _, e := range entities {
		name := strings.TrimSpace(e.Name)
		key := chunking.NormalizeGraphName(name)
		if key == "" {
			continue
		}
		entityMap[key] = entityRow{
			Key:         key,
			Name:        name,
			Type:        strings.TrimSpace(e.Type),
			Description: strings.TrimSpace(e.Description),
			SourceIDs:   uniqueStrings(e.SourceIDs),
			FilePaths:   uniqueStrings(e.FilePaths),
		}
	}
	type relationRow struct {
		SourceKey   string   `json:"source_key"`
		TargetKey   string   `json:"target_key"`
		Description string   `json:"description"`
		Keywords    []string `json:"keywords"`
		Weight      float64  `json:"weight"`
		SourceIDs   []string `json:"source_ids"`
		FilePaths   []string `json:"file_paths"`
	}
	relRows := make([]relationRow, 0, len(relations))
	for _, r := range relations {
		srcName := strings.TrimSpace(r.Source)
		dstName := strings.TrimSpace(r.Target)
		srcKey := chunking.NormalizeGraphName(srcName)
		dstKey := chunking.NormalizeGraphName(dstName)
		if srcKey == "" || dstKey == "" || srcKey == dstKey {
			continue
		}
		if _, ok := entityMap[srcKey]; !ok {
			entityMap[srcKey] = entityRow{Key: srcKey, Name: srcName, SourceIDs: uniqueStrings(r.SourceIDs), FilePaths: uniqueStrings(r.FilePaths)}
		}
		if _, ok := entityMap[dstKey]; !ok {
			entityMap[dstKey] = entityRow{Key: dstKey, Name: dstName, SourceIDs: uniqueStrings(r.SourceIDs), FilePaths: uniqueStrings(r.FilePaths)}
		}
		relRows = append(relRows, relationRow{
			SourceKey:   srcKey,
			TargetKey:   dstKey,
			Description: strings.TrimSpace(r.Description),
			Keywords:    uniqueStrings(r.Keywords),
			Weight:      r.Weight,
			SourceIDs:   uniqueStrings(r.SourceIDs),
			FilePaths:   uniqueStrings(r.FilePaths),
		})
	}
	paramEntities := make([]map[string]any, 0, len(entityMap))
	for _, e := range entityMap {
		paramEntities = append(paramEntities, map[string]any{
			"key":         e.Key,
			"name":        e.Name,
			"type":        e.Type,
			"description": e.Description,
			"source_ids":  e.SourceIDs,
			"file_paths":  e.FilePaths,
		})
	}
	paramRelations := make([]map[string]any, 0, len(relRows))
	for _, r := range relRows {
		paramRelations = append(paramRelations, map[string]any{
			"source_key":  r.SourceKey,
			"target_key":  r.TargetKey,
			"description": r.Description,
			"keywords":    r.Keywords,
			"weight":      r.Weight,
			"source_ids":  r.SourceIDs,
			"file_paths":  r.FilePaths,
		})
	}

	session := g.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: g.database})
	defer session.Close(ctx)
	work := func(tx neo4jdriver.ManagedTransaction) (any, error) {
		if len(paramEntities) > 0 {
			res, err := tx.Run(ctx, `
UNWIND $entities AS row
MERGE (e:Entity {project_id: $project, key: row.key})
ON CREATE SET
  e.name = row.name,
  e.type = row.type,
  e.description = row.description,
  e.source_ids = row.source_ids,
  e.file_paths = row.file_paths
ON MATCH SET
  e.name = CASE WHEN coalesce(e.name, '') = '' THEN row.name ELSE e.name END,
  e.type = CASE WHEN row.type <> '' THEN row.type ELSE coalesce(e.type, '') END,
  e.description = row.description,
  e.source_ids = reduce(acc = coalesce(e.source_ids, []), s IN row.source_ids | CASE WHEN s IN acc THEN acc ELSE acc + s END),
  e.file_paths = reduce(acc = coalesce(e.file_paths, []), p IN row.file_paths | CASE WHEN p IN acc THEN acc ELSE acc + p END)
`, map[string]any{"project": project, "entities": paramEntities})
			if err != nil {
				return nil, err
			}
			if _, err := res.Consume(ctx); err != nil {
				return nil, err
			}
		}
		if len(paramRelations) > 0 {
			res, err := tx.Run(ctx, `
UNWIND $relations AS row
MATCH (a:Entity {project_id: $project, key: row.source_key})
MATCH (b:Entity {project_id: $project, key: row.target_key})
MERGE (a)-[r:RELATION {project_id: $project}]->(b)
ON CREATE SET
  r.description = row.description,
  r.keywords = row.keywords,
  r.weight = row.weight,
  r.source_ids = row.source_ids,
  r.file_paths = row.file_paths
ON MATCH SET
  r.description = row.description,
  r.keywords = row.keywords,
  r.weight = row.weight,
  r.source_ids = reduce(acc = coalesce(r.source_ids, []), s IN row.source_ids | CASE WHEN s IN acc THEN acc ELSE acc + s END),
  r.file_paths = reduce(acc = coalesce(r.file_paths, []), p IN row.file_paths | CASE WHEN p IN acc THEN acc ELSE acc + p END)
`, map[string]any{"project": project, "relations": paramRelations})
			if err != nil {
				return nil, err
			}
			if _, err := res.Consume(ctx); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	if _, err := session.ExecuteWrite(ctx, work); err != nil {
		return fmt.Errorf("neo4j: put graph: %w", err)
	}
	return nil
}

func (g *GraphStore) queryEntities(ctx context.Context, cypher string, params map[string]any) ([]chunking.Entity, error) {
	session := g.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: g.database, AccessMode: neo4jdriver.AccessModeRead})
	defer session.Close(ctx)
	work := func(tx neo4jdriver.ManagedTransaction) (any, error) {
		res, err := tx.Run(ctx, cypher, params)
		if err != nil {
			return nil, err
		}
		records, err := res.Collect(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]chunking.Entity, 0, len(records))
		for _, rec := range records {
			name, _, _ := neo4jdriver.GetRecordValue[string](rec, "name")
			typ, _, _ := neo4jdriver.GetRecordValue[string](rec, "type")
			desc, _, _ := neo4jdriver.GetRecordValue[string](rec, "description")
			sourceValue, _ := rec.Get("source_ids")
			fileValue, _ := rec.Get("file_paths")
			out = append(out, chunking.Entity{
				Name:        name,
				Type:        typ,
				Description: desc,
				SourceIDs:   stringSlice(sourceValue),
				FilePaths:   stringSlice(fileValue),
			})
		}
		return out, nil
	}
	raw, err := session.ExecuteRead(ctx, work)
	if err != nil {
		return nil, fmt.Errorf("neo4j: query entities: %w", err)
	}
	out, _ := raw.([]chunking.Entity)
	return out, nil
}

// GetEntities implements chunking.GraphStore.
func (g *GraphStore) GetEntities(ctx context.Context, project string, names []string) ([]chunking.Entity, error) {
	keys := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		key := chunking.NormalizeGraphName(name)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return []chunking.Entity{}, nil
	}
	return g.queryEntities(ctx, `
MATCH (e:Entity {project_id: $project})
WHERE e.key IN $keys
RETURN e.name AS name, coalesce(e.type, '') AS type, coalesce(e.description, '') AS description,
       coalesce(e.source_ids, []) AS source_ids, coalesce(e.file_paths, []) AS file_paths
ORDER BY e.name`, map[string]any{"project": projectID(project), "keys": keys})
}

// ListEntities implements chunking.GraphStore.
func (g *GraphStore) ListEntities(ctx context.Context, project string) ([]chunking.Entity, error) {
	return g.queryEntities(ctx, `
MATCH (e:Entity {project_id: $project})
RETURN e.name AS name, coalesce(e.type, '') AS type, coalesce(e.description, '') AS description,
       coalesce(e.source_ids, []) AS source_ids, coalesce(e.file_paths, []) AS file_paths
ORDER BY e.name`, map[string]any{"project": projectID(project)})
}

func (g *GraphStore) queryRelations(ctx context.Context, cypher string, params map[string]any) ([]chunking.Relation, error) {
	session := g.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: g.database, AccessMode: neo4jdriver.AccessModeRead})
	defer session.Close(ctx)
	work := func(tx neo4jdriver.ManagedTransaction) (any, error) {
		res, err := tx.Run(ctx, cypher, params)
		if err != nil {
			return nil, err
		}
		records, err := res.Collect(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]chunking.Relation, 0, len(records))
		for _, rec := range records {
			source, _, _ := neo4jdriver.GetRecordValue[string](rec, "source")
			target, _, _ := neo4jdriver.GetRecordValue[string](rec, "target")
			desc, _, _ := neo4jdriver.GetRecordValue[string](rec, "description")
			weight, _, _ := neo4jdriver.GetRecordValue[float64](rec, "weight")
			if weight == 0 {
				rawWeight, _ := rec.Get("weight")
				weight = floatValue(rawWeight)
			}
			kwValue, _ := rec.Get("keywords")
			sourceValue, _ := rec.Get("source_ids")
			fileValue, _ := rec.Get("file_paths")
			out = append(out, chunking.Relation{
				Source:      source,
				Target:      target,
				Description: desc,
				Keywords:    stringSlice(kwValue),
				Weight:      weight,
				SourceIDs:   stringSlice(sourceValue),
				FilePaths:   stringSlice(fileValue),
			})
		}
		return out, nil
	}
	raw, err := session.ExecuteRead(ctx, work)
	if err != nil {
		return nil, fmt.Errorf("neo4j: query relations: %w", err)
	}
	out, _ := raw.([]chunking.Relation)
	return out, nil
}

const relationReturn = `
RETURN startNode(r).name AS source, endNode(r).name AS target,
       coalesce(r.description, '') AS description, coalesce(r.keywords, []) AS keywords,
       coalesce(r.weight, 0.0) AS weight, coalesce(r.source_ids, []) AS source_ids,
       coalesce(r.file_paths, []) AS file_paths`

// ListRelations implements chunking.GraphStore.
func (g *GraphStore) ListRelations(ctx context.Context, project string) ([]chunking.Relation, error) {
	return g.queryRelations(ctx, `
MATCH (a:Entity {project_id: $project})-[r:RELATION {project_id: $project}]->(b:Entity {project_id: $project})
`+relationReturn+`
ORDER BY source, target`, map[string]any{"project": projectID(project)})
}

// GetNeighbors implements chunking.GraphStore with bounded breadth-first
// traversal.
func (g *GraphStore) GetNeighbors(ctx context.Context, project string, names []string, depth int) ([]chunking.Entity, []chunking.Relation, error) {
	if depth < 1 {
		depth = 1
	}
	project = projectID(project)
	frontier := make([]string, 0, len(names))
	visited := map[string]bool{}
	for _, name := range names {
		key := chunking.NormalizeGraphName(name)
		if key != "" && !visited[key] {
			visited[key] = true
			frontier = append(frontier, key)
		}
	}
	if len(frontier) == 0 {
		return []chunking.Entity{}, []chunking.Relation{}, nil
	}
	seedEntities, err := g.GetEntities(ctx, project, names)
	if err != nil {
		return nil, nil, err
	}
	// Only traverse from entities that actually exist.
	frontier = frontier[:0]
	for _, e := range seedEntities {
		if key := chunking.NormalizeGraphName(e.Name); key != "" && !containsString(frontier, key) {
			frontier = append(frontier, key)
		}
	}
	allEntityNames := append([]string(nil), frontier...)
	relationMap := map[string]chunking.Relation{}
	for hop := 0; hop < depth && len(frontier) > 0; hop++ {
		rels, err := g.queryRelations(ctx, `
MATCH (n:Entity {project_id: $project})-[r:RELATION {project_id: $project}]-(m:Entity {project_id: $project})
WHERE n.key IN $keys
`+relationReturn, map[string]any{"project": project, "keys": frontier})
		if err != nil {
			return nil, nil, err
		}
		next := make([]string, 0)
		nextSeen := map[string]bool{}
		for _, rel := range rels {
			key := chunking.NormalizeGraphName(rel.Source) + "\x00" + chunking.NormalizeGraphName(rel.Target)
			relationMap[key] = rel
			for _, endpoint := range []string{rel.Source, rel.Target} {
				norm := chunking.NormalizeGraphName(endpoint)
				if norm == "" || visited[norm] || nextSeen[norm] {
					continue
				}
				nextSeen[norm] = true
				next = append(next, endpoint)
			}
		}
		// Only expand through entities that exist in this project.
		if len(next) > 0 {
			existing, err := g.GetEntities(ctx, project, next)
			if err != nil {
				return nil, nil, err
			}
			frontier = frontier[:0]
			for _, e := range existing {
				key := chunking.NormalizeGraphName(e.Name)
				if key == "" || visited[key] {
					continue
				}
				visited[key] = true
				frontier = append(frontier, key)
				allEntityNames = append(allEntityNames, e.Name)
			}
		} else {
			frontier = nil
		}
	}
	entities, err := g.GetEntities(ctx, project, allEntityNames)
	if err != nil {
		return nil, nil, err
	}
	relations := make([]chunking.Relation, 0, len(relationMap))
	for _, rel := range relationMap {
		relations = append(relations, rel)
	}
	return entities, relations, nil
}

func containsString(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// DeleteSources implements chunking.GraphStore by removing chunk ids from
// nodes/edges and deleting empty records.
func (g *GraphStore) DeleteSources(ctx context.Context, project string, sourceIDs []string) error {
	ids := uniqueStrings(sourceIDs)
	if len(ids) == 0 {
		return nil
	}
	project = projectID(project)
	session := g.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: g.database})
	defer session.Close(ctx)
	work := func(tx neo4jdriver.ManagedTransaction) (any, error) {
		res, err := tx.Run(ctx, `
MATCH ()-[r:RELATION {project_id: $project}]->()
WHERE any(s IN coalesce(r.source_ids, []) WHERE s IN $source_ids)
SET r.source_ids = [s IN coalesce(r.source_ids, []) WHERE NOT s IN $source_ids]
WITH r WHERE size(r.source_ids) = 0
DELETE r`, map[string]any{"project": project, "source_ids": ids})
		if err != nil {
			return nil, err
		}
		if _, err := res.Consume(ctx); err != nil {
			return nil, err
		}
		res, err = tx.Run(ctx, `
MATCH (e:Entity {project_id: $project})
WHERE any(s IN coalesce(e.source_ids, []) WHERE s IN $source_ids)
SET e.source_ids = [s IN coalesce(e.source_ids, []) WHERE NOT s IN $source_ids]
WITH e WHERE size(e.source_ids) = 0
DETACH DELETE e`, map[string]any{"project": project, "source_ids": ids})
		if err != nil {
			return nil, err
		}
		if _, err := res.Consume(ctx); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if _, err := session.ExecuteWrite(ctx, work); err != nil {
		return fmt.Errorf("neo4j: delete sources: %w", err)
	}
	return nil
}

// DropProject implements chunking.GraphStore.
func (g *GraphStore) DropProject(ctx context.Context, project string) error {
	session := g.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: g.database})
	defer session.Close(ctx)
	work := func(tx neo4jdriver.ManagedTransaction) (any, error) {
		res, err := tx.Run(ctx, `
MATCH (e:Entity {project_id: $project})
DETACH DELETE e`, map[string]any{"project": projectID(project)})
		if err != nil {
			return nil, err
		}
		if _, err := res.Consume(ctx); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if _, err := session.ExecuteWrite(ctx, work); err != nil {
		return fmt.Errorf("neo4j: drop project: %w", err)
	}
	return nil
}

var _ chunking.GraphStore = (*GraphStore)(nil)
