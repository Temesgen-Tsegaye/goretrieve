package chunking

import (
	"fmt"
	"sort"
	"strings"
)

// BuildMMChunks converts successfully analyzed sidecar items into multimodal
// chunks. Only modalities enabled in processOptions (i/t/e) are read; items
// with status "skipped" are ignored; status "failure" is an error.
func BuildMMChunks(
	sidecar *Sidecar,
	processOptions string,
	tok Tokenizer,
	docID, filePath string,
	baseOrder int,
	maxExtractTokens, minDescTokens int,
) ([]Chunk, error) {
	if sidecar == nil {
		return nil, nil
	}
	procOpts, err := ParseProcessOptions(processOptions)
	if err != nil {
		return nil, err
	}
	if !procOpts.Images && !procOpts.Tables && !procOpts.Equations {
		return nil, nil
	}
	if tok == nil {
		return nil, fmt.Errorf("chunking: tokenizer is required for multimodal chunks")
	}
	if maxExtractTokens <= 0 {
		maxExtractTokens = DefaultMaxExtractInputTokens
	}
	if minDescTokens <= 0 {
		minDescTokens = DefaultMMDescriptionMinTokens
	}

	type modality struct {
		kind    string
		enabled bool
		items   map[string]SidecarObject
	}
	mods := []modality{
		{kind: "drawing", enabled: procOpts.Images, items: sidecar.Drawings},
		{kind: "table", enabled: procOpts.Tables, items: sidecar.Tables},
		{kind: "equation", enabled: procOpts.Equations, items: sidecar.Equations},
	}

	var out []Chunk
	order := baseOrder
	for _, m := range mods {
		if !m.enabled || len(m.items) == 0 {
			continue
		}
		ids := make([]string, 0, len(m.items))
		for id := range m.items {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for localIdx, id := range ids {
			item := m.items[id]
			if item.ID == "" {
				item.ID = id
			}
			ar := item.LLMAnalyzeResult
			if ar == nil {
				continue
			}
			switch ar.Status {
			case "skipped":
				continue
			case "failure":
				msg := ar.Message
				if msg == "" {
					msg = "no message"
				}
				return nil, &MultimodalAnalysisError{Message: fmt.Sprintf("%s/%s: llm_analyze_result.status='failure' (%s)", kindRoot(m.kind), id, msg)}
			case "success":
				// continue below
			default:
				continue
			}
			name := sanitizeMMText(ar.Name)
			description := sanitizeMMText(ar.Description)
			equationBody := sanitizeMMText(ar.Equation)
			imageType := sanitizeMMText(ar.Type)
			if name == "" {
				return nil, &MultimodalAnalysisError{Message: fmt.Sprintf("%s/%s: success result missing 'name'", kindRoot(m.kind), id)}
			}
			if description == "" {
				return nil, &MultimodalAnalysisError{Message: fmt.Sprintf("%s/%s: success result missing 'description'", kindRoot(m.kind), id)}
			}
			if m.kind == "drawing" && imageType == "" {
				return nil, &MultimodalAnalysisError{Message: fmt.Sprintf("drawings/%s: success result missing 'type'", id)}
			}
			if m.kind == "equation" && equationBody == "" {
				return nil, &MultimodalAnalysisError{Message: fmt.Sprintf("equations/%s: success result missing 'equation'", id)}
			}

			footnotes := make([]string, 0, len(item.Footnotes))
			for _, f := range item.Footnotes {
				f = sanitizeMMText(f)
				if f != "" {
					footnotes = append(footnotes, f)
				}
			}
			footnotesJoined := strings.Join(footnotes, "; ")
			compose := func(desc string) string {
				var head, footnoteLabel string
				switch m.kind {
				case "drawing":
					head = "[Image Name]" + name + "\n[Image Type]" + imageType
					footnoteLabel = "Image Footnotes"
				case "table":
					head = "[Table Name]" + name
					footnoteLabel = "Table Footnotes"
				case "equation":
					head = equationBody + "\n[Equation Name]" + name
					footnoteLabel = "Equation Footnotes"
				}
				sections := []string{head, desc}
				if footnotesJoined != "" {
					sections = append(sections, "["+footnoteLabel+"]"+footnotesJoined)
				}
				return strings.TrimSpace(strings.Join(sections, "\n\n"))
			}

			chunkContent := compose(description)
			tokens := tokenCount(tok, chunkContent)
			if tokens > maxExtractTokens {
				descTokens := tok.Encode(description)
				overflow := tokens - maxExtractTokens
				keep := len(descTokens) - overflow
				if keep < minDescTokens {
					keep = minDescTokens
				}
				if keep > len(descTokens) {
					keep = len(descTokens)
				}
				for {
					truncated := tok.Decode(descTokens[:keep])
					chunkContent = compose(truncated)
					tokens = tokenCount(tok, chunkContent)
					if tokens <= maxExtractTokens || keep <= minDescTokens {
						break
					}
					next := keep - (tokens - maxExtractTokens)
					if next < minDescTokens {
						next = minDescTokens
					}
					if next >= keep {
						next = keep - 1
					}
					if next < minDescTokens {
						keep = minDescTokens
						break
					}
					keep = next
				}
				if tokens > maxExtractTokens {
					return nil, &MultimodalAnalysisError{Message: fmt.Sprintf("%s/%s: multimodal chunk exceeds %d tokens even after truncating description to %d tokens", kindRoot(m.kind), id, maxExtractTokens, minDescTokens)}
				}
			}
			if strings.TrimSpace(chunkContent) == "" {
				continue
			}
			chunk := Chunk{
				ChunkID:         fmt.Sprintf("%s-mm-%s-%03d", docID, m.kind, localIdx),
				ChunkOrderIndex: order,
				Tokens:          tokens,
				Content:         chunkContent,
				FullDocID:       docID,
				FilePath:        filePath,
				Sidecar: &SidecarRef{
					Type: m.kind,
					ID:   id,
					Refs: []SidecarItem{{Type: m.kind, ID: id}},
				},
				Heading:      item.HeadingRef(),
				LLMCacheList: dedupStrings(copyStrings(item.LLMCacheList)),
			}
			out = append(out, chunk)
			order++
		}
	}
	return out, nil
}

func kindRoot(kind string) string {
	switch kind {
	case "drawing":
		return "drawings"
	case "table":
		return "tables"
	default:
		return "equations"
	}
}

func copyStrings(in []string) []string {
	if in == nil {
		return nil
	}
	return append([]string(nil), in...)
}

func sanitizeMMText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' || r >= 0x20 {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}
