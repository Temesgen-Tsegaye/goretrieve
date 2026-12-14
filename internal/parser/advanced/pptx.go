package advanced

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"io"
	"strconv"
	"strings"
)

type pptxState struct {
	e           *emitter
	placeholder string
	inShape     bool
	inTextBody  bool
	inPara      bool
	para        strings.Builder
	level       int
	bullet      bool
	inText      bool
	inPPr       bool
}

func (a *Advanced) emitPptx(ctx context.Context, e *emitter, zr *zip.Reader) error {
	slides := sortedNumbered(zr, "ppt/slides/slide", ".xml")
	for i, f := range slides {
		if err := ctx.Err(); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		e.element = f.Name
		e.setPage(i + 1)
		err = a.emitSlide(ctx, e, rc)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *Advanced) emitSlide(ctx context.Context, e *emitter, r io.Reader) error {
	s := &pptxState{e: e}
	dec := xml.NewDecoder(r)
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
				s.para.Write(t)
			}
		case xml.EndElement:
			if err := s.end(t); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *pptxState) start(t xml.StartElement) error {
	switch t.Name.Local {
	case "sp":
		s.inShape = true
		s.placeholder = ""
	case "ph":
		if s.inShape {
			s.placeholder = strings.ToLower(xmlAttr(t, "type"))
		}
	case "txBody":
		s.inTextBody = true
	case "p":
		if s.inTextBody {
			s.inPara = true
			s.para.Reset()
			s.level = 0
			s.bullet = false
		}
	case "pPr":
		if s.inPara {
			s.inPPr = true
			if n, err := strconv.Atoi(xmlAttr(t, "lvl")); err == nil && n >= 0 {
				s.level = n + 1
			}
		}
	case "buChar", "buAutoNum":
		if s.inPPr {
			s.bullet = true
		}
	case "buNone":
		if s.inPPr {
			s.bullet = false
		}
	case "t":
		if s.inPara {
			s.inText = true
		}
	case "br":
		if s.inPara {
			s.para.WriteByte('\n')
		}
	}
	return nil
}

func (s *pptxState) end(t xml.EndElement) error {
	switch t.Name.Local {
	case "t":
		s.inText = false
	case "p":
		if s.inPara {
			return s.endPara()
		}
	case "pPr":
		s.inPPr = false
	case "txBody":
		s.inTextBody = false
	case "sp":
		s.inShape = false
		s.placeholder = ""
	}
	return nil
}

func (s *pptxState) endPara() error {
	text := normalizeSpace(s.para.String())
	s.para.Reset()
	s.inPara = false
	if text == "" {
		return nil
	}

	switch s.placeholder {
	case "title", "ctrtitle":
		return s.e.heading(text, 1)
	case "subtitle":
		return s.e.heading(text, 2)
	}
	if s.bullet || s.level > 0 {
		level := s.level
		if level < 1 {
			level = 1
		}
		return s.e.listItem(text, level)
	}
	return s.e.paragraph(text)
}
