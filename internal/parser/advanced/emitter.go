package advanced

import (
	"context"
	"strconv"
	"strings"
	"unicode/utf8"

	"goretrieve/internal/document"
	"goretrieve/internal/parser"
)

// emitter turns structured extraction events into content blocks. It owns
// block sequencing, section breadcrumbs, character accounting and table
// buffering so format-specific parsers only have to recognise structure.
type emitter struct {
	ctx       context.Context
	req       parser.ParseRequest
	sink      parser.BlockSink
	artifacts parser.ArtifactSink
	element   string
	page      int
	pageCount int
	maxBlock  int
	seq       int
	charCount int64
	section   []string
	table     *tableBuffer
}

type tableBuffer struct {
	headers []string
	rows    [][]string
	size    int
	meta    map[string]any
}

func newEmitter(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink, maxBlock int) *emitter {
	if maxBlock <= 0 {
		maxBlock = 1 << 20
	}
	return &emitter{ctx: ctx, req: req, sink: sink, maxBlock: maxBlock}
}

// setPage records the current 1-based page/slide and updates the document-wide
// page count.
func (e *emitter) setPage(n int) {
	e.page = n
	if n > e.pageCount {
		e.pageCount = n
	}
}

// write assigns the block identity and provenance, applies the current section
// breadcrumb and forwards the block to the sink.
func (e *emitter) write(blk document.ContentBlock) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	blk.ID = e.req.DocID + "#" + strconv.Itoa(e.seq)
	if blk.Source == nil {
		blk.Source = &document.SourceRef{}
	}
	src := *blk.Source
	src.Engine = "advanced"
	if src.Path == "" {
		src.Path = e.req.OriginalPath()
	}
	if src.Page == 0 {
		src.Page = e.page
	}
	src.Sequence = e.seq
	if src.ElementPath == "" {
		src.ElementPath = e.element
	}
	blk.Source = &src
	if len(e.section) > 0 {
		blk.Section = append([]string(nil), e.section...)
	}

	e.charCount += int64(utf8.RuneCountInString(blockText(blk)))
	e.seq++
	return e.sink.WriteBlock(e.ctx, blk)
}

func blockText(blk document.ContentBlock) string {
	if blk.Table == nil {
		return blk.Content
	}
	var b strings.Builder
	for _, h := range blk.Table.Headers {
		b.WriteString(h)
	}
	for _, row := range blk.Table.Rows {
		for _, cell := range row {
			b.WriteString(cell)
		}
	}
	b.WriteString(blk.Content)
	return b.String()
}

// heading emits a heading and updates the section breadcrumb. A level-2
// heading replaces any previous level-2+ entries while keeping level-1 context.
func (e *emitter) heading(text string, level int) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if level < 1 {
		level = 1
	}
	if level > 6 {
		level = 6
	}
	if level <= len(e.section) {
		e.section = e.section[:level-1]
	}
	e.section = append(e.section, text)
	return e.write(document.ContentBlock{Type: document.TypeHeading, Content: text, Level: level})
}

// paragraph emits one or more paragraph blocks, splitting oversized text at a
// whitespace boundary.
func (e *emitter) paragraph(text string) error {
	text = strings.TrimSpace(text)
	for text != "" {
		chunk := text
		if len(chunk) > e.maxBlock {
			chunk = text[:splitAt(text, e.maxBlock)]
		}
		if err := e.write(document.ContentBlock{Type: document.TypeParagraph, Content: chunk}); err != nil {
			return err
		}
		text = strings.TrimSpace(text[len(chunk):])
	}
	return nil
}

// listItem emits a list item with a 1-based nesting level.
func (e *emitter) listItem(text string, level int) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if level < 1 {
		level = 1
	}
	for text != "" {
		chunk := text
		if len(chunk) > e.maxBlock {
			chunk = text[:splitAt(text, e.maxBlock)]
		}
		if err := e.write(document.ContentBlock{Type: document.TypeListItem, Content: chunk, Level: level}); err != nil {
			return err
		}
		text = strings.TrimSpace(text[len(chunk):])
	}
	return nil
}

