package advanced

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	gd "github.com/unitedrhino/docling"

	"goretrieve/internal/document"
	"goretrieve/internal/parser"
)

type libraryEmitter struct {
	ctx       context.Context
	req       parser.ParseRequest
	sink      parser.BlockSink
	artifacts parser.ArtifactSink
	maxBlock  int
	seq       int
	charCount int64
	pageCount int
}

func newLibraryEmitter(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink, maxBlock int, artifacts parser.ArtifactSink) *libraryEmitter {
	if maxBlock <= 0 {
		maxBlock = 1 << 20
	}
	return &libraryEmitter{
		ctx:       ctx,
		req:       req,
		sink:      sink,
		artifacts: artifacts,
		maxBlock:  maxBlock,
	}
}

// writeArtifacts persists the parser-native document so the raw Docling
// structure and markdown remain available beside the block output.
func (e *libraryEmitter) writeArtifacts(doc *gd.DoclingDocument, items []gd.Item) error {
	if e.artifacts == nil {
		return nil
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if err := e.artifacts.WriteArtifact(e.ctx, "docling.json", raw); err != nil {
		return err
	}
	if md := doc.ToMarkdown(); strings.TrimSpace(md) != "" {
		if err := e.artifacts.WriteArtifact(e.ctx, "document.md", []byte(md)); err != nil {
			return err
		}
	}
	list, err := json.Marshal(items)
	if err != nil {
		return err
	}
	return e.artifacts.WriteArtifact(e.ctx, "content_list.json", list)
}

func (e *libraryEmitter) writeItems(items []gd.Item) error {
	for _, item := range items {
		if err := e.ctx.Err(); err != nil {
			return err
		}
		if err := e.writeItem(item); err != nil {
			return err
		}
	}
	return nil
}

func (e *libraryEmitter) writeItem(item gd.Item) error {
	page := int(item.PageIdx) + 1
	if page < 1 {
		page = 1
	}
	if page > e.pageCount {
		e.pageCount = page
	}
	section := cloneStrings(item.SectionPath)
	bbox := itemBBox(item)
	meta := map[string]any{}
	if item.Label != "" {
		meta["label"] = item.Label
	}
	if item.ImageFootnote != "" {
		meta["footnote"] = item.ImageFootnote
	}
	if item.TableFootnote != "" {
		meta["footnote"] = item.TableFootnote
	}
	if len(meta) == 0 {
		meta = nil
	}

	switch item.Type {
	case gd.ItemTypeText:
		text := strings.TrimSpace(item.Text)
		if text == "" {
			return nil
		}
		switch {
		case item.TextLevel > 0:
			return e.heading(cleanProse(text), int(item.TextLevel), section, page, bbox, meta)
		case item.Label == "list_item":
			return e.listItem(cleanProse(text), 1, section, page, bbox, meta)
		case item.Label == "code":
			code, lang := stripCodeFence(item.Text)
			return e.code(code, lang, section, page, bbox, meta)
		default:
			return e.paragraph(cleanProse(text), section, page, bbox, meta)
		}
	case gd.ItemTypeEquation:
		latex := strings.TrimSpace(item.LaTeX)
		if latex == "" {
			latex = strings.TrimSpace(item.Text)
		}
		return e.equation(latex, section, page, bbox, meta)
	case gd.ItemTypeTable:
		headers, rows, ok := parseGFMTable(item.TableBody)
		if !ok {
			return e.paragraph(cleanProse(item.TableBody), section, page, bbox, meta)
		}
		return e.table(headers, rows, cleanProse(item.TableCaption), section, page, bbox, meta)
	case gd.ItemTypeImage:
		return e.image(item, section, page, bbox, meta)
	case gd.ItemTypeGeneric:
		return e.paragraph(cleanProse(item.Text), section, page, bbox, meta)
	}
	return nil
}

func itemBBox(item gd.Item) *document.BBox {
	if item.BBox == nil {
		return nil
	}
	return &document.BBox{
		Left:   item.BBox.Left,
		Top:    item.BBox.Top,
		Right:  item.BBox.Right,
		Bottom: item.BBox.Bottom,
	}
}

func (e *libraryEmitter) base(typ document.BlockType, content string, level int, section []string, page int, bbox *document.BBox, meta map[string]any) document.ContentBlock {
	return document.ContentBlock{
		Type:    typ,
		Content: content,
		Level:   level,
		Section: cloneStrings(section),
		BBox:    bbox,
		Meta:    cloneMeta(meta),
		Source: &document.SourceRef{
			Engine:      "advanced",
			Path:        e.req.OriginalPath(),
			Page:        page,
			Sequence:    e.seq,
			ElementPath: "docling",
		},
	}
}

func (e *libraryEmitter) write(blk document.ContentBlock) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	blk.ID = e.req.DocID + "#" + strconv.Itoa(e.seq)
	blk.Source.Sequence = e.seq
	e.charCount += int64(utf8.RuneCountInString(blockText(blk)))
	e.seq++
	return e.sink.WriteBlock(e.ctx, blk)
}

