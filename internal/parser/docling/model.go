package docling

import (
	"strconv"
	"strings"
)

// Document is the subset of the DoclingDocument JSON model needed to emit
// content blocks. Unknown fields are ignored.
type Document struct {
	Name     string         `json:"name"`
	Body     Body           `json:"body"`
	Texts    []Text         `json:"texts"`
	Tables   []Table        `json:"tables"`
	Pictures []Picture      `json:"pictures"`
	Groups   []Group        `json:"groups"`
	Pages    map[string]any `json:"pages"`
}

// Body holds the reading-order references to document items.
type Body struct {
	Children []Ref `json:"children"`
}

// Ref is a JSON pointer to another document item.
type Ref struct {
	Ref string `json:"$ref"`
}

type Prov struct {
	PageNo int `json:"page_no"`
}

type Text struct {
	SelfRef      string `json:"self_ref"`
	Label        string `json:"label"`
	Text         string `json:"text"`
	Orig         string `json:"orig"`
	Level        int    `json:"level"`
	Enumerated   bool   `json:"enumerated"`
	CodeLanguage string `json:"code_language"`
	Prov         []Prov `json:"prov"`
	Children     []Ref  `json:"children"`
}

type Table struct {
	SelfRef  string    `json:"self_ref"`
	Label    string    `json:"label"`
	Captions []Ref     `json:"captions"`
	Data     TableData `json:"data"`
	Prov     []Prov    `json:"prov"`
}

type TableData struct {
	Grid       [][]Cell `json:"grid"`
	NumRows    int      `json:"num_rows"`
	NumCols    int      `json:"num_cols"`
	TableCells []Cell   `json:"table_cells"`
}

type Cell struct {
	Text              string `json:"text"`
	RowSpan           int    `json:"row_span"`
	ColSpan           int    `json:"col_span"`
	StartRowOffsetIdx int    `json:"start_row_offset_idx"`
	StartColOffsetIdx int    `json:"start_col_offset_idx"`
	ColumnHeader      bool   `json:"column_header"`
	RowHeader         bool   `json:"row_header"`
}

type Picture struct {
	SelfRef  string    `json:"self_ref"`
	Label    string    `json:"label"`
	Captions []Ref     `json:"captions"`
	Prov     []Prov    `json:"prov"`
	Image    *ImageRef `json:"image"`
}

type ImageRef struct {
	URI      string `json:"uri"`
	Mimetype string `json:"mimetype"`
}

type Group struct {
	SelfRef  string `json:"self_ref"`
	Label    string `json:"label"`
	Children []Ref  `json:"children"`
}

type itemKind int

const (
	itemText itemKind = iota
	itemTable
	itemPicture
)

type item struct {
	kind    itemKind
	text    *Text
	table   *Table
	picture *Picture
}

type docIndex struct {
	texts    map[string]*Text
	tables   map[string]*Table
	pictures map[string]*Picture
	groups   map[string]*Group
	captions map[string]bool
}

func (d *Document) index() *docIndex {
	idx := &docIndex{
		texts:    make(map[string]*Text, len(d.Texts)),
		tables:   make(map[string]*Table, len(d.Tables)),
		pictures: make(map[string]*Picture, len(d.Pictures)),
		groups:   make(map[string]*Group, len(d.Groups)),
		captions: map[string]bool{},
	}
	for i := range d.Texts {
		t := &d.Texts[i]
		idx.texts[refKey(t.SelfRef, "texts", i)] = t
	}
	for i := range d.Tables {
		t := &d.Tables[i]
		idx.tables[refKey(t.SelfRef, "tables", i)] = t
		for _, c := range t.Captions {
			idx.captions[normalizeRef(c.Ref)] = true
		}
	}
	for i := range d.Pictures {
		p := &d.Pictures[i]
		idx.pictures[refKey(p.SelfRef, "pictures", i)] = p
		for _, c := range p.Captions {
			idx.captions[normalizeRef(c.Ref)] = true
		}
	}
	for i := range d.Groups {
		g := &d.Groups[i]
		idx.groups[refKey(g.SelfRef, "groups", i)] = g
	}
	return idx
}

func refKey(selfRef, collection string, i int) string {
	if selfRef != "" {
		return normalizeRef(selfRef)
	}
	return collection + "/" + strconv.Itoa(i)
}

func normalizeRef(ref string) string {
	return strings.TrimPrefix(strings.TrimSpace(ref), "#/")
}

