package basic

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"goretrieve/internal/parser"
)

// isZipXML reports whether the extension is a ZIP container of XML that Basic
// can extract text from using only the standard library.
func isZipXML(ext string) bool {
	switch ext {
	case "docx", "pptx", "xlsx", "odt", "ods", "odp", "epub":
		return true
	}
	return false
}

func (b *Basic) emitZipXML(ctx context.Context, e *emitter, ext string, f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(f, st.Size())
	if err != nil {
		return err
	}
	switch ext {
	case "docx":
		return b.emitDocx(ctx, e, zr)
	case "pptx":
		return b.emitPptx(ctx, e, zr)
	case "xlsx":
		return b.emitXlsx(ctx, e, zr)
	case "odt", "ods", "odp":
		return b.emitODF(ctx, e, zr)
	case "epub":
		return b.emitEpub(ctx, e, zr)
	}
	return &parser.UnsupportedError{Parser: "basic", Ext: ext}
}

// emitTagged streams an XML part and emits one paragraph per paraName element,
// taking text from textName elements only. Used for DOCX (w:p / w:t) and PPTX
// (a:p / a:t).
func (b *Basic) emitTagged(ctx context.Context, e *emitter, r io.Reader, paraName, textName string) error {
	dec := xml.NewDecoder(r)
	inText := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case paraName:
				if err := e.flush(); err != nil {
					return err
				}
			case textName:
				inText = true
			}
		case xml.CharData:
			if inText {
				if err := e.append(string(t)); err != nil {
					return err
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case textName:
				inText = false
			case paraName:
				if err := e.flush(); err != nil {
					return err
				}
			}
		}
	}
	return e.flush()
}

func (b *Basic) emitDocx(ctx context.Context, e *emitter, zr *zip.Reader) error {
	rc, err := openZipEntry(zr, "word/document.xml")
	if err != nil {
		return err
	}
	defer rc.Close()
	e.element = "word/document.xml"
	return b.emitTagged(ctx, e, rc, "p", "t")
}

func (b *Basic) emitPptx(ctx context.Context, e *emitter, zr *zip.Reader) error {
	for _, f := range sortedSlides(zr) {
		rc, err := f.Open()
		if err != nil {
			return err
		}
		e.element = f.Name
		err = b.emitTagged(ctx, e, rc, "p", "t")
		rc.Close()
		if err != nil {
			return err
		}
		if err := e.flush(); err != nil {
			return err
		}
	}
	return nil
}

// emitODF extracts text from content.xml, treating text:p and text:h as
// paragraph boundaries.
func (b *Basic) emitODF(ctx context.Context, e *emitter, zr *zip.Reader) error {
	rc, err := openZipEntry(zr, "content.xml")
	if err != nil {
		return err
	}
	defer rc.Close()
	e.element = "content.xml"

	dec := xml.NewDecoder(rc)
	inP := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "p" || t.Name.Local == "h" {
				if err := e.flush(); err != nil {
					return err
				}
				inP = true
			}
		case xml.CharData:
			if inP {
				if err := e.append(string(t)); err != nil {
					return err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "p" || t.Name.Local == "h" {
				inP = false
				if err := e.flush(); err != nil {
					return err
				}
			}
		}
	}
	return e.flush()
}

func (b *Basic) emitXlsx(ctx context.Context, e *emitter, zr *zip.Reader) error {
	shared, err := readSharedStrings(zr)
	if err != nil {
		return err
	}
	for _, f := range sortedSheets(zr) {
		rc, err := f.Open()
		if err != nil {
			return err
		}
		e.element = f.Name
		err = b.emitSheet(ctx, e, rc, shared)
		rc.Close()
		if err != nil {
			return err
		}
		if err := e.flush(); err != nil {
			return err
		}
	}
	return nil
}

func (b *Basic) emitSheet(ctx context.Context, e *emitter, r io.Reader, shared []string) error {
	dec := xml.NewDecoder(r)
	var cells []string
	var inCell, inV, inInline, inT bool
	var cellType string
	var cellVal, cellText strings.Builder

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				cells = cells[:0]
			case "c":
				inCell = true
				cellType = xmlAttr(t, "t")
				cellVal.Reset()
				cellText.Reset()
			case "v":
				if inCell {
					inV = true
					cellVal.Reset()
				}
			case "is":
				if inCell {
					inInline = true
				}
			case "t":
				if inInline {
					inT = true
					cellText.Reset()
				}
			}
		case xml.CharData:
			if inV {
				cellVal.Write(t)
			}
			if inT {
				cellText.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "row":
				if err := e.append(strings.Join(cells, "\t") + "\n"); err != nil {
					return err
				}
			case "c":
				inCell = false
				cells = append(cells, cellValue(cellType, cellVal.String(), cellText.String(), shared))
			case "v":
				inV = false
			case "is":
				inInline = false
			case "t":
				inT = false
			}
		}
	}
	return nil
}

