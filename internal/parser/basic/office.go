package basic

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"

	"goretrieve/internal/parser"
)

// isODF reports whether the extension is an OpenDocument ZIP container.
func isODF(ext string) bool {
	switch ext {
	case "odt", "ods", "odp":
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
	case "odt", "ods", "odp":
		return b.emitODF(ctx, e, zr)
	}
	return &parser.UnsupportedError{Parser: "basic", Ext: ext}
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

func openZipEntry(zr *zip.Reader, name string) (io.ReadCloser, error) {
	for _, f := range zr.File {
		if f.Name == name {
			return f.Open()
		}
	}
	return nil, fmt.Errorf("zip entry %q not found", name)
}
