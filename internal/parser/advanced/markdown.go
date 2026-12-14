package advanced

import (
	"bufio"
	"context"
	"io"
	"strings"
)

// lineReader reads logical text lines and supports one-line lookahead, which
// markdown needs for setext headings and table separator rows.
type lineReader struct {
	r      *bufio.Reader
	pushed []string
}

func (l *lineReader) next() (string, bool, error) {
	if n := len(l.pushed); n > 0 {
		line := l.pushed[n-1]
		l.pushed = l.pushed[:n-1]
		return line, true, nil
	}
	line, err := l.r.ReadString('\n')
	if err != nil {
		if err == io.EOF && line != "" {
			return trimEOL(line), true, nil
		}
		if err == io.EOF {
			return "", false, nil
		}
		return "", false, err
	}
	return trimEOL(line), true, nil
}

func (l *lineReader) push(line string) {
	l.pushed = append(l.pushed, line)
}

func trimEOL(s string) string {
	s = strings.TrimSuffix(s, "\n")
	return strings.TrimSuffix(s, "\r")
}

// emitMarkdown recognises ATX/setext headings, fenced code, list items, pipe
// tables, blockquotes and paragraphs.
func (a *Advanced) emitMarkdown(ctx context.Context, e *emitter, r io.Reader) error {
	lr := &lineReader{r: bufio.NewReaderSize(r, 64*1024)}

	var para []string
	flushPara := func() error {
		if len(para) == 0 {
			return nil
		}
		text := strings.Join(para, " ")
		para = para[:0]
		return e.paragraph(text)
	}

	var code []string
	fence := ""
	lang := ""

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, ok, err := lr.next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}

		if fence != "" {
			if isFenceClose(line, fence) {
				if err := e.code(strings.Join(code, "\n"), lang); err != nil {
					return err
				}
				code = nil
				fence, lang = "", ""
				continue
			}
			code = append(code, line)
			continue
		}

		if strings.TrimSpace(line) == "" {
			if err := flushPara(); err != nil {
				return err
			}
			continue
		}

		// A setext underline turns the pending paragraph into a heading.
		if len(para) > 0 {
			if level, isSetext := setextLevel(line); isSetext {
				text := strings.Join(para, " ")
				para = para[:0]
				if err := e.heading(text, level); err != nil {
					return err
				}
				continue
			}
		}

		if marker, info, isFence := fenceStart(line); isFence {
			if err := flushPara(); err != nil {
				return err
			}
			fence, lang = marker, info
			code = nil
			continue
		}

		if text, level, isHeading := atxHeading(line); isHeading {
			if err := flushPara(); err != nil {
				return err
			}
			if err := e.heading(text, level); err != nil {
				return err
			}
			continue
		}

		if isRule(line) {
			if err := flushPara(); err != nil {
				return err
			}
			continue
		}

		// Tables require a one-line lookahead for the separator row.
		if strings.Contains(line, "|") {
			nextLine, hasNext, nerr := lr.next()
			if nerr != nil {
				return nerr
			}
			if hasNext && isTableSeparator(nextLine) {
				if err := flushPara(); err != nil {
					return err
				}
				if err := e.beginMarkdownTable(strings.TrimSpace(line)); err != nil {
					return err
				}
				for {
					rowLine, rowOK, rowErr := lr.next()
					if rowErr != nil {
						return rowErr
					}
					if !rowOK {
						break
					}
					if strings.TrimSpace(rowLine) == "" || !strings.Contains(rowLine, "|") {
						lr.push(rowLine)
						break
					}
					if isTableSeparator(rowLine) {
						continue
					}
					if err := e.tableRow(splitTableRow(rowLine)); err != nil {
						return err
					}
				}
				if err := e.flushTable(); err != nil {
					return err
				}
				continue
			}
			if hasNext {
				lr.push(nextLine)
			}
		}

		if alt, dest, isImage := markdownImage(line); isImage {
			if err := flushPara(); err != nil {
				return err
			}
			if err := e.emitMarkdownImage(alt, dest); err != nil {
				return err
			}
			continue
		}

		if text, level, isItem := markdownListItem(line); isItem {
			if err := flushPara(); err != nil {
				return err
			}
			if err := e.listItem(text, level); err != nil {
				return err
			}
			continue
		}

		if quoted, isQuote := blockquoteText(line); isQuote {
			para = append(para, quoted)
			continue
		}

		para = append(para, strings.TrimSpace(line))
	}

	if fence != "" {
		if err := e.code(strings.Join(code, "\n"), lang); err != nil {
			return err
		}
	}
	return flushPara()
}

