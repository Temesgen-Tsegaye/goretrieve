package app

import (
	"errors"
	"testing"

	"goretrieve/internal/parser"
)

func TestBuild(t *testing.T) {
	reg, err := Build(parser.Default())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	names := reg.Engines()
	if len(names) != 2 {
		t.Fatalf("expected 2 engines, got %v", names)
	}

	// Basic is wired and instantiable.
	if _, err := reg.Parser("internal"); err != nil {
		t.Errorf("Parser(internal): %v", err)
	}

	// Advanced is wired and instantiable.
	if _, err := reg.Parser("internal"); err != nil {
		t.Errorf("Parser(internal): %v", err)
	}

	// Docling is wired but requires a configured endpoint.
	if _, err := reg.Parser("docling"); err == nil {
		t.Error("Parser(docling) should fail without an endpoint")
	}

	cfg := parser.Default()
	cfg.Docling.Endpoint = "http://localhost:5001"
	reg, err = Build(cfg)
	if err != nil {
		t.Fatalf("build with docling: %v", err)
	}
	if _, err := reg.Parser("docling"); err != nil {
		t.Errorf("Parser(docling) with endpoint: %v", err)
	}

	// Unknown parser.
	if _, err := reg.Parser("bogus"); !errors.Is(err, parser.ErrUnknownParser) {
		t.Errorf("Parser(bogus) = %v, want ErrUnknownParser", err)
	}
}
