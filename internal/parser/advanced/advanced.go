// Package advanced implements structure-aware extraction. Unlike Basic, which
// returns plain text, Advanced preserves headings, sections, list nesting,
// tables, code fences and image references when the source format carries
// them. Formats without reliable structure are delegated to Basic and are
// reported as raw output.
package advanced

import (
	"context"
	"errors"
	"os"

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

	if !isStructured(ext) {
		if parser.BasicSupports(ext) {
			return a.parseRaw(ctx, req, sink)
		}
		return nil, &parser.UnsupportedError{Parser: "advanced", Ext: ext, Path: req.FilePath}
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
	if a.limits.MaxFileBytes > 0 && size > a.limits.MaxFileBytes {
		return nil, &parser.TooLargeError{Path: req.FilePath, Size: size, Limit: a.limits.MaxFileBytes}
	}
	if a.limits.MaxBlocks > 0 {
		sink = &parser.LimitingSink{Inner: sink, MaxBlocks: a.limits.MaxBlocks}
	}

	e := newEmitter(ctx, req, sink, a.maxBlockBytes())
	e.element = ext

	switch ext {
	case "md", "mdx":
		err = a.emitMarkdown(ctx, e, f)
	case "html", "htm", "xhtml":
		e.element = "html"
		err = a.emitHTML(ctx, e, f)
	case "csv", "tsv":
		err = a.emitCSV(ctx, e, f, ext)
	case "docx", "pptx", "xlsx", "odt", "ods", "odp", "epub":
		err = a.emitZipXML(ctx, e, ext, f, size)
	default:
		return nil, &parser.NotImplementedError{Parser: "advanced", Ext: ext, Path: req.FilePath}
	}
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

// isStructured reports whether Advanced has a structure-aware extractor for ext.
func isStructured(ext string) bool {
	switch ext {
	case "md", "mdx", "html", "htm", "xhtml", "csv", "tsv",
		"docx", "pptx", "xlsx", "odt", "ods", "odp", "epub":
		return true
	}
	return false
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

// parseRaw delegates formats that have no reliable structure to Basic while
// keeping the Advanced engine name in metadata and provenance.
func (a *Advanced) parseRaw(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink) (*document.Metadata, error) {
	meta, err := a.basic.Parse(ctx, req, relabelSink{inner: sink})
	if meta != nil {
		meta.Engine = "advanced"
	}
	return meta, err
}
