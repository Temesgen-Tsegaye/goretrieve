package basic

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/ledongthuc/pdf"

	"goretrieve/internal/parser"
)

// emitPDF extracts text page-by-page using ledongthuc/pdf. It recovers panics
// (the library raises them on malformed input) and returns ErrNoText when a
// document has no extractable text layer (e.g. a scanned PDF).
func (b *Basic) emitPDF(ctx context.Context, e *emitter, r io.ReaderAt, size int64) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("malformed PDF: %v", rec)
		}
	}()

	reader, err := pdf.NewReader(r, size)
	if err != nil {
		return err
	}

	fonts := make(map[string]*pdf.Font)
	for i := 1; i <= reader.NumPage(); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := reader.Page(i)
		for _, name := range p.Fonts() {
			if _, ok := fonts[name]; !ok {
				f := p.Font(name)
				fonts[name] = &f
			}
		}
		text, err := p.GetPlainText(fonts)
		if err != nil {
			return err
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		e.page = i
		e.element = "pdf"
		if err := e.append(text + "\n"); err != nil {
			return err
		}
		if err := e.flush(); err != nil {
			return err
		}
	}

	if e.charCount == 0 {
		return &parser.NoTextError{Path: e.req.FilePath, Format: "pdf"}
	}
	return nil
}
