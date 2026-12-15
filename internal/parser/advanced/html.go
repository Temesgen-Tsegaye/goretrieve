package advanced

import (
	"context"
	"io"
	"strings"

	"golang.org/x/net/html"

	"goretrieve/internal/document"
)

var htmlSkipped = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true,
	"iframe": true, "svg": true, "canvas": true,
	"nav": true, "footer": true, "aside": true,
}

var htmlVoid = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

func hiddenElement(attrs map[string]string) bool {
	if _, ok := attrs["hidden"]; ok {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(attrs["aria-hidden"]), "true") {
		return true
	}
	style := strings.ToLower(strings.ReplaceAll(attrs["style"], " ", ""))
	return strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden")
}

var htmlBoundaries = map[string]bool{
	"div": true, "section": true, "article": true, "header": true, "footer": true,
	"main": true, "aside": true, "nav": true, "blockquote": true, "figure": true,
	"figcaption": true, "dl": true, "dt": true, "dd": true, "address": true,
}

type htmlParser struct {
	e  *emitter
	z  *html.Tokenizer
	at map[string]string

	skip int

	capture bool
	typ     document.BlockType
	level   int
	buf     strings.Builder
	pre     bool
	lang    string

	listDepth int

	tableDepth int
	rows       [][]string
	row        []string
	rowHeader  bool
	headerRow  bool
	inCell     bool
	cell       strings.Builder
}

func (a *Advanced) emitHTML(ctx context.Context, e *emitter, r io.Reader) error {
	h := &htmlParser{e: e, z: html.NewTokenizer(r), at: map[string]string{}}
	if err := h.run(ctx); err != nil {
		return err
	}
	return h.finish()
}

func (h *htmlParser) run(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		tt := h.z.Next()
		switch tt {
		case html.ErrorToken:
			if h.z.Err() == io.EOF {
				return h.finish()
			}
			return h.z.Err()

		case html.StartTagToken, html.SelfClosingTagToken:
			selfClosing := tt == html.SelfClosingTagToken
			name, _ := h.z.TagName()
			n := strings.ToLower(string(name))
			h.readAttrs()

			if h.skip > 0 {
				if !selfClosing && !htmlVoid[n] {
					h.skip++
				}
				continue
			}
			if htmlSkipped[n] || hiddenElement(h.at) {
				if !selfClosing && !htmlVoid[n] {
					h.skip++
				}
				continue
			}

			switch n {
			case "pre":
				if err := h.flushCapture(); err != nil {
					return err
				}
				h.capture = true
				h.typ = document.TypeCode
				h.buf.Reset()
				h.pre = true
				h.lang = ""
			case "code":
				if h.pre {
					if c := h.at["class"]; c != "" {
						h.lang = languageFromClass(c)
					}
				}
			case "h1", "h2", "h3", "h4", "h5", "h6":
				if err := h.flushCapture(); err != nil {
					return err
				}
				h.start(document.TypeHeading, int(n[1]-'0'))
			case "title":
				if err := h.flushCapture(); err != nil {
					return err
				}
				h.start(document.TypeHeading, 1)
			case "p":
				if h.tableDepth > 0 {
					continue
				}
				if h.capture && h.typ == document.TypeListItem {
					continue
				}
				if err := h.flushCapture(); err != nil {
					return err
				}
				h.start(document.TypeParagraph, 0)
			case "li":
				if h.tableDepth > 0 {
					continue
				}
				if err := h.flushCapture(); err != nil {
					return err
				}
				level := h.listDepth
				if level < 1 {
					level = 1
				}
				h.start(document.TypeListItem, level)
			case "ul", "ol":
				if h.tableDepth > 0 {
					continue
				}
				if err := h.flushCapture(); err != nil {
					return err
				}
				h.listDepth++
			case "table":
				if err := h.flushCapture(); err != nil {
					return err
				}
				if h.tableDepth == 0 {
					h.rows = nil
					h.row = nil
					h.headerRow = false
					h.rowHeader = false
				}
				h.tableDepth++
			case "tr":
				if h.tableDepth == 1 {
					h.commitRow()
					h.rowHeader = false
				}
			case "th", "td":
				if h.tableDepth == 1 {
					h.inCell = true
					h.cell.Reset()
					if n == "th" {
						h.rowHeader = true
					}
				}
			case "img":
				if h.tableDepth > 0 {
					continue
				}
				if err := h.flushCapture(); err != nil {
					return err
				}
				alt := strings.TrimSpace(h.at["alt"])
				src := strings.TrimSpace(h.at["src"])
				meta := map[string]any{}
				if alt != "" {
					meta["alt"] = alt
				}
				if err := h.e.image(alt, src, meta); err != nil {
					return err
				}
			case "br":
				h.lineBreak()
			case "hr":
				if err := h.flushCapture(); err != nil {
					return err
				}
			default:
				if htmlBoundaries[n] && h.capture && h.typ == document.TypeParagraph {
					if err := h.flushCapture(); err != nil {
						return err
					}
				}
			}

		case html.EndTagToken:
			name, _ := h.z.TagName()
			n := strings.ToLower(string(name))

			if h.skip > 0 {
				h.skip--
				continue
			}

			switch n {
			case "pre":
				if h.pre {
					text := h.buf.String()
					h.buf.Reset()
					h.capture = false
					h.typ = ""
					h.pre = false
					if err := h.e.code(text, h.lang); err != nil {
						return err
					}
					h.lang = ""
				}
			case "h1", "h2", "h3", "h4", "h5", "h6", "title":
				if err := h.flushCapture(); err != nil {
					return err
				}
			case "p":
				if h.capture && h.typ == document.TypeParagraph {
					if err := h.flushCapture(); err != nil {
						return err
					}
				}
			case "li":
				if h.capture && h.typ == document.TypeListItem {
					if err := h.flushCapture(); err != nil {
						return err
					}
				}
			case "ul", "ol":
				if h.listDepth > 0 {
					h.listDepth--
				}
			case "th", "td":
				if h.tableDepth == 1 && h.inCell {
					h.row = append(h.row, normalizeSpace(h.cell.String()))
					h.cell.Reset()
					h.inCell = false
				}
			case "tr":
				if h.tableDepth == 1 {
					h.commitRow()
				}
			case "table":
				if h.tableDepth > 0 {
					h.tableDepth--
					if h.tableDepth == 0 {
						if err := h.finishTable(); err != nil {
							return err
						}
					}
				}
			default:
				if htmlBoundaries[n] && h.capture && h.typ == document.TypeParagraph {
					if err := h.flushCapture(); err != nil {
						return err
					}
				}
			}

		case html.TextToken:
			if h.skip > 0 {
				continue
			}
			text := string(h.z.Text())
			switch {
			case h.inCell:
				h.cell.WriteString(text)
			case h.capture:
				h.buf.WriteString(text)
			case h.tableDepth == 0:
				h.start(document.TypeParagraph, 0)
				h.buf.WriteString(text)
			}
		}
	}
}