func cellValue(typ, v, inline string, shared []string) string {
	switch typ {
	case "s":
		idx, err := strconv.Atoi(strings.TrimSpace(v))
		if err == nil && idx >= 0 && idx < len(shared) {
			return shared[idx]
		}
		return ""
	case "inlineStr":
		return inline
	default:
		return v
	}
}

func readSharedStrings(zr *zip.Reader) ([]string, error) {
	for _, f := range zr.File {
		if f.Name == "xl/sharedStrings.xml" {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return parseSharedStrings(rc)
		}
	}
	return nil, nil
}

func parseSharedStrings(r io.Reader) ([]string, error) {
	dec := xml.NewDecoder(r)
	var out []string
	var cur strings.Builder
	inSI, inT := false, false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				cur.Reset()
			case "t":
				if inSI {
					inT = true
				}
			}
		case xml.CharData:
			if inT {
				cur.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "si":
				inSI = false
				out = append(out, cur.String())
			}
		}
	}
	return out, nil
}

func (b *Basic) emitEpub(ctx context.Context, e *emitter, zr *zip.Reader) error {
	opfPath, err := findOPF(zr)
	if err != nil {
		return err
	}
	spine, err := readSpine(zr, opfPath)
	if err != nil {
		return err
	}
	dir := path.Dir(opfPath)
	for _, href := range spine {
		name := path.Clean(path.Join(dir, href))
		rc, err := openZipEntry(zr, name)
		if err != nil {
			continue // skip missing/invalid chapter, keep going
		}
		e.element = name
		err = b.emitHTML(ctx, e, rc)
		rc.Close()
		if err != nil {
			return err
		}
		if err := e.flush(); err != nil {
			return err
		}
	}
	return nil
}

func findOPF(zr *zip.Reader) (string, error) {
	rc, err := openZipEntry(zr, "META-INF/container.xml")
	if err != nil {
		return "", err
	}
	defer rc.Close()
	dec := xml.NewDecoder(rc)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "rootfile" {
			if p := xmlAttr(se, "full-path"); p != "" {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("epub: no rootfile in META-INF/container.xml")
}

func readSpine(zr *zip.Reader, opfPath string) ([]string, error) {
	rc, err := openZipEntry(zr, opfPath)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	dec := xml.NewDecoder(rc)
	manifest := map[string]string{}
	var spine []string
	inManifest, inSpine := false, false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "manifest":
				inManifest = true
			case "spine":
				inSpine = true
			case "item":
				if inManifest {
					if id, href := xmlAttr(t, "id"), xmlAttr(t, "href"); id != "" && href != "" {
						manifest[id] = href
					}
				}
			case "itemref":
				if inSpine {
					if idref := xmlAttr(t, "idref"); idref != "" {
						if href, ok := manifest[idref]; ok {
							spine = append(spine, href)
						}
					}
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "manifest":
				inManifest = false
			case "spine":
				inSpine = false
			}
		}
	}
	return spine, nil
}

func xmlAttr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func openZipEntry(zr *zip.Reader, name string) (io.ReadCloser, error) {
	for _, f := range zr.File {
		if f.Name == name {
			return f.Open()
		}
	}
	return nil, fmt.Errorf("zip entry %q not found", name)
}

func sortedSlides(zr *zip.Reader) []*zip.File {
	return sortedNumbered(zr, "ppt/slides/slide", ".xml")
}

func sortedSheets(zr *zip.Reader) []*zip.File {
	return sortedNumbered(zr, "xl/worksheets/sheet", ".xml")
}

// sortedNumbered returns zip entries matching prefix+N+suffix, sorted by N.
func sortedNumbered(zr *zip.Reader, prefix, suffix string) []*zip.File {
	type se struct {
		n int
		f *zip.File
	}
	var s []se
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, prefix) && strings.HasSuffix(f.Name, suffix) {
			mid := strings.TrimSuffix(strings.TrimPrefix(f.Name, prefix), suffix)
			n, _ := strconv.Atoi(mid)
			s = append(s, se{n, f})
		}
	}
	sort.Slice(s, func(i, j int) bool { return s[i].n < s[j].n })
	out := make([]*zip.File, len(s))
	for i := range s {
		out[i] = s[i].f
	}
	return out
}
