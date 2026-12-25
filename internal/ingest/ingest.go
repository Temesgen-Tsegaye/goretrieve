// Package ingest orchestrates parsing a batch of files: it expands input
// paths, resolves a parser per file, streams content blocks to JSONL output,
// and records document metadata.
package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"goretrieve/internal/convert"
	"goretrieve/internal/parser"
)

// LegacyConverter converts legacy Office files to a modern format. Convert
// returns the converted path and a cleanup function.
type LegacyConverter interface {
	Convert(ctx context.Context, src string) (string, func(), error)
}

// Options configures an ingest run.
type Options struct {
	Registry *parser.Registry

	// OutputDir receives one <doc_id>/ directory per document containing
	// content.jsonl, meta.json and parsed/ sidecar files.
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
	// Routing overrides parser routing for this batch (per-project routing).
	Routing *parser.RoutingConfig
	// ProjectID is recorded in parsed metadata for provenance.
	ProjectID string
	// OutputRelPath overrides the relative output directory for a non-archive
	// input (used for surgical replacement of an existing entry).
	OutputRelPath string
	// SourceLabel overrides the provenance path for a non-archive input.
	SourceLabel string
	// DryRun resolves and reports selections without parsing or writing.
	DryRun bool
	// DocID generates a document id from an absolute file path. Defaults to
	// DefaultDocID.
	DocID func(absPath string) string
	// LegacyConverter, when set, converts .doc/.ppt/.xls/.rtf before routing.
	LegacyConverter LegacyConverter
	// OnStart, when set, is called with the display path of each file just
	// before parsing begins.
	OnStart func(file string)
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
	File          string        `json:"file"`
	DocID         string        `json:"doc_id,omitempty"`
	Parser        string        `json:"parser,omitempty"`
	Reason        string        `json:"reason,omitempty"`
	ConvertedFrom string        `json:"converted_from,omitempty"`
	DuplicateOf   string        `json:"duplicate_of,omitempty"`
	Output        string        `json:"output,omitempty"`
	OutputDir     string        `json:"output_dir,omitempty"`
	MetadataPath  string        `json:"metadata_path,omitempty"`
	SidecarPath   string        `json:"sidecar_path,omitempty"`
	RelativePath  string        `json:"relative_path,omitempty"`
	Blocks        int           `json:"blocks,omitempty"`
	CharCount     int64         `json:"char_count,omitempty"`
	Duration      time.Duration `json:"-"`
	Err           error         `json:"-"`
}

// DurationMS exposes the duration for JSON summaries.
func (r Result) DurationMS() int64 { return r.Duration.Milliseconds() }

// DefaultDocID derives a stable document id from the absolute source path.
func DefaultDocID(absPath string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(absPath)))
	return "doc_" + hex.EncodeToString(sum[:8])
}

type fileEntry struct {
	path         string // actual path on disk to parse
	abs          string // logical absolute path used for stable doc IDs
	sourcePath   string // provenance path when path is a temp extraction
	display      string // path shown in results/reports
	archive      string // archive display path for ZIP entries
	archiveEntry string // original directory-preserving path inside the archive
}

