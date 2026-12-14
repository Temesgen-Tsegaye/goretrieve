package advanced

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"goretrieve/internal/parser"
)

func (a *Advanced) emitZipXML(ctx context.Context, e *emitter, ext string, f *os.File, size int64) error {
	zr, err := zip.NewReader(f, size)
	if err != nil {
		return err
	}
	switch ext {
	case "docx":
		return a.emitDocx(ctx, e, zr)
	case "pptx":
		return a.emitPptx(ctx, e, zr)
	case "xlsx":
		return a.emitXlsx(ctx, e, zr)
	case "odt", "ods", "odp":
		return a.emitODF(ctx, e, zr, ext)
	case "epub":
		return a.emitEpub(ctx, e, zr)
	}
	return &parser.UnsupportedError{Parser: "advanced", Ext: ext}
}

func openZipEntry(zr *zip.Reader, name string) (io.ReadCloser, error) {
	for _, f := range zr.File {
		if f.Name == name {
			return f.Open()
		}
	}
	return nil, fmt.Errorf("zip entry %q not found", name)
}

func findZipEntry(zr *zip.Reader, name string) *zip.File {
	for _, f := range zr.File {
		if f.Name == name {
			return f
		}
	}
	return nil
}

func sortedNumbered(zr *zip.Reader, prefix, suffix string) []*zip.File {
	type entry struct {
		n int
		f *zip.File
	}
	var entries []entry
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, prefix) && strings.HasSuffix(f.Name, suffix) {
			mid := strings.TrimSuffix(strings.TrimPrefix(f.Name, prefix), suffix)
			n, _ := strconv.Atoi(mid)
			entries = append(entries, entry{n, f})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].n < entries[j].n })
	out := make([]*zip.File, len(entries))
	for i := range entries {
		out[i] = entries[i].f
	}
	return out
}

func xmlAttr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func xmlAttrNS(t xml.StartElement, space, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name && (space == "" || a.Name.Space == space) {
			return a.Value
		}
	}
	return ""
}

func headingLevelFromStyle(style string, outline int) int {
	if outline > 0 {
		if outline > 6 {
			return 6
		}
		return outline
	}
	s := strings.ToLower(strings.TrimSpace(style))
	s = strings.TrimSuffix(s, "char")
	switch s {
	case "title":
		return 1
	case "subtitle":
		return 2
	}
	if strings.HasPrefix(s, "heading") {
		n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(s, "heading")))
		if err == nil && n >= 1 {
			if n > 6 {
				n = 6
			}
			return n
		}
	}
	return 0
}
