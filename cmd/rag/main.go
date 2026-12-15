// Command rag is the goretrieve ingestion CLI.
package main

import (
	"fmt"
	"os"

	"goretrieve/internal/cli"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	cli.LoadDotEnv(".env")
	root := cli.NewRootCommand(version)
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "rag:", err)
		os.Exit(1)
	}
}
