package chunking

import (
	"context"
	"strings"
)

func (c *Chunker) recursiveChunks(ctx context.Context, content string, opts StrategyOptions) ([]Chunk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	seps := opts.Separators
	if len(seps) == 0 {
		seps = defaultRSeparators
	}
	pieces := splitRecursive(c.Tokenizer, content, opts.ChunkTokenSize, seps)
	merged := mergeRecursivePieces(c.Tokenizer, pieces, opts.ChunkTokenSize, opts.ChunkOverlap)
	out := make([]Chunk, 0, len(merged))
	for _, text := range merged {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		out = append(out, Chunk{
			Tokens:          tokenCount(c.Tokenizer, text),
			Content:         text,
			ChunkOrderIndex: len(out),
		})
	}
	return out, nil
}

func splitRecursive(tok Tokenizer, text string, size int, seps []string) []string {
	if text == "" {
		return nil
	}
	if tokenCount(tok, text) <= size {
		return []string{text}
	}
	if len(seps) == 0 {
		return splitTokensNoOverlap(tok, text, size)
	}
	sep := seps[0]
	rest := seps[1:]
	if sep == "" {
		return splitTokensNoOverlap(tok, text, size)
	}
	parts := strings.Split(text, sep)
	if len(parts) <= 1 {
		return splitRecursive(tok, text, size, rest)
	}
	var out []string
	for i, part := range parts {
		piece := part
		if i < len(parts)-1 {
			piece += sep
		}
		if tokenCount(tok, piece) <= size {
			out = append(out, piece)
			continue
		}
		out = append(out, splitRecursive(tok, piece, size, rest)...)
	}
	return out
}

func splitTokensNoOverlap(tok Tokenizer, text string, size int) []string {
	ids := tok.Encode(text)
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, (len(ids)+size-1)/size)
	for start := 0; start < len(ids); start += size {
		end := start + size
		if end > len(ids) {
			end = len(ids)
		}
		out = append(out, tok.Decode(ids[start:end]))
	}
	return out
}

func mergeRecursivePieces(tok Tokenizer, pieces []string, size, overlap int) []string {
	if overlap < 0 || overlap >= size {
		overlap = 0
	}
	// Defensive: make sure every piece fits before merging. Whitespace-only
	// pieces must be preserved so the merged text still matches the source
	// sidecar exactly; chunk boundaries trim only leading/trailing space.
	queue := make([]string, 0, len(pieces))
	for _, p := range pieces {
		if p == "" {
			continue
		}
		if tokenCount(tok, p) > size {
			queue = append(queue, splitTokensNoOverlap(tok, p, size)...)
		} else {
			queue = append(queue, p)
		}
	}
	var out []string
	var cur string
	curTokens := 0
	flush := func() {
		if strings.TrimSpace(cur) == "" {
			cur = ""
			curTokens = 0
			return
		}
		out = append(out, strings.TrimSpace(cur))
		cur = ""
		curTokens = 0
	}
	for _, p := range queue {
		pt := tokenCount(tok, p)
		if cur != "" && curTokens+pt > size {
			raw := cur
			flush()
			if overlap > 0 {
				maxTail := size - pt
				if maxTail < 0 {
					maxTail = 0
				}
				n := overlap
				if n > maxTail {
					n = maxTail
				}
				if n > 0 {
					tail := tokenTail(tok, raw, n)
					cur = tail
					curTokens = tokenCount(tok, tail)
				}
			}
		}
		cur += p
		curTokens += pt
	}
	flush()
	return out
}
