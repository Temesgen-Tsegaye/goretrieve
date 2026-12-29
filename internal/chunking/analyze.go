package chunking

import (
	"context"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// analyzeMultimodal runs the configured multimodal analyzer over sidecar
// tables/drawings/equations enabled by process_options. Results are stored on
// the in-memory sidecar and persisted back to the modality JSON files so a
// re-chunk (or paused/resumed ingest) reuses them without another VLM call.
func (p *Pipeline) analyzeMultimodal(ctx context.Context, doc FullDoc, sidecar *Sidecar) error {
	if p.cfg.MultimodalAnalyzer == nil || sidecar == nil {
		return nil
	}
	procOpts, err := ParseProcessOptions(doc.ProcessOptions)
	if err != nil {
		return err
	}
	if !procOpts.Images && !procOpts.Tables && !procOpts.Equations {
		return nil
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
	changed := false
	for _, m := range mods {
		if !m.enabled || len(m.items) == 0 {
			continue
		}
		ids := make([]string, 0, len(m.items))
		for id := range m.items {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			item := m.items[id]
			if item.ID == "" {
				item.ID = id
			}
			if item.LLMAnalyzeResult != nil {
				continue
			}
			in := MultimodalAnalyzeInput{
				DocID:    doc.DocID,
				FilePath: doc.FilePath,
				Kind:     m.kind,
				ID:       item.ID,
				Content:  item.Content,
				Caption:  item.Caption,
				Headings: sidecarHeadings(item),
			}
			if m.kind == "drawing" {
				rawPath := strings.TrimSpace(item.Path)
				if rawPath == "" {
					rawPath = strings.TrimSpace(item.Src)
				}
				if resolved := resolveSidecarAsset(sidecar.ParsedDir, rawPath); resolved != "" {
					in.ImagePath = resolved
					in.MimeType = mime.TypeByExtension(strings.ToLower(filepath.Ext(resolved)))
				}
			}
			res, aerr := p.cfg.MultimodalAnalyzer.Analyze(ctx, in)
			if aerr != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				res = &AnalyzeResult{Status: "failure", Message: aerr.Error()}
			}
			if res == nil {
				continue
			}
			if res.Status == "" {
				res.Status = "failure"
				res.Message = "multimodal analyzer returned an empty status"
			}
			item.LLMAnalyzeResult = res
			m.items[id] = item
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if err := sidecar.SaveAnalysis(); err != nil {
		return fmt.Errorf("chunking: persist multimodal analysis: %w", err)
	}
	return nil
}

func sidecarHeadings(item SidecarObject) []string {
	out := make([]string, 0, len(item.ParentHeadings)+len(item.Section)+1)
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	if h := item.HeadingRef(); h != nil {
		for _, p := range h.ParentHeadings {
			add(p)
		}
		add(h.Heading)
	}
	for _, s := range item.Section {
		add(s)
	}
	return out
}

func resolveSidecarAsset(parsedDir, rawPath string) string {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return ""
	}
	candidates := make([]string, 0, 4)
	if !filepath.IsAbs(rawPath) {
		candidates = append(candidates,
			filepath.Join(parsedDir, "assets", rawPath),
			filepath.Join(parsedDir, rawPath),
		)
	}
	candidates = append(candidates, rawPath)
	for _, cand := range candidates {
		st, err := os.Stat(cand)
		if err == nil && !st.IsDir() {
			if abs, aerr := filepath.Abs(cand); aerr == nil {
				return abs
			}
			return cand
		}
	}
	return ""
}
