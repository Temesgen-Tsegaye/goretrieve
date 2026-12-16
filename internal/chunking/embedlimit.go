package chunking

import "strings"

// enforceEmbeddingTokenLimit splits chunks that exceed the embedder token
// limit. Split children preserve heading, sidecar and cache references but
// drop explicit chunk_id values so they receive fresh keys.
func enforceEmbeddingTokenLimit(chunks []Chunk, tok Tokenizer, limit, overlap int) ([]Chunk, error) {
	if limit <= 0 {
		return chunks, nil
	}
	if overlap < 0 || overlap >= limit {
		overlap = 0
	}
	out := make([]Chunk, 0, len(chunks))
	for _, ch := range chunks {
		actual := tokenCount(tok, ch.Content)
		if actual <= limit {
			cp := ch.Clone()
			cp.Tokens = actual
			out = append(out, cp)
			continue
		}
		windows, err := tokenWindows(tok, ch.Content, limit, overlap)
		if err != nil {
			return nil, err
		}
		for _, text := range windows {
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			cp := ch.Clone()
			cp.ChunkID = ""
			cp.Content = text
			cp.Tokens = tokenCount(tok, text)
			out = append(out, cp)
		}
	}
	for i := range out {
		out[i].ChunkOrderIndex = i
	}
	return out, nil
}
