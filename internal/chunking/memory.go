package chunking

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"reflect"
	"sort"
	"sync"
	"unicode/utf8"
)

// RuneTokenizer is a deterministic approximate tokenizer. Each rune is one
// token. It is intended for tests and as a dependency-free default; inject a
// tiktoken-compatible Tokenizer for production parity with LightRAG.
type RuneTokenizer struct{}

// Encode implements Tokenizer.
func (RuneTokenizer) Encode(text string) []int {
	out := make([]int, 0, utf8.RuneCountInString(text))
	for _, r := range text {
		out = append(out, int(r)+1)
	}
	return out
}

// Decode implements Tokenizer.
func (RuneTokenizer) Decode(tokens []int) string {
	out := make([]rune, 0, len(tokens))
	for _, t := range tokens {
		if t > 0 {
			out = append(out, rune(t-1))
		}
	}
	return string(out)
}

// MemoryKVStore is a concurrency-safe in-memory KVStore for tests and local
// development.
type MemoryKVStore struct {
	mu   sync.RWMutex
	data map[string]map[string][]byte
}

// NewMemoryKVStore returns an empty in-memory KV store.
func NewMemoryKVStore() *MemoryKVStore {
	return &MemoryKVStore{data: map[string]map[string][]byte{}}
}

// Get implements KVStore.
func (s *MemoryKVStore) Get(_ context.Context, ns, key string) ([]byte, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	items, ok := s.data[ns]
	if !ok {
		return nil, false, nil
	}
	v, ok := items[key]
	if !ok {
		return nil, false, nil
	}
	return cloneBytes(v), true, nil
}

// GetMany implements KVStore.
func (s *MemoryKVStore) GetMany(ctx context.Context, ns string, keys []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(keys))
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := s.data[ns]
	for _, k := range keys {
		if v, ok := items[k]; ok {
			out[k] = cloneBytes(v)
		}
	}
	return out, nil
}

// Upsert implements KVStore.
func (s *MemoryKVStore) Upsert(ctx context.Context, ns string, items map[string][]byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket, ok := s.data[ns]
	if !ok {
		bucket = map[string][]byte{}
		s.data[ns] = bucket
	}
	for k, v := range items {
		bucket[k] = cloneBytes(v)
	}
	return nil
}

// Delete implements KVStore.
func (s *MemoryKVStore) Delete(ctx context.Context, ns string, keys []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket := s.data[ns]
	for _, k := range keys {
		delete(bucket, k)
	}
	return nil
}

// List implements KVStore.
func (s *MemoryKVStore) List(ctx context.Context, ns, prefix string) (map[string][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string][]byte{}
	for k, v := range s.data[ns] {
		if len(prefix) == 0 || len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			out[k] = cloneBytes(v)
		}
	}
	return out, nil
}

// Flush implements KVStore.
func (s *MemoryKVStore) Flush(context.Context, string) error { return nil }

// Drop implements KVStore.
func (s *MemoryKVStore) Drop(_ context.Context, ns string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, ns)
	return nil
}

// MemoryVectorStore is a concurrency-safe brute-force VectorStore for tests
// and local development.
type MemoryVectorStore struct {
	mu   sync.RWMutex
	data map[string]map[string]VectorRecord
}

// NewMemoryVectorStore returns an empty in-memory vector store.
func NewMemoryVectorStore() *MemoryVectorStore {
	return &MemoryVectorStore{data: map[string]map[string]VectorRecord{}}
}

// Upsert implements VectorStore.
func (s *MemoryVectorStore) Upsert(ctx context.Context, ns string, records []VectorRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(records) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket, ok := s.data[ns]
	if !ok {
		bucket = map[string]VectorRecord{}
		s.data[ns] = bucket
	}
	for _, r := range records {
		cp := VectorRecord{
			ID:      r.ID,
			Vector:  append([]float32(nil), r.Vector...),
			Content: r.Content,
		}
		if r.Metadata != nil {
			cp.Metadata = make(map[string]any, len(r.Metadata))
			for k, v := range r.Metadata {
				cp.Metadata[k] = v
			}
		}
		bucket[r.ID] = cp
	}
	return nil
}

