package rag

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"goretrieve/internal/llm"
	"goretrieve/internal/retrieval"
)

const retrievalRoutingPrompt = `You are the retrieval router for a GraphRAG system.
Choose the single best retrieval mode for the user's question before retrieval runs.

Available modes:
- "keyword": exact lookups for names, titles, dates, IDs, codes, amounts, quoted phrases, or specific document text.
- "vector": semantic or paraphrased conceptual questions where wording in documents may differ.
- "hybrid": general questions that benefit from both exact terms and semantic similarity (also includes graph expansion).
- "graph": entity/relationship questions: who holds a role, who reports to whom, ownership, replacements, connections between entities, or multi-hop relationships.
- "global": dataset-wide or corpus-wide questions: main themes, overall summaries, cross-document synthesis, trends across all documents, comparisons across the whole dataset.

Prefer "graph" for role/relationship questions (for example "who is the current Fleet Manager?").
Prefer "global" for questions that ask about themes, trends, summaries or conclusions across the whole dataset/corpus.
Prefer "keyword" for exact named facts, IDs, dates, and quoted phrases.
Prefer "vector" for paraphrased conceptual questions.
Prefer "hybrid" when uncertain or when multiple signals are useful.

Return ONLY JSON:
{"mode":"keyword|vector|hybrid|graph|global","reason":"one short sentence explaining the choice"}`

type llmRetrievalPlanner struct {
	chat *llm.Client
}

func newRetrievalModePlanner(chat *llm.Client) retrieval.ModePlanner {
	return &llmRetrievalPlanner{chat: chat}
}

func (p *llmRetrievalPlanner) Plan(ctx context.Context, query string) (retrieval.ModeDecision, error) {
	if p == nil || p.chat == nil || p.chat.Available() != nil {
		return retrieval.HeuristicModePlan(query), nil
	}
	raw, err := p.chat.Complete(ctx, retrievalRoutingPrompt, "Question: "+query)
	if err != nil {
		return retrieval.ModeDecision{}, err
	}
	text := strings.TrimSpace(raw)
	if idx := strings.Index(text, "{"); idx >= 0 {
		text = text[idx:]
	}
	if idx := strings.LastIndex(text, "}"); idx >= 0 {
		text = text[:idx+1]
	}
	var decision retrieval.ModeDecision
	if err := json.Unmarshal([]byte(text), &decision); err != nil {
		return retrieval.ModeDecision{}, fmt.Errorf("parse retrieval mode decision: %w", err)
	}
	decision.Mode = strings.ToLower(strings.TrimSpace(decision.Mode))
	switch decision.Mode {
	case retrieval.ModeKeyword, retrieval.ModeVector, retrieval.ModeHybrid, retrieval.ModeGraph, retrieval.ModeGlobal:
	default:
		return retrieval.ModeDecision{}, fmt.Errorf("planner returned invalid mode %q", decision.Mode)
	}
	if strings.TrimSpace(decision.Reason) == "" {
		decision.Reason = "selected by retrieval planner"
	}
	return decision, nil
}
