package ingest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"goretrieve/internal/document"
)

// OutputExistsError reports an existing output file and no --overwrite.
type OutputExistsError struct {
	Path string
}

func (e *OutputExistsError) Error() string {
	return fmt.Sprintf("output already exists: %s (use --overwrite)", e.Path)
}

func ensureDir(dir string) error {
	return os.MkdirAll(dir, 0o755)
}

// docWriter streams blocks and sidecars into one staging directory per
// document and commits it atomically as <output>/<relPath>/ where relPath is
// normally the doc id, or the archive-relative path for archive entries:
//
//	<relPath>/content.jsonl                streamed content blocks
//	<relPath>/meta.json                    document metadata
//	<relPath>/parsed/blocks.jsonl          meta line + reconstructable blocks
//	<relPath>/parsed/meta.json             sidecar document metadata
//	<relPath>/parsed/tables.json           table objects, when present
//	<relPath>/parsed/drawings.json         image objects, when present
//	<relPath>/parsed/equations.json        equations, when present
//	<relPath>/parsed/docling.json          raw structured parser document, when emitted
//	<relPath>/parsed/document.md           markdown rendering, when emitted
//	<relPath>/parsed/assets/...            extracted image bytes, when emitted
//
// Everything is written to a hidden staging directory and renamed only after
// parsing succeeds, so failed documents leave no partial files behind.
type docWriter struct {
	ctx       context.Context
	overwrite bool

	docDir     string
	relPath    string
	blockPath  string
	metaPath   string
	sidecarDir string

	stageDir   string
	blockTmp   string
	metaTmp    string
	sidecarTmp string

	blockFile *os.File
	metaFile  *os.File
	buf       *bufio.Writer
	enc       *json.Encoder

	tables    *jsonContainer
	drawings  *jsonContainer
	equations *jsonContainer

	count int
	done  bool
}

func newDocWriter(ctx context.Context, dir, relPath string, overwrite bool) (*docWriter, error) {
	relPath = filepath.Clean(filepath.FromSlash(strings.TrimSpace(relPath)))
	if relPath == "" || relPath == "." || filepath.IsAbs(relPath) || relPath == ".." ||
		strings.HasPrefix(relPath, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("ingest: invalid output path %q", relPath)
	}
	docDir := filepath.Join(dir, relPath)
	if !withinDir(docDir, dir) || docDir == filepath.Clean(dir) {
		return nil, fmt.Errorf("ingest: output path escapes output dir: %q", relPath)
	}
	w := &docWriter{
		ctx:        ctx,
		overwrite:  overwrite,
		relPath:    relPath,
		docDir:     docDir,
		blockPath:  filepath.Join(docDir, "content.jsonl"),
		metaPath:   filepath.Join(docDir, "meta.json"),
		sidecarDir: filepath.Join(docDir, "parsed"),
	}
	if !overwrite {
		if _, err := os.Stat(docDir); err == nil {
			return nil, &OutputExistsError{Path: docDir}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}

	stageDir, err := os.MkdirTemp(dir, ".goretrieve-ingest-*")
	if err != nil {
		return nil, err
	}
	w.stageDir = stageDir
	_ = os.Chmod(stageDir, 0o755)
	w.blockTmp = filepath.Join(stageDir, "content.jsonl")
	w.metaTmp = filepath.Join(stageDir, "meta.json")
	w.sidecarTmp = filepath.Join(stageDir, "parsed")
	if err := os.MkdirAll(w.sidecarTmp, 0o755); err != nil {
		w.abort()
		return nil, err
	}

	bf, err := os.Create(w.blockTmp)
	if err != nil {
		w.abort()
		return nil, err
	}
	w.blockFile = bf
	_ = bf.Chmod(0o644)

	mf, err := os.Create(w.metaTmp)
	if err != nil {
		w.abort()
		return nil, err
	}
	w.metaFile = mf
	_ = mf.Chmod(0o644)

	w.tables = &jsonContainer{path: filepath.Join(w.sidecarTmp, "tables.json"), key: "tables"}
	w.drawings = &jsonContainer{path: filepath.Join(w.sidecarTmp, "drawings.json"), key: "drawings"}
	w.equations = &jsonContainer{path: filepath.Join(w.sidecarTmp, "equations.json"), key: "equations"}

	w.buf = bufio.NewWriterSize(bf, 64*1024)
	w.enc = json.NewEncoder(w.buf)
	return w, nil
}

// WriteBlock implements parser.BlockSink.
func (w *docWriter) WriteBlock(ctx context.Context, b document.ContentBlock) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := w.enc.Encode(b); err != nil {
		return err
	}
	if err := w.addSidecarObject(b); err != nil {
		return err
	}
	w.count++
	return nil
}

