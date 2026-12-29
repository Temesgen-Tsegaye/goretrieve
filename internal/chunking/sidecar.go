package chunking

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SidecarObject is one item from tables.json / drawings.json / equations.json.
type SidecarObject struct {
	ID               string          `json:"id"`
	BlockID          string          `json:"blockid,omitempty"`
	HeadingRaw       json.RawMessage `json:"heading"`
	ParentHeadings   []string        `json:"parent_headings,omitempty"`
	Level            int             `json:"level"`
	Section          []string        `json:"section,omitempty"`
	Format           string          `json:"format,omitempty"`
	Content          string          `json:"content,omitempty"`
	Caption          string          `json:"caption,omitempty"`
	Path             string          `json:"path,omitempty"`
	Src              string          `json:"src,omitempty"`
	Page             int             `json:"page,omitempty"`
	Footnotes        []string        `json:"footnotes,omitempty"`
	LLMAnalyzeResult *AnalyzeResult  `json:"llm_analyze_result,omitempty"`
	LLMCacheList     []string        `json:"llm_cache_list,omitempty"`
	Extras           map[string]any  `json:"extras,omitempty"`
}

type modalityFile struct {
	Path    string
	Root    string
	Wrapped bool
	Extras  map[string]json.RawMessage
}

// HeadingRef converts the sidecar heading representation (string or object)
// into a HeadingRef. It returns nil when no heading metadata is present.
func (o *SidecarObject) HeadingRef() *HeadingRef {
	if len(o.HeadingRaw) == 0 && len(o.ParentHeadings) == 0 && o.Level == 0 {
		return nil
	}
	if len(o.HeadingRaw) > 0 {
		var s string
		if err := json.Unmarshal(o.HeadingRaw, &s); err == nil {
			level := o.Level
			parents := append([]string(nil), o.ParentHeadings...)
			if s == "" && level == 0 && len(parents) == 0 {
				return nil
			}
			return &HeadingRef{Level: level, Heading: s, ParentHeadings: parents}
		}
		var obj struct {
			Level          int      `json:"level"`
			Heading        string   `json:"heading"`
			ParentHeadings []string `json:"parent_headings"`
		}
		if err := json.Unmarshal(o.HeadingRaw, &obj); err == nil {
			if obj.Level == 0 && obj.Heading == "" && len(obj.ParentHeadings) == 0 {
				return nil
			}
			return &HeadingRef{Level: obj.Level, Heading: obj.Heading, ParentHeadings: obj.ParentHeadings}
		}
	}
	if o.Level == 0 && len(o.ParentHeadings) == 0 {
		return nil
	}
	return &HeadingRef{Level: o.Level, ParentHeadings: append([]string(nil), o.ParentHeadings...)}
}

// Sidecar holds a parsed LightRAG-compatible sidecar directory.
type Sidecar struct {
	BlocksPath string
	ParsedDir  string
	Meta       map[string]any
	Blocks     []Block
	Tables     map[string]SidecarObject
	Drawings   map[string]SidecarObject
	Equations  map[string]SidecarObject

	modalityFiles map[string]*modalityFile
}

type sidecarItemSide struct {
	HeadingRaw     json.RawMessage `json:"heading"`
	ParentHeadings []string        `json:"parent_headings"`
	Level          int             `json:"level"`
}

// ReadSidecar loads blocks.jsonl and the modality sidecars next to it.
// A malformed blocks.jsonl or sidecar JSON returns an error; callers must fail
// the document instead of silently dropping content.
func ReadSidecar(blocksPath string) (*Sidecar, error) {
	s := &Sidecar{
		BlocksPath:    blocksPath,
		ParsedDir:     filepath.Dir(blocksPath),
		Tables:        map[string]SidecarObject{},
		Drawings:      map[string]SidecarObject{},
		Equations:     map[string]SidecarObject{},
		modalityFiles: map[string]*modalityFile{},
	}
	if err := s.readBlocks(); err != nil {
		return nil, err
	}
	if err := s.readModalities(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Sidecar) readBlocks() error {
	f, err := os.Open(s.BlocksPath)
	if err != nil {
		return err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
	lineNo := 0
	sawMeta := false
	blockIdx := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			return &BlocksSidecarCorruptError{Path: s.BlocksPath, Line: lineNo, Err: err}
		}
		var typ string
		if v, ok := raw["type"]; ok {
			_ = json.Unmarshal(v, &typ)
		}
		switch typ {
		case "meta":
			if sawMeta {
				return &BlocksSidecarCorruptError{Path: s.BlocksPath, Line: lineNo, Err: fmt.Errorf("duplicate meta line")}
			}
			sawMeta = true
			var meta map[string]any
			if err := json.Unmarshal([]byte(line), &meta); err != nil {
				return &BlocksSidecarCorruptError{Path: s.BlocksPath, Line: lineNo, Err: err}
			}
			s.Meta = meta
		case "content", "":
			var b Block
			if err := json.Unmarshal([]byte(line), &b); err != nil {
				return &BlocksSidecarCorruptError{Path: s.BlocksPath, Line: lineNo, Err: err}
			}
			if b.BlockID == "" {
				b.BlockID = fmt.Sprintf("block-%04d", blockIdx)
			}
			s.Blocks = append(s.Blocks, b)
			blockIdx++
		default:
			return &BlocksSidecarCorruptError{Path: s.BlocksPath, Line: lineNo, Err: fmt.Errorf("unknown block line type %q", typ)}
		}
	}
	if err := sc.Err(); err != nil {
		return &BlocksSidecarCorruptError{Path: s.BlocksPath, Err: err}
	}
	_ = sawMeta
	return nil
}

