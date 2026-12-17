package cli

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"goretrieve/internal/rag"
	"goretrieve/internal/server"
)

// configureLogger installs a structured text logger on stderr. The level can
// be raised with GORETRIEVE_LOG_LEVEL=debug|info|warn|error.
func configureLogger() {
	level := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(os.Getenv("GORETRIEVE_LOG_LEVEL"))) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
}

func newServeCommand(version string) *cobra.Command {
	var configPath, addr string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the Gin HTTP API for chunking, retrieval and answer generation",
		Long: "Serve the RAG HTTP API. Documents can be ingested from pasted text or\n" +
			"uploaded files, chunked with the configured parser engines, embedded and\n" +
			"retrieved with keyword, vector or hybrid search.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			configureLogger()
			cfg, err := rag.Load(configPath)
			if err != nil {
				return err
			}
			cfg.ApplyEnv()
			if addr != "" {
				cfg.Server.Addr = addr
			}
			parserCfg, err := loadConfig(configPath)
			if err != nil {
				return err
			}
			engine, err := rag.New(cmd.Context(), cfg, parserCfg)
			if err != nil {
				return err
			}
			defer engine.Close()

			router := server.New(engine, cfg, version)
			srv := &http.Server{
				Addr:              cfg.Server.Addr,
				Handler:           router,
				ReadHeaderTimeout: 10 * time.Second,
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			errCh := make(chan error, 1)
			go func() {
				info := engine.Info()
				cmd.Printf("goretrieve API listening on http://%s (storage=%s, embedding=%s/%s, llm=%v)\n",
					displayAddr(cfg.Server.Addr), info.StorageBackend,
					info.EmbeddingProvider, info.EmbeddingModel,
					info.LLMAvailable)
				attrs := []any{
					"addr", displayAddr(cfg.Server.Addr),
					"storage", info.StorageBackend,
					"embedding_provider", info.EmbeddingProvider,
					"embedding_model", info.EmbeddingModel,
					"llm_available", info.LLMAvailable,
				}
				if info.LLMError != "" {
					attrs = append(attrs, "llm_error", info.LLMError)
				}
				slog.Info("server listening", attrs...)
				errCh <- srv.ListenAndServe()
			}()

			select {
			case err := <-errCh:
				if errors.Is(err, http.ErrServerClosed) {
					return nil
				}
				return err
			case <-ctx.Done():
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_ = srv.Shutdown(shutdownCtx)
				return nil
			}
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "config file (default: rag.yaml if present)")
	cmd.Flags().StringVar(&addr, "addr", "", "listen address (default from rag.yaml server.addr, :8080)")
	return cmd
}

func displayAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if strings.HasPrefix(addr, ":") {
		return "localhost" + addr
	}
	return addr
}