// WriteArtifact implements parser.ArtifactSink.
func (w *docWriter) WriteArtifact(ctx context.Context, name string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	clean := path.Clean(strings.TrimSpace(name))
	if clean == "" || clean == "." || path.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return fmt.Errorf("ingest: invalid artifact name %q", name)
	}
	full := filepath.Join(w.sidecarTmp, filepath.FromSlash(clean))
	if !withinDir(full, w.sidecarTmp) {
		return fmt.Errorf("ingest: artifact path escapes sidecar directory: %q", name)
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, data, 0o644)
}

func (w *docWriter) addSidecarObject(b document.ContentBlock) error {
	page := 0
	if b.Source != nil {
		page = b.Source.Page
	}
	switch b.Type {
	case document.TypeTable:
		if b.Table == nil {
			return nil
		}
		rows := make([][]string, 0, len(b.Table.Rows)+1)
		if len(b.Table.Headers) > 0 {
			rows = append(rows, b.Table.Headers)
		}
		rows = append(rows, b.Table.Rows...)
		if len(rows) == 0 {
			return nil
		}
		content, err := json.Marshal(rows)
		if err != nil {
			return err
		}
		value := map[string]any{
			"id":        b.ID,
			"blockid":   b.ID,
			"format":    "json",
			"content":   string(content),
			"dimension": []int{len(rows), maxColumns(rows)},
			"caption":   b.Content,
			"page":      page,
		}
		if len(b.Table.Headers) > 0 {
			value["table_header"] = b.Table.Headers
		}
		if len(b.Section) > 0 {
			value["section"] = b.Section
		}
		return w.tables.add(b.ID, value)
	case document.TypeImage:
		src, _ := b.Meta["src"].(string)
		value := map[string]any{
			"id":      b.ID,
			"blockid": b.ID,
			"path":    src,
			"src":     src,
			"caption": b.Content,
			"page":    page,
		}
		if len(b.Section) > 0 {
			value["section"] = b.Section
		}
		return w.drawings.add(b.ID, value)
	case document.TypeEquation:
		value := map[string]any{
			"id":      b.ID,
			"blockid": b.ID,
			"format":  "latex",
			"content": b.Content,
			"page":    page,
		}
		if len(b.Section) > 0 {
			value["section"] = b.Section
		}
		return w.equations.add(b.ID, value)
	}
	return nil
}

func (w *docWriter) commit(meta *document.Metadata) error {
	if w.done {
		return nil
	}
	if err := w.buf.Flush(); err != nil {
		return err
	}
	if err := w.blockFile.Close(); err != nil {
		return err
	}
	w.blockFile = nil

	menc := json.NewEncoder(w.metaFile)
	menc.SetIndent("", "  ")
	if err := menc.Encode(meta); err != nil {
		return err
	}
	if err := w.metaFile.Close(); err != nil {
		return err
	}
	w.metaFile = nil

	for _, c := range []*jsonContainer{w.tables, w.drawings, w.equations} {
		if err := c.close(); err != nil {
			return err
		}
	}
	if err := w.writeSidecarMeta(meta); err != nil {
		return err
	}
	if err := w.writeSidecarBlocks(meta); err != nil {
		return err
	}

	if w.overwrite {
		_ = os.RemoveAll(w.docDir)
	}
	if err := os.MkdirAll(filepath.Dir(w.docDir), 0o755); err != nil {
		return err
	}
	if err := os.Rename(w.stageDir, w.docDir); err != nil {
		return err
	}
	w.stageDir = ""
	w.done = true
	return nil
}

