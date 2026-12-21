package parser

import (
	"errors"
	"strings"
)

// Extension lists are the single source of truth for engine capabilities.
// They match the compatibility matrix; a format is listed here only when the
// engine can actually extract its content (or, for limited formats, its text).
var (
	textExtensions   = []string{"txt", "log", "conf", "ini", "properties", "sh", "bat", "sql"}
	codeExtensions   = []string{"go", "py", "js", "ts", "jsx", "tsx", "java", "c", "h", "cpp", "hpp", "rs", "php", "rb", "swift", "css", "scss", "less"}
	dataExtensions   = []string{"xml", "json", "jsonl", "csv", "tsv", "yaml", "yml"}
	markupExtensions = []string{"md", "mdx", "rst", "tex", "html", "htm", "xhtml"}
	officeExtensions = []string{"docx", "odt", "ods", "odp", "pptx", "xlsx", "pdf", "epub"}
	imageExtensions  = []string{"png", "jpg", "jpeg", "tiff", "tif", "webp", "bmp", "gif"}
	mailExtensions   = []string{"eml", "mbox"}
)

// ImageExtensions returns the image formats OCR-capable Basic accepts.
func ImageExtensions() []string { return append([]string(nil), imageExtensions...) }

// MailExtensions returns the email formats the Advanced engine supports.
func MailExtensions() []string { return append([]string(nil), mailExtensions...) }

// BasicExtensions reports the plain-text formats the Basic engine targets.
// Basic deliberately handles only readable text and markup; binary office,
// PDF, archive and image formats belong to Advanced or Docling.
func BasicExtensions() []string {
	out := make([]string, 0, len(textExtensions)+len(codeExtensions)+len(dataExtensions)+len(markupExtensions))
	out = append(out, textExtensions...)
	out = append(out, codeExtensions...)
	out = append(out, dataExtensions...)
	out = append(out, markupExtensions...)
	return out
}

// AdvancedExtensions reports the file extensions the Advanced engine targets.
// It covers plain text plus structured office/PDF/EPUB and legacy binary
// formats handled by the local pure-Go library.
func AdvancedExtensions() []string {
	out := append(BasicExtensions(), officeExtensions...)
	out = append(out, "doc", "xls")
	return out
}

// PlainTextExtensions are the formats Basic streams as raw text without markup.
func PlainTextExtensions() []string {
	out := make([]string, 0, len(textExtensions)+len(codeExtensions)+8)
	out = append(out, textExtensions...)
	out = append(out, codeExtensions...)
	out = append(out, "md", "mdx", "rst", "tex")
	out = append(out, "csv", "tsv", "json", "jsonl", "yaml", "yml")
	return out
}

// DoclingExtensions reports Docling's baseline formats plus any deployment
// extras (e.g. legacy Office handled via LibreOffice on the service side).
func DoclingExtensions(extra []string) []string {
	out := []string{"pdf", "docx", "pptx", "xlsx", "md", "html", "xhtml", "epub"}
	out = append(out, imageExtensions...)
	for _, e := range extra {
		e = normalizeExt(e)
		if e != "" && !containsStr(out, e) {
			out = append(out, e)
		}
	}
	return out
}

// BasicSupports reports whether the Basic engine's target capability set
// includes the given (normalized) extension.
func BasicSupports(ext string) bool { return containsStr(BasicExtensions(), normalizeExt(ext)) }

// IsPlainText reports whether Basic extracts the extension as raw text.
func IsPlainText(ext string) bool { return containsStr(PlainTextExtensions(), normalizeExt(ext)) }

// BuiltinEngineSpecs returns the canonical engine specs for the built-in
// engines. Factories are left nil; the wiring layer sets them for engines that
// are implemented.
func BuiltinEngineSpecs(cfg Config) []EngineSpec {
	basicExts := BasicExtensions()
	advExts := append(AdvancedExtensions(), mailExtensions...)
	return []EngineSpec{
		{Name: "basic", Extensions: basicExts},
		{Name: "advanced", Extensions: advExts},
		{
			Name:       "docling",
			Extensions: DoclingExtensions(cfg.Docling.ExtraSuffixes),
			Available: func() error {
				if strings.TrimSpace(cfg.Docling.Endpoint) == "" {
					return errors.New("docling endpoint is not configured")
				}
				return nil
			},
		},
	}
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// normalizeExt lowercases an extension and strips leading/trailing dots.
func normalizeExt(s string) string {
	return strings.ToLower(strings.Trim(strings.TrimSpace(s), "."))
}
