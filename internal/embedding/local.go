package embedding

import (
	"context"
	"hash/fnv"
	"math"

	"goretrieve/internal/chunking"
)

// LocalEmbedder is a dependency-free hashing (feature-hashing) embedder. It
// maps word and bigram features into a fixed-size signed vector and
// L2-normalizes the result, so cosine similarity approximates lexical overlap.
//
// It is not a semantic model. It exists so chunking and retrieval work out of
// the box; configure the Ollama or OpenAI-compatible providers in rag.yaml for
// real semantic embeddings.
type LocalEmbedder struct {
	Dim          int
	MaxTok       int
	ModelIDValue string
}

var _ chunking.Embedder = (*LocalEmbedder)(nil)

// NewLocal returns a local hashing embedder. Dimensions below 16 are raised to
// 16 so the default configuration is always usable.
func NewLocal(dim int) *LocalEmbedder {
	if dim < 16 {
		dim = 16
	}
	return &LocalEmbedder{Dim: dim, MaxTok: 8192, ModelIDValue: "local-hashing-v1"}
}

// ModelID implements chunking.Embedder.
func (e *LocalEmbedder) ModelID() string {
	if e.ModelIDValue == "" {
		return "local-hashing-v1"
	}
	return e.ModelIDValue
}

// Dimension implements chunking.Embedder.
func (e *LocalEmbedder) Dimension() int {
	if e.Dim <= 0 {
		return 512
	}
	return e.Dim
}

// MaxTokens implements chunking.Embedder.
func (e *LocalEmbedder) MaxTokens() int { return e.MaxTok }

// Embed implements chunking.Embedder.
func (e *LocalEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([][]float32, len(texts))
	dim := e.Dimension()
	for i, text := range texts {
		out[i] = hashVector(text, dim)
	}
	return out, nil
}

func hashVector(text string, dim int) []float32 {
	features := Features(text)
	vec := make([]float32, dim)
	if len(features) == 0 {
		return vec
	}
	counts := make(map[uint64]float64, len(features))
	signs := make(map[uint64]float64, len(features))
	for _, f := range features {
		h := fnv.New64a()
		_, _ = h.Write([]byte(f))
		sum := h.Sum64()
		counts[sum]++
		if sum&(1<<63) != 0 {
			signs[sum] = -1
		} else {
			signs[sum] = 1
		}
	}
	var norm float64
	for sum, count := range counts {
		bucket := int(sum % uint64(dim))
		weight := (1 + math.Log(count)) * signs[sum]
		vec[bucket] += float32(weight)
		norm += weight * weight
	}
	if norm > 0 {
		n := float32(math.Sqrt(norm))
		for i := range vec {
			vec[i] /= n
		}
	}
	return vec
}
