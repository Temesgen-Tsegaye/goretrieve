package rag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"goretrieve/internal/chunking"
	"goretrieve/internal/llm"
)

const tableAnalysisPrompt = `You analyze a table extracted from a document for a multimodal RAG index.
Return ONLY a JSON object with this exact shape:
{"name": "short descriptive table name", "description": "concise factual summary of what the table shows, including key values if useful"}`
const equationAnalysisPrompt = `You analyze an equation extracted from a document for a multimodal RAG index.
Return ONLY a JSON object with this exact shape:
{"name": "short descriptive equation name", "description": "what the equation means or represents", "equation": "the equation in LaTeX"}`
const imageAnalysisPrompt = `You analyze an image extracted from a document for a multimodal RAG index.
Return ONLY a JSON object with this exact shape:
{"name": "short descriptive image name", "type": "chart|diagram|photo|screenshot|logo|other", "description": "concise factual description of the image content"}`

type multimodalAnalyzer struct {
	vlm *llm.Client
}

func newMultimodalAnalyzer(vlm *llm.Client) chunking.MultimodalAnalyzer {
	if vlm == nil {
		return nil
	}
	return &multimodalAnalyzer{vlm: vlm}
}

func (a *multimodalAnalyzer) Analyze(ctx context.Context, in chunking.MultimodalAnalyzeInput) (*chunking.AnalyzeResult, error) {
	if a == nil || a.vlm == nil {
		return &chunking.AnalyzeResult{Status: "skipped", Message: "no VLM configured"}, nil
	}
	if err := a.vlm.Available(); err != nil {
		return &chunking.AnalyzeResult{Status: "skipped", Message: err.Error()}, nil
	}
	contextText := buildMMPromptContext(in)
	switch in.Kind {
	case "table":
		if strings.TrimSpace(in.Content) == "" && strings.TrimSpace(in.Caption) == "" {
			return &chunking.AnalyzeResult{Status: "skipped", Message: "table has no content or caption"}, nil
		}
		prompt := contextText + "\nTable content:\n" + truncateRunesString(in.Content, 8000)
		raw, err := a.vlm.Complete(ctx, tableAnalysisPrompt, prompt)
		if err != nil {
			return nil, err
		}
		var parsed struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		if err := parseMMResponse(raw, &parsed); err != nil {
			return nil, err
		}
		parsed.Name = strings.TrimSpace(parsed.Name)
		parsed.Description = strings.TrimSpace(parsed.Description)
		if parsed.Name == "" || parsed.Description == "" {
			return nil, errors.New("table analysis JSON must include name and description")
		}
		return &chunking.AnalyzeResult{
			Status:      "success",
			Name:        truncateRunesString(parsed.Name, 160),
			Description: truncateRunesString(parsed.Description, 1600),
		}, nil
	case "equation":
		if strings.TrimSpace(in.Content) == "" {
			return &chunking.AnalyzeResult{Status: "skipped", Message: "equation has no content"}, nil
		}
		prompt := contextText + "\nEquation (LaTeX):\n" + truncateRunesString(in.Content, 4000)
		raw, err := a.vlm.Complete(ctx, equationAnalysisPrompt, prompt)
		if err != nil {
			return nil, err
		}
		var parsed struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Equation    string `json:"equation"`
		}
		if err := parseMMResponse(raw, &parsed); err != nil {
			return nil, err
		}
		parsed.Name = strings.TrimSpace(parsed.Name)
		parsed.Description = strings.TrimSpace(parsed.Description)
		parsed.Equation = strings.TrimSpace(parsed.Equation)
		if parsed.Equation == "" {
			parsed.Equation = strings.TrimSpace(in.Content)
		}
		if parsed.Name == "" || parsed.Description == "" || parsed.Equation == "" {
			return nil, errors.New("equation analysis JSON must include name, description and equation")
		}
		return &chunking.AnalyzeResult{
			Status:      "success",
			Name:        truncateRunesString(parsed.Name, 160),
			Description: truncateRunesString(parsed.Description, 1600),
			Equation:    truncateRunesString(parsed.Equation, 1600),
		}, nil
	case "drawing":
		if strings.TrimSpace(in.ImagePath) == "" {
			return &chunking.AnalyzeResult{Status: "skipped", Message: "image file path is unavailable"}, nil
		}
		img, err := os.ReadFile(in.ImagePath)
		if err != nil {
			return &chunking.AnalyzeResult{Status: "skipped", Message: "image file unavailable: " + err.Error()}, nil
		}
		mime := strings.TrimSpace(in.MimeType)
		if mime == "" {
			mime = "image/png"
		}
		prompt := contextText + "\nAnalyze the attached image."
		raw, err := a.vlm.CompleteVision(ctx, imageAnalysisPrompt, prompt, img, mime)
		if err != nil {
			return nil, err
		}
		var parsed struct {
			Name        string `json:"name"`
			Type        string `json:"type"`
			Description string `json:"description"`
		}
		if err := parseMMResponse(raw, &parsed); err != nil {
			return nil, err
		}
		parsed.Name = strings.TrimSpace(parsed.Name)
		parsed.Type = strings.TrimSpace(parsed.Type)
		parsed.Description = strings.TrimSpace(parsed.Description)
		if parsed.Name == "" || parsed.Type == "" || parsed.Description == "" {
			return nil, errors.New("image analysis JSON must include name, type and description")
		}
		return &chunking.AnalyzeResult{
			Status:      "success",
			Name:        truncateRunesString(parsed.Name, 160),
			Type:        truncateRunesString(parsed.Type, 80),
			Description: truncateRunesString(parsed.Description, 1600),
		}, nil
	default:
		return &chunking.AnalyzeResult{Status: "skipped", Message: fmt.Sprintf("unsupported modality %q", in.Kind)}, nil
	}
}

func buildMMPromptContext(in chunking.MultimodalAnalyzeInput) string {
	var b strings.Builder
	b.WriteString("Document: " + in.FilePath + "\nItem kind: " + in.Kind + " (" + in.ID + ")")
	if len(in.Headings) > 0 {
		b.WriteString("\nSection headings: " + strings.Join(in.Headings, " > "))
	}
	if strings.TrimSpace(in.Caption) != "" {
		b.WriteString("\nCaption: " + strings.TrimSpace(in.Caption))
	}
	return b.String()
}

func parseMMResponse(raw string, dst any) error {
	text := strings.TrimSpace(raw)
	if idx := strings.Index(text, "{"); idx >= 0 {
		text = text[idx:]
	}
	if idx := strings.LastIndex(text, "}"); idx >= 0 {
		text = text[:idx+1]
	}
	if err := json.Unmarshal([]byte(text), dst); err != nil {
		return fmt.Errorf("parse multimodal analysis JSON: %w", err)
	}
	return nil
}

func truncateRunesString(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}
