package chunking

import (
	"context"
	"encoding/json"
	"strings"
)

type pPiece struct {
	content string
	blockID string
	heading *HeadingRef
	frozen  bool
}

type pChunkAccum struct {
	parts   []string
	ids     []string
	heading *HeadingRef
	tokens  int
}

func (c *Chunker) paragraphChunks(ctx context.Context, sidecar *Sidecar, opts StrategyOptions) ([]Chunk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if sidecar == nil {
		return nil, nil
	}
	blocks := sidecar.Blocks
	if opts.DropReferences {
		blocks = dropReferenceBlocks(blocks, opts)
	}
	var pieces []pPiece
	for _, blk := range blocks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var h *HeadingRef
		if blk.Heading != "" || blk.Level > 0 || len(blk.ParentHeadings) > 0 {
			h = &HeadingRef{
				Level:          blk.Level,
				Heading:        blk.Heading,
				ParentHeadings: append([]string(nil), blk.ParentHeadings...),
			}
		}
		content := strings.TrimSpace(blk.Content)
		if content == "" {
			continue
		}
		sub, err := c.splitParagraphContent(ctx, content, opts)
		if err != nil {
			return nil, err
		}
		for _, sp := range sub {
			sp.blockID = blk.BlockID
			sp.heading = h
			pieces = append(pieces, sp)
		}
	}

	var out []Chunk
	var cur *pChunkAccum
	flush := func() {
		if cur == nil || len(cur.parts) == 0 {
			cur = nil
			return
		}
		content := strings.TrimSpace(strings.Join(cur.parts, "\n\n"))
		if content != "" {
			refs := make([]SidecarItem, 0, len(cur.ids))
			seen := map[string]struct{}{}
			for _, id := range cur.ids {
				if _, ok := seen[id]; ok {
					continue
				}
				seen[id] = struct{}{}
				refs = append(refs, SidecarItem{Type: "block", ID: id})
			}
			primary := ""
			if len(refs) > 0 {
				primary = refs[0].ID
			}
			out = append(out, Chunk{
				Tokens:          tokenCount(c.Tokenizer, content),
				Content:         content,
				ChunkOrderIndex: len(out),
				Sidecar: &SidecarRef{
					Type: "block",
					ID:   primary,
					Refs: refs,
				},
				Heading: cloneHeading(cur.heading),
			})
		}
		cur = nil
	}

	for _, p := range pieces {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p.content = strings.TrimSpace(p.content)
		if p.content == "" {
			continue
		}
		pt := tokenCount(c.Tokenizer, p.content)
		if p.frozen {
			flush()
			out = append(out, Chunk{
				Tokens:          pt,
				Content:         p.content,
				ChunkOrderIndex: len(out),
				Sidecar: &SidecarRef{
					Type: "block",
					ID:   p.blockID,
					Refs: []SidecarItem{{Type: "block", ID: p.blockID}},
				},
				Heading: cloneHeading(p.heading),
			})
			continue
		}
		if cur == nil {
			cur = &pChunkAccum{}
			cur.heading = cloneHeading(p.heading)
		}
		canMerge := true
		if cur.tokens+pt > opts.ChunkTokenSize && len(cur.parts) > 0 {
			canMerge = false
		}
		if len(cur.parts) > 0 && !headingsCompatible(cur.heading, p.heading, strings.Join(cur.parts, "\n\n")) {
			canMerge = false
		}
		if len(cur.parts) > 0 && cur.tokens+pt > opts.ChunkTokenSize {
			canMerge = false
		}
		if !canMerge && len(cur.parts) > 0 {
			flush()
			cur = &pChunkAccum{heading: cloneHeading(p.heading)}
		}
		cur.parts = append(cur.parts, p.content)
		cur.ids = append(cur.ids, p.blockID)
		if cur.heading == nil {
			cur.heading = cloneHeading(p.heading)
		}
		cur.tokens = tokenCount(c.Tokenizer, strings.Join(cur.parts, "\n\n"))
	}
	flush()
	return out, nil
}

func headingsCompatible(cur, next *HeadingRef, currentContent string) bool {
	if cur == nil || next == nil {
		return true
	}
	if cur.Level == next.Level && cur.Heading == next.Heading && equalStrings(cur.ParentHeadings, next.ParentHeadings) {
		return true
	}
	// A body-less heading block can glue forward into its first child block.
	if isHeadingOnly(currentContent) {
		return true
	}
	return false
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func cloneHeading(h *HeadingRef) *HeadingRef {
	if h == nil {
		return nil
	}
	out := *h
	out.ParentHeadings = append([]string(nil), h.ParentHeadings...)
	return &out
}

func isHeadingOnly(content string) bool {
	content = strings.TrimSpace(content)
	if content == "" {
		return false
	}
	lines := strings.Split(content, "\n")
	found := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !isMarkdownHeadingLine(line) {
			return false
		}
		found = true
	}
	return found
}

func isMarkdownHeadingLine(line string) bool {
	i := 0
	for i < len(line) && line[i] == '#' {
		i++
	}
	if i == 0 || i > 6 {
		return false
	}
	return i < len(line) && line[i] == ' '
}

