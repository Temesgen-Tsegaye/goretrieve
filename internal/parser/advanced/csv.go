package advanced

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
)

// emitCSV emits one table block per CSV/TSV file. The first record is treated
// as the header row, matching the usual convention for tabular data.
func (a *Advanced) emitCSV(ctx context.Context, e *emitter, r io.Reader, ext string) error {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	cr.ReuseRecord = true
	if ext == "tsv" {
		cr.Comma = '\t'
	}

	header, err := cr.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	e.beginTable(header, map[string]any{"format": ext})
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
		if err := e.tableRow(row); err != nil {
			return err
		}
	}
	return e.flushTable()
}
