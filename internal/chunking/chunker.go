package chunking

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ChunkInput is the input for one chunking run.
type ChunkInput struct {
	DocID                 string
	FilePath              string
	Content               string
	BlocksPath            string
	ParseFormat           string
	ParseEngine           string
	ProcessOptions        string
	ChunkOptions          map[string]any
	Sidecar               *Sidecar
	EmbeddingTokenLimit   int
	EmbeddingChunkOverlap int
}

// ChunkOutput is the ordered chunk result before persistence.
type ChunkOutput struct {
	Ordered           []Chunk
	ChunkMethod       string
	ChunkOpts         string
	MMChunks          int
	HardFallbackSplit string
}

// Chunker runs the chunking strategies over extracted content and sidecars.
type Chunker struct {
	Tokenizer              Tokenizer
	Embedder               Embedder
	CustomChunker          CustomChunker
	MaxExtractInputTokens  int
	MinMMDescriptionTokens int
}

// Chunk dispatches the configured chunker, appends multimodal chunks,
// enforces embedding limits, backfills sidecar refs, and returns the ordered
// result.
func (c *Chunker) Chunk(ctx context.Context, in ChunkInput) (*ChunkOutput, error) {
	if c == nil || c.Tokenizer == nil {
		return nil, errors.New("chunking: tokenizer is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if in.ChunkOptions == nil {
		in.ChunkOptions = map[string]any{}
	}
	procOpts, err := ParseProcessOptions(in.ProcessOptions)
	if err != nil {
		return nil, err
	}

	sidecar := in.Sidecar
	if sidecar == nil && strings.TrimSpace(in.BlocksPath) != "" {
		loaded, err := ReadSidecar(in.BlocksPath)
		switch {
		case err == nil:
			sidecar = loaded
		case os.IsNotExist(err):
			// No sidecar: P degrades to R, backfill/multimodal are skipped.
		default:
			return nil, err
		}
	}

	selector := "F"
	if procOpts.ChunkingExplicit {
		selector = procOpts.Chunking
	}
	opts, err := ResolveStrategyOptions(selector, in.ChunkOptions)
	if err != nil {
		return nil, err
	}

	var chunks []Chunk
	method := ChunkMethodFixed
	backfillEligible := true

	switch {
	case procOpts.ChunkingExplicit && selector == "P":
		if sidecar == nil || len(sidecar.Blocks) == 0 {
			// P requires structured sidecar content; degrade to R.
			rOpts, rerr := ResolveStrategyOptions("R", in.ChunkOptions)
			if rerr != nil {
				return nil, rerr
			}
			chunks, err = c.recursiveChunks(ctx, in.Content, rOpts)
			opts = rOpts
			method = ChunkMethodRecursive
			if err != nil {
				return nil, err
			}
		} else {
			chunks, err = c.paragraphChunks(ctx, sidecar, opts)
			method = ChunkMethodParagraphSemantic
			if err != nil {
				return nil, err
			}
		}
	case procOpts.ChunkingExplicit && selector == "C":
		if c.CustomChunker != nil {
			chunks, err = c.runCustom(ctx, in, procOpts, opts)
			method = ChunkMethodCustom
			backfillEligible = false
		} else {
			chunks, err = c.fixedChunks(ctx, in.Content, opts)
			method = ChunkMethodCustomFallback
		}
		if err != nil {
			return nil, err
		}
	case procOpts.ChunkingExplicit:
		switch selector {
		case "F":
			chunks, err = c.fixedChunks(ctx, in.Content, opts)
			method = ChunkMethodFixed
		case "R":
			chunks, err = c.recursiveChunks(ctx, in.Content, opts)
			method = ChunkMethodRecursive
		case "V":
			chunks, err = c.semanticVectorChunks(ctx, in.Content, opts)
			method = ChunkMethodSemanticVector
		default:
			err = fmt.Errorf("%w: unknown selector %q", ErrChunkOptions, selector)
		}
		if err != nil {
			return nil, err
		}
	default:
		if c.CustomChunker != nil {
			chunks, err = c.runCustom(ctx, in, procOpts, opts)
			method = ChunkMethodLegacyChunkingFunc
			backfillEligible = false
		} else {
			chunks, err = c.fixedChunks(ctx, in.Content, opts)
			method = ChunkMethodLegacyChunkingFunc
		}
		if err != nil {
			return nil, err
		}
	}

	chunkOptsStr := FormatChunkOpts(selector, opts)

	// Append multimodal chunks built from analyzed sidecars.
	mmChunks := 0
	if sidecar != nil {
		maxOrder := -1
		for _, ch := range chunks {
			if ch.ChunkOrderIndex > maxOrder {
				maxOrder = ch.ChunkOrderIndex
			}
		}
		mm, merr := BuildMMChunks(sidecar, in.ProcessOptions, c.Tokenizer, in.DocID, in.FilePath, maxOrder+1, c.maxExtractTokens(), c.minMMDescTokens())
		if merr != nil {
			return nil, merr
		}
		if len(mm) > 0 {
			chunks = append(chunks, mm...)
			mmChunks = len(mm)
		}
	}

	// Hard-split chunks that exceed the embedding token limit.
	hardSplit := ""
	if in.EmbeddingTokenLimit > 0 {
		limit := in.EmbeddingTokenLimit
		overlap := in.EmbeddingChunkOverlap
		if overlap < 0 {
			overlap = 0
		}
		if overlap >= limit {
			overlap = 0
		}
		before := len(chunks)
		chunks, err = enforceEmbeddingTokenLimit(chunks, c.Tokenizer, limit, overlap)
		if err != nil {
			return nil, err
		}
		if len(chunks) != before {
			hardSplit = fmt.Sprintf("%d -> %d", before, len(chunks))
		}
	}

	// Backfill block provenance for built-in chunkers.
	if sidecar != nil && backfillEligible {
		if err := BackfillChunkRefs(chunks, sidecar); err != nil {
			return nil, err
		}
	}

	normalizeOrders(chunks, in.DocID, in.FilePath, c.Tokenizer)
	return &ChunkOutput{
		Ordered:           chunks,
		ChunkMethod:       method,
		ChunkOpts:         chunkOptsStr,
		MMChunks:          mmChunks,
		HardFallbackSplit: hardSplit,
	}, nil
}

func (c *Chunker) maxExtractTokens() int {
	if c.MaxExtractInputTokens > 0 {
		return c.MaxExtractInputTokens
	}
	return DefaultMaxExtractInputTokens
}

func (c *Chunker) minMMDescTokens() int {
	if c.MinMMDescriptionTokens > 0 {
		return c.MinMMDescriptionTokens
	}
	return DefaultMMDescriptionMinTokens
}

func normalizeOrders(chunks []Chunk, docID, filePath string, tok Tokenizer) {
	for i := range chunks {
		chunks[i].ChunkOrderIndex = i
		if chunks[i].FullDocID == "" {
			chunks[i].FullDocID = docID
		}
		if chunks[i].FilePath == "" {
			chunks[i].FilePath = filePath
		}
		if chunks[i].Tokens == 0 && tok != nil {
			chunks[i].Tokens = tokenCount(tok, chunks[i].Content)
		}
		if chunks[i].LLMCacheList != nil {
			chunks[i].LLMCacheList = dedupStrings(chunks[i].LLMCacheList)
		}
	}
}
