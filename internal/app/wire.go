// Package app wires the built-in engine specs together with their parser
// factories. It is the single place that knows which engines are implemented.
package app

import (
	"goretrieve/internal/parser"
	"goretrieve/internal/parser/advanced"
	"goretrieve/internal/parser/basic"
)

// Build assembles a fully wired Registry from the built-in engine specs.
func Build(cfg parser.Config) (*parser.Registry, error) {
	reg := parser.NewRegistry(cfg)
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
			// Implemented in a later stage; routing still resolves the name
			// but instantiating it reports "no factory".
			spec.Factory = nil
		}
		if err := reg.Register(spec); err != nil {
			return nil, err
		}
	}
	return reg, nil
}
