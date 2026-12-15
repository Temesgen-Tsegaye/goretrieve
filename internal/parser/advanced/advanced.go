// Package advanced implements structure-aware extraction on top of the pure-Go
// github.com/unitedrhino/docling document parser. The library emits a
// DoclingDocument/content-list with headings, sections, tables, images and
// equations; this package maps that model to goretrieve content blocks.
//
// ODF text/spreadsheet/presentation files are the exception: no mature pure-Go
// ODF library exists, so those keep the small local reader.
package advanced

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	gd "github.com/unitedrhino/docling"

	"goretrieve/internal/document"
	"goretrieve/internal/parser"
	"goretrieve/internal/parser/basic"
)

// Advanced extracts structured content from markup, tabular and office files.
type Advanced struct {
	limits parser.LimitsConfig
	basic  *basic.Basic
}

// New returns an Advanced parser configured with the given limits.
func New(limits parser.LimitsConfig) *Advanced {
	return &Advanced{limits: limits, basic: basic.New(limits)}
}

// Parse implements parser.Parser.
func (a *Advanced) Parse(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink) (*document.Metadata, error) {
	if sink == nil {
		return nil, errors.New("advanced: nil sink")
	}
	ext, err := parser.ExtensionOf(req.FilePath)
	if err != nil {
		return nil, err
	}

	switch {
	case isODF(ext):
		return a.parseODF(ctx, req, sink, ext)
	case ext == "md" || ext == "markdown" || ext == "mdx":
		return a.parseMarkdown(ctx, req, sink, ext)
	case ext == "html" || ext == "htm" || ext == "xhtml":
		return a.parseHTML(ctx, req, sink, ext)
	case ext == "csv" || ext == "tsv":
		return a.parseCSV(ctx, req, sink, ext)
	case isMailExt(ext):
		return a.parseMail(ctx, req, sink, ext)
	case isLibraryExt(ext):
		return a.parseLibrary(ctx, req, sink, ext)
	case parser.BasicSupports(ext):
		return a.parseRaw(ctx, req, sink)
	default:
		return nil, &parser.UnsupportedError{Parser: "advanced", Ext: ext, Path: req.FilePath}
	}
}

// isLibraryExt reports whether the binary document library has a native parser
// for the extension. Text-based formats stay on the streaming paths.
func isLibraryExt(ext string) bool {
	switch ext {
	case "docx", "pptx", "xlsx", "epub", "pdf", "doc", "xls":
		return true
	}
	return false
}

func isODF(ext string) bool {
	switch ext {
	case "odt", "ods", "odp":
		return true
	}
	return false
}

func (a *Advanced) parseLibrary(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink, ext string) (*document.Metadata, error) {
	data, err := a.readFile(req.FilePath)
	if err != nil {
		return nil, err
	}

	artifacts, _ := sink.(parser.ArtifactSink)
	if a.limits.MaxBlocks > 0 {
		sink = &parser.LimitingSink{Inner: sink, MaxBlocks: a.limits.MaxBlocks}
	}

	doc, err := parseLibraryDocument(ext, req.FilePath, data, a.limits)
	if err != nil {
		if ext == "pdf" && strings.Contains(err.Error(), "content is empty") {
			return nil, &parser.NoTextError{Path: req.FilePath, Format: "pdf"}
		}
		return nil, fmt.Errorf("advanced: %s: %w", req.FilePath, err)
	}
	items := gd.ToContentList(doc, "goretrieve")
	if hidden := invisiblePages(doc); len(hidden) > 0 {
		filtered := items[:0]
		for _, item := range items {
			if hidden[item.PageIdx+1] {
				continue
			}
			filtered = append(filtered, item)
		}
		items = filtered
	}

	e := newLibraryEmitter(ctx, req, sink, a.maxBlockBytes(), artifacts)
	if err := e.writeArtifacts(doc, items); err != nil {
		return nil, err
	}
	if err := e.writeItems(items); err != nil {
		return nil, err
	}
	if e.seq == 0 {
		return nil, &parser.NoTextError{Path: req.FilePath, Format: ext}
	}

	pages := len(doc.Pages)
	if pages < e.pageCount {
		pages = e.pageCount
	}
	return &document.Metadata{
		DocID:       req.DocID,
		Path:        req.OriginalPath(),
		Engine:      "advanced",
		ParseFormat: "structured",
		PageCount:   pages,
		CharCount:   e.charCount,
		Extra: map[string]any{
			"extension":      ext,
			"docling_schema": doc.SchemaName,
		},
	}, nil
}