// writeSidecarBlocks writes a meta line followed by one sidecar block per
// content block. Tables are rewritten to markdown so concatenating content
// reconstructs the visible document text.
func (w *docWriter) writeSidecarBlocks(meta *document.Metadata) error {
	in, err := os.Open(w.blockTmp)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(filepath.Join(w.sidecarTmp, "blocks.jsonl"))
	if err != nil {
		return err
	}
	defer out.Close()
	bw := bufio.NewWriterSize(out, 64*1024)
	enc := json.NewEncoder(bw)

	if err := enc.Encode(sidecarMetaFrom(meta, w.count)); err != nil {
		return err
	}

	dec := json.NewDecoder(in)
	for {
		var blk document.ContentBlock
		if err := dec.Decode(&blk); err != nil {
			if err == io.EOF {
				break
			}
			return err
		}
		if err := enc.Encode(sidecarBlockFrom(blk)); err != nil {
			return err
		}
	}
	return bw.Flush()
}

func (w *docWriter) writeSidecarMeta(meta *document.Metadata) error {
	f, err := os.Create(filepath.Join(w.sidecarTmp, "meta.json"))
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(meta)
}

func (w *docWriter) abort() {
	if w.done {
		return
	}
	if w.blockFile != nil {
		w.blockFile.Close()
		w.blockFile = nil
	}
	if w.metaFile != nil {
		w.metaFile.Close()
		w.metaFile = nil
	}
	for _, c := range []*jsonContainer{w.tables, w.drawings, w.equations} {
		if c != nil {
			c.abort()
		}
	}
	if w.stageDir != "" {
		os.RemoveAll(w.stageDir)
		w.stageDir = ""
	}
}

type jsonContainer struct {
	path  string
	key   string
	file  *os.File
	first bool
}

func (c *jsonContainer) add(id string, value any) error {
	if c.file == nil {
		f, err := os.Create(c.path)
		if err != nil {
			return err
		}
		c.file = f
		c.first = true
		if _, err := io.WriteString(f, `{"version":"1.0","`+c.key+`":{`); err != nil {
			return err
		}
	}
	if !c.first {
		if _, err := io.WriteString(c.file, ","); err != nil {
			return err
		}
	}
	c.first = false
	idJSON, err := json.Marshal(id)
	if err != nil {
		return err
	}
	valueJSON, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if _, err := c.file.Write(idJSON); err != nil {
		return err
	}
	if _, err := io.WriteString(c.file, ":"); err != nil {
		return err
	}
	_, err = c.file.Write(valueJSON)
	return err
}

func (c *jsonContainer) close() error {
	if c.file == nil {
		return nil
	}
	if _, err := io.WriteString(c.file, "}}"); err != nil {
		return err
	}
	err := c.file.Close()
	c.file = nil
	return err
}

func (c *jsonContainer) abort() {
	if c.file != nil {
		c.file.Close()
		c.file = nil
	}
	os.Remove(c.path)
}

type sidecarMeta struct {
	Type           string         `json:"type"`
	Format         string         `json:"format"`
	Version        string         `json:"version"`
	DocumentName   string         `json:"document_name"`
	DocumentFormat string         `json:"document_format"`
	Blocks         int            `json:"blocks"`
	DocID          string         `json:"doc_id"`
	ParseEngine    string         `json:"parse_engine"`
	ParseFormat    string         `json:"parse_format"`
	PageCount      int            `json:"page_count,omitempty"`
	CharCount      int64          `json:"char_count,omitempty"`
	Path           string         `json:"path"`
	Extra          map[string]any `json:"extra,omitempty"`
}

func sidecarMetaFrom(meta *document.Metadata, blocks int) sidecarMeta {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(meta.Path)), ".")
	return sidecarMeta{
		Type:           "meta",
		Format:         "goretrieve",
		Version:        "1.0",
		DocumentName:   filepath.Base(meta.Path),
		DocumentFormat: ext,
		Blocks:         blocks,
		DocID:          meta.DocID,
		ParseEngine:    meta.Engine,
		ParseFormat:    meta.ParseFormat,
		PageCount:      meta.PageCount,
		CharCount:      meta.CharCount,
		Path:           meta.Path,
		Extra:          meta.Extra,
	}
}