// ordered returns items in reading order. It follows body.children (including
// nested groups) and appends any unreferenced content afterwards so a partial
// body never silently loses tables or pictures.
func (d *Document) ordered() []item {
	idx := d.index()
	var out []item
	visited := map[string]bool{}

	var walk func(refs []Ref)
	walk = func(refs []Ref) {
		for _, r := range refs {
			key := normalizeRef(r.Ref)
			if key == "" || visited[key] {
				continue
			}
			visited[key] = true
			switch {
			case idx.texts[key] != nil:
				out = append(out, item{kind: itemText, text: idx.texts[key]})
			case idx.tables[key] != nil:
				out = append(out, item{kind: itemTable, table: idx.tables[key]})
			case idx.pictures[key] != nil:
				out = append(out, item{kind: itemPicture, picture: idx.pictures[key]})
			case idx.groups[key] != nil:
				walk(idx.groups[key].Children)
			}
		}
	}
	walk(d.Body.Children)

	for i := range d.Texts {
		key := refKey(d.Texts[i].SelfRef, "texts", i)
		if !visited[key] {
			visited[key] = true
			out = append(out, item{kind: itemText, text: &d.Texts[i]})
		}
	}
	for i := range d.Tables {
		key := refKey(d.Tables[i].SelfRef, "tables", i)
		if !visited[key] {
			visited[key] = true
			out = append(out, item{kind: itemTable, table: &d.Tables[i]})
		}
	}
	for i := range d.Pictures {
		key := refKey(d.Pictures[i].SelfRef, "pictures", i)
		if !visited[key] {
			visited[key] = true
			out = append(out, item{kind: itemPicture, picture: &d.Pictures[i]})
		}
	}
	return out
}

func (idx *docIndex) caption(refs []Ref) string {
	parts := make([]string, 0, len(refs))
	for _, ref := range refs {
		if t := idx.texts[normalizeRef(ref.Ref)]; t != nil {
			if s := strings.TrimSpace(t.Text); s != "" {
				parts = append(parts, s)
			}
		}
	}
	return strings.Join(parts, " ")
}

func (d *Document) pageCount() int {
	max := len(d.Pages)
	for key := range d.Pages {
		if n, err := strconv.Atoi(key); err == nil && n > max {
			max = n
		}
	}
	return max
}

func (d *Document) hasContent() bool {
	return len(d.Texts) > 0 || len(d.Tables) > 0 || len(d.Pictures) > 0
}

func firstPage(prov []Prov) int {
	for _, p := range prov {
		if p.PageNo > 0 {
			return p.PageNo
		}
	}
	return 0
}

// tableRows converts the Docling table representation into headers and rows.
// It accepts both the grid form and the offset-based table_cells form.
func tableRows(data TableData) (headers []string, rows [][]string) {
	if len(data.Grid) > 0 {
		grid := make([][]string, 0, len(data.Grid))
		for _, row := range data.Grid {
			cells := make([]string, len(row))
			for i, c := range row {
				cells[i] = c.Text
			}
			grid = append(grid, cells)
		}
		if len(grid) > 0 && hasColumnHeader(data.Grid[0]) {
			return grid[0], grid[1:]
		}
		return nil, grid
	}
	if len(data.TableCells) == 0 {
		return nil, nil
	}

	height, width := data.NumRows, data.NumCols
	for _, c := range data.TableCells {
		if c.StartRowOffsetIdx+c.RowSpan > height {
			height = c.StartRowOffsetIdx + max(c.RowSpan, 1)
		}
		if c.StartColOffsetIdx+c.ColSpan > width {
			width = c.StartColOffsetIdx + max(c.ColSpan, 1)
		}
	}
	if height <= 0 || width <= 0 {
		return nil, nil
	}
	grid := make([][]string, height)
	for i := range grid {
		grid[i] = make([]string, width)
	}
	headerRow := false
	for _, c := range data.TableCells {
		r, col := c.StartRowOffsetIdx, c.StartColOffsetIdx
		if r < 0 || r >= height || col < 0 || col >= width {
			continue
		}
		grid[r][col] = c.Text
		if r == 0 && c.ColumnHeader {
			headerRow = true
		}
	}
	if headerRow && len(grid) > 0 {
		return grid[0], grid[1:]
	}
	return nil, grid
}

func hasColumnHeader(row []Cell) bool {
	for _, c := range row {
		if c.ColumnHeader {
			return true
		}
	}
	return false
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
