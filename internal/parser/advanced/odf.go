package advanced

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"io"
	"strconv"
	"strings"
)

type odfState struct {
	e   *emitter
	ext string

	inP     bool
	inH     bool
	inList  bool
	inItem  bool
	listDep int
	level   int
	buf     strings.Builder

	page       int
	titleFrame bool
	titleLevel int

	tableDep  int
	inRow     bool
	inCell    bool
	cellValue string
	cell      strings.Builder
	row       []string
}

func (a *Advanced) emitODF(ctx context.Context, e *emitter, zr *zip.Reader, ext string) error {
	rc, err := openZipEntry(zr, "content.xml")
	if err != nil {
		return err
	}
	defer rc.Close()
	e.element = "content.xml"

	s := &odfState{e: e, ext: ext}
	dec := xml.NewDecoder(rc)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if err := s.start(t); err != nil {
				return err
			}
		case xml.CharData:
			s.inline(string(t))
		case xml.EndElement:
			if err := s.end(t); err != nil {
				return err
			}
		}
	}
	return e.flushTable()
}

func (s *odfState) start(t xml.StartElement) error {
	switch t.Name.Local {
	case "h":
		s.inH = true
		s.level = 1
		if n, err := strconv.Atoi(xmlAttr(t, "outline-level")); err == nil && n >= 1 {
			s.level = n
		}
		s.buf.Reset()
	case "p":
		if !s.inH {
			s.inP = true
			s.buf.Reset()
		}
	case "list":
		if s.tableDep == 0 {
			s.inList = true
			s.listDep++
		}
	case "list-item":
		if s.tableDep == 0 {
			s.inItem = true
			s.buf.Reset()
		}
	case "table":
		if s.tableDep == 0 {
			meta := map[string]any{"format": s.ext}
			if name := xmlAttr(t, "name"); name != "" {
				meta["table"] = name
			}
			s.e.beginTable(nil, meta)
		}
		s.tableDep++
	case "table-row":
		if s.tableDep == 1 {
			s.inRow = true
			s.row = nil
		}
	case "table-cell", "covered-table-cell":
		if s.tableDep == 1 {
			s.inCell = true
			s.cell.Reset()
			s.cellValue = xmlAttr(t, "value")
		}
	case "draw-page":
		s.page++
		s.e.setPage(s.page)
	case "frame":
		if s.ext == "odp" {
			switch strings.ToLower(xmlAttr(t, "class")) {
			case "title":
				s.titleFrame = true
				s.titleLevel = 1
			case "subtitle":
				s.titleFrame = true
				s.titleLevel = 2
			}
		}
	case "s":
		s.inline(" ")
	case "tab":
		s.inline("\t")
	case "line-break":
		s.inline("\n")
	}
	return nil
}

func (s *odfState) end(t xml.EndElement) error {
	switch t.Name.Local {
	case "h":
		text := normalizeSpace(s.buf.String())
		s.buf.Reset()
		s.inH = false
		if s.inCell {
			s.appendCell(text)
		} else if err := s.e.heading(text, s.level); err != nil {
			return err
		}
	case "p":
		text := normalizeSpace(s.buf.String())
		s.buf.Reset()
		s.inP = false
		if s.inCell {
			s.appendCell(text)
			break
		}
		var err error
		switch {
		case s.titleFrame:
			err = s.e.heading(text, s.titleLevel)
		case s.inItem:
			err = s.e.listItem(text, maxInt(s.listDep, 1))
		default:
			err = s.e.paragraph(text)
		}
		if err != nil {
			return err
		}
	case "list-item":
		if s.inItem {
			if text := normalizeSpace(s.buf.String()); text != "" {
				s.buf.Reset()
				if err := s.e.listItem(text, maxInt(s.listDep, 1)); err != nil {
					return err
				}
			}
			s.inItem = false
		}
	case "list":
		if s.inList {
			s.listDep--
			if s.listDep <= 0 {
				s.listDep = 0
				s.inList = false
			}
		}
	case "table-cell", "covered-table-cell":
		if s.tableDep == 1 && s.inCell {
			value := normalizeSpace(s.cell.String())
			if value == "" {
				value = s.cellValue
			}
			s.row = append(s.row, value)
			s.cell.Reset()
			s.inCell = false
		}
	case "table-row":
		if s.tableDep == 1 && s.inRow {
			if len(s.row) > 0 {
				if err := s.e.tableRow(s.row); err != nil {
					return err
				}
			}
			s.row = nil
			s.inRow = false
		}
	case "table":
		if s.tableDep > 0 {
			s.tableDep--
			if s.tableDep == 0 {
				if err := s.e.flushTable(); err != nil {
					return err
				}
			}
		}
	case "frame":
		s.titleFrame = false
	}
	return nil
}

func (s *odfState) inline(text string) {
	switch {
	case s.inCell:
		s.cell.WriteString(text)
	case s.inH, s.inP, s.inItem:
		s.buf.WriteString(text)
	}
}

func (s *odfState) appendCell(text string) {
	if text == "" {
		return
	}
	if s.cell.Len() > 0 {
		s.cell.WriteByte(' ')
	}
	s.cell.WriteString(text)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
