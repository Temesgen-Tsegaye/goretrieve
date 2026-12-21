// Package cli implements the rag command tree on top of the ingest
// orchestrator and parser registry.
package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"goretrieve/internal/parser"
)

// NewRootCommand builds the rag CLI.
func NewRootCommand(version string) *cobra.Command {
	root := &cobra.Command{
		Use:           "rag",
		Short:         "Memory-efficient document ingestion for RAG",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newIngestCommand())
	root.AddCommand(newParsersCommand())
	root.AddCommand(newRoutingCommand())
	root.AddCommand(newProjectsCommand())
	root.AddCommand(newServeCommand(version))
	root.AddCommand(newVersionCommand(version))
	return root
}

// loadConfig loads path, or rag.yaml when present, otherwise the defaults.
func loadConfig(path string) (parser.Config, error) {
	if path == "" {
		if _, err := os.Stat("rag.yaml"); err == nil {
			path = "rag.yaml"
		}
	}
	if path == "" {
		return parser.Default(), nil
	}
	return parser.Load(path)
}

func newVersionCommand(version string) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the rag version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintln(cmd.OutOrStdout(), version)
		},
	}
}
