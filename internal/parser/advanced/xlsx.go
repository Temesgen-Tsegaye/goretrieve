package advanced

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"io"
	"path"
	"strconv"
	"strings"
)

type sheetRef struct {
	name string
	path string
}

func (a *Advanced) emitXlsx(ctx context.Context, e *emitter, zr *zip.Reader) error {
	shared, err := readSharedStrings(zr)
	if err != nil {
		return err
	}
	for _, sheet := range workbookSheets(zr) {
		if err := ctx.Err(); err != nil {
			return err
		}
		f := findZipEntry(zr, sheet.path)
		if f == nil {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		e.element = sheet.path
		meta := map[string]any{"format": "xlsx"}
		if sheet.name != "" {
			meta["sheet"] = sheet.name
		}
		e.beginTable(nil, meta)
		err = emitSheetRows(ctx, e, rc, shared)
		rc.Close()
		if err != nil {
			return err
		}
		if err := e.flushTable(); err != nil {
			return err
		}
	}
	return nil
}

func emitSheetRows(ctx context.Context, e *emitter, r io.Reader, shared []string) error {
	dec := xml.NewDecoder(r)
	var cells []string
	var cellVal, cellText strings.Builder
	inRow, inCell, inV, inInline, inT := false, false, false, false, false
	cellType := ""
	cellColumn := -1

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				inRow = true
				cells = cells[:0]
			case "c":
				if inRow {
					inCell = true
					cellType = xmlAttr(t, "t")
					cellColumn = cellCol(xmlAttr(t, "r"))
					cellVal.Reset()
					cellText.Reset()
				}
			case "v":
				if inCell {
					inV = true
				}
			case "is":
				if inCell {
					inInline = true
				}
			case "t":
				if inInline {
					inT = true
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
				if inRow && len(cells) > 0 {
					if err := e.tableRow(cells); err != nil {
						return err
					}
				}
				inRow = false
			case "v":
				inV = false
			case "is":
				inInline = false
			case "t":
				inT = false
			case "c":
				if inCell {
					value := cellValue(cellType, cellVal.String(), cellText.String(), shared)
					cells = putCell(cells, cellColumn, value)
					inCell = false
					cellColumn = -1
				}
			}
		}
	}
}

func putCell(cells []string, col int, value string) []string {
	if col < 0 {
		return append(cells, value)
	}
	for len(cells) < col {
		cells = append(cells, "")
	}
	if len(cells) == col {
		return append(cells, value)
	}
	cells[col] = value
	return cells
}

// cellCol extracts the column index from an A1-style cell reference.
func cellCol(ref string) int {
	if ref == "" {
		return -1
	}
	n, seen := 0, false
	for i := 0; i < len(ref); i++ {
		ch := ref[i]
		switch {
		case ch >= 'A' && ch <= 'Z':
			n = n*26 + int(ch-'A'+1)
			seen = true
		case ch >= 'a' && ch <= 'z':
			n = n*26 + int(ch-'a'+1)
			seen = true
		default:
			if seen {
				return n - 1
			}
			return -1
		}
	}
	if !seen {
		return -1
	}
	return n - 1
}

func cellValue(typ, raw, inline string, shared []string) string {
	switch typ {
	case "s":
		idx, err := strconv.Atoi(strings.TrimSpace(raw))
		if err == nil && idx >= 0 && idx < len(shared) {
			return shared[idx]
		}
		return ""
	case "inlineStr":
		return inline
	default:
		return raw
	}
}

func readSharedStrings(zr *zip.Reader) ([]string, error) {
	f := findZipEntry(zr, "xl/sharedStrings.xml")
	if f == nil {
		return nil, nil
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return parseSharedStrings(rc)
}

func parseSharedStrings(r io.Reader) ([]string, error) {
	dec := xml.NewDecoder(r)
	var out []string
	var cur strings.Builder
	inSI, inT := false, false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return out, nil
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
}

// workbookSheets returns sheets in workbook order with their zip paths. It
// falls back to numeric sheet order when the workbook metadata is unavailable.
func workbookSheets(zr *zip.Reader) []sheetRef {
	type named struct {
		name string
		rid  string
	}
	var names []named
	if f := findZipEntry(zr, "xl/workbook.xml"); f != nil {
		if rc, err := f.Open(); err == nil {
			dec := xml.NewDecoder(rc)
			for {
				tok, err := dec.Token()
				if err != nil {
					break
				}
				if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "sheet" {
					names = append(names, named{
						name: xmlAttr(se, "name"),
						rid:  xmlAttr(se, "id"),
					})
				}
			}
			rc.Close()
		}
	}

	rels := workbookRels(zr)
	if len(names) > 0 && len(rels) > 0 {
		out := make([]sheetRef, 0, len(names))
		for _, n := range names {
			if p := rels[n.rid]; p != "" {
				out = append(out, sheetRef{name: n.name, path: p})
			}
		}
		if len(out) == len(names) {
			return out
		}
	}

	files := sortedNumbered(zr, "xl/worksheets/sheet", ".xml")
	out := make([]sheetRef, len(files))
	for i, f := range files {
		name := ""
		if i < len(names) {
			name = names[i].name
		}
		out[i] = sheetRef{name: name, path: f.Name}
	}
	return out
}

func workbookRels(zr *zip.Reader) map[string]string {
	f := findZipEntry(zr, "xl/_rels/workbook.xml.rels")
	if f == nil {
		return nil
	}
	rc, err := f.Open()
	if err != nil {
		return nil
	}
	defer rc.Close()
	rels := map[string]string{}
	dec := xml.NewDecoder(rc)
	for {
		tok, err := dec.Token()
		if err != nil {
			return rels
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "Relationship" {
			continue
		}
		id, target := xmlAttr(se, "Id"), xmlAttr(se, "Target")
		if id == "" || target == "" {
			continue
		}
		target = strings.TrimPrefix(target, "/")
		if !strings.HasPrefix(target, "xl/") {
			target = path.Join("xl", target)
		}
		rels[id] = target
	}
}