// code emits a code block, preserving whitespace and splitting at a line
// boundary when the block exceeds the configured block size.
func (e *emitter) code(text, language string) error {
	text = strings.Trim(text, "\r\n")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	for text != "" {
		chunk := text
		if len(chunk) > e.maxBlock {
			cut := strings.LastIndexByte(text[:e.maxBlock], '\n')
			if cut <= 0 {
				cut = e.maxBlock
			}
			chunk = strings.TrimRight(text[:cut], "\r\n")
			text = strings.TrimLeft(text[cut:], "\r\n")
		} else {
			text = ""
		}
		if strings.TrimSpace(chunk) == "" {
			continue
		}
		if err := e.write(document.ContentBlock{
			Type:     document.TypeCode,
			Content:  chunk,
			Language: strings.TrimSpace(language),
		}); err != nil {
			return err
		}
	}
	return nil
}

// image emits an image reference. Image bytes are never loaded.
func (e *emitter) image(caption, src string, meta map[string]any) error {
	m := map[string]any{}
	for k, v := range meta {
		m[k] = v
	}
	if src != "" {
		m["src"] = src
	}
	if caption == "" {
		caption = src
	}
	if caption == "" && len(m) == 0 {
		return nil
	}
	return e.write(document.ContentBlock{Type: document.TypeImage, Content: strings.TrimSpace(caption), Meta: m})
}

// beginTable starts buffering a table. Headers may be nil when the format does
// not mark a header row.
func (e *emitter) beginTable(headers []string, meta map[string]any) {
	e.table = &tableBuffer{
		headers: cloneStrings(headers),
		meta:    cloneMeta(meta),
	}
}

// tableRow appends a row, copying it because format parsers reuse buffers.
// When the buffered table reaches the block-size limit it is flushed with the
// same headers so a large sheet becomes several table blocks.
func (e *emitter) tableRow(row []string) error {
	if e.table == nil {
		e.beginTable(nil, nil)
	}
	r := cloneStrings(row)
	e.table.rows = append(e.table.rows, r)
	e.table.size += rowBytes(r)
	if e.maxBlock > 0 && e.table.size >= e.maxBlock {
		headers, meta := e.table.headers, e.table.meta
		if err := e.flushTable(); err != nil {
			return err
		}
		e.beginTable(headers, meta)
	}
	return nil
}

// flushTable emits the currently buffered table, if any.
func (e *emitter) flushTable() error {
	buf := e.table
	e.table = nil
	if buf == nil || (len(buf.headers) == 0 && len(buf.rows) == 0) {
		return nil
	}
	blk := document.ContentBlock{
		Type: document.TypeTable,
		Table: &document.TableData{
			Headers: buf.headers,
			Rows:    buf.rows,
		},
	}
	if len(buf.meta) > 0 {
		blk.Meta = buf.meta
	}
	return e.write(blk)
}

func (e *emitter) finish() (*document.Metadata, error) {
	if err := e.flushTable(); err != nil {
		return nil, err
	}
	ext, _ := parser.ExtensionOf(e.req.OriginalPath())
	return &document.Metadata{
		DocID:       e.req.DocID,
		Path:        e.req.OriginalPath(),
		Engine:      "advanced",
		ParseFormat: "structured",
		PageCount:   e.pageCount,
		CharCount:   e.charCount,
		Extra:       map[string]any{"extension": ext},
	}, nil
}

// splitAt returns an index into s (<= n) at a whitespace boundary.
func splitAt(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	idx := strings.LastIndexAny(s[:n], " \t\n\r")
	if idx <= 0 {
		return n
	}
	return idx
}

func rowBytes(row []string) int {
	n := len(row)
	for _, c := range row {
		n += len(c)
	}
	return n
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	return append([]string(nil), in...)
}

func cloneMeta(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// normalizeSpace collapses runs of whitespace into single spaces.
func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
