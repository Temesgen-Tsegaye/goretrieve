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

			".pdf":  "docling",
			".png":  "docling",
			".jpg":  "docling",
			".jpeg": "docling",
			".tiff": "docling",
			".tif":  "docling",
			".webp": "docling",
			".bmp":  "docling",
			".gif":  "docling",

			// Legacy Office: Docling (requires LibreOffice on the service side)
			// or the optional local converter.
			".doc": "docling",
			".ppt": "docling",
			".xls": "docling",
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

// normalize lowercases keys/values and ensures routing keys carry a leading dot.
func (c *Config) normalize() {
	if strings.TrimSpace(c.Default) == "" {
		c.Default = "basic"
	}
	c.Default = strings.ToLower(strings.TrimSpace(c.Default))

	norm := make(map[string]string, len(c.Routing))
	for k, v := range c.Routing {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" || k == "." {
			continue
		}
		if !strings.HasPrefix(k, ".") {
			k = "." + k
		}
		norm[k] = strings.ToLower(strings.TrimSpace(v))
	}
	c.Routing = norm

	for i, rule := range c.Rules {
		c.Rules[i] = strings.TrimSpace(rule)
	}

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
}
