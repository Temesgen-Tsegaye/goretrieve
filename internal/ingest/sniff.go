package ingest

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// sniffExtension guesses a file's logical extension from its content. It is
// used to fix extensionless files and misnamed containers (for example an XLSX
// file named .pdf).
func sniffExtension(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := f.Read(head)
	head = head[:n]
	if len(head) == 0 {
		return ""
	}
	switch {
	case bytes.HasPrefix(head, []byte("%PDF-")):
		return "pdf"
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x05\x06")):
		if ext := sniffZipExtension(path); ext != "" {
			return ext
		}
		return "zip"
	case len(head) >= 8 && bytes.Equal(head[:8], []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}):
		return "doc"
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case len(head) >= 3 && head[0] == 0xFF && head[1] == 0xD8 && head[2] == 0xFF:
		return "jpg"
	case bytes.HasPrefix(head, []byte("GIF87a")), bytes.HasPrefix(head, []byte("GIF89a")):
		return "gif"
	case bytes.HasPrefix(head, []byte("BM")):
		return "bmp"
	case bytes.HasPrefix(head, []byte("II*\x00")), bytes.HasPrefix(head, []byte("MM\x00*")):
		return "tiff"
	case len(head) >= 12 && bytes.HasPrefix(head, []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")):
		return "webp"
	}
	if looksLikeText(head) {
		return "txt"
	}
	return ""
}

func sniffZipExtension(path string) string {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "zip"
	}
	defer zr.Close()
	has := func(name string) bool {
		for _, f := range zr.File {
			if f.Name == name {
				return true
			}
		}
		return false
	}
	switch {
	case has("word/document.xml"):
		return "docx"
	case has("xl/workbook.xml"):
		return "xlsx"
	case has("ppt/presentation.xml"):
		return "pptx"
	}
	for _, f := range zr.File {
		if f.Name == "mimetype" {
			rc, err := f.Open()
			if err == nil {
				b, _ := io.ReadAll(io.LimitReader(rc, 128))
				rc.Close()
				mime := strings.TrimSpace(string(b))
				switch {
				case strings.Contains(mime, "epub"):
					return "epub"
				case strings.Contains(mime, "opendocument.text"):
					return "odt"
				case strings.Contains(mime, "opendocument.spreadsheet"):
					return "ods"
				case strings.Contains(mime, "opendocument.presentation"):
					return "odp"
				}
			}
		}
	}
	if has("META-INF/container.xml") {
		return "epub"
	}
	if has("content.xml") {
		return "odt"
	}
	return "zip"
}

func looksLikeText(head []byte) bool {
	if bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	valid := utf8.Valid(head)
	if !valid {
		for i := 1; i <= 3 && i < len(head); i++ {
			if utf8.Valid(head[:len(head)-i]) {
				valid = true
				break
			}
		}
	}
	if !valid {
		return false
	}
	printable, total := 0, 0
	for _, r := range string(head) {
		total++
		if r == '\n' || r == '\r' || r == '\t' || (r >= 0x20 && r != 0x7f) {
			printable++
		}
	}
	return total > 0 && printable*10 >= total*9
}

// isConcreteSniff reports whether a sniffed extension is specific enough to
// override a valid declared extension (for example .pdf -> xlsx).
func isConcreteSniff(ext string) bool {
	if ext == "" || ext == "txt" || ext == "zip" {
		return false
	}
	switch ext {
	case "pdf", "docx", "xlsx", "pptx", "odt", "ods", "odp", "epub",
		"png", "jpg", "jpeg", "tiff", "tif", "webp", "bmp", "gif", "doc":
		return true
	}
	return false
}

// materializeWithExt creates a temporary path with the requested extension so
// existing parsers can keep using filename-based dispatch while provenance
// keeps the original path.
func materializeWithExt(workspace, src, ext string) (string, error) {
	dir, err := os.MkdirTemp(workspace, "sniff-")
	if err != nil {
		return "", err
	}
	base := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	if base == "" {
		base = "document"
	}
	relBase := base
	if rel, relErr := filepath.Rel(workspace, src); relErr == nil && rel != "." &&
		!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
		// Preserve the ZIP entry's directory path when correcting a sniffed
		// extension, instead of flattening it into the sniff workspace root.
		relBase = strings.TrimSuffix(rel, filepath.Ext(rel))
	}
	dst := filepath.Join(dir, relBase+"."+ext)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(src)
	if err != nil {
		abs = src
	}
	if err := os.Symlink(abs, dst); err == nil {
		return dst, nil
	}
	// Fall back to copying when symlinks are unavailable.
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return dst, nil
}
