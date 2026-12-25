package docling

import (
	"context"
	"encoding/base64"
	"strconv"
	"strings"
	"unicode/utf8"

	"goretrieve/internal/document"
	"goretrieve/internal/parser"
)

type emitter struct {
	ctx       context.Context
	req       parser.ParseRequest
	sink      parser.BlockSink
	artifacts parser.ArtifactSink
	maxBlock  int
	seq       int
	charCount int64
	pageCount int
	section   []string
	element   string
}

func newEmitter(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink, maxBlock int, artifacts parser.ArtifactSink) *emitter {
	if maxBlock <= 0 {
		maxBlock = 1 << 20
	}
	return &emitter{ctx: ctx, req: req, sink: sink, artifacts: artifacts, maxBlock: maxBlock, element: "docling"}
}

func (e *emitter) write(blk document.ContentBlock, page int) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	blk.ID = e.req.DocID + "#" + strconv.Itoa(e.seq)
	blk.Source = &document.SourceRef{
		Engine:      "docling",
		Path:        e.req.OriginalPath(),
		Page:        page,
		Sequence:    e.seq,
		ElementPath: e.element,
	}
	if len(e.section) > 0 {
		blk.Section = append([]string(nil), e.section...)
	}
	if page > e.pageCount {
		e.pageCount = page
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
	b.WriteString(blk.Content)
	for _, h := range blk.Table.Headers {
		b.WriteString(h)
	}
	for _, row := range blk.Table.Rows {
		for _, c := range row {
			b.WriteString(c)
		}
	}
	return b.String()
}

func (e *emitter) heading(text string, level, page int) error {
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
	return e.write(document.ContentBlock{Type: document.TypeHeading, Content: text, Level: level}, page)
}

func (e *emitter) paragraph(text string, page int) error {
	return e.paragraphMeta(text, page, nil)
}

func (e *emitter) paragraphMeta(text string, page int, meta map[string]any) error {
	text = strings.TrimSpace(text)
	for text != "" {
		chunk := text
		if len(chunk) > e.maxBlock {
			chunk = text[:splitAt(text, e.maxBlock)]
		}
		blk := document.ContentBlock{Type: document.TypeParagraph, Content: chunk}
		if len(meta) > 0 {
			blk.Meta = cloneMeta(meta)
		}
		if err := e.write(blk, page); err != nil {
			return err
		}
		text = strings.TrimSpace(text[len(chunk):])
	}
	return nil
}

func (e *emitter) listItem(text string, level, page int) error {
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
		if err := e.write(document.ContentBlock{
			Type: document.TypeListItem, Content: chunk, Level: level,
		}, page); err != nil {
			return err
		}
		text = strings.TrimSpace(text[len(chunk):])
	}
	return nil
}

func (e *emitter) code(text, language string, page int) error {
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
			Type: document.TypeCode, Content: chunk, Language: language,
		}, page); err != nil {
			return err
		}
	}
	return nil
}

func (e *emitter) equation(latex string, page int) error {
	latex = strings.TrimSpace(latex)
	if latex == "" {
		return nil
	}
	return e.write(document.ContentBlock{
		Type: document.TypeEquation, Content: latex, Language: "latex",
	}, page)
}

func (e *emitter) table(headers []string, rows [][]string, caption string, meta map[string]any, page int) error {
	if len(headers) == 0 && len(rows) == 0 {
		return nil
	}
	if len(rows) == 0 {
		// A table with only a header row still carries a real grid.
		blk := document.ContentBlock{
			Type:    document.TypeTable,
			Content: strings.TrimSpace(caption),
			Table:   &document.TableData{Headers: cloneStrings(headers)},
		}
		if len(meta) > 0 {
			blk.Meta = cloneMeta(meta)
		}
		return e.write(blk, page)
	}

	start := 0
	size := headersSize(headers)
	for start < len(rows) {
		end := start
		batchSize := 0
		for end < len(rows) {
			rowSize := rowBytes(rows[end])
			if end > start && size+batchSize+rowSize > e.maxBlock {
				break
			}
			batchSize += rowSize
			end++
		}
		blk := document.ContentBlock{
			Type: document.TypeTable,
			Table: &document.TableData{
				Headers: cloneStrings(headers),
				Rows:    cloneRows(rows[start:end]),
			},
		}
		if start == 0 {
			blk.Content = strings.TrimSpace(caption)
		}
		if len(meta) > 0 {
			blk.Meta = cloneMeta(meta)
		}
		if err := e.write(blk, page); err != nil {
			return err
		}
		start = end
		size = 0
	}
	return nil
}

func (e *emitter) image(caption, src string, meta map[string]any, page int) error {
	m := cloneMeta(meta)
	if m == nil {
		m = map[string]any{}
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
	return e.write(document.ContentBlock{
		Type: document.TypeImage, Content: strings.TrimSpace(caption), Meta: m,
	}, page)
}

func (e *emitter) metadata(parseFormat string, pages int) *document.Metadata {
	if pages > e.pageCount {
		e.pageCount = pages
	}
	return &document.Metadata{
		DocID:       e.req.DocID,
		Path:        e.req.OriginalPath(),
		Engine:      "docling",
		ParseFormat: parseFormat,
		PageCount:   e.pageCount,
		CharCount:   e.charCount,
	}
}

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

func headersSize(headers []string) int {
	n := 0
	for _, h := range headers {
		n += len(h)
	}
	return n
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

func cloneRows(in [][]string) [][]string {
	out := make([][]string, len(in))
	for i, row := range in {
		out[i] = cloneStrings(row)
	}
	return out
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

func decodeImageDataURI(uri string) (mime string, data []byte, ok bool) {
	if !strings.HasPrefix(uri, "data:") {
		return "", nil, false
	}
	comma := strings.IndexByte(uri, ',')
	if comma < 0 {
		return "", nil, false
	}
	header := uri[len("data:"):comma]
	if !strings.HasSuffix(header, ";base64") {
		return "", nil, false
	}
	mime = strings.TrimSuffix(header, ";base64")
	decoded, err := base64.StdEncoding.DecodeString(uri[comma+1:])
	if err != nil {
		return "", nil, false
	}
	return mime, decoded, true
}

func imageExt(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png":
		return "png"
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	case "image/bmp":
		return "bmp"
	case "image/tiff":
		return "tiff"
	case "image/svg+xml":
		return "svg"
	}
	return "bin"
}
