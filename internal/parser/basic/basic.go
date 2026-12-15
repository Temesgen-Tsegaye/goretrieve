// Package basic implements the lightweight Basic parser: best-effort plain-text
// extraction from any format that has an extractable text layer. It streams
// input, preserves paragraph boundaries where practical, and returns an error
// only when a file yields no readable text (images, scanned PDFs, binary
// legacy Office).
package basic

import (
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"

	"goretrieve/internal/document"
	"goretrieve/internal/ocr"
	"goretrieve/internal/parser"
)

// Basic extracts readable plain text without attempting layout reconstruction.
type Basic struct {
	limits parser.LimitsConfig
	ocr    *ocr.Client
}

// New returns a Basic parser configured with the given limits.
func New(limits parser.LimitsConfig) *Basic {
	return &Basic{limits: limits}
}

// NewWithOCR returns a Basic parser that can OCR images and scanned PDFs when
// the optional OCR client is available.
func NewWithOCR(limits parser.LimitsConfig, client *ocr.Client) *Basic {
	return &Basic{limits: limits, ocr: client}
}

// Parse implements parser.Parser.
func (b *Basic) Parse(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink) (*document.Metadata, error) {
	if sink == nil {
		return nil, errors.New("basic: nil sink")
	}
	ext, err := parser.ExtensionOf(req.FilePath)
	if err != nil {
		return nil, err
	}

	f, err := os.Open(req.FilePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var size int64
	if st, statErr := f.Stat(); statErr == nil {
		size = st.Size()
	}
	if b.limits.MaxFileBytes > 0 && size > b.limits.MaxFileBytes {
		return nil, &parser.TooLargeError{Path: req.FilePath, Size: size, Limit: b.limits.MaxFileBytes}
	}

	if b.limits.MaxBlocks > 0 {
		sink = &parser.LimitingSink{Inner: sink, MaxBlocks: b.limits.MaxBlocks}
	}

	e := newEmitter(ctx, req, sink, b.maxBlockBytes())

	switch {
	case ext == "html" || ext == "htm" || ext == "xhtml":
		e.element = "html"
		err = b.emitHTML(ctx, e, f)
	case ext == "xml":
		e.element = "xml"
		err = b.emitXML(ctx, e, f)
	case isImage(ext):
		err = b.emitImageOCR(ctx, e, req.FilePath)
	case ext == "pdf" || ext == "docx" || ext == "pptx" || ext == "xlsx" || ext == "epub":
		e.element = "docling"
		err = b.emitLibrary(ctx, e, ext, f)
		if err == nil && e.seq == 0 {
			if ext == "pdf" && b.ocrAvailable() {
				err = b.emitPDFOCR(ctx, e, req.FilePath)
			} else if ext == "pdf" {
				err = &parser.NoTextError{Path: req.FilePath, Format: "pdf"}
			} else {
				err = &parser.NoTextError{Path: req.FilePath, Format: ext}
			}
		}
	case isODF(ext):
		err = b.emitZipXML(ctx, e, ext, f)
	case parser.IsPlainText(ext):
		err = b.emitText(ctx, e, f)
	default:
		if parser.BasicSupports(ext) {
			return nil, &parser.NotImplementedError{Parser: "basic", Ext: ext, Path: req.FilePath}
		}
		return nil, &parser.UnsupportedError{Parser: "basic", Ext: ext, Path: req.FilePath}
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

func isImage(ext string) bool {
	switch ext {
	case "png", "jpg", "jpeg", "tiff", "tif", "webp", "bmp", "gif":
		return true
	}
	return false
}

func (b *Basic) ocrAvailable() bool {
	return b.ocr != nil && b.ocr.Available() == nil
}

func (b *Basic) maxBlockBytes() int {
	if b.limits.MaxBlockBytes > 0 {
		return b.limits.MaxBlockBytes
	}
	return 1 << 20
}

// emitText streams text-like files and splits them into paragraphs on blank
// lines. Internal line breaks within a paragraph are preserved.
func (b *Basic) emitText(ctx context.Context, e *emitter, r io.Reader) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, rerr := br.ReadString('\n')
		if strings.TrimSpace(line) == "" {
			if err := e.flush(); err != nil {
				return err
			}
		} else if err := e.append(line); err != nil {
			return err
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			return rerr
		}
	}
	return e.flush()
}

// blockTags are HTML elements that introduce a paragraph boundary.
var blockTags = map[string]bool{
	"p": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"li": true, "tr": true, "th": true, "td": true, "br": true, "hr": true,
	"div": true, "section": true, "article": true, "header": true, "footer": true,
	"ul": true, "ol": true, "table": true, "blockquote": true, "pre": true, "title": true,
}

// skippedTags are HTML elements whose content is not readable text.
var skippedTags = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true, "iframe": true, "svg": true,
	"nav": true, "footer": true, "aside": true,
}

var basicVoidTags = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