// Run expands inputs and processes every file. Fatal setup errors are returned
// from the second value; per-file failures are recorded in the results.
func (o *Orchestrator) Run(ctx context.Context, inputs []string) ([]Result, error) {
	outputAbs, err := filepath.Abs(o.opts.OutputDir)
	if err != nil {
		return nil, err
	}
	workspace, err := os.MkdirTemp("", "goretrieve-ingest-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workspace)
	files, expandErrors := expandInputs(inputs, o.opts.Recursive, outputAbs)
	expanded, archiveErrors := expandArchiveFiles(files, workspace)
	files = expanded
	expandErrors = append(expandErrors, archiveErrors...)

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
		Routing:  o.opts.Routing,
	}

	if o.opts.DryRun {
		for _, f := range files {
			parsePath := f.path
			origExt := ""
			if o.opts.LegacyConverter != nil {
				if ext, extErr := parser.ExtensionOf(f.path); extErr == nil && convert.IsLegacyExt(ext) {
					if target, ok := convert.TargetExt(ext); ok {
						parsePath = strings.TrimSuffix(f.path, filepath.Ext(f.path)) + "." + target
						origExt = ext
					}
				}
			}
			sel, selErr := o.opts.Registry.Resolve(parsePath, selectOpts)
			reason := sel.Reason
			if origExt != "" {
				reason = strings.TrimSpace(reason + " (will convert from ." + origExt + ")")
			}
			res := Result{File: displayPath(f), Parser: sel.Parser, Reason: reason}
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

	// Content-hash dedupe: identical files are parsed once; later copies are
	// reported as duplicates instead of creating another document.
	duplicateOf := make([]string, len(files))
	firstByHash := map[string]int{}
	for i, f := range files {
		h, herr := fileHash(f.path)
		if herr != nil {
			continue
		}
		if first, ok := firstByHash[h]; ok {
			duplicateOf[i] = displayPath(files[first])
		} else {
			firstByHash[h] = i
		}
	}

	ordered := make([]Result, len(files))
	jobs := make(chan int)
	var wg sync.WaitGroup
	worker := func() {
		defer wg.Done()
		for i := range jobs {
			f := files[i]
			var res Result
			if duplicateOf[i] != "" {
				res = Result{File: displayPath(f), Reason: "duplicate content", DuplicateOf: duplicateOf[i]}
			} else {
				res = o.ingestFile(ctx, f, selectOpts, workspace)
			}
			ordered[i] = res
			if o.opts.OnResult != nil {
				func() {
					defer func() {
						if r := recover(); r != nil {
							slog.Error("ingest result callback panic",
								"file", displayPath(f),
								"panic", fmt.Sprint(r),
								"stack", string(debug.Stack()),
							)
						}
					}()
					o.opts.OnResult(res)
				}()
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

func (o *Orchestrator) ingestFile(ctx context.Context, f fileEntry, selectOpts parser.SelectOptions, workspace string) (res Result) {
	start := time.Now()
	label := displayPath(f)
	res = Result{File: label}
	defer func() {
		if r := recover(); r != nil {
			slog.Error("ingest file panic",
				"file", label,
				"panic", fmt.Sprint(r),
				"stack", string(debug.Stack()),
			)
			res = Result{
				File:     label,
				Err:      fmt.Errorf("internal panic while parsing %s: %v", label, r),
				Duration: time.Since(start),
			}
			return
		}
		res.Duration = time.Since(start)
	}()

	if err := ctx.Err(); err != nil {
		res.Err = err
		return res
	}
	if o.opts.OnStart != nil {
		o.opts.OnStart(displayPath(f))
	}

	parsePath := f.path
	sourcePath := f.sourcePath
	if sourcePath == "" {
		sourcePath = f.path
	}
	origExt := ""
	if o.opts.LegacyConverter != nil {
		if ext, extErr := parser.ExtensionOf(f.path); extErr == nil && convert.IsLegacyExt(ext) {
			converted, cleanup, convErr := o.opts.LegacyConverter.Convert(ctx, f.path)
			if convErr != nil {
				res.Err = fmt.Errorf("convert legacy file: %w", convErr)
				return res
			}
			if cleanup != nil {
				defer cleanup()
			}
			parsePath = converted
			origExt = ext
			res.ConvertedFrom = displayPath(f)
		}
	}

	sniffNote := ""
	if origExt == "" {
		declaredExt, declaredErr := parser.ExtensionOf(parsePath)
		sniffed := sniffExtension(parsePath)
		useExt := ""
		if declaredErr != nil && sniffed != "" {
			useExt = sniffed
		} else if declaredErr == nil && sniffed != "" && sniffed != declaredExt && isConcreteSniff(sniffed) {
			useExt = sniffed
		}
		if useExt != "" {
			if temp, terr := materializeWithExt(workspace, parsePath, useExt); terr == nil {
				parsePath = temp
				sniffNote = fmt.Sprintf(" (content sniffed as .%s)", useExt)
			}
		}
	}

	sel, err := o.opts.Registry.Resolve(parsePath, selectOpts)
	res.Parser, res.Reason = sel.Parser, sel.Reason
	if origExt != "" {
		res.Reason = strings.TrimSpace(res.Reason + " (converted from ." + origExt + ")")
	}
	if sniffNote != "" {
		res.Reason = strings.TrimSpace(res.Reason + sniffNote)
	}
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
	outputRel := res.DocID
	if f.archiveEntry == "" && strings.TrimSpace(o.opts.OutputRelPath) != "" {
		outputRel = filepath.Clean(filepath.FromSlash(strings.TrimSpace(o.opts.OutputRelPath)))
	} else if rel := archiveOutputRel(f); rel != "" {
		outputRel = rel
	}
	res.OutputDir = filepath.Join(o.opts.OutputDir, outputRel)
	res.RelativePath = f.archiveEntry
	if f.archiveEntry == "" && strings.TrimSpace(o.opts.SourceLabel) != "" {
		sourcePath = o.opts.SourceLabel
	}
	w, err := newDocWriter(ctx, o.opts.OutputDir, outputRel, o.opts.Overwrite)
	if err != nil {
		res.Err = err
		return res
	}
	defer w.abort()

	meta, err := p.Parse(ctx, parser.ParseRequest{
		FilePath:   parsePath,
		SourcePath: sourcePath,
		DocID:      res.DocID,
	}, w)
	if err != nil {
		res.Err = rewriteErrPath(err, parsePath, label)
		return res
	}
	if o.opts.ProjectID != "" && meta.Extra == nil {
		meta.Extra = map[string]any{}
	}
	if o.opts.ProjectID != "" {
		meta.Extra["project_id"] = o.opts.ProjectID
	}
	if f.archiveEntry != "" {
		if meta.Extra == nil {
			meta.Extra = map[string]any{}
		}
		// Keep the original ZIP directory structure together with the parsed
		// document so downstream consumers can reconstruct where it lived.
		if f.archive != "" {
			meta.Extra["archive"] = f.archive
		}
		meta.Extra["archive_path"] = f.archiveEntry
	}
	if err := w.commit(meta); err != nil {
		res.Err = err
		return res
	}

	res.Output = w.blockPath
	res.MetadataPath = w.metaPath
	res.SidecarPath = w.sidecarDir
	res.Blocks = w.count
	res.CharCount = meta.CharCount
	return res
}

type pathRewriteError struct {
	msg string
	err error
}

func (e pathRewriteError) Error() string { return e.msg }
func (e pathRewriteError) Unwrap() error { return e.err }

// rewriteErrPath displays the logical upload/archive path instead of the
// temporary extraction path while preserving errors.Is/As behavior.
func rewriteErrPath(err error, path, label string) error {
	if err == nil || path == "" || path == label {
		return err
	}
	return pathRewriteError{
		msg: strings.ReplaceAll(err.Error(), path, label),
		err: err,
	}
}

func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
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
