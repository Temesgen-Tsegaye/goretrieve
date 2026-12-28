package parser

import (
	"fmt"
	pathpkg "path"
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

type routingRule struct {
	pattern string
	engine  string
}

func normalizeEngineName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	switch name {
	case "basic", "advanced", "parser":
		return "internal"
	default:
		return name
	}
}

func compileRules(specs []string) []routingRule {
	out := make([]routingRule, 0, len(specs))
	for _, spec := range specs {
		pattern, engine, ok := strings.Cut(spec, ":")
		if !ok {
			continue
		}
		pattern = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(pattern)), ".")
		engine = normalizeEngineName(engine)
		if pattern == "" || engine == "" {
			continue
		}
		if _, err := pathpkg.Match(pattern, "pdf"); err != nil {
			continue
		}
		out = append(out, routingRule{pattern: pattern, engine: engine})
	}
	return out
}

// Registry holds engine specs, resolves file paths to engines, and lazily
// instantiates parser instances.
type Registry struct {
	mu      sync.RWMutex
	cfg     Config
	engines map[string]*EngineSpec
	parsers map[string]Parser
	rules   []routingRule
}

// NewRegistry returns a Registry backed by cfg. Engine specs must be registered
// before use (see BuiltinEngineSpecs and the app wiring package).
func NewRegistry(cfg Config) *Registry {
	cfg.normalize()
	return &Registry{
		cfg:     cfg,
		engines: map[string]*EngineSpec{},
		parsers: map[string]Parser{},
		rules:   compileRules(cfg.Rules),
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
	// Routing overrides the registry's active routing snapshot for this
	// resolution (used for per-project routing stored in the database).
	Routing *RoutingConfig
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
//  3. ordered routing rules (first matching pattern wins)
//  4. exact extension routing
//  5. default parser
//
// When fallback is enabled and the highest-precedence engine is unsupported or
// unavailable, later rules are tried in order, followed by any other registered
// engine that supports the extension. When fallback is disabled, only the
// highest-precedence rule is considered and failures return a clear error
// rather than silently switching engines.
func (r *Registry) Resolve(path string, opts SelectOptions) (Selection, error) {
	ext, err := ExtensionOf(path)
	if err != nil {
		return Selection{File: path, Err: err.Error()}, err
	}

	r.mu.RLock()
	cfg := r.cfg
	rules := append([]routingRule(nil), r.rules...)
	r.mu.RUnlock()
	if opts.Routing != nil {
		rc := normalizeRouting(*opts.Routing)
		cfg.Default = rc.Default
		cfg.Routing = rc.Routing
		cfg.Rules = rc.Rules
		cfg.Fallback = rc.Fallback
		rules = compileRules(rc.Rules)
	}

	fallback := cfg.Fallback.Enabled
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
	for _, rule := range rules {
		if matched, _ := pathpkg.Match(rule.pattern, ext); matched {
			candidates = append(candidates, candidate{rule.engine, "routing rule"})
		}
	}
	if name, ok := cfg.Routing["."+ext]; ok {
		candidates = append(candidates, candidate{name, "extension routing"})
	}
	candidates = append(candidates, candidate{cfg.Default, "default parser"})

	if fallback {
		// If the configured candidates cannot handle the file (for example a
		// PDF routed to an unavailable Docling service after Basic became
		// text-only), fall back to another registered engine that advertises
		// the extension.
		seen := make(map[string]bool, len(candidates))
		for _, c := range candidates {
			seen[c.name] = true
		}
		for _, name := range r.Engines() {
			if seen[name] || !r.Supports(name, ext) {
				continue
			}
			candidates = append(candidates, candidate{name, "compatible parser"})
			seen[name] = true
		}
	}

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

// RoutingConfig is the mutable parser-routing subset of Config. It is stored
// in the KV database and exposed through the HTTP API and CLI.
type RoutingConfig struct {
	Default  string            `yaml:"default" json:"default"`
	Routing  map[string]string `yaml:"routing" json:"routing"`
	Rules    []string          `yaml:"rules" json:"rules"`
	Fallback FallbackConfig    `yaml:"fallback" json:"fallback"`
}

// RoutingConfig returns a deep copy of the current routing settings.
func (r *Registry) RoutingConfig() RoutingConfig {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cfg.RoutingConfig()
}

// RoutingConfig extracts the routing subset from a parser configuration.
func (c Config) RoutingConfig() RoutingConfig {
	return normalizeRouting(RoutingConfig{
		Default:  c.Default,
		Routing:  cloneRouting(c.Routing),
		Rules:    append([]string(nil), c.Rules...),
		Fallback: c.Fallback,
	})
}

// normaliseRouting normalises user-supplied routing settings without mutating
// unrelated parser configuration.
func normalizeRouting(rc RoutingConfig) RoutingConfig {
	rc.Default = normalizeEngineName(rc.Default)
	if rc.Default == "" {
		rc.Default = "internal"
	}
	norm := make(map[string]string, len(rc.Routing))
	for k, v := range rc.Routing {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" || k == "." {
			continue
		}
		if !strings.HasPrefix(k, ".") {
			k = "." + k
		}
		norm[k] = normalizeEngineName(v)
	}
	rc.Routing = norm
	rules := make([]string, 0, len(rc.Rules))
	for _, rule := range rc.Rules {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			continue
		}
		if pattern, engine, ok := strings.Cut(rule, ":"); ok {
			rule = strings.TrimSpace(pattern) + ":" + normalizeEngineName(engine)
		}
		rules = append(rules, rule)
	}
	rc.Rules = rules
	return rc
}

func cloneRouting(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ValidateRoutingConfig checks routing settings against the registered
// engines without changing the live registry.
func (r *Registry) ValidateRoutingConfig(rc RoutingConfig) (RoutingConfig, error) {
	rc = normalizeRouting(rc)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if err := r.validateRoutingLocked(rc); err != nil {
		return rc, err
	}
	return rc, nil
}

func (r *Registry) validateRoutingLocked(rc RoutingConfig) error {
	if _, ok := r.engines[rc.Default]; !ok {
		return fmt.Errorf("parser routing: unknown default engine %q", rc.Default)
	}
	for ext, name := range rc.Routing {
		if name == "" {
			return fmt.Errorf("parser routing: empty engine for extension %q", ext)
		}
		if _, ok := r.engines[name]; !ok {
			return fmt.Errorf("parser routing: unknown engine %q for extension %q", name, ext)
		}
	}
	for _, spec := range rc.Rules {
		pattern, engine, ok := strings.Cut(spec, ":")
		if !ok {
			return fmt.Errorf("parser routing: invalid rule %q (want pattern:engine)", spec)
		}
		pattern = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(pattern)), ".")
		engine = normalizeEngineName(engine)
		if pattern == "" || engine == "" {
			return fmt.Errorf("parser routing: invalid rule %q (want pattern:engine)", spec)
		}
		if _, err := pathpkg.Match(pattern, "pdf"); err != nil {
			return fmt.Errorf("parser routing: invalid rule pattern %q: %w", pattern, err)
		}
		if _, ok := r.engines[engine]; !ok {
			return fmt.Errorf("parser routing: unknown engine %q in rule %q", engine, spec)
		}
	}
	return nil
}

// SetRoutingConfig validates and applies routing settings atomically. The
// persisted parser instances and engine specs are left untouched.
func (r *Registry) SetRoutingConfig(rc RoutingConfig) error {
	rc = normalizeRouting(rc)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.validateRoutingLocked(rc); err != nil {
		return err
	}
	r.cfg.Default = rc.Default
	r.cfg.Routing = cloneRouting(rc.Routing)
	r.cfg.Rules = append([]string(nil), rc.Rules...)
	r.cfg.Fallback = rc.Fallback
	r.rules = compileRules(rc.Rules)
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
