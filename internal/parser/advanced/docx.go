package advanced

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"io"
	"strconv"
	"strings"
)

type docxState struct {
	e *emitter

	inPara    bool
	para      strings.Builder
	pStyle    string
	outline   int
	hasNum    bool
	numLevel  int
	inPPr     bool
	inText    bool
	tableDep  int
	tableRows int
	inCell    bool
	cell      strings.Builder
	row       []string
	rowHeader bool
}

func (a *Advanced) emitDocx(ctx context.Context, e *emitter, zr *zip.Reader) error {
	rc, err := openZipEntry(zr, "word/document.xml")
	if err != nil {
		return err
	}
	defer rc.Close()
	e.element = "word/document.xml"

	s := &docxState{e: e}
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
			if s.inText {
				if s.inCell && s.tableDep == 1 {
					s.cell.Write(t)
				} else {
					s.para.Write(t)
				}
			}
		case xml.EndElement:
			if err := s.end(t); err != nil {
				return err
			}
		}
	}
	return e.flushTable()
}

func (s *docxState) start(t xml.StartElement) error {
	switch t.Name.Local {
	case "tbl":
		s.tableDep++
	case "tr":
		if s.tableDep == 1 {
			s.row = nil
			s.rowHeader = false
		}
	case "tc":
		if s.tableDep == 1 {
			s.inCell = true
			s.cell.Reset()
		}
	case "tblHeader":
		if s.tableDep == 1 {
			s.rowHeader = true
		}
	case "p":
		s.resetPara()
	case "pPr":
		s.inPPr = true
	case "pStyle":
		if s.inPPr {
			s.pStyle = xmlAttr(t, "val")
		}
	case "outlineLvl":
		if s.inPPr {
			if n, err := strconv.Atoi(xmlAttr(t, "val")); err == nil && n >= 0 {
				s.outline = n + 1
			}
		}
	case "numPr":
		if s.inPPr {
			s.hasNum = true
		}
	case "ilvl":
		if s.inPPr {
			if n, err := strconv.Atoi(xmlAttr(t, "val")); err == nil && n >= 0 {
				s.numLevel = n + 1
			}
		}
	case "t":
		s.inText = true
	case "tab":
		s.writeInline("\t")
	case "br", "cr":
		s.writeInline("\n")
	}
	return nil
}

func (s *docxState) end(t xml.EndElement) error {
	switch t.Name.Local {
	case "t":
		s.inText = false
	case "p":
		if err := s.endPara(); err != nil {
			return err
		}
	case "tc":
		if s.tableDep == 1 {
			s.row = append(s.row, normalizeSpace(s.cell.String()))
			s.cell.Reset()
			s.inCell = false
		}
	case "tr":
		if s.tableDep == 1 {
			if err := s.endRow(); err != nil {
				return err
			}
		}
	case "tbl":
		if s.tableDep > 0 {
			s.tableDep--
		}
		if s.tableDep == 0 {
			if err := s.e.flushTable(); err != nil {
				return err
			}
			s.tableRows = 0
		}
	case "pPr":
		s.inPPr = false
	}
	return nil
}

func (s *docxState) resetPara() {
	s.inPara = true
	s.para.Reset()
	s.pStyle = ""
	s.outline = 0
	s.hasNum = false
	s.numLevel = 0
}

func (s *docxState) writeInline(text string) {
	if s.inCell && s.tableDep == 1 {
		s.cell.WriteString(text)
		return
	}
	s.para.WriteString(text)
}

func (s *docxState) endPara() error {
	text := normalizeSpace(s.para.String())
	s.para.Reset()
	s.inPara = false
	if text == "" {
		return nil
	}

	if s.inCell && s.tableDep == 1 {
		if s.cell.Len() > 0 {
			s.cell.WriteByte(' ')
		}
		s.cell.WriteString(text)
		return nil
	}

	if level := headingLevelFromStyle(s.pStyle, s.outline); level > 0 {
		return s.e.heading(text, level)
	}
	if s.hasNum {
		level := s.numLevel
		if level < 1 {
			level = 1
		}
		return s.e.listItem(text, level)
	}
	return s.e.paragraph(text)
}

func (s *docxState) endRow() error {
	if len(s.row) == 0 {
		return nil
	}
	if s.tableRows == 0 {
		if s.rowHeader {
			s.e.beginTable(s.row, map[string]any{"format": "docx"})
		} else {
			s.e.beginTable(nil, map[string]any{"format": "docx"})
			if err := s.e.tableRow(s.row); err != nil {
				return err
			}
		}
	} else if err := s.e.tableRow(s.row); err != nil {
		return err
	}
	s.tableRows++
	s.row = nil
	return nil
}
