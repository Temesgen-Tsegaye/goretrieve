package parser

import (
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config is the parser configuration loaded from YAML (rag.yaml).
type Config struct {
	Default   string            `yaml:"default" json:"default"`
	Routing   map[string]string `yaml:"routing" json:"routing"` // ".ext" -> engine
	Rules     []string          `yaml:"rules" json:"rules"`     // ordered "pattern:engine" rules
	Fallback  FallbackConfig    `yaml:"fallback" json:"fallback"`
	Limits    LimitsConfig      `yaml:"limits" json:"limits"`
	Docling   DoclingConfig     `yaml:"docling" json:"docling"`
	Converter ConverterConfig   `yaml:"converter" json:"converter"`
	OCR       OCRConfig         `yaml:"ocr" json:"ocr"`
}

// OCRConfig configures the optional vision-model OCR fallback used for images
// and scanned PDFs when Docling is unavailable. It speaks the OpenAI-compatible
// chat-completions protocol (DeepSeek by default).
type OCRConfig struct {
	Enabled        bool   `yaml:"enabled" json:"enabled"`
	Provider       string `yaml:"provider" json:"provider"` // "deepseek"
	BaseURL        string `yaml:"base_url" json:"base_url"`
	Model          string `yaml:"model" json:"model"`
	APIKey         string `yaml:"api_key" json:"api_key"`
	APIKeyEnv      string `yaml:"api_key_env" json:"api_key_env"`
	TimeoutSeconds int    `yaml:"timeout_seconds" json:"timeout_seconds"`
	MaxImageBytes  int64  `yaml:"max_image_bytes" json:"max_image_bytes"`
	MaxPages       int    `yaml:"max_pages" json:"max_pages"`
	RenderDPI      int    `yaml:"render_dpi" json:"render_dpi"`
}

// FallbackConfig controls whether routing silently falls back to a lower
// precedence rule when the selected engine is unsupported or unavailable.
type FallbackConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
}

// LimitsConfig bounds resource usage during parsing. A zero value disables the
// corresponding limit.
type LimitsConfig struct {
	MaxFileBytes  int64 `yaml:"max_file_bytes" json:"max_file_bytes"`
	MaxBlocks     int   `yaml:"max_blocks" json:"max_blocks"`
	MaxBlockBytes int   `yaml:"max_block_bytes" json:"max_block_bytes"`
	MaxPages      int   `yaml:"max_pages" json:"max_pages"`
}

// DoclingConfig configures the external Docling HTTP service.
type DoclingConfig struct {
	Endpoint      string   `yaml:"endpoint" json:"endpoint"`
	APIKey        string   `yaml:"api_key" json:"api_key"`
	ExtraSuffixes []string `yaml:"extra_suffixes" json:"extra_suffixes"` // e.g. doc,ppt,xls

	// Mode is "sync" (default), "async", or "auto". Auto uses the synchronous
	// endpoint first and switches to asynchronous submission when the service
	// does not expose it.
	Mode string `yaml:"mode" json:"mode"`
	// TimeoutSeconds bounds a single HTTP request and the total asynchronous
	// conversion wait. Zero uses the default.
	TimeoutSeconds int `yaml:"timeout_seconds" json:"timeout_seconds"`
	// PollIntervalMillis controls asynchronous status polling. Zero uses the
	// default.
	PollIntervalMillis int `yaml:"poll_interval_ms" json:"poll_interval_ms"`
	// MaxResponseBytes bounds the Docling JSON response. Zero uses the default.
	MaxResponseBytes int64 `yaml:"max_response_bytes" json:"max_response_bytes"`
	// CacheEnabled reuses successful Docling responses for identical inputs,
	// endpoints and options. Defaults to true.
	CacheEnabled bool `yaml:"cache_enabled" json:"cache_enabled"`
	// CacheDir overrides the default user cache directory.
	CacheDir string `yaml:"cache_dir" json:"cache_dir"`
	// Options are passed through to Docling's ConvertDocumentsOptions.
	Options map[string]any `yaml:"options" json:"options"`
}

// ConverterConfig configures the optional LibreOffice converter for legacy
// binary Office formats (.doc/.ppt/.xls/.rtf).
type ConverterConfig struct {
	Enabled        bool   `yaml:"enabled" json:"enabled"`
	Path           string `yaml:"path" json:"path"` // empty searches PATH
	TimeoutSeconds int    `yaml:"timeout_seconds" json:"timeout_seconds"`
}

