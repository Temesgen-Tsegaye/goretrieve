// Package document defines the common content-block representation shared by
// all parser engines. The parsing layer produces these blocks; downstream
// stages (chunking, embedding, storage) consume them.
package document

// BlockType classifies a single extracted content block.
type BlockType string

const (
	// TypeMetadata marks a document-level metadata record.
	TypeMetadata BlockType = "metadata"
	// TypeHeading is a section heading.
	TypeHeading BlockType = "heading"
	// TypeParagraph is a plain paragraph of text.
	TypeParagraph BlockType = "paragraph"
	// TypeListItem is an individual list item.
	TypeListItem BlockType = "list_item"
	// TypeTable is a structured table.
	TypeTable BlockType = "table"
	// TypeImage is a reference to an image (bytes are never held here).
	TypeImage BlockType = "image"
	// TypeCode is a code block.
	TypeCode BlockType = "code"
	// TypeEquation is a LaTeX equation.
	TypeEquation BlockType = "equation"
)

// BBox is a normalized page-space bounding box.
type BBox struct {
	Left   float64 `json:"left"`
	Top    float64 `json:"top"`
	Right  float64 `json:"right"`
	Bottom float64 `json:"bottom"`
}

// SourceRef records where a block came from and its position in the source.
type SourceRef struct {
	Engine      string `json:"engine"`
	Path        string `json:"path,omitempty"`
	Page        int    `json:"page,omitempty"` // 1-based; 0 means unknown
	Sequence    int    `json:"sequence,omitempty"`
	ElementPath string `json:"element_path,omitempty"` // e.g. "word/document.xml"
}

// TableData is the structured payload of a table block.
type TableData struct {
	Headers []string   `json:"headers,omitempty"`
	Rows    [][]string `json:"rows"`
}

// ContentBlock is a single unit of extracted content. Optional fields are only
// set when an engine can populate them reliably; Basic never fabricates
// structure it cannot extract.
type ContentBlock struct {
	ID          string         `json:"id"`
	Type        BlockType      `json:"type"`
	Content     string         `json:"content"`
	Level       int            `json:"level,omitempty"`        // heading level or list nesting
	Section     []string       `json:"section,omitempty"`      // heading breadcrumb
	SessionType string         `json:"session_type,omitempty"` // body, preface, TOC, references, appendix
	Language    string         `json:"language,omitempty"`     // for code blocks
	Table       *TableData     `json:"table,omitempty"`        // set when Type == TypeTable
	BBox        *BBox          `json:"bbox,omitempty"`         // page-space position, when known
	Source      *SourceRef     `json:"source,omitempty"`
	Meta        map[string]any `json:"meta,omitempty"` // engine-specific extras
}

// Metadata describes the document as a whole. It is returned once by a
// Parser.Parse call, while content is streamed to the sink.
type Metadata struct {
	DocID       string         `json:"doc_id"`
	Path        string         `json:"path"`
	Engine      string         `json:"engine"`
	ParseFormat string         `json:"parse_format"` // "raw" or "structured"
	PageCount   int            `json:"page_count,omitempty"`
	CharCount   int64          `json:"char_count,omitempty"`
	Extra       map[string]any `json:"extra,omitempty"`
}
