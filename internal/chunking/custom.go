package chunking

import (
	"context"
	"strings"
)

// ChunkingContext carries document metadata for context-aware custom chunkers.
type ChunkingContext struct {
	DocID           string
	FilePath        string
	SidecarLocation string
	ParseFormat     string
	ParseEngine     string
	ProcessOptions  string
}

// CustomChunkInput is passed to a custom chunker callback.
type CustomChunkInput struct {
	Context              ChunkingContext
	Tokenizer            Tokenizer
	Content              string
	ChunkTokenSize       int
	ChunkOverlap         int
	SplitByCharacter     string
	SplitByCharacterOnly bool
	ChunkOptions         map[string]any
}

// CustomChunker is the extension point for selector "C" / legacy callbacks.
type CustomChunker interface {
	Chunk(ctx context.Context, in CustomChunkInput) ([]Chunk, error)
}

// CustomChunkFunc adapts a function to CustomChunker.
type CustomChunkFunc func(ctx context.Context, in CustomChunkInput) ([]Chunk, error)

// Chunk implements CustomChunker.
func (f CustomChunkFunc) Chunk(ctx context.Context, in CustomChunkInput) ([]Chunk, error) {
	return f(ctx, in)
}

func (c *Chunker) runCustom(ctx context.Context, in ChunkInput, procOpts ProcessOptions, opts StrategyOptions) ([]Chunk, error) {
	chunks, err := c.CustomChunker.Chunk(ctx, CustomChunkInput{
		Context: ChunkingContext{
			DocID:           in.DocID,
			FilePath:        in.FilePath,
			SidecarLocation: in.BlocksPath,
			ParseFormat:     in.ParseFormat,
			ParseEngine:     in.ParseEngine,
			ProcessOptions:  in.ProcessOptions,
		},
		Tokenizer:            c.Tokenizer,
		Content:              in.Content,
		ChunkTokenSize:       opts.ChunkTokenSize,
		ChunkOverlap:         opts.ChunkOverlap,
		SplitByCharacter:     opts.SplitByCharacter,
		SplitByCharacterOnly: opts.SplitByCharacterOnly,
		ChunkOptions:         in.ChunkOptions,
	})
	if err != nil {
		return nil, err
	}
	out := make([]Chunk, 0, len(chunks))
	for i, ch := range chunks {
		ch = ch.Clone()
		if strings.TrimSpace(ch.Content) == "" {
			continue
		}
		if ch.ChunkOrderIndex == 0 && i > 0 {
			ch.ChunkOrderIndex = i
		}
		if ch.FullDocID == "" {
			ch.FullDocID = in.DocID
		}
		if ch.FilePath == "" {
			ch.FilePath = in.FilePath
		}
		if ch.Tokens == 0 {
			ch.Tokens = tokenCount(c.Tokenizer, ch.Content)
		}
		out = append(out, ch)
	}
	return out, nil
}
