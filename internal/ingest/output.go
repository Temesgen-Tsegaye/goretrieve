package ingest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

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

// docWriter streams blocks into a temporary JSONL file and metadata into a
// temporary JSON file. Both are renamed into place only after parsing
// succeeds, so failed runs do not leave partial outputs.
type docWriter struct {
	ctx context.Context

	blockPath string
	metaPath  string
	blockTmp  string
	metaTmp   string

	blockFile *os.File
	metaFile  *os.File
	buf       *bufio.Writer
	enc       *json.Encoder

	count      int
	blockMoved bool
	done       bool
}

func newDocWriter(ctx context.Context, dir, docID string, overwrite bool) (*docWriter, error) {
	w := &docWriter{
		ctx:       ctx,
		blockPath: filepath.Join(dir, docID+".jsonl"),
		metaPath:  filepath.Join(dir, docID+".meta.json"),
	}
	if !overwrite {
		for _, p := range []string{w.blockPath, w.metaPath} {
			if _, err := os.Stat(p); err == nil {
				return nil, &OutputExistsError{Path: p}
			} else if !os.IsNotExist(err) {
				return nil, err
			}
		}
	}

	bf, err := os.CreateTemp(dir, "."+docID+".*.jsonl.tmp")
	if err != nil {
		return nil, err
	}
	w.blockTmp = bf.Name()
	w.blockFile = bf
	_ = bf.Chmod(0o644)

	mf, err := os.CreateTemp(dir, "."+docID+".*.meta.json.tmp")
	if err != nil {
		w.abort()
		return nil, err
	}
	w.metaTmp = mf.Name()
	w.metaFile = mf
	_ = mf.Chmod(0o644)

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
	w.count++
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

	if err := moveFile(w.blockTmp, w.blockPath); err != nil {
		return err
	}
	w.blockMoved = true
	if err := moveFile(w.metaTmp, w.metaPath); err != nil {
		return err
	}
	w.done = true
	return nil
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
	if w.blockTmp != "" {
		os.Remove(w.blockTmp)
	}
	if w.metaTmp != "" {
		os.Remove(w.metaTmp)
	}
	if w.blockMoved {
		os.Remove(w.blockPath)
	}
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Windows cannot rename over an existing file.
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Rename(src, dst)
}
