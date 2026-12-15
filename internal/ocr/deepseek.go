// Package ocr implements an optional vision-model OCR fallback for images and
// scanned PDFs. It speaks the OpenAI-compatible chat-completions protocol and
// defaults to DeepSeek's multimodal model.
package ocr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"goretrieve/internal/parser"
)

const (
	defaultPrompt = "Transcribe all readable text from this image exactly as it appears. " +
		"Preserve numbers, dates, names, and table-like layout. Output only the transcribed text."
	maxResponseBytes = 8 << 20
)

// Client calls a vision-capable chat-completions endpoint to transcribe images.
type Client struct {
	cfg  parser.OCRConfig
	key  string
	http *http.Client
}

// New returns an OCR client. It does not fail when the API key is missing;
// Available reports that condition so callers can disable OCR gracefully.
func New(cfg parser.OCRConfig) *Client {
	key := strings.TrimSpace(cfg.APIKey)
	if key == "" && cfg.APIKeyEnv != "" {
		key = strings.TrimSpace(os.Getenv(cfg.APIKeyEnv))
	}
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	return &Client{cfg: cfg, key: key, http: &http.Client{Timeout: timeout}}
}

// Available reports whether OCR is enabled and fully configured.
func (c *Client) Available() error {
	if c == nil {
		return errors.New("ocr is not configured")
	}
	if !c.cfg.Enabled {
		return errors.New("ocr is disabled")
	}
	if c.cfg.Provider != "" && c.cfg.Provider != "deepseek" {
		return fmt.Errorf("ocr provider %q is not supported", c.cfg.Provider)
	}
	if c.key == "" {
		env := c.cfg.APIKeyEnv
		if env == "" {
			env = "DEEPSEEK_API_KEY"
		}
		return fmt.Errorf("ocr API key is missing (set %s or ocr.api_key)", env)
	}
	if c.cfg.BaseURL == "" || c.cfg.Model == "" {
		return errors.New("ocr base_url/model is not configured")
	}
	return nil
}

// Provider returns the configured provider name.
func (c *Client) Provider() string {
	if c == nil || c.cfg.Provider == "" {
		return "ocr"
	}
	return c.cfg.Provider
}

// PageText is the transcribed text of one rendered PDF page.
type PageText struct {
	Page int
	Text string
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// ExtractImage transcribes a single image file.
func (c *Client) ExtractImage(ctx context.Context, imagePath string) (string, error) {
	if err := c.Available(); err != nil {
		return "", err
	}
	st, err := os.Stat(imagePath)
	if err != nil {
		return "", err
	}
	if c.cfg.MaxImageBytes > 0 && st.Size() > c.cfg.MaxImageBytes {
		return "", fmt.Errorf("ocr: image %s exceeds limit %d bytes", imagePath, c.cfg.MaxImageBytes)
	}
	data, err := os.ReadFile(imagePath)
	if err != nil {
		return "", err
	}
	mime := mimeForPath(imagePath)
	dataURL := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
	return c.chat(ctx, defaultPrompt, dataURL)
}

func (c *Client) chat(ctx context.Context, prompt, imageDataURL string) (string, error) {
	reqBody := chatRequest{
		Model: c.cfg.Model,
		Messages: []chatMessage{{
			Role: "user",
			Content: []contentPart{
				{Type: "text", Text: prompt},
				{Type: "image_url", ImageURL: &imageURL{URL: imageDataURL}},
			},
		}},
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(c.cfg.BaseURL, "/")
	endpoint := base + "/chat/completions"
	if strings.HasSuffix(base, "/v1") {
		endpoint = base + "/chat/completions"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("ocr request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("ocr: API returned %s: %s", resp.Status, truncate(string(body), 400))
	}
	var out chatResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("ocr: decode response: %w", err)
	}
	if out.Error != nil && out.Error.Message != "" {
		return "", fmt.Errorf("ocr: %s", out.Error.Message)
	}
	if len(out.Choices) == 0 {
		return "", errors.New("ocr: empty response")
	}
	return strings.TrimSpace(out.Choices[0].Message.Content), nil
}

// ExtractPDF renders up to MaxPages pages with pdftoppm (optional external
// tool) and OCRs each rendered page. It returns fewer pages if the PDF has
// fewer pages than MaxPages.
func (c *Client) ExtractPDF(ctx context.Context, pdfPath string) ([]PageText, error) {
	if err := c.Available(); err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		return nil, errors.New("ocr: pdftoppm is required for scanned PDF OCR")
	}
	tmp, err := os.MkdirTemp("", "goretrieve-ocr-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	maxPages := c.cfg.MaxPages
	if maxPages <= 0 {
		maxPages = 2
	}
	dpi := c.cfg.RenderDPI
	if dpi <= 0 {
		dpi = 150
	}
	prefix := filepath.Join(tmp, "page")
	args := []string{
		"-png", "-r", strconv.Itoa(dpi),
		"-f", "1", "-l", strconv.Itoa(maxPages),
		pdfPath, prefix,
	}
	cmd := exec.CommandContext(ctx, "pdftoppm", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ocr: render PDF: %v: %s", err, truncate(string(out), 300))
	}
	matches, err := filepath.Glob(prefix + "-*.png")
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	if len(matches) == 0 {
		return nil, errors.New("ocr: PDF rendered no pages")
	}
	pages := make([]PageText, 0, len(matches))
	for i, imagePath := range matches {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		text, err := c.ExtractImage(ctx, imagePath)
		if err != nil {
			return nil, fmt.Errorf("ocr: page %d: %w", i+1, err)
		}
		pages = append(pages, PageText{Page: i + 1, Text: text})
	}
	return pages, nil
}

func mimeForPath(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".bmp":
		return "image/bmp"
	case ".tif", ".tiff":
		return "image/tiff"
	default:
		return "image/png"
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
