package chunking

import (
	"context"
	"fmt"
	"strings"
)

func (c *Chunker) fixedChunks(ctx context.Context, content string, opts StrategyOptions) ([]Chunk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var texts []string
	if opts.SplitByCharacter != "" {
		segments := strings.Split(content, opts.SplitByCharacter)
		for _, seg := range segments {
			if strings.TrimSpace(seg) == "" {
				continue
			}
			if opts.SplitByCharacterOnly {
				if tokenCount(c.Tokenizer, seg) > opts.ChunkTokenSize {
					return nil, fmt.Errorf("%w: segment exceeds chunk_token_size with split_by_character_only", ErrChunkOptions)
				}
				texts = append(texts, strings.TrimSpace(seg))
				continue
			}
			win, err := tokenWindows(c.Tokenizer, seg, opts.ChunkTokenSize, opts.ChunkOverlap)
			if err != nil {
				return nil, err
			}
			texts = append(texts, win...)
		}
	} else {
		win, err := tokenWindows(c.Tokenizer, content, opts.ChunkTokenSize, opts.ChunkOverlap)
		if err != nil {
			return nil, err
		}
		texts = win
	}
	out := make([]Chunk, 0, len(texts))
	for _, text := range texts {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out = append(out, Chunk{
			Tokens:          tokenCount(c.Tokenizer, text),
			Content:         text,
			ChunkOrderIndex: len(out),
		})
	}
	return out, nil
}

// tokenWindows splits content into fixed token windows with overlap.
func tokenWindows(tok Tokenizer, content string, size, overlap int) ([]string, error) {
	if size < 1 {
		return nil, fmt.Errorf("%w: chunk_token_size must be >= 1", ErrChunkOptions)
	}
	if overlap < 0 || overlap >= size {
		return nil, fmt.Errorf("%w: chunk_overlap_token_size must be in [0, chunk_token_size)", ErrChunkOptions)
	}
	ids := tok.Encode(content)
	if len(ids) == 0 {
		return nil, nil
	}
	step := size - overlap
	out := make([]string, 0, (len(ids)+step-1)/step)
	for start := 0; start < len(ids); start += step {
		end := start + size
		if end > len(ids) {
			end = len(ids)
		}
		out = append(out, tok.Decode(ids[start:end]))
		if end == len(ids) {
			break
		}
	}
	return out, nil
}
