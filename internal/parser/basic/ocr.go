package basic

import (
	"context"
	"strings"

	"goretrieve/internal/parser"
)

// emitImageOCR transcribes an image using the optional OCR client.
func (b *Basic) emitImageOCR(ctx context.Context, e *emitter, path string) error {
	if b.ocr == nil {
		return &parser.UnsupportedError{Parser: "basic", Ext: "image", Path: path}
	}
	if err := b.ocr.Available(); err != nil {
		return &parser.UnavailableError{Parser: "basic", Path: path, Reason: err.Error()}
	}
	text, err := b.ocr.ExtractImage(ctx, path)
	if err != nil {
		return err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return &parser.NoTextError{Path: path, Format: "image"}
	}
	e.element = "ocr:" + b.ocr.Provider()
	e.ocrUsed = true
	if err := e.append(text + "\n"); err != nil {
		return err
	}
	return e.flush()
}

// emitPDFOCR renders pages of a scanned PDF and transcribes them via OCR.
func (b *Basic) emitPDFOCR(ctx context.Context, e *emitter, path string) error {
	pages, err := b.ocr.ExtractPDF(ctx, path)
	if err != nil {
		return err
	}
	e.element = "ocr:" + b.ocr.Provider()
	e.ocrUsed = true
	emitted := false
	for _, p := range pages {
		text := strings.TrimSpace(p.Text)
		if text == "" {
			continue
		}
		e.page = p.Page
		if err := e.append(text + "\n"); err != nil {
			return err
		}
		if err := e.flush(); err != nil {
			return err
		}
		emitted = true
	}
	if !emitted {
		return &parser.NoTextError{Path: path, Format: "pdf"}
	}
	return nil
}
