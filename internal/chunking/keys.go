package chunking

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"strings"
)

// md5Hex returns the lowercase hexadecimal MD5 digest of s.
func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// BuildChunkMap assigns stable chunk keys and returns the chunk dictionary
// persisted in text_chunks and chunks_vdb. Key selection follows LightRAG:
// explicit chunk_id (prefixed with doc_id-), else positional
// "<doc_id>-chunk-NNN", else a content hash, with a collision guard.
func BuildChunkMap(ordered []Chunk, docID, filePath string, tok Tokenizer) map[string]Chunk {
	out := make(map[string]Chunk, len(ordered))
	for _, raw := range ordered {
		c := raw.Clone()
		if strings.TrimSpace(c.Content) == "" {
			continue
		}
		c.FullDocID = docID
		if c.FilePath == "" {
			c.FilePath = filePath
		}
		if c.Tokens == 0 && tok != nil {
			c.Tokens = tokenCount(tok, c.Content)
		}
		c.LLMCacheList = dedupStrings(c.LLMCacheList)

		var key string
		explicit := strings.TrimSpace(c.ChunkID)
		switch {
		case explicit != "":
			if strings.HasPrefix(explicit, docID+"-") {
				key = explicit
			} else {
				key = docID + "-" + explicit
			}
		default:
			key = fmt.Sprintf("%s-chunk-%03d", docID, c.ChunkOrderIndex)
		}
		if key == "" {
			key = computeChunkHash(docID + ":" + c.Content)
		}
		if _, exists := out[key]; exists {
			key = computeChunkHash(fmt.Sprintf("%s:%d:%s", docID, c.ChunkOrderIndex, c.Content))
		}
		for {
			if _, exists := out[key]; !exists {
				break
			}
			key = computeChunkHash(fmt.Sprintf("%s:%d:%s:%d", docID, c.ChunkOrderIndex, c.Content, len(out)))
		}
		// Ensure extractors see the final persisted chunk key when attaching
		// graph provenance (SourceIDs).
		c.ChunkID = key
		out[key] = c
	}
	return out
}

func computeChunkHash(s string) string {
	return "chunk-" + md5Hex(s)
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
