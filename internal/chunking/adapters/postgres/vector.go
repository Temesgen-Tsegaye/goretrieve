package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgvector/pgvector-go"

	"goretrieve/internal/chunking"
)

// VectorStore implements chunking.VectorStore using the pgvector extension.
// A single table stores all namespaces with a namespace column; metadata is
// JSONB and filtered with JSONB containment.
type VectorStore struct {
	pool     *pgxpool.Pool
	table    string
	rawTable string
	dim      int
}

// NewVectorStore constructs a pgvector-backed store, ensuring the extension,
// table and HNSW cosine index exist.
func NewVectorStore(ctx context.Context, pool *pgxpool.Pool, table string, dimension int) (*VectorStore, error) {
	if pool == nil {
		return nil, errors.New("postgres: nil pool")
	}
	if dimension <= 0 {
		return nil, errors.New("postgres: vector dimension must be > 0")
	}
	if strings.TrimSpace(table) == "" {
		table = "goretrieve_chunks_vdb"
	}
	quoted, err := quoteTable(table)
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS vector`); err != nil {
		return nil, fmt.Errorf("postgres: ensure pgvector extension: %w", err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS %s (
	namespace text NOT NULL,
	id text NOT NULL,
	content text NOT NULL,
	metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
	embedding vector(%d) NOT NULL,
	updated_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (namespace, id)
)`, quoted, dimension)); err != nil {
		return nil, fmt.Errorf("postgres: ensure vector table: %w", err)
	}
	idxBase, err := indexNameForTable(table)
	if err != nil {
		return nil, err
	}
	metaIdx := quoteIdent(idxBase + "_metadata_gin")
	if _, err := pool.Exec(ctx, fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s USING gin (metadata)`, metaIdx, quoted)); err != nil {
		return nil, fmt.Errorf("postgres: ensure vector metadata index: %w", err)
	}
	hnswIdx := quoteIdent(idxBase + "_embedding_hnsw")
	if _, err := pool.Exec(ctx, fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s USING hnsw (embedding vector_cosine_ops)`, hnswIdx, quoted)); err != nil {
		return nil, fmt.Errorf("postgres: ensure vector hnsw index: %w", err)
	}
	return &VectorStore{pool: pool, table: quoted, rawTable: table, dim: dimension}, nil
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

var _ chunking.VectorStore = (*VectorStore)(nil)

// Dimension returns the configured vector dimension.
func (v *VectorStore) Dimension() int { return v.dim }

// Table returns the raw configured table name.
func (v *VectorStore) Table() string { return v.rawTable }

// Upsert implements chunking.VectorStore.
func (v *VectorStore) Upsert(ctx context.Context, ns string, records []chunking.VectorRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(records) == 0 {
		return nil
	}
	sql := fmt.Sprintf(`
INSERT INTO %s (namespace, id, content, metadata, embedding, updated_at)
VALUES ($1, $2, $3, $4::jsonb, $5::vector, now())
ON CONFLICT (namespace, id) DO UPDATE SET
	content = EXCLUDED.content,
	metadata = EXCLUDED.metadata,
	embedding = EXCLUDED.embedding,
	updated_at = now()`, v.table)
	batch := pgxBatch{}
	for _, r := range records {
		if strings.TrimSpace(r.ID) == "" {
			return errors.New("postgres: vector record id is required")
		}
		if len(r.Vector) != v.dim {
			return fmt.Errorf("postgres: vector for %q has dimension %d, want %d", r.ID, len(r.Vector), v.dim)
		}
		meta := r.Metadata
		if meta == nil {
			meta = map[string]any{}
		}
		metaBytes, err := json.Marshal(meta)
		if err != nil {
			return fmt.Errorf("postgres: marshal vector metadata for %q: %w", r.ID, err)
		}
		vecLiteral := pgvector.NewVector(r.Vector).String()
		batch.queue(sql, ns, r.ID, r.Content, string(metaBytes), vecLiteral)
	}
	return v.execBatch(ctx, len(records), &batch)
}

// Query implements chunking.VectorStore with cosine similarity.
func (v *VectorStore) Query(ctx context.Context, ns string, vector []float32, topK int, filter chunking.VectorFilter) ([]chunking.VectorHit, error) {
	if len(vector) != v.dim {
		return nil, fmt.Errorf("postgres: query vector has dimension %d, want %d", len(vector), v.dim)
	}
	if topK <= 0 {
		topK = 10
	}
	filterJSON := "{}"
	if len(filter) > 0 {
		b, err := json.Marshal(filter)
		if err != nil {
			return nil, fmt.Errorf("postgres: marshal vector filter: %w", err)
		}
		filterJSON = string(b)
	}
	vecLiteral := pgvector.NewVector(vector).String()
	rows, err := v.pool.Query(ctx, fmt.Sprintf(`
SELECT id, content, metadata, 1 - (embedding <=> $1::vector) AS score
FROM %s
WHERE namespace = $2 AND metadata @> $3::jsonb
ORDER BY embedding <=> $1::vector
LIMIT $4`, v.table), vecLiteral, ns, filterJSON, topK)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []chunking.VectorHit
	for rows.Next() {
		var hit chunking.VectorHit
		var metaBytes []byte
		if err := rows.Scan(&hit.ID, &hit.Content, &metaBytes, &hit.Score); err != nil {
			return nil, err
		}
		if len(metaBytes) > 0 {
			var meta map[string]any
			if err := json.Unmarshal(metaBytes, &meta); err != nil {
				return nil, fmt.Errorf("postgres: decode vector metadata for %q: %w", hit.ID, err)
			}
			hit.Metadata = meta
		}
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}

// Delete implements chunking.VectorStore.
func (v *VectorStore) Delete(ctx context.Context, ns string, ids []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := v.pool.Exec(ctx,
		fmt.Sprintf(`DELETE FROM %s WHERE namespace = $1 AND id = ANY($2)`, v.table),
		ns, ids,
	)
	return err
}

// Flush implements chunking.VectorStore (writes are synchronous).
func (v *VectorStore) Flush(context.Context, string) error { return nil }

// Drop implements chunking.VectorStore.
func (v *VectorStore) Drop(ctx context.Context, ns string) error {
	_, err := v.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE namespace = $1`, v.table), ns)
	return err
}

// Small wrapper to avoid leaking pgx.Batch in method signatures.
type pgxBatch struct {
	items []batchItem
}

type batchItem struct {
	sql  string
	args []any
}

func (b *pgxBatch) queue(sql string, args ...any) {
	b.items = append(b.items, batchItem{sql: sql, args: args})
}

func (v *VectorStore) execBatch(ctx context.Context, n int, b *pgxBatch) error {
	conn, err := v.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, item := range b.items {
		if _, err := tx.Exec(ctx, item.sql, item.args...); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
