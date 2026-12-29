package rag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"goretrieve/internal/chunking"
	"goretrieve/internal/chunking/adapters/postgres"
	"goretrieve/internal/parser"
)

const (
	parserRoutingNamespace = "config"
	parserRoutingKey       = "parser_routing"
)

// ParserEngineInfo describes a registered parser engine for UI/CLI discovery.
type ParserEngineInfo struct {
	Name       string   `json:"name"`
	Extensions []string `json:"extensions"`
	Available  bool     `json:"available"`
	Error      string   `json:"error,omitempty"`
}

// LoadParserRouting reads the persisted routing config from the KV store.
func LoadParserRouting(ctx context.Context, kv chunking.KVStore) (parser.RoutingConfig, bool, error) {
	if kv == nil {
		return parser.RoutingConfig{}, false, errors.New("rag: nil kv store")
	}
	raw, ok, err := kv.Get(ctx, parserRoutingNamespace, parserRoutingKey)
	if err != nil {
		return parser.RoutingConfig{}, false, fmt.Errorf("rag: load parser routing: %w", err)
	}
	if !ok || len(strings.TrimSpace(string(raw))) == 0 {
		return parser.RoutingConfig{}, false, nil
	}
	var rc parser.RoutingConfig
	if err := json.Unmarshal(raw, &rc); err != nil {
		return parser.RoutingConfig{}, false, fmt.Errorf("rag: decode parser routing: %w", err)
	}
	return rc, true, nil
}

// SaveParserRouting writes the routing config to the KV store.
func SaveParserRouting(ctx context.Context, kv chunking.KVStore, rc parser.RoutingConfig) error {
	if kv == nil {
		return errors.New("rag: nil kv store")
	}
	data, err := json.Marshal(rc)
	if err != nil {
		return fmt.Errorf("rag: encode parser routing: %w", err)
	}
	if err := kv.Upsert(ctx, parserRoutingNamespace, map[string][]byte{parserRoutingKey: data}); err != nil {
		return fmt.Errorf("rag: save parser routing: %w", err)
	}
	return nil
}

// DeleteParserRouting removes the persisted routing override.
func DeleteParserRouting(ctx context.Context, kv chunking.KVStore) error {
	if kv == nil {
		return errors.New("rag: nil kv store")
	}
	if err := kv.Delete(ctx, parserRoutingNamespace, []string{parserRoutingKey}); err != nil {
		return fmt.Errorf("rag: delete parser routing: %w", err)
	}
	return nil
}

// OpenKV opens only the configured KV backend. It is used by CLI commands
// (for example the HTTP API/UI) that need to read or update persisted parser
// settings without building the full retrieval engine. The returned cleanup
// function releases any backend resources.
func OpenKV(ctx context.Context, cfg Config) (chunking.KVStore, func(), error) {
	cfg.Normalize()
	switch cfg.Storage.Backend {
	case "memory", "":
		return chunking.NewMemoryKVStore(), func() {}, nil
	case "postgres":
		dsn := strings.TrimSpace(cfg.Storage.PostgresDSN)
		if dsn == "" {
			dsn = strings.TrimSpace(os.Getenv(cfg.Storage.PostgresDSNEnv))
		}
		if dsn == "" {
			return nil, nil, fmt.Errorf("rag: postgres storage requires %s or storage.postgres_dsn", cfg.Storage.PostgresDSNEnv)
		}
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return nil, nil, fmt.Errorf("rag: postgres pool: %w", err)
		}
		pingCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = pool.Ping(pingCtx)
		cancel()
		if err != nil {
			pool.Close()
			return nil, nil, fmt.Errorf("rag: connect postgres: %w", err)
		}
		kv, err := postgres.NewKV(ctx, pool, cfg.Storage.KVTable)
		if err != nil {
			pool.Close()
			return nil, nil, fmt.Errorf("rag: postgres kv: %w", err)
		}
		return kv, pool.Close, nil
	default:
		return nil, nil, fmt.Errorf("rag: unsupported storage backend %q (use memory or postgres)", cfg.Storage.Backend)
	}
}

// ParserRouting returns the active routing configuration and engine catalog
// for a project (default project when omitted).
func (e *Engine) ParserRouting(ctx context.Context, projectID ...string) (parser.RoutingConfig, []ParserEngineInfo, error) {
	if err := ctx.Err(); err != nil {
		return parser.RoutingConfig{}, nil, err
	}
	id, err := e.requireProject(ctx, optionalProjectID(projectID))
	if err != nil {
		return parser.RoutingConfig{}, nil, err
	}
	rc, err := e.routingForProject(ctx, id)
	if err != nil {
		return parser.RoutingConfig{}, nil, err
	}
	engines := make([]ParserEngineInfo, 0)
	for _, name := range e.registry.Engines() {
		info := ParserEngineInfo{
			Name:       name,
			Extensions: e.registry.Extensions(name),
		}
		if err := e.registry.Available(name); err != nil {
			info.Error = err.Error()
		} else {
			info.Available = true
		}
		engines = append(engines, info)
	}
	return rc, engines, nil
}

func (e *Engine) routingForProject(ctx context.Context, projectID string) (parser.RoutingConfig, error) {
	stored, ok, err := LoadProjectParserRouting(ctx, e.kv, projectID)
	if err != nil {
		return parser.RoutingConfig{}, err
	}
	if ok {
		return stored, nil
	}
	rc := e.defaultRouting
	if err := SaveProjectParserRouting(ctx, e.kv, projectID, rc); err != nil {
		return parser.RoutingConfig{}, err
	}
	return rc, nil
}

// UpdateParserRouting validates, persists and applies routing settings for a
// project (default project when omitted).
func (e *Engine) UpdateParserRouting(ctx context.Context, rc parser.RoutingConfig, projectID ...string) (parser.RoutingConfig, error) {
	id, err := e.requireProject(ctx, optionalProjectID(projectID))
	if err != nil {
		return parser.RoutingConfig{}, err
	}
	e.routingMu.Lock()
	defer e.routingMu.Unlock()
	normalized, err := e.registry.ValidateRoutingConfig(rc)
	if err != nil {
		return parser.RoutingConfig{}, err
	}
	if err := SaveProjectParserRouting(ctx, e.kv, id, normalized); err != nil {
		return parser.RoutingConfig{}, err
	}
	if id == DefaultProjectID {
		if err := e.registry.SetRoutingConfig(normalized); err != nil {
			return parser.RoutingConfig{}, err
		}
	}
	return normalized, nil
}

// ResetParserRouting removes the persisted override for a project and restores
// the routing loaded from rag.yaml / parser defaults.
func (e *Engine) ResetParserRouting(ctx context.Context, projectID ...string) (parser.RoutingConfig, error) {
	id, err := e.requireProject(ctx, optionalProjectID(projectID))
	if err != nil {
		return parser.RoutingConfig{}, err
	}
	e.routingMu.Lock()
	defer e.routingMu.Unlock()
	if err := DeleteProjectParserRouting(ctx, e.kv, id); err != nil {
		return parser.RoutingConfig{}, err
	}
	if id == DefaultProjectID {
		if err := e.registry.SetRoutingConfig(e.defaultRouting); err != nil {
			return parser.RoutingConfig{}, err
		}
	}
	return e.defaultRouting, nil
}
