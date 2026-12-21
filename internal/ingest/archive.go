package ingest

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"archive/zip"

	"goretrieve/internal/parser"
)

const (
	maxArchiveEntries = 1000
	maxArchiveBytes   = 1 << 30 // 1 GiB uncompressed total per archive
	maxArchiveDepth   = 3
)

// expandArchiveFiles replaces .zip inputs with their safely extracted entries.
// Entries are placed in workspace, which the caller removes after the run.
func expandArchiveFiles(files []fileEntry, workspace string) ([]fileEntry, []expandError) {
	var out []fileEntry
	var errs []expandError
	for _, f := range files {
		ext, err := parser.ExtensionOf(f.path)
		if err != nil || ext != "zip" {
			out = append(out, f)
			continue
		}
		entries, expErr := expandZipArchive(f, workspace, 1)
		if expErr != nil {
			errs = append(errs, expandError{path: displayPath(f), err: expErr})
			continue
		}
		out = append(out, entries...)
	}
	return out, errs
}

func displayPath(f fileEntry) string {
	if f.display != "" {
		return f.display
	}
	return f.path
}

func expandZipArchive(archive fileEntry, workspace string, depth int) ([]fileEntry, error) {
	zr, err := zip.OpenReader(archive.path)
	if err != nil {
		return nil, fmt.Errorf("open zip: %w", err)
	}
	defer zr.Close()
	if len(zr.File) > maxArchiveEntries {
		return nil, fmt.Errorf("zip has %d entries, limit is %d", len(zr.File), maxArchiveEntries)
	}
	archiveLabel := displayPath(archive)
	absArchive := archive.abs
	if absArchive == "" {
		absArchive, err = filepath.Abs(archive.path)
		if err != nil {
			absArchive = archive.path
		}
	}
	destRoot, err := os.MkdirTemp(workspace, "zip-")
	if err != nil {
		return nil, err
	}
	var entries []fileEntry
	var total int64
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		clean := path.Clean(strings.ReplaceAll(zf.Name, "\\", "/"))
		if clean == "." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") || clean == ".." {
			return nil, fmt.Errorf("unsafe zip entry path %q", zf.Name)
		}
		dest := filepath.Join(destRoot, filepath.FromSlash(clean))
		if !withinDir(dest, destRoot) {
			return nil, fmt.Errorf("unsafe zip entry path %q", zf.Name)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return nil, err
		}
		rc, err := zf.Open()
		if err != nil {
			return nil, fmt.Errorf("open entry %q: %w", zf.Name, err)
		}
		out, err := os.Create(dest)
		if err != nil {
			rc.Close()
			return nil, err
		}
		remaining := maxArchiveBytes - total
		if remaining <= 0 {
			out.Close()
			rc.Close()
			return nil, fmt.Errorf("zip uncompressed size exceeds limit %d bytes", maxArchiveBytes)
		}
		n, copyErr := io.Copy(out, io.LimitReader(rc, remaining+1))
		closeErr := out.Close()
		rc.Close()
		if copyErr != nil {
			return nil, copyErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		total += n
		if total > maxArchiveBytes {
			return nil, fmt.Errorf("zip uncompressed size exceeds limit %d bytes", maxArchiveBytes)
		}
		label := archiveLabel + "!" + clean
		abs := absArchive + "!" + clean
		entry := fileEntry{
			path:         dest,
			abs:          abs,
			sourcePath:   label,
			display:      label,
			archive:      archiveLabel,
			archiveEntry: clean,
		}
		if strings.EqualFold(path.Ext(clean), ".zip") && depth < maxArchiveDepth {
			nested, nerr := expandZipArchive(entry, workspace, depth+1)
			if nerr != nil {
				return nil, fmt.Errorf("nested %s: %w", label, nerr)
			}
			entries = append(entries, nested...)
			continue
		}
		entries = append(entries, entry)
	}
	return entries, nil
}