func (e *emitter) beginMarkdownTable(headerLine string) error {
	e.beginTable(splitTableRow(headerLine), map[string]any{"format": "markdown"})
	return nil
}

func atxHeading(line string) (string, int, bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 {
		return "", 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == '#' {
		n++
	}
	if n == 0 || n > 6 {
		return "", 0, false
	}
	if n < len(trimmed) && trimmed[n] != ' ' && trimmed[n] != '\t' {
		return "", 0, false
	}
	text := strings.TrimSpace(trimmed[n:])
	// Strip an optional closing hash sequence preceded by a space.
	if i := strings.LastIndex(text, " #"); i >= 0 && strings.Trim(text[i+1:], "#") == "" {
		text = strings.TrimSpace(text[:i])
	}
	return text, n, true
}

func setextLevel(line string) (int, bool) {
	s := strings.TrimSpace(line)
	if s == "" {
		return 0, false
	}
	switch {
	case strings.Trim(s, "=") == "":
		return 1, true
	case strings.Trim(s, "-") == "":
		return 2, true
	}
	return 0, false
}

func fenceStart(line string) (marker, language string, ok bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 {
		return "", "", false
	}
	ch := byte(0)
	if strings.HasPrefix(trimmed, "```") {
		ch = '`'
	} else if strings.HasPrefix(trimmed, "~~~") {
		ch = '~'
	} else {
		return "", "", false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	info := strings.TrimSpace(trimmed[n:])
	fields := strings.Fields(info)
	if len(fields) > 0 {
		language = strings.Trim(fields[0], "{}")
	}
	return trimmed[:n], language, true
}

func isFenceClose(line, marker string) bool {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < len(marker) {
		return false
	}
	if !strings.HasPrefix(trimmed, marker) {
		return false
	}
	return strings.TrimSpace(trimmed[len(marker):]) == ""
}

func isRule(line string) bool {
	s := strings.ReplaceAll(strings.TrimSpace(line), " ", "")
	if len(s) < 3 {
		return false
	}
	for _, ch := range []byte{'-', '*', '_'} {
		if strings.Trim(s, string(ch)) == "" {
			return true
		}
	}
	return false
}

func markdownListItem(line string) (string, int, bool) {
	trimmed := strings.TrimLeft(line, " ")
	indent := len(line) - len(trimmed)
	level := indent/2 + 1
	if level > 6 {
		level = 6
	}

	if len(trimmed) >= 2 {
		switch trimmed[0] {
		case '-', '*', '+':
			if trimmed[1] == ' ' || trimmed[1] == '\t' {
				return strings.TrimSpace(trimmed[2:]), level, true
			}
		}
	}

	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	if i > 0 && i+1 < len(trimmed) && (trimmed[i] == '.' || trimmed[i] == ')') && (trimmed[i+1] == ' ' || trimmed[i+1] == '\t') {
		return strings.TrimSpace(trimmed[i+2:]), level, true
	}
	return "", 0, false
}

func blockquoteText(line string) (string, bool) {
	trimmed := strings.TrimLeft(line, " ")
	if !strings.HasPrefix(trimmed, ">") {
		return "", false
	}
	text := strings.TrimPrefix(trimmed, ">")
	return strings.TrimSpace(text), true
}

func splitTableRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "|")
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = strings.TrimSpace(p)
	}
	return out
}

func isTableSeparator(line string) bool {
	cells := splitTableRow(line)
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		c = strings.TrimSpace(strings.Trim(c, ":"))
		if c == "" || strings.Trim(c, "-") != "" {
			return false
		}
	}
	return true
}
