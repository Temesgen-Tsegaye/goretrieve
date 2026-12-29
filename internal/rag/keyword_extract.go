package rag

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"goretrieve/internal/chunking"
	"goretrieve/internal/llm"
	"goretrieve/internal/retrieval"
)

const keywordExtractionSystemPrompt = `You extract retrieval keywords for a GraphRAG system.
Read the user's question and return ONLY a JSON object with this exact shape:
{
  "low_level_keywords": ["specific entities, names, attributes, facts"],
  "high_level_keywords": ["broader themes, concepts, categories"]
}
Rules:
- Low-level keywords are concrete entities, people, organizations, products, dates, IDs or specific topics.
- High-level keywords are broad themes or concepts useful for finding related relationships.
- Keep keywords short (1-4 words), deduplicated, in the question's language.
- Return both arrays even when empty.`

type llmKeywordExtractor struct {
	chat         *llm.Client
	kv           chunking.KVStore
	cacheEnabled bool
}

func newLLMKeywordExtractor(chat *llm.Client, kv chunking.KVStore, cacheEnabled bool) retrieval.KeywordExtractor {
	if chat == nil {
		return nil
	}
	return &llmKeywordExtractor{chat: chat, kv: kv, cacheEnabled: cacheEnabled}
}

func (k *llmKeywordExtractor) ExtractKeywords(ctx context.Context, query string) (retrieval.QueryKeywords, error) {
	if k == nil || k.chat == nil || k.chat.Available() != nil {
		return retrieval.QueryKeywords{}, nil
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return retrieval.QueryKeywords{}, nil
	}
	if k.cacheEnabled && k.kv != nil {
		var cached retrieval.QueryKeywords
		key := cacheStoreKey("shared", "keywords", k.chat.Model(), query)
		if cacheGetJSON(ctx, k.kv, key, &cached) && !cached.Empty() {
			return cached, nil
		}
	}
	raw, err := k.chat.Complete(ctx, keywordExtractionSystemPrompt, "Question: "+query)
	if err != nil {
		return retrieval.QueryKeywords{}, err
	}
	var out struct {
		LowLevel  []string `json:"low_level_keywords"`
		HighLevel []string `json:"high_level_keywords"`
	}
	text := strings.TrimSpace(raw)
	if idx := strings.Index(text, "{"); idx >= 0 {
		text = text[idx:]
	}
	if idx := strings.LastIndex(text, "}"); idx >= 0 {
		text = text[:idx+1]
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return retrieval.QueryKeywords{}, fmt.Errorf("parse keyword extraction JSON: %w", err)
	}
	kw := retrieval.QueryKeywords{
		LowLevel:  cleanKeywords(out.LowLevel),
		HighLevel: cleanKeywords(out.HighLevel),
	}
	if k.cacheEnabled && k.kv != nil && !kw.Empty() {
		key := cacheStoreKey("shared", "keywords", k.chat.Model(), query)
		_ = cacheSetJSON(ctx, k.kv, key, kw)
	}
	return kw, nil
}
