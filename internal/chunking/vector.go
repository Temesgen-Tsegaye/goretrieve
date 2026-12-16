package chunking

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/clipperhouse/uax29/v2/sentences"
)

func (c *Chunker) semanticVectorChunks(ctx context.Context, content string, opts StrategyOptions) ([]Chunk, error) {
	if c.Embedder == nil {
		return nil, ErrMissingEmbedder
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sentences := splitSentencesExact(content)
	if len(sentences) == 0 {
		return nil, nil
	}
	vectors, err := embedBatched(ctx, c.Embedder, sentences)
	if err != nil {
		return nil, err
	}
	if len(vectors) != len(sentences) {
		return nil, fmt.Errorf("chunking: embedder returned %d vectors for %d sentences", len(vectors), len(sentences))
	}
	breaks := make([]bool, len(sentences))
	if len(sentences) > 1 {
		distances := make([]float64, len(sentences)-1)
		for i := 0; i < len(sentences)-1; i++ {
			distances[i] = 1 - cosineSimilarity(vectors[i], vectors[i+1])
		}
		threshold, wantGE := semanticThreshold(opts, distances)
		for i, d := range distances {
			if wantGE {
				breaks[i] = d >= threshold
			} else {
				breaks[i] = d > threshold
			}
		}
	}

	var out []Chunk
	var group strings.Builder
	groupTokens := 0
	emitGroup := func() error {
		if strings.TrimSpace(group.String()) == "" {
			group.Reset()
			groupTokens = 0
			return nil
		}
		text := strings.TrimSpace(group.String())
		group.Reset()
		groupTokens = 0
		if tokenCount(c.Tokenizer, text) <= opts.ChunkTokenSize {
			out = append(out, Chunk{
				Tokens:          tokenCount(c.Tokenizer, text),
				Content:         text,
				ChunkOrderIndex: len(out),
			})
			return nil
		}
		// Hard cap: re-split oversized semantic chunks through R-like logic.
		pieces := splitRecursive(c.Tokenizer, text, opts.ChunkTokenSize, defaultRSeparators)
		merged := mergeRecursivePieces(c.Tokenizer, pieces, opts.ChunkTokenSize, 0)
		for _, piece := range merged {
			piece = strings.TrimSpace(piece)
			if piece == "" {
				continue
			}
			out = append(out, Chunk{
				Tokens:          tokenCount(c.Tokenizer, piece),
				Content:         piece,
				ChunkOrderIndex: len(out),
			})
		}
		return nil
	}

	for i, sentence := range sentences {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if strings.TrimSpace(sentence) == "" {
			if groupTokens > 0 {
				group.WriteString(sentence)
			}
			continue
		}
		group.WriteString(sentence)
		groupTokens += tokenCount(c.Tokenizer, sentence)
		if i < len(sentences)-1 && breaks[i] {
			if err := emitGroup(); err != nil {
				return nil, err
			}
		}
	}
	if err := emitGroup(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("chunking: semantic vector chunker produced no chunks")
	}
	return out, nil
}

func semanticThreshold(opts StrategyOptions, distances []float64) (float64, bool) {
	if len(distances) == 0 {
		return 0, false
	}
	amount := 0.0
	hasAmount := opts.BreakpointThresholdAmt != nil
	if hasAmount {
		amount = *opts.BreakpointThresholdAmt
	}
	switch strings.ToLower(opts.BreakpointThresholdType) {
	case "standard_deviation":
		if !hasAmount {
			amount = 1.0
		}
		mean := 0.0
		for _, d := range distances {
			mean += d
		}
		mean /= float64(len(distances))
		var variance float64
		for _, d := range distances {
			variance += (d - mean) * (d - mean)
		}
		std := math.Sqrt(variance / float64(len(distances)))
		return mean + amount*std, false
	case "interquartile":
		if !hasAmount {
			amount = 1.5
		}
		q1 := quantile(distances, 25)
		q3 := quantile(distances, 75)
		return q3 + amount*(q3-q1), false
	case "gradient":
		threshold := distances[0]
		for _, d := range distances[1:] {
			if d > threshold {
				threshold = d
			}
		}
		return threshold, true
	default: // percentile
		if !hasAmount {
			amount = 95
		}
		return quantile(distances, amount), false
	}
}

func quantile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	cp := append([]float64(nil), values...)
	sort.Float64s(cp)
	if p <= 0 {
		return cp[0]
	}
	if p >= 100 {
		return cp[len(cp)-1]
	}
	idx := int(math.Ceil(p/100*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func embedBatched(ctx context.Context, emb Embedder, texts []string) ([][]float32, error) {
	const batch = DefaultEmbeddingBatchSize
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += batch {
		end := start + batch
		if end > len(texts) {
			end = len(texts)
		}
		part, err := emb.Embed(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	return out, nil
}

// splitSentencesExact splits text into sentence spans using the existing
// UAX #29 sentence tokenizer (uax29/v2/sentences).
func splitSentencesExact(text string) []string {
	if text == "" {
		return nil
	}
	var out []string
	tokens := sentences.FromString(text)
	for tokens.Next() {
		if v := tokens.Value(); v != "" {
			out = append(out, v)
		}
	}
	return out
}
