package rag

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ReadIngestEntryOriginal returns the original uploaded bytes for an ingest
// entry (or its replacement file when one exists) and a suggested filename.
// For zip entries the file is read from the preserved original archive.
func (e *Engine) ReadIngestEntryOriginal(ctx context.Context, batchID, entryID, projectID string) ([]byte, string, error) {
	detail, err := e.GetIngestBatch(ctx, batchID, projectID)
	if err != nil {
		return nil, "", err
	}
	var entry *IngestEntry
	for i := range detail.Entries {
		if detail.Entries[i].ID == entryID {
			entry = &detail.Entries[i]
			break
		}
	}
	if entry == nil {
		return nil, "", ErrNotFound
	}
	if strings.TrimSpace(entry.ReplacementPath) != "" {
		data, err := os.ReadFile(entry.ReplacementPath)
		if err != nil {
			return nil, "", err
		}
		return data, filepath.Base(entry.ReplacementPath), nil
	}
	storage := strings.TrimSpace(entry.StoragePath)
	if storage == "" {
		storage = strings.TrimSpace(detail.OriginalPath)
	}
	if storage == "" {
		return nil, "", fmt.Errorf("rag: original file is not available for this entry")
	}
	if strings.Contains(storage, "!") {
		parts := strings.Split(storage, "!")
		data, err := os.ReadFile(parts[0])
		if err != nil {
			return nil, "", err
		}
		for i, part := range parts[1:] {
			data, err = readZipEntryBytes(data, part)
			if err != nil {
				return nil, "", err
			}
			if i == len(parts)-2 {
				return data, path.Base(strings.ReplaceAll(part, "\\", "/")), nil
			}
		}
	}
	data, err := os.ReadFile(storage)
	if err != nil {
		return nil, "", err
	}
	name := entry.Name
	if strings.TrimSpace(name) == "" {
		name = filepath.Base(storage)
	}
	return data, name, nil
}

func readZipEntryBytes(data []byte, name string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	clean := path.Clean(strings.ReplaceAll(name, "\\", "/"))
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		fn := path.Clean(strings.ReplaceAll(f.Name, "\\", "/"))
		if fn != clean {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return io.ReadAll(rc)
	}
	return nil, fmt.Errorf("rag: archive entry %q not found", name)
}
