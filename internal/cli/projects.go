package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"goretrieve/internal/rag"
)

func openProjectsEngine(ctx context.Context, configPath string) (*rag.Engine, error) {
	parserCfg, err := loadConfig(configPath)
	if err != nil {
		return nil, err
	}
	ragCfg, err := rag.Load(configPath)
	if err != nil {
		return nil, err
	}
	return rag.New(ctx, ragCfg, parserCfg)
}

func printMemoryProjectWarning(w io.Writer, cfg rag.Config) {
	if cfg.Storage.Backend == "memory" || cfg.Storage.Backend == "" {
		fmt.Fprintln(w, "warning: storage.backend=memory; project changes are process-local and will not persist")
	}
}

func newProjectsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "projects",
		Short: "List and manage projects (isolated document/retrieval workspaces)",
		Long: "Every document, chunk, vector, parser routing config and retrieval query\n" +
			"is scoped to a project. The default project exists automatically.\n" +
			"With storage.backend=postgres projects persist and are shared between\n" +
			"the UI, server and CLI.",
	}
	cmd.AddCommand(
		newProjectsListCommand(),
		newProjectsShowCommand(),
		newProjectsCreateCommand(),
		newProjectsUpdateCommand(),
		newProjectsDeleteCommand(),
	)
	return cmd
}

func newProjectsListCommand() *cobra.Command {
	var configPath string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List projects",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			eng, err := openProjectsEngine(cmd.Context(), configPath)
			if err != nil {
				return err
			}
			defer eng.Close()
			projects, err := eng.ListProjects(cmd.Context())
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return writeJSON(out, projects)
			}
			tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tCREATED\tDESCRIPTION")
			for _, p := range projects {
				marker := p.ID
				if p.ID == rag.DefaultProjectID {
					marker += " (default)"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", marker, p.Name, formatUnixTime(p.CreatedAt), p.Description)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "config file (default: rag.yaml if present)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newProjectsShowCommand() *cobra.Command {
	var configPath string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <project-id>",
		Short: "Show one project",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			eng, err := openProjectsEngine(cmd.Context(), configPath)
			if err != nil {
				return err
			}
			defer eng.Close()
			p, err := eng.GetProject(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return writeJSON(out, p)
			}
			fmt.Fprintf(out, "id: %s\nname: %s\n", p.ID, p.Name)
			if p.Description != "" {
				fmt.Fprintf(out, "description: %s\n", p.Description)
			}
			fmt.Fprintf(out, "created_at: %s\nupdated_at: %s\n", formatUnixTime(p.CreatedAt), formatUnixTime(p.UpdatedAt))
			return nil
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "config file (default: rag.yaml if present)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newProjectsCreateCommand() *cobra.Command {
	var configPath, id, description string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a project",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			eng, err := openProjectsEngine(cmd.Context(), configPath)
			if err != nil {
				return err
			}
			defer eng.Close()
			p, err := eng.CreateProject(cmd.Context(), rag.CreateProjectInput{
				ID:          id,
				Name:        args[0],
				Description: description,
			})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			printMemoryProjectWarning(out, eng.Config())
			if asJSON {
				return writeJSON(out, p)
			}
			fmt.Fprintf(out, "created project %s (%s)\n", p.ID, p.Name)
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&configPath, "config", "", "config file (default: rag.yaml if present)")
	flags.StringVar(&id, "id", "", "project id (default: slug derived from name)")
	flags.StringVar(&description, "description", "", "project description")
	flags.BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newProjectsUpdateCommand() *cobra.Command {
	var configPath, name, description string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "update <project-id>",
		Short: "Update a project's name or description",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			eng, err := openProjectsEngine(cmd.Context(), configPath)
			if err != nil {
				return err
			}
			defer eng.Close()
			input := rag.UpdateProjectInput{}
			if cmd.Flags().Changed("name") {
				input.Name = &name
			}
			if cmd.Flags().Changed("description") {
				input.Description = &description
			}
			p, err := eng.UpdateProject(cmd.Context(), args[0], input)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			printMemoryProjectWarning(out, eng.Config())
			if asJSON {
				return writeJSON(out, p)
			}
			fmt.Fprintf(out, "updated project %s (%s)\n", p.ID, p.Name)
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&configPath, "config", "", "config file (default: rag.yaml if present)")
	flags.StringVar(&name, "name", "", "new project name")
	flags.StringVar(&description, "description", "", "new project description")
	flags.BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newProjectsDeleteCommand() *cobra.Command {
	var configPath string
	cmd := &cobra.Command{
		Use:   "delete <project-id>",
		Short: "Delete a project and all of its documents, chunks, vectors and output",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			eng, err := openProjectsEngine(cmd.Context(), configPath)
			if err != nil {
				return err
			}
			defer eng.Close()
			id := rag.NormalizeProjectID(args[0])
			if err := eng.DeleteProject(cmd.Context(), id); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			printMemoryProjectWarning(out, eng.Config())
			fmt.Fprintf(out, "deleted project %s\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "config file (default: rag.yaml if present)")
	return cmd
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func formatUnixTime(sec int64) string {
	if sec <= 0 {
		return "—"
	}
	return time.Unix(sec, 0).UTC().Format(time.RFC3339)
}