func parseLibraryDocument(ext, name string, data []byte, limits parser.LimitsConfig) (*gd.DoclingDocument, error) {
	switch ext {
	case "mdx":
		return gd.ParseMarkdown(data)
	case "xhtml":
		return gd.ParseHTML(data)
	case "tsv":
		csvData, err := tsvToCSV(data)
		if err != nil {
			return nil, err
		}
		return gd.ParseCSV(csvData)
	}

	options := gd.ParseOptions{OriginURI: name}
	if ext == "pdf" {
		if limits.MaxFileBytes > 0 {
			options.PDFLimits.MaxFileBytes = limits.MaxFileBytes
		}
		if limits.MaxPages > 0 {
			options.PDFLimits.MaxPages = limits.MaxPages
		}
	}
	return gd.ParseByExtWithOptions(name, data, options)
}

// readFile reads the whole input. The library parser is not streaming, so the
// configured file-size limit is enforced before allocating the buffer.
func (a *Advanced) readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if a.limits.MaxFileBytes > 0 && st.Size() > a.limits.MaxFileBytes {
		return nil, &parser.TooLargeError{Path: path, Size: st.Size(), Limit: a.limits.MaxFileBytes}
	}
	return os.ReadFile(path)
}

// parseODF keeps the small local ODF reader because no mature pure-Go library
// covers ODT/ODS/ODP structured extraction.
func (a *Advanced) parseODF(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink, ext string) (*document.Metadata, error) {
	f, err := os.Open(req.FilePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if a.limits.MaxFileBytes > 0 && st.Size() > a.limits.MaxFileBytes {
		return nil, &parser.TooLargeError{Path: req.FilePath, Size: st.Size(), Limit: a.limits.MaxFileBytes}
	}
	if a.limits.MaxBlocks > 0 {
		sink = &parser.LimitingSink{Inner: sink, MaxBlocks: a.limits.MaxBlocks}
	}

	zr, err := zip.NewReader(f, st.Size())
	if err != nil {
		return nil, err
	}
	e := newEmitter(ctx, req, sink, a.maxBlockBytes())
	err = a.emitODF(ctx, e, zr, ext)
	if err != nil {
		return nil, err
	}
	return e.finish()
}

func (a *Advanced) maxBlockBytes() int {
	if a.limits.MaxBlockBytes > 0 {
		return a.limits.MaxBlockBytes
	}
	return 1 << 20
}

// invisiblePages returns the 1-based pages whose content belongs to an
// invisible layer (for example hidden spreadsheet sheets). Items on those
// pages are skipped from ordinary extraction.
func invisiblePages(doc *gd.DoclingDocument) map[int64]bool {
	pages := map[int64]bool{}
	mark := func(layer gd.ContentLayer, prov []gd.ProvenanceItem) {
		if layer != gd.LayerInvisible {
			return
		}
		for _, p := range prov {
			if p.PageNo > 0 {
				pages[p.PageNo] = true
			}
		}
	}
	for i := range doc.Tables {
		mark(doc.Tables[i].ContentLayer, doc.Tables[i].Prov)
	}
	for i := range doc.Texts {
		mark(doc.Texts[i].ContentLayer, doc.Texts[i].Prov)
	}
	for i := range doc.Pictures {
		mark(doc.Pictures[i].ContentLayer, doc.Pictures[i].Prov)
	}
	return pages
}

// relabelSink rewrites Basic's provenance to the engine the caller selected.
type relabelSink struct {
	inner parser.BlockSink
}

func (s relabelSink) WriteBlock(ctx context.Context, b document.ContentBlock) error {
	if b.Source == nil {
		b.Source = &document.SourceRef{}
	}
	b.Source.Engine = "advanced"
	return s.inner.WriteBlock(ctx, b)
}

// parseRaw delegates formats without a structured library backend to Basic
// while keeping the Advanced engine name in metadata and provenance.
func (a *Advanced) parseRaw(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink) (*document.Metadata, error) {
	meta, err := a.basic.Parse(ctx, req, relabelSink{inner: sink})
	if meta != nil {
		meta.Engine = "advanced"
	}
	return meta, err
}
