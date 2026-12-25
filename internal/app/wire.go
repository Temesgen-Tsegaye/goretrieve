// Package app wires the built-in engine specs together with their parser
// factories. It is the single place that knows which engines are implemented.
package app

import (
	"goretrieve/internal/ocr"
	"goretrieve/internal/parser"
	"goretrieve/internal/parser/advanced"
	"goretrieve/internal/parser/basic"
	"goretrieve/internal/parser/docling"
)

// Build assembles a fully wired Registry from the built-in engine specs.
func Build(cfg parser.Config) (*parser.Registry, error) {
	reg := parser.NewRegistry(cfg)
	var ocrClient *ocr.Client
	if cfg.OCR.Enabled {
		ocrClient = ocr.New(cfg.OCR)
	}
	for _, spec := range parser.BuiltinEngineSpecs(cfg) {
		switch spec.Name {
		case "basic":
			spec.Factory = func() (parser.Parser, error) {
				return basic.New(cfg.Limits), nil
			}
		case "advanced":
			spec.Factory = func() (parser.Parser, error) {
				return advanced.New(cfg.Limits), nil
			}
		case "docling":
			spec.Factory = func() (parser.Parser, error) {
				return docling.NewWithOCR(cfg.Docling, cfg.Limits, ocrClient)
			}
		}
		if err := reg.Register(spec); err != nil {
			return nil, err
		}
	}
	return reg, nil
}
