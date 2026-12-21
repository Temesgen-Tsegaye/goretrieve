package cli

import (
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"goretrieve/internal/app"
	"goretrieve/internal/convert"
	"goretrieve/internal/ingest"
	"goretrieve/internal/rag"
)

func newIngestCommand() *cobra.Command {
	var (
		configPath string
		parserName string
		projectID  string
		outputDir  string
		format     string
		fallback   bool
		recursive  bool
		overwrite  bool
		dryRun     bool
		workers    int

		convertLegacy   bool
		libreofficePath string
	)

	cmd := &cobra.Command{
		Use:   "ingest [flags] <file-or-dir>...",
		Short: "Parse documents into streamed JSONL content blocks",
		Long: "Parse one or more documents into <output>/<doc_id>/ containing\n" +
			"content.jsonl, meta.json and a parsed/ sidecar directory. Directories are\n" +
			"read one level deep unless --recursive is set.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if format != "jsonl" {
				return fmt.Errorf("unsupported output format %q (only jsonl is supported)", format)
			}
			if workers < 1 {
				return fmt.Errorf("--workers must be at least 1")
			}

			cfg, err := loadConfig(configPath)
			if err != nil {
				return err
			}
			cfg, err = applyStoredRoutingToParserConfig(cmd.Context(), configPath, projectID, cfg)
			if err != nil {
				return err
			}
			projectID = rag.NormalizeProjectID(projectID)
			reg, err := app.Build(cfg)
			if err != nil {
				return err
			}

			opts := ingest.Options{
				Registry:  reg,
				OutputDir: filepath.Join(outputDir, projectID),
				Overwrite: overwrite,
				Workers:   workers,
				Recursive: recursive,
				Parser:    parserName,
				ProjectID: projectID,
				DryRun:    dryRun,
			}
			if cmd.Flags().Changed("fallback") {
				opts.Fallback = &fallback
			}

			useConverter := cfg.Converter.Enabled || libreofficePath != ""
			if cmd.Flags().Changed("convert-legacy") {
				useConverter = convertLegacy || libreofficePath != ""
			}
			if useConverter {
				bin := cfg.Converter.Path
				if libreofficePath != "" {
					bin = libreofficePath
				}
				timeout := time.Duration(cfg.Converter.TimeoutSeconds) * time.Second
				conv, err := convert.New(bin, timeout)
				if err != nil {
					return err
				}
				opts.LegacyConverter = conv
			}

			out := cmd.OutOrStdout()
			var mu sync.Mutex
			if !dryRun {
				opts.OnResult = func(r ingest.Result) {
					mu.Lock()
					defer mu.Unlock()
					printResult(out, r)
				}
			}

			orch, err := ingest.New(opts)
			if err != nil {
				return err
			}
			results, err := orch.Run(cmd.Context(), args)
			if err != nil {
				return err
			}

			if dryRun {
				printPlan(out, results)
			}
			files, ok, failed, blocks, chars := ingest.Summarize(results)
			if !dryRun {
				fmt.Fprintf(out, "\n%d file(s): %d ok, %d failed, %d blocks, %d chars\n", files, ok, failed, blocks, chars)
			}
			if failed > 0 {
				return fmt.Errorf("%d file(s) failed", failed)
			}
			return nil
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&configPath, "config", "", "parser config file (default: rag.yaml if present)")
	flags.StringVar(&parserName, "parser", "auto", "parser override: auto or an engine name")
	flags.StringVar(&projectID, "project", rag.DefaultProjectID, "project id")
	flags.BoolVar(&fallback, "fallback", false, "allow fallback routing when the selected engine is unavailable (overrides config)")
	flags.StringVarP(&outputDir, "output", "o", "extracted", "output directory")
	flags.StringVar(&format, "format", "jsonl", "output format (jsonl)")
	flags.IntVar(&workers, "workers", 1, "number of files parsed concurrently")
	flags.BoolVarP(&recursive, "recursive", "r", false, "walk directory inputs recursively")
	flags.BoolVar(&overwrite, "overwrite", false, "replace existing output files")
	flags.BoolVar(&dryRun, "dry-run", false, "show parser selection without parsing or writing")
	flags.BoolVar(&convertLegacy, "convert-legacy", false, "convert .doc/.ppt/.xls/.rtf with LibreOffice before routing")
	flags.StringVar(&libreofficePath, "libreoffice", "", "path to the soffice/libreoffice binary (enables legacy conversion)")
	return cmd
}

func printResult(w io.Writer, r ingest.Result) {
	if r.Err != nil {
		fmt.Fprintf(w, "FAIL  %s: %v\n", r.File, r.Err)
		return
	}
	if r.DuplicateOf != "" {
		fmt.Fprintf(w, "skip  %s: duplicate of %s\n", r.File, r.DuplicateOf)
		return
	}
	fmt.Fprintf(w, "ok    %s -> %s (%d blocks, %d chars) %s\n",
		r.File, r.Parser, r.Blocks, r.CharCount, r.Output)
	if r.SidecarPath != "" {
		fmt.Fprintf(w, "      sidecar: %s\n", r.SidecarPath)
	}
}

func printPlan(w io.Writer, results []ingest.Result) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "FILE\tPARSER\tREASON")
	for _, r := range results {
		name, reason := r.Parser, r.Reason
		if r.Err != nil {
			if name == "" {
				name = "-"
			}
			reason = r.Err.Error()
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", r.File, name, reason)
	}
	tw.Flush()
}
