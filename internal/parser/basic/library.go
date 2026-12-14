package basic

import (
	"context"
	"io"
	"strings"

	gd "github.com/unitedrhino/docling"

	"goretrieve/internal/parser"
)

// emitLibrary flattens the library's structured content list back to Basic's
// raw paragraph stream. Text-like formats stay on the streaming paths; office,
// EPUB and PDF files use the library so we do not maintain duplicate OOXML/PDF
// readers.
func (b *Basic) emitLibrary(ctx context.Context, e *emitter, ext string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	options := gd.ParseOptions{OriginURI: e.req.OriginalPath()}
	if ext == "pdf" {
		if b.limits.MaxFileBytes > 0 {
			options.PDFLimits.MaxFileBytes = b.limits.MaxFileBytes
		}
		if b.limits.MaxPages > 0 {
			options.PDFLimits.MaxPages = b.limits.MaxPages
		}
	}
	doc, err := gd.ParseByExtWithOptions(e.req.FilePath, data, options)
	if err != nil {
		if ext == "pdf" && strings.Contains(err.Error(), "content is empty") {
			return &parser.NoTextError{Path: e.req.FilePath, Format: "pdf"}
		}
		return err
	}
	for _, item := range gd.ToContentList(doc, "basic") {
		if err := ctx.Err(); err != nil {
			return err
		}
		text := flattenLibraryItem(item)
		if strings.TrimSpace(text) == "" {
			continue
		}
		if item.PageIdx >= 0 {
			e.page = int(item.PageIdx) + 1
		}
		e.element = "docling"
		if err := e.append(text + "\n"); err != nil {
			return err
		}
		if err := e.flush(); err != nil {
			return err
		}
	}
	return nil
}

func flattenLibraryItem(item gd.Item) string {
	switch item.Type {
	case gd.ItemTypeText:
		return item.Text
	case gd.ItemTypeGeneric:
		return item.Text
	case gd.ItemTypeTable:
		parts := make([]string, 0, 2)
		if caption := strings.TrimSpace(item.TableCaption); caption != "" {
			parts = append(parts, caption)
		}
		if body := strings.TrimSpace(item.TableBody); body != "" {
			parts = append(parts, body)
		}
		return strings.Join(parts, "\n")
	case gd.ItemTypeImage:
		return strings.TrimSpace(item.ImageCaption)
	case gd.ItemTypeEquation:
		if latex := strings.TrimSpace(item.LaTeX); latex != "" {
			return latex
		}
		return item.Text
	}
	return ""
}
