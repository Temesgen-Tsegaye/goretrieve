package advanced

import (
	"bufio"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// emitCSV emits one table block per CSV/TSV file. It detects the delimiter
// (for CSV) and decodes Windows-1252 input when the sample is not valid UTF-8.
func (a *Advanced) emitCSV(ctx context.Context, e *emitter, r io.Reader, ext string) error {
	br := bufio.NewReaderSize(r, 64*1024)
	sample, _ := br.Peek(64 * 1024)

	delim := ','
	charset := "utf-8"
	if ext == "tsv" {
		delim = '\t'
	} else {
		delim = sniffDelimiter(sample)
	}

	// Strip a UTF-8 BOM when present.
	if len(sample) >= 3 && sample[0] == 0xEF && sample[1] == 0xBB && sample[2] == 0xBF {
		_, _ = br.Discard(3)
	}

	var reader io.Reader = br
	if !sampleIsUTF8(sample) {
		charset = "windows-1252"
		reader = charmap.Windows1252.NewDecoder().Reader(br)
	}

	cr := csv.NewReader(reader)
	cr.Comma = delim
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	cr.ReuseRecord = true

	header, err := cr.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	e.beginTable(header, map[string]any{
		"format":    ext,
		"delimiter": string(delim),
		"charset":   charset,
	})
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := cr.Read()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		if len(row) < len(header) {
			padded := make([]string, len(header))
			copy(padded, row)
			row = padded
		}
		if err := e.tableRow(row); err != nil {
			return err
		}
	}
	return e.flushTable()
}

// sniffDelimiter picks the most consistent delimiter among comma, semicolon,
// tab and pipe in the first lines of the sample, ignoring quoted regions.
func sniffDelimiter(sample []byte) rune {
	candidates := []rune{',', ';', '\t', '|'}
	lines := strings.Split(string(sample), "\n")
	if len(lines) > 20 {
		lines = lines[:20]
	}
	best := ','
	bestScore := -1.0
	for _, cand := range candidates {
		var total, counted int
		for _, line := range lines {
			line = strings.TrimRight(line, "\r")
			if strings.TrimSpace(line) == "" {
				continue
			}
			n := countDelimiterOutsideQuotes(line, cand)
			if n > 0 {
				total += n
				counted++
			}
		}
		if counted == 0 {
			continue
		}
		score := float64(total)/float64(counted) + float64(counted)/100
		if score > bestScore {
			bestScore = score
			best = cand
		}
	}
	return best
}

func countDelimiterOutsideQuotes(line string, delim rune) int {
	inQuotes := false
	count := 0
	for _, r := range line {
		switch r {
		case '"':
			inQuotes = !inQuotes
		default:
			if r == delim && !inQuotes {
				count++
			}
		}
	}
	return count
}

// sampleIsUTF8 reports whether sample is valid UTF-8, tolerating a multibyte
// rune cut off at the end of the sample window.
func sampleIsUTF8(sample []byte) bool {
	if utf8.Valid(sample) {
		return true
	}
	for i := 1; i <= 3 && i < len(sample); i++ {
		if utf8.Valid(sample[:len(sample)-i]) {
			return true
		}
	}
	return false
}