func (s *Sidecar) readModalities() error {
	base := strings.TrimSuffix(s.BlocksPath, ".blocks.jsonl")
	type modality struct {
		ext  string
		sel  func(p string) (map[string]SidecarObject, *modalityFile, error)
		dest *map[string]SidecarObject
	}
	mods := []modality{
		{".tables.json", func(p string) (map[string]SidecarObject, *modalityFile, error) {
			return readObjectContainer(p, "tables")
		}, &s.Tables},
		{".drawings.json", func(p string) (map[string]SidecarObject, *modalityFile, error) {
			return readObjectContainer(p, "drawings")
		}, &s.Drawings},
		{".equations.json", func(p string) (map[string]SidecarObject, *modalityFile, error) {
			return readObjectContainer(p, "equations")
		}, &s.Equations},
	}
	for _, m := range mods {
		var candidates []string
		if base != s.BlocksPath {
			candidates = append(candidates, base+m.ext)
		}
		// Also support the goretrieve layout: <dir>/tables.json.
		candidates = append(candidates, filepath.Join(s.ParsedDir, strings.TrimPrefix(m.ext, ".")))
		var path string
		for _, cand := range candidates {
			if _, err := os.Stat(cand); err == nil {
				path = cand
				break
			}
		}
		if path == "" {
			continue
		}
		items, mf, err := m.sel(path)
		if err != nil {
			return &BlocksSidecarCorruptError{Path: path, Err: err}
		}
		*m.dest = items
		if s.modalityFiles == nil {
			s.modalityFiles = map[string]*modalityFile{}
		}
		s.modalityFiles[mf.Root] = mf
	}
	return nil
}

func readObjectContainer(path, root string) (map[string]SidecarObject, *modalityFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, nil, err
	}
	rawItems, wrapped := top[root]
	if !wrapped {
		// Be tolerant of a bare object container without the root wrapper.
		rawItems = data
	}
	var items map[string]SidecarObject
	if err := json.Unmarshal(rawItems, &items); err != nil {
		// A wrapper object has a "version" key; a bare container made of item
		// objects does not. Returning the error keeps corrupt sidecars loud.
		return nil, nil, fmt.Errorf("parse %s items: %w", root, err)
	}
	if items == nil {
		items = map[string]SidecarObject{}
	}
	mf := &modalityFile{Path: path, Root: root, Wrapped: wrapped}
	if wrapped {
		mf.Extras = map[string]json.RawMessage{}
		for k, v := range top {
			if k != root {
				mf.Extras[k] = v
			}
		}
	}
	for id, item := range items {
		if item.ID == "" {
			item.ID = id
			items[id] = item
		}
	}
	return items, mf, nil
}

// SaveAnalysis persists llm_analyze_result updates back into the modality
// sidecar files, preserving wrapper metadata such as "version".
func (s *Sidecar) SaveAnalysis() error {
	if s == nil || len(s.modalityFiles) == 0 {
		return nil
	}
	for root, mf := range s.modalityFiles {
		var items map[string]SidecarObject
		switch root {
		case "tables":
			items = s.Tables
		case "drawings":
			items = s.Drawings
		case "equations":
			items = s.Equations
		default:
			continue
		}
		var out []byte
		var err error
		if mf.Wrapped {
			top := map[string]json.RawMessage{}
			for k, v := range mf.Extras {
				top[k] = v
			}
			raw, merr := json.Marshal(items)
			if merr != nil {
				return merr
			}
			top[root] = raw
			out, err = json.MarshalIndent(top, "", "  ")
		} else {
			out, err = json.MarshalIndent(items, "", "  ")
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(mf.Path, append(out, '\n'), 0o644); err != nil {
			return err
		}
	}
	return nil
}

type blockRange struct {
	block Block
	start int
	end   int
}

// mergedWithRanges returns the concatenated sidecar content exactly as the
// lightrag sidecar format defines merged_text (content fields joined by
// "\n\n") along with each block's byte range.
func (s *Sidecar) mergedWithRanges() (string, []blockRange) {
	var b strings.Builder
	ranges := make([]blockRange, 0, len(s.Blocks))
	first := true
	for _, blk := range s.Blocks {
		if blk.Content == "" {
			continue
		}
		if !first {
			b.WriteString("\n\n")
		}
		first = false
		start := b.Len()
		b.WriteString(blk.Content)
		ranges = append(ranges, blockRange{block: blk, start: start, end: b.Len()})
	}
	return b.String(), ranges
}

// MergedContent returns the concatenated non-empty block content joined by
// blank lines, matching the LightRAG sidecar merged_text definition.
func (s *Sidecar) MergedContent() string {
	merged, _ := s.mergedWithRanges()
	return merged
}
