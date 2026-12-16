package chunking

import (
	"strings"
)

// BackfillChunkRefs maps chunks from structure-agnostic chunkers (F/R/V and
// the custom fixed-token fallback) back to source block IDs in the sidecar.
// Chunks that already carry a Sidecar ref are left untouched. A chunk that
// cannot be located fails with ChunkBlockMatchError.
func BackfillChunkRefs(chunks []Chunk, sidecar *Sidecar) error {
	if sidecar == nil {
		return nil
	}
	merged, ranges := sidecar.mergedWithRanges()
	lastStart := 0
	for i := range chunks {
		if chunks[i].Sidecar != nil {
			continue
		}
		content := strings.TrimSpace(chunks[i].Content)
		if content == "" {
			continue
		}
		if merged == "" || len(ranges) == 0 {
			return &ChunkBlockMatchError{ChunkOrderIndex: chunks[i].ChunkOrderIndex, Preview: previewText(content)}
		}
		idx := -1
		if lastStart <= len(merged) {
			if rel := strings.Index(merged[lastStart:], content); rel >= 0 {
				idx = lastStart + rel
			}
		}
		if idx < 0 {
			if rel := strings.Index(merged, content); rel >= 0 {
				idx = rel
			}
		}
		if idx < 0 {
			return &ChunkBlockMatchError{ChunkOrderIndex: chunks[i].ChunkOrderIndex, Preview: previewText(content)}
		}
		lastStart = idx
		end := idx + len(content)
		refs := make([]SidecarItem, 0, 2)
		seen := map[string]struct{}{}
		for _, r := range ranges {
			if r.start < end && r.end > idx {
				id := r.block.BlockID
				if id == "" {
					continue
				}
				if _, ok := seen[id]; ok {
					continue
				}
				seen[id] = struct{}{}
				refs = append(refs, SidecarItem{Type: "block", ID: id})
			}
		}
		if len(refs) == 0 {
			return &ChunkBlockMatchError{ChunkOrderIndex: chunks[i].ChunkOrderIndex, Preview: previewText(content)}
		}
		chunks[i].Sidecar = &SidecarRef{Type: "block", ID: refs[0].ID, Refs: refs}
	}
	return nil
}

func previewText(s string) string {
	const max = 80
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