func (e *libraryEmitter) heading(text string, level int, section []string, page int, bbox *document.BBox, meta map[string]any) error {
	if level < 1 {
		level = 1
	}
	if level > 6 {
		level = 6
	}
	if len(section) == 0 {
		section = []string{text}
	}
	return e.writeChunked(document.TypeHeading, text, level, "", section, page, bbox, meta)
}

func (e *libraryEmitter) paragraph(text string, section []string, page int, bbox *document.BBox, meta map[string]any) error {
	return e.writeChunked(document.TypeParagraph, text, 0, "", section, page, bbox, meta)
}

func (e *libraryEmitter) listItem(text string, level int, section []string, page int, bbox *document.BBox, meta map[string]any) error {
	if level < 1 {
		level = 1
	}
	return e.writeChunked(document.TypeListItem, text, level, "", section, page, bbox, meta)
}

func (e *libraryEmitter) equation(latex string, section []string, page int, bbox *document.BBox, meta map[string]any) error {
	return e.writeChunked(document.TypeEquation, latex, 0, "latex", section, page, bbox, meta)
}

func (e *libraryEmitter) code(text, language string, section []string, page int, bbox *document.BBox, meta map[string]any) error {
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
		blk := e.base(document.TypeCode, chunk, 0, section, page, bbox, meta)
		blk.Language = strings.TrimSpace(language)
		if err := e.write(blk); err != nil {
			return err
		}
	}
	return nil
}

func (e *libraryEmitter) writeChunked(typ document.BlockType, text string, level int, language string, section []string, page int, bbox *document.BBox, meta map[string]any) error {
	text = strings.TrimSpace(text)
	for text != "" {
		chunk := text
		if len(chunk) > e.maxBlock {
			chunk = text[:splitAt(text, e.maxBlock)]
		}
		blk := e.base(typ, chunk, level, section, page, bbox, meta)
		blk.Language = language
		if err := e.write(blk); err != nil {
			return err
		}
		text = strings.TrimSpace(text[len(chunk):])
	}
	return nil
}

func (e *libraryEmitter) table(headers []string, rows [][]string, caption string, section []string, page int, bbox *document.BBox, meta map[string]any) error {
	if len(headers) == 0 && len(rows) == 0 {
		return nil
	}
	if len(rows) == 0 {
		blk := e.base(document.TypeTable, strings.TrimSpace(caption), 0, section, page, bbox, meta)
		blk.Table = &document.TableData{Headers: cloneStrings(headers)}
		return e.write(blk)
	}

	start := 0
	for start < len(rows) {
		end := start
		size := headersBytes(headers)
		for end < len(rows) {
			rowSize := rowBytes(rows[end])
			if end > start && size+rowSize > e.maxBlock {
				break
			}
			size += rowSize
			end++
		}
		blk := e.base(document.TypeTable, "", 0, section, page, bbox, meta)
		if start == 0 {
			blk.Content = strings.TrimSpace(caption)
		}
		blk.Table = &document.TableData{
			Headers: cloneStrings(headers),
			Rows:    cloneRows(rows[start:end]),
		}
		if err := e.write(blk); err != nil {
			return err
		}
		start = end
	}
	return nil
}

