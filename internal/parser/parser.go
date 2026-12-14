// Package parser defines the parser interface, the engine registry and the
// extension-to-engine routing rules shared by all engines.
//
// The parsing layer is intentionally isolated from chunking, embedding, vector
// storage and knowledge-graph extraction.
package parser

import (
	"context"

	"goretrieve/internal/document"
)

// BlockSink receives blocks as they are extracted. Implementations stream to
// disk, a database, or (in tests) a slice. Returning a non-nil error stops
// parsing early; the parser aborts and returns that error.
type BlockSink interface {
	WriteBlock(ctx context.Context, block document.ContentBlock) error
}

// ArtifactSink is implemented by sinks that can also persist parser-native
// artifacts such as Docling JSON, markdown renderings or extracted image
// assets. Names are slash-separated paths relative to the document's sidecar
// directory; implementations must reject paths that escape it.
type ArtifactSink interface {
	WriteArtifact(ctx context.Context, name string, data []byte) error
}

// EmitFunc adapts a function to the BlockSink interface.
type EmitFunc func(context.Context, document.ContentBlock) error

// WriteBlock implements BlockSink.
func (f EmitFunc) WriteBlock(ctx context.Context, b document.ContentBlock) error {
	return f(ctx, b)
}

// CollectSink gathers blocks into an in-memory slice. Intended for tests and
// small files; production ingestion should use a streaming sink.
type CollectSink struct {
	Blocks []document.ContentBlock
}

// WriteBlock implements BlockSink.
func (s *CollectSink) WriteBlock(_ context.Context, b document.ContentBlock) error {
	s.Blocks = append(s.Blocks, b)
	return nil
}

// ParseRequest describes a single document to parse.
type ParseRequest struct {
	FilePath string
	// SourcePath is the original path when FilePath points to a converted or
	// temporary copy. Provenance and metadata use SourcePath when set.
	SourcePath string
	DocID      string
	Options    map[string]any // engine-specific overrides (OCR, page range, ...)
}

// OriginalPath returns the path used for provenance and metadata.
func (r ParseRequest) OriginalPath() string {
	if r.SourcePath != "" {
		return r.SourcePath
	}
	return r.FilePath
}

// Parser extracts content from a document. It writes content blocks to sink as
// it goes and returns document-level metadata once extraction completes.
//
// Implementations must:
//   - stream input rather than buffering whole files where possible,
//   - respect ctx cancellation between blocks,
//   - propagate a non-nil sink error immediately.
type Parser interface {
	Parse(ctx context.Context, req ParseRequest, sink BlockSink) (*document.Metadata, error)
}
