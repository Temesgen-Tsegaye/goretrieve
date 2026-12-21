package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"goretrieve/internal/app"
	"goretrieve/internal/chunking"
	"goretrieve/internal/parser"
	"goretrieve/internal/rag"
)

type routingContext struct {
	parserCfg parser.Config
	ragCfg    rag.Config
	kv        chunking.KVStore
	projectID string
	cleanup   func()
}

func ensureCLIProject(ctx context.Context, kv chunking.KVStore, raw string) (string, error) {
	id := rag.NormalizeProjectID(raw)
	if err := rag.ValidateProjectID(id); err != nil {
		return "", err
	}
	if id == rag.DefaultProjectID {
		if err := rag.EnsureDefaultProject(ctx, kv); err != nil {
			return "", err
		}
		return id, nil
	}
	ok, err := rag.ProjectExists(ctx, kv, id)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%w: %q", rag.ErrProjectNotFound, id)
	}
	return id, nil
}

func openRoutingContext(ctx context.Context, configPath, project string) (*routingContext, error) {
	parserCfg, err := loadConfig(configPath)
	if err != nil {
		return nil, err
	}
	ragCfg, err := rag.Load(configPath)
	if err != nil {
		return nil, err
	}
	kv, cleanup, err := rag.OpenKV(ctx, ragCfg)
	if err != nil {
		return nil, err
	}
	projectID, err := ensureCLIProject(ctx, kv, project)
	if err != nil {
		cleanup()
		return nil, err
	}
	return &routingContext{parserCfg: parserCfg, ragCfg: ragCfg, kv: kv, projectID: projectID, cleanup: cleanup}, nil
}

func (c *routingContext) close() {
	if c.cleanup != nil {
		c.cleanup()
	}
}

func (c *routingContext) current(ctx context.Context) (parser.RoutingConfig, bool, error) {
	stored, ok, err := rag.LoadProjectParserRouting(ctx, c.kv, c.projectID)
	if err != nil {
		return parser.RoutingConfig{}, false, err
	}
	if ok {
		return stored, true, nil
	}
	return c.parserCfg.RoutingConfig(), false, nil
}

func newRoutingCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "routing",
		Short: "Show or edit parser routing and fallback stored in the KV database",
		Long: "Manage extension routing and ordered glob rules. The configuration is\n" +
			"stored in the configured storage KV database (storage.backend). With\n" +
			"the in-memory backend changes last only for the life of the server;\n" +
			"use postgres to share and persist them between the UI, server and CLI.",
	}
	cmd.AddCommand(newRoutingShowCommand(), newRoutingSetCommand(), newRoutingResetCommand())
	return cmd
}

func newRoutingShowCommand() *cobra.Command {
	var configPath, project string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show the active parser routing configuration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			rc, err := openRoutingContext(ctx, configPath, project)
			if err != nil {
				return err
			}
			defer rc.close()
			cfg, fromDB, err := rc.current(ctx)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(struct {
					Project string               `json:"project_id"`
					Source  string               `json:"source"`
					Storage string               `json:"storage"`
					Config  parser.RoutingConfig `json:"config"`
				}{Project: rc.projectID, Source: sourceLabel(fromDB), Storage: rc.ragCfg.Storage.Backend, Config: cfg})
			}
			printRouting(out, rc.projectID, cfg, sourceLabel(fromDB), rc.ragCfg.Storage.Backend)
			return nil
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "config file (default: rag.yaml if present)")
	cmd.Flags().StringVar(&project, "project", rag.DefaultProjectID, "project id")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newRoutingSetCommand() *cobra.Command {
	var (
		configPath  string
		project     string
		defaultName string
		fallback    bool
		routes      []string
		rules       []string
		clearRoutes bool
		clearRules  bool
		fromFile    string
	)
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Update parser routing in the KV database",
		Long: "Update the active routing config and persist it to the KV database.\n" +
			"--route ext=engine sets one extension mapping (ext= removes it).\n" +
			"--rule pattern:engine replaces the ordered rules list when supplied.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			rc, err := openRoutingContext(ctx, configPath, project)
			if err != nil {
				return err
			}
			defer rc.close()

			next, _, err := rc.current(ctx)
			if err != nil {
				return err
			}
			if fromFile != "" {
				data, err := readFile(fromFile)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(data, &next); err != nil {
					return fmt.Errorf("decode routing JSON: %w", err)
				}
			}
			if cmd.Flags().Changed("default") {
				next.Default = defaultName
			}
			if cmd.Flags().Changed("fallback") {
				next.Fallback.Enabled = fallback
			}
			if clearRoutes {
				next.Routing = map[string]string{}
			}
			if next.Routing == nil {
				next.Routing = map[string]string{}
			}
			for _, item := range routes {
				ext, engine, ok := strings.Cut(item, "=")
				if !ok {
					return fmt.Errorf("invalid --route %q (want ext=engine)", item)
				}
				ext = strings.ToLower(strings.TrimSpace(ext))
				if ext == "" {
					return fmt.Errorf("invalid --route %q: empty extension", item)
				}
				if !strings.HasPrefix(ext, ".") {
					ext = "." + ext
				}
				engine = strings.ToLower(strings.TrimSpace(engine))
				if engine == "" {
					delete(next.Routing, ext)
				} else {
					next.Routing[ext] = engine
				}
			}
			if clearRules {
				next.Rules = nil
			}
			if len(rules) > 0 {
				next.Rules = append([]string(nil), rules...)
			}

			reg, err := app.Build(rc.parserCfg)
			if err != nil {
				return err
			}
			normalized, err := reg.ValidateRoutingConfig(next)
			if err != nil {
				return err
			}
			if err := rag.SaveProjectParserRouting(ctx, rc.kv, rc.projectID, normalized); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if rc.ragCfg.Storage.Backend == "memory" || rc.ragCfg.Storage.Backend == "" {
				fmt.Fprintln(out, "warning: storage.backend=memory; routing changes are not shared across processes or restarts")
			}
			printRouting(out, rc.projectID, normalized, "database", rc.ragCfg.Storage.Backend)
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&configPath, "config", "", "config file (default: rag.yaml if present)")
	flags.StringVar(&project, "project", rag.DefaultProjectID, "project id")
	flags.StringVar(&defaultName, "default", "", "default parser engine")
	flags.BoolVar(&fallback, "fallback", false, "enable or disable fallback (use --fallback=false to disable)")
	flags.StringArrayVar(&routes, "route", nil, "extension route ext=engine (repeatable; ext= removes)")
	flags.StringArrayVar(&rules, "rule", nil, "ordered glob rule pattern:engine (repeatable; replaces rules)")
	flags.BoolVar(&clearRoutes, "clear-routes", false, "remove all extension routes before applying --route")
	flags.BoolVar(&clearRules, "clear-rules", false, "remove all ordered rules before applying --rule")
	flags.StringVar(&fromFile, "file", "", "JSON file containing a full routing config")
	return cmd
}