func (e *libraryEmitter) image(item gd.Item, section []string, page int, bbox *document.BBox, meta map[string]any) error {
	src := strings.TrimSpace(item.ImgPath)
	if src != "" && strings.HasPrefix(src, "data:") {
		if e.artifacts != nil {
			mime, data, ok := decodeDataURI(src)
			if ok {
				name := fmt.Sprintf("assets/image-%04d.%s", e.seq, imageExt(mime))
				if err := e.artifacts.WriteArtifact(e.ctx, name, data); err != nil {
					return err
				}
				src = name
				if meta == nil {
					meta = map[string]any{}
				}
				meta["mimetype"] = mime
			} else {
				src = ""
			}
		} else {
			if meta == nil {
				meta = map[string]any{}
			}
			meta["embedded_image"] = true
			src = ""
		}
	}
	if src != "" {
		if meta == nil {
			meta = map[string]any{}
		}
		meta["src"] = src
	}
	caption := strings.TrimSpace(item.ImageCaption)
	if caption == "" {
		caption = src
	}
	caption = cleanProse(caption)
	if caption == "" && len(meta) == 0 {
		return nil
	}
	return e.write(e.base(document.TypeImage, caption, 0, section, page, bbox, meta))
}

func cloneRows(in [][]string) [][]string {
	out := make([][]string, len(in))
	for i, row := range in {
		out[i] = cloneStrings(row)
	}
	return out
}

func headersBytes(headers []string) int {
	n := 0
	for _, h := range headers {
		n += len(h)
	}
	return n
}

func tsvToCSV(data []byte) ([]byte, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma = '\t'
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	for {
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if err := w.Write(record); err != nil {
			return nil, err
		}
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

func stripCodeFence(s string) (string, string) {
	lines := strings.Split(s, "\n")
	if len(lines) == 0 {
		return s, ""
	}
	first := strings.TrimSpace(lines[0])
	if !strings.HasPrefix(first, "```") {
		return strings.TrimRight(s, "\r\n"), ""
	}
	lang := strings.TrimSpace(strings.TrimPrefix(first, "```"))
	if len(lines) > 1 && strings.TrimSpace(lines[len(lines)-1]) == "```" {
		lines = lines[1 : len(lines)-1]
	} else {
		lines = lines[1:]
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\r\n"), lang
}

func parseGFMTable(body string) ([]string, [][]string, bool) {
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) < 2 {
		return nil, nil, false
	}
	headers := splitMarkdownRow(lines[0])
	separator := splitMarkdownRow(lines[1])
	if len(headers) == 0 || len(separator) != len(headers) {
		return nil, nil, false
	}
	for _, cell := range separator {
		cell = strings.TrimSpace(strings.Trim(cell, ":"))
		if cell == "" || strings.Trim(cell, "-") != "" {
			return nil, nil, false
		}
	}
	rows := make([][]string, 0, len(lines)-2)
	for _, line := range lines[2:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		row := splitMarkdownRow(line)
		for len(row) < len(headers) {
			row = append(row, "")
		}
		if len(row) > len(headers) {
			row = row[:len(headers)]
		}
		rows = append(rows, row)
	}
	return headers, rows, true
}

func splitMarkdownRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	if s == "" {
		return nil
	}
	var cells []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && s[i+1] == '|' {
			cur.WriteByte('|')
			i++
			continue
		}
		if s[i] == '|' {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(s[i])
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

func decodeDataURI(uri string) (mime string, data []byte, ok bool) {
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

// cleanProse removes the spacing artifacts some HTML/Office extractors leave
// before punctuation, without touching code or table cell content.
func cleanProse(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	for _, repl := range [][2]string{
		{" .", "."}, {" ,", ","}, {" ;", ";"}, {" :", ":"},
		{" !", "!"}, {" ?", "?"}, {" )", ")"}, {"( ", "("},
	} {
		s = strings.ReplaceAll(s, repl[0], repl[1])
	}
	return s
}