// emitHTML strips markup and emits paragraph blocks split on block-level
// elements, skipping script/style/nav/footer and hidden elements.
func (b *Basic) emitHTML(ctx context.Context, e *emitter, r io.Reader) error {
	z := html.NewTokenizer(r)
	skip := 0
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			if z.Err() == io.EOF {
				return e.flush()
			}
			return z.Err()
		case html.StartTagToken, html.SelfClosingTagToken:
			name := strings.ToLower(string(zTagName(z)))
			hidden := basicHTMLAttrs(z)
			selfClosing := tt == html.SelfClosingTagToken
			if skip > 0 {
				if !selfClosing && !basicVoidTags[name] {
					skip++
				}
				continue
			}
			if skippedTags[name] || hidden {
				if !selfClosing && !basicVoidTags[name] {
					skip++
				}
				continue
			}
			if blockTags[name] {
				if err := e.flush(); err != nil {
					return err
				}
			}
		case html.EndTagToken:
			if skip > 0 {
				skip--
				continue
			}
			name := strings.ToLower(string(zTagName(z)))
			if blockTags[name] {
				if err := e.flush(); err != nil {
					return err
				}
			}
		case html.TextToken:
			if skip == 0 {
				if err := e.append(strings.TrimSpace(string(z.Text())) + " "); err != nil {
					return err
				}
			}
		}
	}
}

func basicHTMLAttrs(z *html.Tokenizer) bool {
	hidden := false
	for {
		k, v, more := z.TagAttr()
		key := strings.ToLower(string(k))
		val := strings.ToLower(string(v))
		switch key {
		case "hidden":
			hidden = true
		case "aria-hidden":
			if val == "true" {
				hidden = true
			}
		case "style":
			compact := strings.ReplaceAll(val, " ", "")
			if strings.Contains(compact, "display:none") || strings.Contains(compact, "visibility:hidden") {
				hidden = true
			}
		}
		if !more {
			return hidden
		}
	}
}

func zTagName(z *html.Tokenizer) []byte {
	name, _ := z.TagName()
	return name
}

// emitXML streams element text and emits one paragraph per element boundary.
func (b *Basic) emitXML(ctx context.Context, e *emitter, r io.Reader) error {
	dec := xml.NewDecoder(r)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.CharData:
			if err := e.append(string(t)); err != nil {
				return err
			}
		case xml.StartElement, xml.EndElement:
			if e.hasContent() {
				if err := e.flush(); err != nil {
					return err
				}
			}
		}
	}
	return e.flush()
}

// emitter accumulates text and flushes it as paragraph blocks, splitting
// oversized content at whitespace boundaries.
type emitter struct {
	ctx       context.Context
	req       parser.ParseRequest
	sink      parser.BlockSink
	element   string
	page      int
	pageCount int
	ocrUsed   bool
	maxBlock  int
	builder   strings.Builder
	dirty     bool
	seq       int
	charCount int64
}

func newEmitter(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink, maxBlock int) *emitter {
	return &emitter{ctx: ctx, req: req, sink: sink, maxBlock: maxBlock}
}

func (e *emitter) append(s string) error {
	if s == "" {
		return nil
	}
	e.builder.WriteString(s)
	if strings.TrimSpace(s) != "" {
		e.dirty = true
	}
	if e.builder.Len() >= e.maxBlock {
		return e.flush()
	}
	return nil
}

func (e *emitter) hasContent() bool { return e.dirty }

func (e *emitter) flush() error {
	s := strings.TrimSpace(e.builder.String())
	e.builder.Reset()
	e.dirty = false
	for s != "" {
		cut := len(s)
		if cut > e.maxBlock {
			cut = splitAt(s, e.maxBlock)
		}
		if err := e.emit(s[:cut]); err != nil {
			return err
		}
		s = strings.TrimSpace(s[cut:])
	}
	return nil
}

func (e *emitter) finish() (*document.Metadata, error) {
	if err := e.flush(); err != nil {
		return nil, err
	}
	return e.metadata(), nil
}

func (e *emitter) emit(s string) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	if e.page > e.pageCount {
		e.pageCount = e.page
	}
	e.charCount += int64(utf8.RuneCountInString(s))
	blk := document.ContentBlock{
		ID:      e.req.DocID + "#" + strconv.Itoa(e.seq),
		Type:    document.TypeParagraph,
		Content: s,
		Source: &document.SourceRef{
			Engine:      "basic",
			Path:        e.req.OriginalPath(),
			Page:        e.page,
			Sequence:    e.seq,
			ElementPath: e.element,
		},
	}
	e.seq++
	return e.sink.WriteBlock(e.ctx, blk)
}

func (e *emitter) metadata() *document.Metadata {
	ext, _ := parser.ExtensionOf(e.req.OriginalPath())
	extra := map[string]any{"extension": ext}
	if e.ocrUsed {
		extra["ocr"] = "vision"
	}
	return &document.Metadata{
		DocID:       e.req.DocID,
		Path:        e.req.OriginalPath(),
		Engine:      "basic",
		ParseFormat: "raw",
		PageCount:   e.pageCount,
		CharCount:   e.charCount,
		Extra:       extra,
	}
}

// splitAt returns an index into s (<= n) at a whitespace boundary, or n if none
// exists within the window.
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