func newRoutingResetCommand() *cobra.Command {
	var configPath, project string
	cmd := &cobra.Command{
		Use:   "reset",
		Short: "Remove the database override and restore rag.yaml routing",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			rc, err := openRoutingContext(ctx, configPath, project)
			if err != nil {
				return err
			}
			defer rc.close()
			if err := rag.DeleteProjectParserRouting(ctx, rc.kv, rc.projectID); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if rc.ragCfg.Storage.Backend == "memory" || rc.ragCfg.Storage.Backend == "" {
				fmt.Fprintln(out, "warning: storage.backend=memory; routing changes are not shared across processes or restarts")
			}
			printRouting(out, rc.projectID, rc.parserCfg.RoutingConfig(), "rag.yaml", rc.ragCfg.Storage.Backend)
			return nil
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "config file (default: rag.yaml if present)")
	cmd.Flags().StringVar(&project, "project", rag.DefaultProjectID, "project id")
	return cmd
}

func sourceLabel(fromDB bool) string {
	if fromDB {
		return "database"
	}
	return "rag.yaml"
}

func printRouting(w io.Writer, projectID string, cfg parser.RoutingConfig, source, storage string) {
	fmt.Fprintf(w, "project: %s\n", projectID)
	fmt.Fprintf(w, "source: %s (storage=%s)\n", source, storage)
	fmt.Fprintf(w, "default: %s\n", cfg.Default)
	fmt.Fprintf(w, "fallback.enabled: %t\n", cfg.Fallback.Enabled)
	if len(cfg.Routing) == 0 {
		fmt.Fprintln(w, "routing: (none)")
	} else {
		fmt.Fprintln(w, "routing:")
		keys := make([]string, 0, len(cfg.Routing))
		for ext := range cfg.Routing {
			keys = append(keys, ext)
		}
		sort.Strings(keys)
		for _, ext := range keys {
			fmt.Fprintf(w, "  %s -> %s\n", ext, cfg.Routing[ext])
		}
	}
	if len(cfg.Rules) == 0 {
		fmt.Fprintln(w, "rules: (none)")
		return
	}
	fmt.Fprintln(w, "rules:")
	for i, rule := range cfg.Rules {
		fmt.Fprintf(w, "  %d. %s\n", i+1, rule)
	}
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

// applyStoredRoutingToParserConfig loads database routing for `rag ingest`.
func applyStoredRoutingToParserConfig(ctx context.Context, configPath, project string, cfg parser.Config) (parser.Config, error) {
	ragCfg, err := rag.Load(configPath)
	if err != nil {
		return cfg, err
	}
	kv, cleanup, err := rag.OpenKV(ctx, ragCfg)
	if err != nil {
		return cfg, err
	}
	defer cleanup()
	projectID, err := ensureCLIProject(ctx, kv, project)
	if err != nil {
		return cfg, err
	}
	stored, ok, err := rag.LoadProjectParserRouting(ctx, kv, projectID)
	if err != nil {
		return cfg, err
	}
	if ok {
		cfg.SetRoutingConfig(stored)
	}
	return cfg, nil
}
