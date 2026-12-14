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
	if len(names) != 3 {
		t.Fatalf("expected 3 engines, got %v", names)
	}

	// Basic is wired and instantiable.
	if _, err := reg.Parser("basic"); err != nil {
		t.Errorf("Parser(basic): %v", err)
	}

	// Advanced is wired and instantiable.
	if _, err := reg.Parser("advanced"); err != nil {
		t.Errorf("Parser(advanced): %v", err)
	}

	// Docling resolves by name but has no factory yet.
	if _, err := reg.Parser("docling"); err == nil {
		t.Error("Parser(docling) should report no factory")
	}

	// Unknown parser.
	if _, err := reg.Parser("bogus"); !errors.Is(err, parser.ErrUnknownParser) {
		t.Errorf("Parser(bogus) = %v, want ErrUnknownParser", err)
	}
}