// Query implements VectorStore using cosine similarity.
func (s *MemoryVectorStore) Query(ctx context.Context, ns string, vector []float32, topK int, filter VectorFilter) ([]VectorHit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if topK <= 0 {
		topK = 10
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	bucket := s.data[ns]
	hits := make([]VectorHit, 0, len(bucket))
	for _, rec := range bucket {
		if !matchFilter(rec.Metadata, filter) {
			continue
		}
		if len(rec.Vector) != len(vector) {
			continue
		}
		score := cosineSimilarity(vector, rec.Vector)
		hits = append(hits, VectorHit{
			ID:       rec.ID,
			Score:    score,
			Content:  rec.Content,
			Metadata: cloneMetadata(rec.Metadata),
		})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score == hits[j].Score {
			return hits[i].ID < hits[j].ID
		}
		return hits[i].Score > hits[j].Score
	})
	if len(hits) > topK {
		hits = hits[:topK]
	}
	return hits, nil
}

// Delete implements VectorStore.
func (s *MemoryVectorStore) Delete(ctx context.Context, ns string, ids []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket := s.data[ns]
	for _, id := range ids {
		delete(bucket, id)
	}
	return nil
}

// Flush implements VectorStore.
func (s *MemoryVectorStore) Flush(context.Context, string) error { return nil }

// Drop implements VectorStore.
func (s *MemoryVectorStore) Drop(_ context.Context, ns string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, ns)
	return nil
}

// All returns a copy of all records in a namespace (useful in tests).
func (s *MemoryVectorStore) All(ns string) map[string]VectorRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]VectorRecord, len(s.data[ns]))
	for k, v := range s.data[ns] {
		out[k] = v
	}
	return out
}

func matchFilter(meta map[string]any, filter VectorFilter) bool {
	for k, want := range filter {
		got, ok := meta[k]
		if !ok {
			return false
		}
		if !reflect.DeepEqual(got, want) && fmt.Sprint(got) != fmt.Sprint(want) {
			return false
		}
	}
	return true
}

func cloneMetadata(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// FakeEmbedder returns deterministic pseudo-random unit-normalized vectors
// derived from the input text. It is intended for tests and local pipelines
// that exercise storage without a real embedding model.
type FakeEmbedder struct {
	Model    string
	Dim      int
	MaxTok   int
	FailWith error
}

// ModelID implements Embedder.
func (f *FakeEmbedder) ModelID() string {
	if f.Model == "" {
		return "fake"
	}
	return f.Model
}

// Dimension implements Embedder.
func (f *FakeEmbedder) Dimension() int {
	if f.Dim <= 0 {
		return 16
	}
	return f.Dim
}

// MaxTokens implements Embedder.
func (f *FakeEmbedder) MaxTokens() int { return f.MaxTok }

// Embed implements Embedder.
func (f *FakeEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.FailWith != nil {
		return nil, f.FailWith
	}
	dim := f.Dimension()
	out := make([][]float32, len(texts))
	for i, text := range texts {
		vec := make([]float32, dim)
		seed := sha256.Sum256([]byte(text))
		var counter uint32
		for j := 0; j < dim; {
			buf := make([]byte, len(seed)+4)
			copy(buf, seed[:])
			binary.BigEndian.PutUint32(buf[len(seed):], counter)
			sum := sha256.Sum256(buf)
			counter++
			for k := 0; k+4 <= len(sum) && j < dim; k += 4 {
				v := int32(binary.BigEndian.Uint32(sum[k : k+4]))
				vec[j] = float32(v) / float32(math.MaxInt32)
				j++
			}
		}
		var norm float64
		for _, v := range vec {
			norm += float64(v) * float64(v)
		}
		if norm > 0 {
			n := math.Sqrt(norm)
			for j := range vec {
				vec[j] = float32(float64(vec[j]) / n)
			}
		}
		out[i] = vec
	}
	return out, nil
}
