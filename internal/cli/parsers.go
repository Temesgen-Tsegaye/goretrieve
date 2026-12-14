package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"goretrieve/internal/app"
)

func newParsersCommand() *cobra.Command {
	var configPath string
	cmd := &cobra.Command{
		Use:   "parsers",
		Short: "List parser engines and their availability",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(configPath)
			if err != nil {
				return err
			}
			reg, err := app.Build(cfg)
			if err != nil {
				return err
			}

			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ENGINE\tSTATUS\tEXTENSIONS")
			for _, name := range reg.Engines() {
				status := "ready"
				if err := reg.Available(name); err != nil {
					status = "unavailable: " + err.Error()
				}
				exts := reg.Extensions(name)
				fmt.Fprintf(tw, "%s\t%s\t%s\n", name, status, strings.Join(exts, ","))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "parser config file (default: rag.yaml if present)")
	return cmd
}
