package advanced

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"path"
)

func (a *Advanced) emitEpub(ctx context.Context, e *emitter, zr *zip.Reader) error {
	opfPath, err := epubOPF(zr)
	if err != nil {
		return err
	}
	spine, err := epubSpine(zr, opfPath)
	if err != nil {
		return err
	}
	dir := path.Dir(opfPath)
	for _, href := range spine {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := path.Clean(path.Join(dir, href))
		rc, err := openZipEntry(zr, name)
		if err != nil {
			continue
		}
		e.element = name
		err = a.emitHTML(ctx, e, rc)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func epubOPF(zr *zip.Reader) (string, error) {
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

func epubSpine(zr *zip.Reader, opfPath string) ([]string, error) {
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
					id, href := xmlAttr(t, "id"), xmlAttr(t, "href")
					if id != "" && href != "" {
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
