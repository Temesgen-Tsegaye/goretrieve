package chunking

import (
	"fmt"
	"strconv"
	"strings"
)

// ProcessOptions are the per-document processing letters from LightRAG
// (for example "ietP" or "R!"). Chunking selects one strategy letter.
type ProcessOptions struct {
	Images           bool
	Tables           bool
	Equations        bool
	SkipKG           bool
	Chunking         string // "", "F", "R", "V", "P", "C"
	ChunkingExplicit bool
}

// ParseProcessOptions parses a LightRAG process_options string. Unknown
// characters and multiple chunking selectors are rejected.
func ParseProcessOptions(s string) (ProcessOptions, error) {
	var out ProcessOptions
	for _, r := range s {
		switch r {
		case 'i':
			out.Images = true
		case 't':
			out.Tables = true
		case 'e':
			out.Equations = true
		case '!':
			out.SkipKG = true
		case 'F', 'R', 'V', 'P', 'C':
			if out.ChunkingExplicit {
				return out, fmt.Errorf("%w: multiple chunking strategies in %q", ErrChunkOptions, s)
			}
			out.Chunking = string(r)
			out.ChunkingExplicit = true
		default:
			return out, fmt.Errorf("%w: unknown process option %q in %q", ErrChunkOptions, r, s)
		}
	}
	return out, nil
}

// StrategyOptions holds resolved chunker parameters for one chunking call.
type StrategyOptions struct {
	ChunkTokenSize          int
	ChunkOverlap            int
	SplitByCharacter        string
	SplitByCharacterOnly    bool
	Separators              []string
	BreakpointThresholdType string
	BreakpointThresholdAmt  *float64
	BufferSize              int
	DropReferences          bool
	ReferenceHeadings       []string
	ReferencesTailN         int
}

var defaultRSeparators = []string{"\n\n", "\n", "。", "！", "？", "；", "，", " ", ""}

// defaultReferenceHeadings are LightRAG's default reference section headings.
var defaultReferenceHeadings = []string{"References", "Bibliography", "参考文献"}

// ResolveStrategyOptions resolves parameters for selector ("F","R","V","P","C").
// raw is the frozen chunk_options snapshot from full_docs.
func ResolveStrategyOptions(selector string, raw map[string]any) (StrategyOptions, error) {
	opts := StrategyOptions{ChunkTokenSize: DefaultChunkTokenSize, ChunkOverlap: DefaultChunkOverlapTokenSize}
	if err := validateOptionMapShape(raw); err != nil {
		return opts, err
	}
	top := raw
	if top == nil {
		top = map[string]any{}
	}
	overlapExplicit := false

	switch strings.ToUpper(selector) {
	case "F", "C":
		sub := subMap(top, "fixed_token")
		size, ok := lookupInt(sub, top, "chunk_token_size", "chunk_ts")
		if ok {
			opts.ChunkTokenSize = size
		}
		if ov, ok := lookupInt(sub, top, "chunk_overlap_token_size", "chunk_ol"); ok {
			opts.ChunkOverlap = ov
			overlapExplicit = true
		}
		opts.SplitByCharacter = lookupString(sub, top, "split_by_character")
		if b, ok := lookupBool(sub, top, "split_by_character_only"); ok {
			opts.SplitByCharacterOnly = b
		}
	case "R":
		sub := subMap(top, "recursive_character")
		if size, ok := lookupInt(sub, top, "chunk_token_size", "chunk_ts"); ok {
			opts.ChunkTokenSize = size
		}
		if ov, ok := lookupInt(sub, top, "chunk_overlap_token_size", "chunk_ol"); ok {
			opts.ChunkOverlap = ov
			overlapExplicit = true
		}
		opts.Separators = defaultRSeparators
		if seps, ok := lookupStrings(sub, top, "separators"); ok {
			opts.Separators = normalizeSeparators(seps)
			if len(opts.Separators) == 0 {
				opts.Separators = []string{"\n\n", "\n", " ", ""}
			}
		}
	case "V":
		sub := subMap(top, "semantic_vector")
		if size, ok := lookupInt(sub, top, "chunk_token_size", "chunk_ts"); ok {
			opts.ChunkTokenSize = size
		}
		opts.ChunkOverlap = 0
		opts.BreakpointThresholdType = "percentile"
		if t := lookupString(sub, top, "breakpoint_threshold_type"); t != "" {
			opts.BreakpointThresholdType = t
		}
		if amt, ok := lookupFloat(sub, top, "breakpoint_threshold_amount"); ok {
			opts.BreakpointThresholdAmt = &amt
		}
		opts.BufferSize = 1
		if b, ok := lookupInt(sub, top, "buffer_size"); ok && b > 0 {
			opts.BufferSize = b
		}
	case "P":
		sub := subMap(top, "paragraph_semantic")
		opts.ChunkTokenSize = DefaultParagraphChunkTokenSize
		if size, ok := lookupInt(sub, top, "chunk_token_size", "chunk_ts"); ok {
			opts.ChunkTokenSize = size
		}
		if ov, ok := lookupInt(sub, top, "chunk_overlap_token_size", "chunk_ol"); ok {
			opts.ChunkOverlap = ov
			overlapExplicit = true
		}
		if v, ok := lookupBool(sub, top, "drop_references"); ok {
			opts.DropReferences = v
		} else if v, ok := lookupBool(sub, top, "drop_rf"); ok {
			opts.DropReferences = v
		}
		opts.ReferenceHeadings = defaultReferenceHeadings
		if hs, ok := lookupStrings(sub, top, "reference_headings"); ok && len(hs) > 0 {
			opts.ReferenceHeadings = hs
		}
		if n, ok := lookupInt(sub, top, "references_tail_n"); ok && n >= 0 {
			opts.ReferencesTailN = n
		}
	default:
		return opts, fmt.Errorf("%w: unknown chunking selector %q", ErrChunkOptions, selector)
	}

	if opts.ChunkTokenSize < 1 {
		return opts, fmt.Errorf("%w: chunk_token_size must be >= 1", ErrChunkOptions)
	}
	if opts.ChunkOverlap < 0 {
		return opts, fmt.Errorf("%w: chunk_overlap_token_size must be >= 0", ErrChunkOptions)
	}
	if selector != "V" && !overlapExplicit && opts.ChunkOverlap >= opts.ChunkTokenSize {
		opts.ChunkOverlap = opts.ChunkTokenSize - 1
		if opts.ChunkOverlap < 0 {
			opts.ChunkOverlap = 0
		}
	}
	if selector != "V" && opts.ChunkOverlap >= opts.ChunkTokenSize {
		return opts, fmt.Errorf("%w: chunk_overlap_token_size must be smaller than chunk_token_size", ErrChunkOptions)
	}
	return opts, nil
}

