package rag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"goretrieve/internal/chunking"
)

// cacheStoreKey builds a deterministic cache key scoped by project and kind.
func cacheStoreKey(projectID, kind, model string, parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	projectID = NormalizeProjectID(projectID)
	return "llm:" + kind + ":" + projectID + ":" + strings.TrimSpace(model) + ":" + hex.EncodeToString(h.Sum(nil))
}

func cacheGetJSON(ctx context.Context, kv chunking.KVStore, key string, dst any) bool {
	if kv == nil || key == "" {
		return false
	}
	raw, ok, err := kv.Get(ctx, chunking.NSLLMCache, key)
	if err != nil || !ok || len(raw) == 0 {
		return false
	}
	return json.Unmarshal(raw, dst) == nil
}

func cacheSetJSON(ctx context.Context, kv chunking.KVStore, key string, value any) error {
	if kv == nil || key == "" {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := kv.Upsert(ctx, chunking.NSLLMCache, map[string][]byte{key: raw}); err != nil {
		return err
	}
	return kv.Flush(ctx, chunking.NSLLMCache)
}

// invalidateAnswerCache removes cached answers for a project after ingest or
// deletion so stale answers are never returned.
func (e *Engine) invalidateAnswerCache(ctx context.Context, projectID string) {
	if e == nil || e.kv == nil || !e.cfg.LLM.CacheEnabled {
		return
	}
	prefix := "llm:answer:" + NormalizeProjectID(projectID) + ":"
	items, err := e.kv.List(ctx, chunking.NSLLMCache, prefix)
	if err != nil || len(items) == 0 {
		return
	}
	keys := make([]string, 0, len(items))
	for k := range items {
		keys = append(keys, k)
	}
	if err := e.kv.Delete(ctx, chunking.NSLLMCache, keys); err == nil {
		_ = e.kv.Flush(ctx, chunking.NSLLMCache)
	}
}