func dropReferenceBlocks(blocks []Block, opts StrategyOptions) []Block {
	start := 0
	if opts.ReferencesTailN > 0 && len(blocks) > opts.ReferencesTailN {
		start = len(blocks) - opts.ReferencesTailN
	}
	headings := opts.ReferenceHeadings
	if len(headings) == 0 {
		headings = defaultReferenceHeadings
	}
	for i := start; i < len(blocks); i++ {
		h := strings.ToLower(strings.TrimSpace(blocks[i].Heading))
		if h == "" {
			continue
		}
		for _, want := range headings {
			if strings.Contains(h, strings.ToLower(strings.TrimSpace(want))) {
				return blocks[:i]
			}
		}
	}
	return blocks
}

func (c *Chunker) splitParagraphContent(ctx context.Context, content string, opts StrategyOptions) ([]pPiece, error) {
	if tokenCount(c.Tokenizer, content) <= opts.ChunkTokenSize {
		return []pPiece{{content: content}}, nil
	}
	if strings.Contains(strings.ToLower(content), "<table") {
		return c.splitParagraphWithTables(ctx, content, opts)
	}
	pieces := splitRecursive(c.Tokenizer, content, opts.ChunkTokenSize, defaultRSeparators)
	merged := mergeRecursivePieces(c.Tokenizer, pieces, opts.ChunkTokenSize, opts.ChunkOverlap)
	out := make([]pPiece, 0, len(merged))
	for _, text := range merged {
		text = strings.TrimSpace(text)
		if text != "" {
			out = append(out, pPiece{content: text})
		}
	}
	return out, nil
}

func (c *Chunker) splitParagraphWithTables(ctx context.Context, content string, opts StrategyOptions) ([]pPiece, error) {
	var out []pPiece
	emitText := func(text string) error {
		text = strings.TrimSpace(text)
		if text == "" {
			return nil
		}
		if tokenCount(c.Tokenizer, text) <= opts.ChunkTokenSize {
			out = append(out, pPiece{content: text})
			return nil
		}
		pieces := splitRecursive(c.Tokenizer, text, opts.ChunkTokenSize, defaultRSeparators)
		merged := mergeRecursivePieces(c.Tokenizer, pieces, opts.ChunkTokenSize, opts.ChunkOverlap)
		for _, m := range merged {
			m = strings.TrimSpace(m)
			if m != "" {
				out = append(out, pPiece{content: m})
			}
		}
		return nil
	}

	lower := strings.ToLower(content)
	pos := 0
	for pos < len(content) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		idxRel := strings.Index(lower[pos:], "<table")
		if idxRel < 0 {
			if err := emitText(content[pos:]); err != nil {
				return nil, err
			}
			break
		}
		idx := pos + idxRel
		gtRel := strings.IndexByte(content[idx:], '>')
		if gtRel < 0 {
			if err := emitText(content[pos:]); err != nil {
				return nil, err
			}
			break
		}
		gt := idx + gtRel
		closeRel := strings.Index(lower[gt+1:], "</table>")
		if closeRel < 0 {
			if err := emitText(content[pos:]); err != nil {
				return nil, err
			}
			break
		}
		closeIdx := gt + 1 + closeRel
		end := closeIdx + len("</table>")
		if err := emitText(content[pos:idx]); err != nil {
			return nil, err
		}
		tableTag := content[idx:end]
		tablePieces := c.splitTableTag(tableTag, opts)
		out = append(out, tablePieces...)
		pos = end
	}
	return out, nil
}

func (c *Chunker) splitTableTag(tag string, opts StrategyOptions) []pPiece {
	tableBudget := int(float64(opts.ChunkTokenSize) * 0.625)
	if tableBudget < 1 {
		tableBudget = opts.ChunkTokenSize
	}
	if tokenCount(c.Tokenizer, tag) <= tableBudget {
		return []pPiece{{content: strings.TrimSpace(tag), frozen: true}}
	}
	gt := strings.IndexByte(tag, '>')
	closeIdx := strings.LastIndex(strings.ToLower(tag), "</table>")
	if gt < 0 || closeIdx < 0 || closeIdx <= gt {
		return splitFrozenFallback(c.Tokenizer, tag, opts)
	}
	head := tag[:gt+1]
	body := strings.TrimSpace(tag[gt+1 : closeIdx])
	if strings.Contains(head, `format="json"`) || strings.HasPrefix(body, "[") {
		var rows [][]string
		if err := json.Unmarshal([]byte(body), &rows); err == nil && len(rows) > 0 {
			var out []pPiece
			start := 0
			for start < len(rows) {
				end := start + 1
				for end < len(rows) {
					raw, err := json.Marshal(rows[start : end+1])
					if err != nil {
						break
					}
					text := head + string(raw) + "</table>"
					if tokenCount(c.Tokenizer, text) > tableBudget {
						break
					}
					end++
				}
				raw, err := json.Marshal(rows[start:end])
				if err == nil {
					out = append(out, pPiece{content: head + string(raw) + "</table>", frozen: true})
				}
				start = end
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	return splitFrozenFallback(c.Tokenizer, tag, opts)
}

func splitFrozenFallback(tok Tokenizer, text string, opts StrategyOptions) []pPiece {
	pieces := splitRecursive(tok, text, opts.ChunkTokenSize, defaultRSeparators)
	merged := mergeRecursivePieces(tok, pieces, opts.ChunkTokenSize, 0)
	out := make([]pPiece, 0, len(merged))
	for _, m := range merged {
		m = strings.TrimSpace(m)
		if m != "" {
			out = append(out, pPiece{content: m, frozen: true})
		}
	}
	return out
}
