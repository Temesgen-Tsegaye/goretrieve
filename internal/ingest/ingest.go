// Package ingest orchestrates parsing a batch of files: it expands input
// paths, resolves a parser per file, streams content blocks to JSONL output,
// and records document metadata.
package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"goretrieve/internal/parser"
)

// Options configures an ingest run.
type Options struct {
	Registry *parser.Registry

	// OutputDir receives <doc_id>.jsonl and <doc_id>.meta.json files.
	OutputDir string
	// Overwrite allows replacing existing output files.
	Overwrite bool
	// Workers is the number of concurrent file parsers. Values below 1 mean 1.
	Workers int
	// Recursive walks subdirectories of directory inputs.
	Recursive bool
	// Parser is a batch-level parser override: "", "auto", or an engine name.
	Parser string
	// Fallback overrides the config fallback flag; nil uses config.
	Fallback *bool
	// PerFile maps individual paths to parser names.
	PerFile map[string]string
	// DryRun resolves and reports selections without parsing or writing.
	DryRun bool
	// DocID generates a document id from an absolute file path. Defaults to
	// DefaultDocID.
	DocID func(absPath string) string
	// OnResult, when set, is called as each file completes. It may be called
	// concurrently when Workers > 1.
	OnResult func(Result)
}

// Orchestrator runs an ingest batch.
type Orchestrator struct {
	opts Options
}

// New validates opts and returns an orchestrator.
func New(opts Options) (*Orchestrator, error) {
	if opts.Registry == nil {
		return nil, errors.New("ingest: nil registry")
	}
	if opts.OutputDir == "" {
		opts.OutputDir = "extracted"
	}
	if opts.Workers < 1 {
		opts.Workers = 1
	}
	if opts.DocID == nil {
		opts.DocID = DefaultDocID
	}
	return &Orchestrator{opts: opts}, nil
}

// Result describes the outcome for one input file.
type Result struct {
	File         string        `json:"file"`
	DocID        string        `json:"doc_id,omitempty"`
	Parser       string        `json:"parser,omitempty"`
	Reason       string        `json:"reason,omitempty"`
	Output       string        `json:"output,omitempty"`
	MetadataPath string        `json:"metadata_path,omitempty"`
	Blocks       int           `json:"blocks,omitempty"`
	CharCount    int64         `json:"char_count,omitempty"`
	Duration     time.Duration `json:"-"`
	Err          error         `json:"-"`
}

// DurationMS exposes the duration for JSON summaries.
func (r Result) DurationMS() int64 { return r.Duration.Milliseconds() }

// DefaultDocID derives a stable document id from the absolute source path.
func DefaultDocID(absPath string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(absPath)))
	return "doc_" + hex.EncodeToString(sum[:8])
}

type fileEntry struct {
	path string
	abs  string
}

// Run expands inputs and processes every file. Fatal setup errors are returned
// from the second value; per-file failures are recorded in the results.
func (o *Orchestrator) Run(ctx context.Context, inputs []string) ([]Result, error) {
	outputAbs, err := filepath.Abs(o.opts.OutputDir)
	if err != nil {
		return nil, err
	}
	files, expandErrors := expandInputs(inputs, o.opts.Recursive, outputAbs)

	results := make([]Result, 0, len(files)+len(expandErrors))
	for _, e := range expandErrors {
		results = append(results, Result{File: e.path, Err: e.err})
	}
	if o.opts.OnResult != nil {
		for _, r := range results {
			o.opts.OnResult(r)
		}
	}

	selectOpts := parser.SelectOptions{
		Parser:   o.opts.Parser,
		Fallback: o.opts.Fallback,
		PerFile:  o.opts.PerFile,
	}

	if o.opts.DryRun {
		for _, f := range files {
			sel, selErr := o.opts.Registry.Resolve(f.path, selectOpts)
			res := Result{File: f.path, Parser: sel.Parser, Reason: sel.Reason}
			if selErr != nil {
				res.Err = selErr
			}
			results = append(results, res)
		}
		return results, nil
	}

	if err := ensureDir(o.opts.OutputDir); err != nil {
		return nil, err
	}

	ordered := make([]Result, len(files))
	jobs := make(chan int)
	var wg sync.WaitGroup
	worker := func() {
		defer wg.Done()
		for i := range jobs {
			f := files[i]
			res := o.ingestFile(ctx, f, selectOpts)
			ordered[i] = res
			if o.opts.OnResult != nil {
				o.opts.OnResult(res)
			}
		}
	}
	for i := 0; i < o.opts.Workers; i++ {
		wg.Add(1)
		go worker()
	}
	for i := range files {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	return append(results, ordered...), nil
}

func (o *Orchestrator) ingestFile(ctx context.Context, f fileEntry, selectOpts parser.SelectOptions) (res Result) {
	start := time.Now()
	res = Result{File: f.path}
	defer func() { res.Duration = time.Since(start) }()

	if err := ctx.Err(); err != nil {
		res.Err = err
		return res
	}

	sel, err := o.opts.Registry.Resolve(f.path, selectOpts)
	res.Parser, res.Reason = sel.Parser, sel.Reason
	if err != nil {
		res.Err = err
		return res
	}
	p, err := o.opts.Registry.Parser(sel.Parser)
	if err != nil {
		res.Err = err
		return res
	}

	res.DocID = o.opts.DocID(f.abs)
	w, err := newDocWriter(ctx, o.opts.OutputDir, res.DocID, o.opts.Overwrite)
	if err != nil {
		res.Err = err
		return res
	}
	defer w.abort()

	meta, err := p.Parse(ctx, parser.ParseRequest{FilePath: f.path, DocID: res.DocID}, w)
	if err != nil {
		res.Err = err
		return res
	}
	if err := w.commit(meta); err != nil {
		res.Err = err
		return res
	}

	res.Output = w.blockPath
	res.MetadataPath = w.metaPath
	res.Blocks = w.count
	res.CharCount = meta.CharCount
	return res
}

// Failed reports whether any result contains an error.
func Failed(results []Result) bool {
	for _, r := range results {
		if r.Err != nil {
			return true
		}
	}
	return false
}

// Summarize returns aggregate counts across results.
func Summarize(results []Result) (files, ok, failed, blocks int, chars int64) {
	files = len(results)
	for _, r := range results {
		if r.Err != nil {
			failed++
			continue
		}
		ok++
		blocks += r.Blocks
		chars += r.CharCount
	}
	return files, ok, failed, blocks, chars
}