// Default returns the recommended routing configuration. Text, code, config and
// data formats fall through to the basic engine; structured formats use the
// Go-native advanced engine; PDFs and images use Docling.
func Default() Config {
	return Config{
		Default: "basic",
		Routing: map[string]string{
			".md":    "advanced",
			".mdx":   "advanced",
			".html":  "advanced",
			".htm":   "advanced",
			".xhtml": "advanced",
			".csv":   "advanced",
			".tsv":   "advanced",
			".docx":  "advanced",
			".odt":   "advanced",
			".ods":   "advanced",
			".odp":   "advanced",
			".pptx":  "advanced",
			".xlsx":  "advanced",
			".epub":  "advanced",
			".eml":   "advanced",
			".mbox":  "advanced",

			".pdf":  "docling",
			".png":  "docling",
			".jpg":  "docling",
			".jpeg": "docling",
			".tiff": "docling",
			".tif":  "docling",
			".webp": "docling",
			".bmp":  "docling",
			".gif":  "docling",

			// Legacy Office: .doc/.xls have a pure-Go library parser; .ppt/.rtf
			// need Docling/LibreOffice or the optional local converter.
			".doc": "advanced",
			".ppt": "docling",
			".xls": "advanced",
			".rtf": "docling",
		},
		Fallback: FallbackConfig{Enabled: false},
		Limits: LimitsConfig{
			MaxFileBytes:  512 << 20, // 512 MiB
			MaxBlockBytes: 1 << 20,   // 1 MiB per block
		},
		Docling: DoclingConfig{
			Mode:               "sync",
			TimeoutSeconds:     300,
			PollIntervalMillis: 1000,
			MaxResponseBytes:   256 << 20, // 256 MiB
			CacheEnabled:       true,
		},
		Converter: ConverterConfig{
			TimeoutSeconds: 120,
		},
		OCR: OCRConfig{
			Provider:       "deepseek",
			BaseURL:        "https://api.deepseek.com",
			Model:          "deepseek-flash",
			APIKeyEnv:      "DEEPSEEK_API_KEY",
			TimeoutSeconds: 120,
			MaxImageBytes:  10 << 20,
			MaxPages:       2,
			RenderDPI:      150,
		},
	}
}

// Load reads a YAML configuration file, applying it over the defaults.
func Load(path string) (Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	cfg.normalize()
	return cfg, nil
}

// SetRoutingConfig replaces only the routing settings in c.
func (c *Config) SetRoutingConfig(rc RoutingConfig) {
	rc = normalizeRouting(rc)
	c.Default = rc.Default
	c.Routing = cloneRouting(rc.Routing)
	c.Rules = append([]string(nil), rc.Rules...)
	c.Fallback = rc.Fallback
}

// normalize lowercases keys/values and ensures routing keys carry a leading dot.
func (c *Config) normalize() {
	if strings.TrimSpace(c.Default) == "" {
		c.Default = "basic"
	}
	c.Default = strings.ToLower(strings.TrimSpace(c.Default))

	rc := normalizeRouting(RoutingConfig{
		Default:  c.Default,
		Routing:  c.Routing,
		Rules:    c.Rules,
		Fallback: c.Fallback,
	})
	c.Default = rc.Default
	c.Routing = rc.Routing
	c.Rules = rc.Rules
	c.Fallback = rc.Fallback

	for i, s := range c.Docling.ExtraSuffixes {
		c.Docling.ExtraSuffixes[i] = normalizeExt(s)
	}

	c.Docling.Endpoint = strings.TrimRight(strings.TrimSpace(c.Docling.Endpoint), "/")
	c.Docling.Mode = strings.ToLower(strings.TrimSpace(c.Docling.Mode))
	c.Docling.CacheDir = strings.TrimSpace(c.Docling.CacheDir)
	if c.Docling.Mode == "" {
		c.Docling.Mode = "sync"
	}
	if c.Docling.TimeoutSeconds <= 0 {
		c.Docling.TimeoutSeconds = 300
	}
	if c.Docling.PollIntervalMillis <= 0 {
		c.Docling.PollIntervalMillis = 1000
	}
	if c.Docling.MaxResponseBytes <= 0 {
		c.Docling.MaxResponseBytes = 256 << 20
	}

	c.Converter.Path = strings.TrimSpace(c.Converter.Path)
	if c.Converter.TimeoutSeconds <= 0 {
		c.Converter.TimeoutSeconds = 120
	}

	c.OCR.Provider = strings.ToLower(strings.TrimSpace(c.OCR.Provider))
	if c.OCR.Provider == "" {
		c.OCR.Provider = "deepseek"
	}
	c.OCR.BaseURL = strings.TrimRight(strings.TrimSpace(c.OCR.BaseURL), "/")
	if c.OCR.BaseURL == "" {
		c.OCR.BaseURL = "https://api.deepseek.com"
	}
	c.OCR.Model = strings.TrimSpace(c.OCR.Model)
	if c.OCR.Model == "" {
		c.OCR.Model = "deepseek-flash"
	}
	c.OCR.APIKey = strings.TrimSpace(c.OCR.APIKey)
	c.OCR.APIKeyEnv = strings.TrimSpace(c.OCR.APIKeyEnv)
	if c.OCR.APIKeyEnv == "" {
		c.OCR.APIKeyEnv = "DEEPSEEK_API_KEY"
	}
	if c.OCR.TimeoutSeconds <= 0 {
		c.OCR.TimeoutSeconds = 120
	}
	if c.OCR.MaxImageBytes <= 0 {
		c.OCR.MaxImageBytes = 10 << 20
	}
	if c.OCR.MaxPages <= 0 {
		c.OCR.MaxPages = 2
	}
	if c.OCR.RenderDPI <= 0 {
		c.OCR.RenderDPI = 150
	}
}