func (h *htmlParser) readAttrs() {
	clear(h.at)
	for {
		k, v, more := h.z.TagAttr()
		h.at[strings.ToLower(string(k))] = string(v)
		if !more {
			return
		}
	}
}

func (h *htmlParser) start(typ document.BlockType, level int) {
	h.capture = true
	h.typ = typ
	h.level = level
	h.buf.Reset()
}

func (h *htmlParser) flushCapture() error {
	if !h.capture {
		return nil
	}
	typ, level := h.typ, h.level
	text := h.buf.String()
	h.buf.Reset()
	h.capture = false
	h.typ = ""

	switch typ {
	case document.TypeHeading:
		return h.e.heading(normalizeSpace(text), level)
	case document.TypeListItem:
		return h.e.listItem(normalizeSpace(text), level)
	case document.TypeParagraph:
		return h.e.paragraph(normalizeSpace(text))
	case document.TypeCode:
		return h.e.code(text, h.lang)
	}
	return nil
}

func (h *htmlParser) lineBreak() {
	switch {
	case h.pre, h.capture:
		h.buf.WriteByte('\n')
	case h.inCell:
		h.cell.WriteByte('\n')
	}
}

func (h *htmlParser) commitRow() {
	if len(h.row) == 0 {
		return
	}
	if len(h.rows) == 0 && h.rowHeader {
		h.headerRow = true
	}
	h.rows = append(h.rows, h.row)
	h.row = nil
}

func (h *htmlParser) finishTable() error {
	h.commitRow()
	if len(h.rows) == 0 {
		return nil
	}
	var headers []string
	rows := h.rows
	if h.headerRow {
		headers = rows[0]
		rows = rows[1:]
	}
	h.e.beginTable(headers, map[string]any{"format": "html"})
	for _, row := range rows {
		if err := h.e.tableRow(row); err != nil {
			return err
		}
	}
	h.rows = nil
	h.headerRow = false
	return h.e.flushTable()
}

func (h *htmlParser) finish() error {
	if err := h.flushCapture(); err != nil {
		return err
	}
	if h.tableDepth > 0 {
		h.tableDepth = 0
		if err := h.finishTable(); err != nil {
			return err
		}
	}
	return nil
}

func languageFromClass(class string) string {
	for _, f := range strings.Fields(class) {
		for _, prefix := range []string{"language-", "lang-"} {
			if strings.HasPrefix(f, prefix) {
				return strings.TrimPrefix(f, prefix)
			}
		}
	}
	return ""
}
