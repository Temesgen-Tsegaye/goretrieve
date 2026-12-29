// Command server runs the goretrieve HTTP API and serves the web UI's API.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"goretrieve/internal/parser"
	"goretrieve/internal/rag"
	"goretrieve/internal/server"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	loadDotEnv(".env")
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "server:", err)
		os.Exit(1)
	}
}

func run() error {
	configureLogger()
	configPath := strings.TrimSpace(os.Getenv("GORETRIEVE_CONFIG"))
	cfg, err := rag.Load(configPath)
	if err != nil {
		return err
	}
	cfg.ApplyEnv()
	parserCfg, err := parser.Load(configPath)
	if err != nil {
		return err
	}
	engine, err := rag.New(context.Background(), cfg, parserCfg)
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	info := engine.Info()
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
	fmt.Printf("goretrieve API listening on http://%s (storage=%s, embedding=%s/%s, llm=%v)\n",
		displayAddr(cfg.Server.Addr), info.StorageBackend,
		info.EmbeddingProvider, info.EmbeddingModel,
		info.LLMAvailable)
	slog.Info("server listening", attrs...)

	errCh := make(chan error, 1)
	go func() {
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
}

func displayAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if strings.HasPrefix(addr, ":") {
		return "localhost" + addr
	}
	return addr
}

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

// loadDotEnv reads simple KEY=VALUE lines from path and sets environment
// variables that are not already present in the process environment. Missing
// files are ignored.
func loadDotEnv(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		val = strings.TrimSpace(val)
		val = strings.Trim(val, `"'`)
		if err := os.Setenv(key, val); err != nil {
			continue
		}
	}
}
