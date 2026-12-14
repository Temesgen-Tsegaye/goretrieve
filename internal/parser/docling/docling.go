// Package docling implements the Docling HTTP engine. It uploads a document to
// a Docling Serve instance, receives the DoclingDocument JSON and streams its
// reading order into structured content blocks.
package docling

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"goretrieve/internal/document"
	"goretrieve/internal/parser"
)

// Parser is the Docling-backed parser engine.
type Parser struct {
	limits parser.LimitsConfig
	client *client
}

// New returns a Docling parser. It validates the endpoint and client settings.
func New(cfg parser.DoclingConfig, limits parser.LimitsConfig) (*Parser, error) {
	c, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &Parser{limits: limits, client: c}, nil
}

// Parse implements parser.Parser.
func (p *Parser) Parse(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink) (*document.Metadata, error) {
	if sink == nil {
		return nil, errors.New("docling: nil sink")
	}
	if _, err := parser.ExtensionOf(req.FilePath); err != nil {
		return nil, err
	}
	st, err := os.Stat(req.FilePath)
	if err != nil {
		return nil, err
	}
	if p.limits.MaxFileBytes > 0 && st.Size() > p.limits.MaxFileBytes {
		return nil, &parser.TooLargeError{Path: req.FilePath, Size: st.Size(), Limit: p.limits.MaxFileBytes}
	}
	artifacts, _ := sink.(parser.ArtifactSink)
	if p.limits.MaxBlocks > 0 {
		sink = &parser.LimitingSink{Inner: sink, MaxBlocks: p.limits.MaxBlocks}
	}

	conv, err := p.client.convert(ctx, req.FilePath)
	if err != nil {
		return nil, err
	}
	return p.emit(ctx, req, sink, artifacts, conv)
}

func (p *Parser) emit(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink, artifacts parser.ArtifactSink, conv *conversion) (*document.Metadata, error) {
	e := newEmitter(ctx, req, sink, p.maxBlockBytes(), artifacts)
	format := "structured"

	if artifacts != nil {
		if len(conv.Raw) > 0 {
			if err := artifacts.WriteArtifact(ctx, "docling.json", conv.Raw); err != nil {
				return nil, err
			}
		}
		if strings.TrimSpace(conv.Markdown) != "" {
			if err := artifacts.WriteArtifact(ctx, "document.md", []byte(conv.Markdown)); err != nil {
				return nil, err
			}
		}
	}

	if conv.Document != nil && conv.Document.hasContent() {
		if err := emitDocument(ctx, e, conv.Document); err != nil {
			return nil, err
		}
	}
	if e.seq == 0 {
		fallback := strings.TrimSpace(conv.Text)
		if fallback == "" {
			fallback = conv.Markdown
		}
		if strings.TrimSpace(fallback) != "" {
			format = "raw"
			if err := emitFallback(e, fallback); err != nil {
				return nil, err
			}
		}
	}
	if e.seq == 0 {
		return nil, &parser.NoTextError{Path: req.FilePath, Format: "docling"}
	}

	pages := 0
	if conv.Document != nil {
		pages = conv.Document.pageCount()
	}
	return e.metadata(format, pages), nil
}

func (p *Parser) maxBlockBytes() int {
	if p.limits.MaxBlockBytes > 0 {
		return p.limits.MaxBlockBytes
	}
	return 1 << 20
}

func emitDocument(ctx context.Context, e *emitter, doc *Document) error {
	idx := doc.index()
	for _, it := range doc.ordered() {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch it.kind {
		case itemText:
			if err := emitText(e, idx, it.text); err != nil {
				return err
			}
		case itemTable:
			if err := emitTable(e, idx, it.table); err != nil {
				return err
			}
		case itemPicture:
			if err := emitPicture(e, idx, it.picture); err != nil {
				return err
			}
		}
	}
	return nil
}

func emitText(e *emitter, idx *docIndex, t *Text) error {
	if t == nil {
		return nil
	}
	if t.SelfRef != "" && idx.captions[normalizeRef(t.SelfRef)] {
		// Captions are attached to their table or picture instead of being
		// emitted as standalone paragraphs.
		return nil
	}
	text := strings.TrimSpace(t.Text)
	if text == "" {
		text = strings.TrimSpace(t.Orig)
	}
	if text == "" {
		return nil
	}
	page := firstPage(t.Prov)
	label := strings.ToLower(strings.TrimSpace(t.Label))

	switch label {
	case "title":
		return e.heading(text, 1, page)
	case "section_header", "section-header":
		return e.heading(text, clampLevel(t.Level), page)
	case "list_item":
		return e.listItem(text, clampLevel(t.Level), page)
	case "code":
		return e.code(text, t.CodeLanguage, page)
	case "formula":
		return e.equation(text, page)
	}

	meta := map[string]any{}
	if label != "" && label != "text" && label != "paragraph" {
		meta["label"] = label
	}
	if t.SelfRef != "" {
		meta["self_ref"] = t.SelfRef
	}
	if len(meta) == 0 {
		meta = nil
	}
	return e.paragraphMeta(text, page, meta)
}

func emitTable(e *emitter, idx *docIndex, t *Table) error {
	if t == nil {
		return nil
	}
	headers, rows := tableRows(t.Data)
	caption := idx.caption(t.Captions)
	page := firstPage(t.Prov)
	meta := map[string]any{"label": "table"}
	if t.SelfRef != "" {
		meta["self_ref"] = t.SelfRef
	}
	if len(headers) == 0 && len(rows) == 0 {
		if caption != "" {
			return e.paragraphMeta(caption, page, meta)
		}
		return nil
	}
	return e.table(headers, rows, caption, meta, page)
}

func emitPicture(e *emitter, idx *docIndex, pic *Picture) error {
	if pic == nil {
		return nil
	}
	caption := idx.caption(pic.Captions)
	page := firstPage(pic.Prov)
	meta := map[string]any{"label": "picture"}
	if pic.SelfRef != "" {
		meta["self_ref"] = pic.SelfRef
	}
	src := ""
	if pic.Image != nil {
		src = pic.Image.URI
		if pic.Image.Mimetype != "" {
			meta["mimetype"] = pic.Image.Mimetype
		}
	}
	if strings.HasPrefix(src, "data:") {
		if e.artifacts != nil {
			mime, data, ok := decodeImageDataURI(src)
			if ok {
				name := fmt.Sprintf("assets/image-%04d.%s", e.seq, imageExt(mime))
				if err := e.artifacts.WriteArtifact(e.ctx, name, data); err != nil {
					return err
				}
				src = name
				meta["mimetype"] = mime
			} else {
				src = ""
			}
		} else {
			meta["embedded_image"] = true
			src = ""
		}
	}
	if caption == "" && src == "" {
		return nil
	}
	return e.image(caption, src, meta, page)
}

func emitFallback(e *emitter, text string) error {
	for _, para := range strings.Split(text, "\n\n") {
		if strings.TrimSpace(para) == "" {
			continue
		}
		if err := e.paragraph(para, 0); err != nil {
			return err
		}
	}
	return nil
}

func clampLevel(level int) int {
	if level < 1 {
		return 1
	}
	if level > 6 {
		return 6
	}
	return level
}

// Compile-time check that Parser implements the engine contract.
var _ parser.Parser = (*Parser)(nil)