// FormatChunkOpts renders a compact parameter summary for doc_status metadata.
func FormatChunkOpts(selector string, o StrategyOptions) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("chunk_token_size=%d", o.ChunkTokenSize))
	if selector != "V" {
		parts = append(parts, fmt.Sprintf("chunk_overlap_token_size=%d", o.ChunkOverlap))
	}
	switch strings.ToUpper(selector) {
	case "F", "C":
		if o.SplitByCharacter != "" {
			parts = append(parts, fmt.Sprintf("split_by_character=%q", o.SplitByCharacter))
		}
		if o.SplitByCharacterOnly {
			parts = append(parts, "split_by_character_only=true")
		}
	case "V":
		parts = append(parts, fmt.Sprintf("breakpoint_threshold_type=%s", o.BreakpointThresholdType))
		if o.BreakpointThresholdAmt != nil {
			parts = append(parts, fmt.Sprintf("breakpoint_threshold_amount=%g", *o.BreakpointThresholdAmt))
		}
	case "P":
		if o.DropReferences {
			parts = append(parts, "drop_references=true")
		}
	}
	return strings.Join(parts, ", ")
}

func normalizeSeparators(in []string) []string {
	maxLen := 64
	if len(in) > maxLen {
		in = in[:maxLen]
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if len(s) > 256 {
			continue
		}
		out = append(out, s)
	}
	return out
}

func validateOptionMapShape(raw map[string]any) error {
	for k, v := range raw {
		switch k {
		case "fixed_token", "recursive_character", "semantic_vector", "paragraph_semantic":
			if v == nil {
				continue
			}
			if _, ok := v.(map[string]any); !ok {
				return fmt.Errorf("%w: %s must be an object", ErrChunkOptions, k)
			}
		}
	}
	return nil
}

func subMap(top map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := top[k]; ok {
			if m, ok := v.(map[string]any); ok {
				for kk, vv := range m {
					out[kk] = vv
				}
			}
		}
	}
	return out
}

func lookupRaw(sub, top map[string]any, names ...string) (any, bool) {
	for _, n := range names {
		if v, ok := sub[n]; ok && v != nil {
			return v, true
		}
	}
	for _, n := range names {
		if v, ok := top[n]; ok && v != nil {
			return v, true
		}
	}
	return nil, false
}

func lookupString(sub, top map[string]any, names ...string) string {
	v, ok := lookupRaw(sub, top, names...)
	if !ok {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case fmt.Stringer:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

func lookupInt(sub, top map[string]any, names ...string) (int, bool) {
	v, ok := lookupRaw(sub, top, names...)
	if !ok {
		return 0, false
	}
	switch x := v.(type) {
	case int:
		return x, true
	case int32:
		return int(x), true
	case int64:
		return int(x), true
	case uint:
		return int(x), true
	case uint64:
		return int(x), true
	case float32:
		return int(x), true
	case float64:
		return int(x), true
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n, true
		}
	}
	return 0, false
}

func lookupFloat(sub, top map[string]any, names ...string) (float64, bool) {
	v, ok := lookupRaw(sub, top, names...)
	if !ok {
		return 0, false
	}
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

func lookupBool(sub, top map[string]any, names ...string) (bool, bool) {
	v, ok := lookupRaw(sub, top, names...)
	if !ok {
		return false, false
	}
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		if b, err := strconv.ParseBool(strings.TrimSpace(x)); err == nil {
			return b, true
		}
	}
	return false, false
}

func lookupStrings(sub, top map[string]any, names ...string) ([]string, bool) {
	v, ok := lookupRaw(sub, top, names...)
	if !ok {
		return nil, false
	}
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...), true
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			} else if e != nil {
				out = append(out, fmt.Sprint(e))
			}
		}
		return out, true
	case string:
		// Allow JSON array-ish comma separated string only when explicitly
		// supplied; otherwise treat as single separator.
		return []string{x}, true
	}
	return nil, false
}
