package parser

import (
	"errors"
	"testing"
)

func mustRegistry(t *testing.T, cfg Config) *Registry {
	t.Helper()
	reg := NewRegistry(cfg)
	for _, s := range BuiltinEngineSpecs(cfg) {
		if err := reg.Register(s); err != nil {
			t.Fatalf("register %s: %v", s.Name, err)
		}
	}
	return reg
}

func doclingCfg() Config {
	cfg := Default()
	cfg.Docling.Endpoint = "http://localhost:5001"
	return cfg
}

func TestExtensionOf(t *testing.T) {
	cases := []struct {
		path string
		ext  string
		err  bool
	}{
		{"report.pdf", "pdf", false},
		{"notes.TXT", "txt", false},
		{"archive.tar.gz", "gz", false},
		{"path/to/policy.Docx", "docx", false},
		{"Makefile", "", true},
		{".gitignore", "", true},
	}
	for _, c := range cases {
		got, err := ExtensionOf(c.path)
		if c.err {
			if err == nil {
				t.Errorf("ExtensionOf(%q) expected error, got %q", c.path, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ExtensionOf(%q) unexpected error: %v", c.path, err)
			continue
		}
		if got != c.ext {
			t.Errorf("ExtensionOf(%q) = %q, want %q", c.path, got, c.ext)
		}
	}
}

func TestResolvePrecedence(t *testing.T) {
	cfg := doclingCfg()
	cfg.Routing[".txt"] = "internal"
	reg := mustRegistry(t, cfg)

	// Per-file override wins over batch override and routing.
	sel, err := reg.Resolve("a.txt", SelectOptions{
		Parser:  "internal",
		PerFile: map[string]string{"a.txt": "internal"},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sel.Parser != "internal" || sel.Reason != "per-file override" {
		t.Fatalf("got %q (%s), want parser (per-file override)", sel.Parser, sel.Reason)
	}

	// Batch override wins over routing.
	sel, err = reg.Resolve("a.txt", SelectOptions{Parser: "internal"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sel.Parser != "internal" || sel.Reason != "explicit batch override" {
		t.Fatalf("got %q (%s), want parser (explicit batch override)", sel.Parser, sel.Reason)
	}

	// "auto" defers to extension routing.
	sel, err = reg.Resolve("a.txt", SelectOptions{Parser: "auto"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sel.Parser != "internal" || sel.Reason != "extension routing" {
		t.Fatalf("got %q (%s), want parser (extension routing)", sel.Parser, sel.Reason)
	}
}

func TestResolveDefault(t *testing.T) {
	reg := mustRegistry(t, doclingCfg())
	sel, err := reg.Resolve("notes.txt", SelectOptions{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sel.Parser != "internal" || sel.Reason != "default parser" {
		t.Fatalf("got %q (%s), want parser (default parser)", sel.Parser, sel.Reason)
	}
}

func TestResolveUnsupported(t *testing.T) {
	reg := mustRegistry(t, doclingCfg())
	_, err := reg.Resolve("image.png", SelectOptions{Parser: "internal"})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("want ErrUnsupported, got %v", err)
	}
}

func TestResolveUnavailable(t *testing.T) {
	cfg := Default() // no docling endpoint
	reg := mustRegistry(t, cfg)
	_, err := reg.Resolve("report.pdf", SelectOptions{})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}
}

func TestResolveUnknownParser(t *testing.T) {
	reg := mustRegistry(t, doclingCfg())
	_, err := reg.Resolve("a.txt", SelectOptions{Parser: "bogus"})
	if !errors.Is(err, ErrUnknownParser) {
		t.Fatalf("want ErrUnknownParser, got %v", err)
	}
}

func TestResolveFallbackEnabled(t *testing.T) {
	cfg := Default() // docling unavailable; default is parser
	cfg.Default = "internal"
	cfg.Fallback.Enabled = true
	reg := mustRegistry(t, cfg)

	// .pdf routes to docling (unavailable) -> falls back to default parser.
	sel, err := reg.Resolve("report.pdf", SelectOptions{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sel.Parser != "internal" || sel.Reason != "default parser (fallback)" {
		t.Fatalf("got %q (%s), want parser (default parser (fallback))", sel.Parser, sel.Reason)
	}

	// Batch override to docling (unsupported for .txt) -> falls back to routing.
	cfg2 := doclingCfg()
	cfg2.Routing[".txt"] = "internal"
	cfg2.Fallback.Enabled = true
	reg2 := mustRegistry(t, cfg2)
	sel, err = reg2.Resolve("a.txt", SelectOptions{Parser: "docling"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sel.Parser != "internal" || sel.Reason != "extension routing (fallback)" {
		t.Fatalf("got %q (%s), want parser (extension routing (fallback))", sel.Parser, sel.Reason)
	}
}

func TestResolveFallbackReachesCompatibleLocalParser(t *testing.T) {
	cfg := Default() // docling unavailable, default parser (text-only)
	cfg.Fallback.Enabled = true
	reg := mustRegistry(t, cfg)

	sel, err := reg.Resolve("report.pdf", SelectOptions{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sel.Parser != "internal" || sel.Reason != "default parser (fallback)" {
		t.Fatalf("got %q (%s), want parser (default parser (fallback))", sel.Parser, sel.Reason)
	}

	cfg.Fallback.Enabled = false
	reg = mustRegistry(t, cfg)
	if _, err := reg.Resolve("report.pdf", SelectOptions{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("fallback off: got %v, want ErrUnavailable", err)
	}
}

func TestResolveFallbackDisabledNoSilentSwitch(t *testing.T) {
	cfg := Default() // fallback disabled by default
	reg := mustRegistry(t, cfg)
	_, err := reg.Resolve("report.pdf", SelectOptions{})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable with fallback disabled, got %v", err)
	}
}

func TestPlan(t *testing.T) {
	reg := mustRegistry(t, doclingCfg())
	got := reg.Plan([]string{"report.pdf", "policy.docx", "notes.txt"}, SelectOptions{})
	if len(got) != 3 {
		t.Fatalf("got %d selections, want 3", len(got))
	}
	want := []struct{ parser, reason string }{
		{"docling", "extension routing"},
		{"internal", "extension routing"},
		{"internal", "default parser"},
	}
	for i, w := range want {
		if got[i].Parser != w.parser || got[i].Reason != w.reason {
			t.Errorf("plan[%d] = %q (%s), want %q (%s)", i, got[i].Parser, got[i].Reason, w.parser, w.reason)
		}
	}
}

func TestResolveMatchesSpecExample(t *testing.T) {
	reg := mustRegistry(t, doclingCfg())
	sel, err := reg.Resolve("report.pdf", SelectOptions{Parser: "docling"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sel.Parser != "docling" || sel.Reason != "explicit batch override" {
		t.Fatalf("got %q (%s), want docling (explicit batch override)", sel.Parser, sel.Reason)
	}
}

func TestResolveIgnoresFilenameHint(t *testing.T) {
	reg := mustRegistry(t, doclingCfg())
	// A bracketed engine name is just part of the filename now; .pdf follows
	// the configured extension routing.
	sel, err := reg.Resolve("report.[parser].pdf", SelectOptions{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sel.Parser != "docling" || sel.Reason != "extension routing" {
		t.Fatalf("got %q (%s), want docling (extension routing)", sel.Parser, sel.Reason)
	}
}

func TestResolveOrderedRules(t *testing.T) {
	cfg := doclingCfg()
	cfg.Rules = []string{
		"doc*:parser",
		"pdf:parser",
		"*:parser",
	}
	reg := mustRegistry(t, cfg)

	cases := []struct {
		file, parser, reason string
	}{
		{"report.docx", "internal", "routing rule"},
		{"report.pdf", "internal", "routing rule"},
		{"notes.txt", "internal", "routing rule"},
	}
	for _, c := range cases {
		sel, err := reg.Resolve(c.file, SelectOptions{})
		if err != nil {
			t.Errorf("resolve %s: %v", c.file, err)
			continue
		}
		if sel.Parser != c.parser || sel.Reason != c.reason {
			t.Errorf("%s = %q (%s), want %q (%s)", c.file, sel.Parser, sel.Reason, c.parser, c.reason)
		}
	}
}

func TestResolveRuleOrderAndFallback(t *testing.T) {
	cfg := doclingCfg()
	cfg.Rules = []string{"pdf:docling", "pdf:parser", "*:parser"}
	reg := mustRegistry(t, cfg)

	sel, err := reg.Resolve("report.pdf", SelectOptions{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sel.Parser != "docling" {
		t.Errorf("first matching rule = %q, want docling", sel.Parser)
	}

	cfg.Docling.Endpoint = ""
	reg = mustRegistry(t, cfg)
	_, err = reg.Resolve("report.pdf", SelectOptions{})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable with fallback off, got %v", err)
	}

	cfg.Fallback.Enabled = true
	reg = mustRegistry(t, cfg)
	sel, err = reg.Resolve("report.pdf", SelectOptions{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sel.Parser != "internal" || sel.Reason != "routing rule (fallback)" {
		t.Fatalf("got %q (%s), want parser (routing rule (fallback))", sel.Parser, sel.Reason)
	}
}
