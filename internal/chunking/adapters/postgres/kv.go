// Package postgres provides PostgreSQL-backed KV and pgvector-backed Vector
// adapters for the chunking storage interfaces. It uses jackc/pgx/v5 and
// pgvector-go instead of reimplementing the wire protocol or vector encoding.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"goretrieve/internal/chunking"
)

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func quoteTable(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("postgres: empty table name")
	}
	parts := strings.Split(name, ".")
	if len(parts) > 2 {
		return "", fmt.Errorf("postgres: invalid table name %q", name)
	}
	quoted := make([]string, 0, len(parts))
	for _, p := range parts {
		if !identRE.MatchString(p) {
			return "", fmt.Errorf("postgres: invalid identifier %q in table name %q", p, name)
		}
		quoted = append(quoted, pgx.Identifier{p}.Sanitize())
	}
	return strings.Join(quoted, "."), nil
}

func indexNameForTable(table string) (string, error) {
	name := strings.ReplaceAll(strings.TrimSpace(table), ".", "_")
	if !identRE.MatchString(name) {
		return "", fmt.Errorf("postgres: cannot derive index name from table %q", table)
	}
	return name, nil
}

// KV implements chunking.KVStore on PostgreSQL.
type KV struct {
	pool     *pgxpool.Pool
	table    string // quoted SQL identifier
	rawTable string
}

// NewKV constructs a PostgreSQL KV store and ensures its table exists.
func NewKV(ctx context.Context, pool *pgxpool.Pool, table string) (*KV, error) {
	if pool == nil {
		return nil, errors.New("postgres: nil pool")
	}
	if strings.TrimSpace(table) == "" {
		table = "goretrieve_kv"
	}
	quoted, err := quoteTable(table)
	if err != nil {
		return nil, err
	}
	_, err = pool.Exec(ctx, fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS %s (
	namespace text NOT NULL,
	key text NOT NULL,
	value bytea NOT NULL,
	updated_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (namespace, key)
)`, quoted))
	if err != nil {
		return nil, fmt.Errorf("postgres: ensure kv table: %w", err)
	}
	return &KV{pool: pool, table: quoted, rawTable: table}, nil
}

var _ chunking.KVStore = (*KV)(nil)

// Get implements chunking.KVStore.
func (k *KV) Get(ctx context.Context, ns, key string) ([]byte, bool, error) {
	var value []byte
	err := k.pool.QueryRow(ctx,
		fmt.Sprintf(`SELECT value FROM %s WHERE namespace = $1 AND key = $2`, k.table),
		ns, key,
	).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return append([]byte(nil), value...), true, nil
}

// GetMany implements chunking.KVStore.
func (k *KV) GetMany(ctx context.Context, ns string, keys []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := k.pool.Query(ctx,
		fmt.Sprintf(`SELECT key, value FROM %s WHERE namespace = $1 AND key = ANY($2)`, k.table),
		ns, keys,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key] = append([]byte(nil), value...)
	}
	return out, rows.Err()
}

// Upsert implements chunking.KVStore.
func (k *KV) Upsert(ctx context.Context, ns string, items map[string][]byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	sql := fmt.Sprintf(`
INSERT INTO %s (namespace, key, value, updated_at)
VALUES ($1, $2, $3, now())
ON CONFLICT (namespace, key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, k.table)
	for key, value := range items {
		batch.Queue(sql, ns, key, value)
	}
	br := k.pool.SendBatch(ctx, batch)
	defer br.Close()
	for range items {
		if _, err := br.Exec(); err != nil {
			return err
		}
	}
	return nil
}

// Delete implements chunking.KVStore.
func (k *KV) Delete(ctx context.Context, ns string, keys []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	_, err := k.pool.Exec(ctx,
		fmt.Sprintf(`DELETE FROM %s WHERE namespace = $1 AND key = ANY($2)`, k.table),
		ns, keys,
	)
	return err
}

// List implements chunking.KVStore using a prefix match.
func (k *KV) List(ctx context.Context, ns, prefix string) (map[string][]byte, error) {
	rows, err := k.pool.Query(ctx,
		fmt.Sprintf(`SELECT key, value FROM %s WHERE namespace = $1 AND left(key, char_length($2)) = $2`, k.table),
		ns, prefix,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]byte{}
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key] = append([]byte(nil), value...)
	}
	return out, rows.Err()
}

// Flush implements chunking.KVStore (writes are synchronous).
func (k *KV) Flush(context.Context, string) error { return nil }

// Drop implements chunking.KVStore by deleting all keys in the namespace.
func (k *KV) Drop(ctx context.Context, ns string) error {
	_, err := k.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE namespace = $1`, k.table), ns)
	return err
}

// Table returns the raw configured table name (useful for tests/migrations).
func (k *KV) Table() string { return k.rawTable }
