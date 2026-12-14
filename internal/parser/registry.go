package parser

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// EngineSpec describes an engine's capabilities and how to construct it.
type EngineSpec struct {
	Name       string
	Extensions []string     // supported extensions (lowercase, no dot)
	Available  func() error // nil means always available
	Factory    func() (Parser, error)
}

// Registry holds engine specs, resolves file paths to engines, and lazily
// instantiates parser instances.
type Registry struct {
	mu      sync.RWMutex
	cfg     Config
	engines map[string]*EngineSpec
	parsers map[string]Parser
}

// NewRegistry returns a Registry backed by cfg. Engine specs must be registered
// before use (see BuiltinEngineSpecs and the app wiring package).
func NewRegistry(cfg Config) *Registry {
	cfg.normalize()
	return &Registry{
		cfg:     cfg,
		engines: map[string]*EngineSpec{},
		parsers: map[string]Parser{},
	}
}

// Register adds an engine spec. It fails on empty or duplicate names.
func (r *Registry) Register(spec EngineSpec) error {
	if strings.TrimSpace(spec.Name) == "" {
		return fmt.Errorf("register: empty engine name")
	}
	s := spec
	s.Extensions = normalizeExts(spec.Extensions)

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.engines[s.Name]; exists {
		return fmt.Errorf("register: engine %q already registered", s.Name)
	}
	r.engines[s.Name] = &s
	return nil
}

// Engines returns the registered engine names in sorted order.
func (r *Registry) Engines() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.engines))
	for n := range r.engines {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Extensions returns a copy of the extensions an engine supports.
func (r *Registry) Extensions(name string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	spec, ok := r.engines[name]
	if !ok {
		return nil
	}
	return append([]string(nil), spec.Extensions...)
}

// Supports reports whether engine name supports the given extension.
func (r *Registry) Supports(name, ext string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	spec, ok := r.engines[name]
	if !ok {
		return false
	}
	return containsStr(spec.Extensions, normalizeExt(ext))
}

// Available returns nil if the engine is usable, otherwise a descriptive error.
func (r *Registry) Available(name string) error {
	r.mu.RLock()
	spec, ok := r.engines[name]
	r.mu.RUnlock()
	if !ok {
		return &UnknownParserError{Parser: name}
	}
	if spec.Available != nil {
		return spec.Available()
	}
	return nil
}

// Parser returns a parser instance for name, constructing it lazily.
func (r *Registry) Parser(name string) (Parser, error) {
	r.mu.RLock()
	if p, ok := r.parsers[name]; ok {
		r.mu.RUnlock()
		return p, nil
	}
	spec, ok := r.engines[name]
	r.mu.RUnlock()
	if !ok {
		return nil, &UnknownParserError{Parser: name}
	}
	if spec.Factory == nil {
		return nil, fmt.Errorf("parser %q has no factory registered", name)
	}
	p, err := spec.Factory()
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.parsers[name] = p
	r.mu.Unlock()
	return p, nil
}

// SelectOptions carries explicit parser choices used when resolving a file.
type SelectOptions struct {
	// Parser is a batch-level override: "", "auto", or an engine name.
	Parser string
	// Fallback overrides the config fallback flag; nil uses config.
	Fallback *bool
	// PerFile is a per-file override map keyed by path (highest priority).
	PerFile map[string]string
}

// Selection reports the parser chosen for a file and why.
type Selection struct {
	File   string `json:"file"`
	Parser string `json:"parser,omitempty"`
	Reason string `json:"reason,omitempty"`
	Err    string `json:"error,omitempty"`
}

// ExtensionOf returns the normalized (lowercase, no dot) extension of path, or
// an error if the path has no recognizable extension.
func ExtensionOf(path string) (string, error) {
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	if ext == "" || ext == "." || ext == base {
		return "", &UnknownExtensionError{Path: path}
	}
	return normalizeExt(ext), nil
}

// Resolve selects an engine for a single file following this precedence:
//
//  1. per-file override
//  2. batch override (unless "auto")
//  3. extension routing
//  4. default parser
//
// When fallback is enabled and the highest-precedence engine is unsupported or
// unavailable, lower-precedence rules are tried in order. When fallback is
// disabled, only the highest-precedence rule is considered and failures return
// a clear error rather than silently switching engines.
func (r *Registry) Resolve(path string, opts SelectOptions) (Selection, error) {
	ext, err := ExtensionOf(path)
	if err != nil {
		return Selection{File: path, Err: err.Error()}, err
	}

	fallback := r.cfg.Fallback.Enabled
	if opts.Fallback != nil {
		fallback = *opts.Fallback
	}

	type candidate struct {
		name   string
		reason string
	}
	var candidates []candidate
	if p := opts.PerFile[path]; p != "" && p != "auto" {
		candidates = append(candidates, candidate{p, "per-file override"})
	}
	if opts.Parser != "" && opts.Parser != "auto" {
		candidates = append(candidates, candidate{opts.Parser, "explicit batch override"})
	}
	if name, ok := r.cfg.Routing["."+ext]; ok {
		candidates = append(candidates, candidate{name, "extension routing"})
	}
	candidates = append(candidates, candidate{r.cfg.Default, "default parser"})

	var firstErr error
	for i, c := range candidates {
		if !fallback && i > 0 {
			break
		}
		if cerr := r.checkUsable(path, c.name, ext); cerr == nil {
			sel := Selection{File: path, Parser: c.name, Reason: c.reason}
			if i > 0 {
				sel.Reason += " (fallback)"
			}
			return sel, nil
		} else if firstErr == nil {
			firstErr = cerr
		}
	}

	sel := Selection{File: path, Err: firstErr.Error()}
	return sel, firstErr
}

// Plan resolves every path and returns a selection per file. Errors are
// recorded per selection rather than aborting the whole batch.
func (r *Registry) Plan(paths []string, opts SelectOptions) []Selection {
	out := make([]Selection, 0, len(paths))
	for _, p := range paths {
		sel, _ := r.Resolve(p, opts)
		out = append(out, sel)
	}
	return out
}

func (r *Registry) checkUsable(path, name, ext string) error {
	r.mu.RLock()
	spec, ok := r.engines[name]
	r.mu.RUnlock()
	if !ok {
		return &UnknownParserError{Parser: name, Path: path}
	}
	if !containsStr(spec.Extensions, normalizeExt(ext)) {
		return &UnsupportedError{Parser: name, Ext: ext, Path: path}
	}
	if spec.Available != nil {
		if err := spec.Available(); err != nil {
			return &UnavailableError{Parser: name, Path: path, Reason: err.Error()}
		}
	}
	return nil
}

func normalizeExts(exts []string) []string {
	seen := make(map[string]bool, len(exts))
	out := make([]string, 0, len(exts))
	for _, e := range exts {
		e = normalizeExt(e)
		if e == "" || seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	return out
}