type sidecarBlock struct {
	Type           string              `json:"type"`
	BlockID        string              `json:"blockid"`
	Format         string              `json:"format"`
	Content        string              `json:"content"`
	Heading        string              `json:"heading,omitempty"`
	ParentHeadings []string            `json:"parent_headings,omitempty"`
	Level          int                 `json:"level,omitempty"`
	SessionType    string              `json:"session_type,omitempty"`
	Page           int                 `json:"page,omitempty"`
	BBox           *document.BBox      `json:"bbox,omitempty"`
	Source         *document.SourceRef `json:"source,omitempty"`
	Meta           map[string]any      `json:"meta,omitempty"`
}

func sidecarBlockFrom(b document.ContentBlock) sidecarBlock {
	format := "plain_text"
	switch b.Type {
	case document.TypeTable:
		format = "table"
	case document.TypeImage:
		format = "image"
	case document.TypeEquation:
		format = "equation"
	case document.TypeCode:
		format = "code"
	}

	heading := ""
	var parents []string
	if b.Type == document.TypeHeading {
		heading = b.Content
		parents = b.Section
		if len(parents) > 0 && parents[len(parents)-1] == heading {
			parents = parents[:len(parents)-1]
		}
	} else if len(b.Section) > 0 {
		heading = b.Section[len(b.Section)-1]
		parents = b.Section[:len(b.Section)-1]
	}

	page := 0
	if b.Source != nil {
		page = b.Source.Page
	}
	session := b.SessionType
	if session == "" {
		session = "body"
	}
	return sidecarBlock{
		Type:           "content",
		BlockID:        b.ID,
		Format:         format,
		Content:        sidecarContent(b),
		Heading:        heading,
		ParentHeadings: cloneStrings(parents),
		Level:          b.Level,
		SessionType:    session,
		Page:           page,
		BBox:           b.BBox,
		Source:         b.Source,
		Meta:           b.Meta,
	}
}

func sidecarContent(b document.ContentBlock) string {
	switch b.Type {
	case document.TypeTable:
		if b.Table != nil {
			return renderTableMarkdown(b.Table)
		}
	case document.TypeImage:
		if strings.TrimSpace(b.Content) != "" {
			return b.Content
		}
		if b.Meta != nil {
			if src, _ := b.Meta["src"].(string); src != "" {
				return `<drawing src="` + src + `" />`
			}
		}
	}
	return b.Content
}

func renderTableMarkdown(tbl *document.TableData) string {
	if tbl == nil {
		return ""
	}
	cols := maxColumns(tbl.Rows)
	if len(tbl.Headers) > cols {
		cols = len(tbl.Headers)
	}
	if cols == 0 {
		return ""
	}
	headers := tbl.Headers
	if len(headers) == 0 {
		headers = make([]string, cols)
	}
	var b strings.Builder
	writeRow := func(row []string) {
		b.WriteString("|")
		for i := 0; i < cols; i++ {
			cell := ""
			if i < len(row) {
				cell = row[i]
			}
			cell = strings.ReplaceAll(cell, "|", `\|`)
			cell = strings.ReplaceAll(cell, "\n", "<br>")
			b.WriteString(" ")
			b.WriteString(cell)
			b.WriteString(" |")
		}
		b.WriteString("\n")
	}
	writeRow(headers)
	b.WriteString("|")
	for i := 0; i < cols; i++ {
		b.WriteString(" --- |")
	}
	b.WriteString("\n")
	for _, row := range tbl.Rows {
		writeRow(row)
	}
	return strings.TrimRight(b.String(), "\n")
}

func maxColumns(rows [][]string) int {
	n := 0
	for _, row := range rows {
		if len(row) > n {
			n = len(row)
		}
	}
	return n
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	return append([]string(nil), in...)
}

var _ interface {
	WriteArtifact(context.Context, string, []byte) error
} = (*docWriter)(nil)
