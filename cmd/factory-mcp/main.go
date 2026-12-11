// Command factory-mcp is the local software factory MCP server.
//
// One server instance is registered once per host and serves every
// repository: each tool call names its repository with the optional repo
// input, or the server's default directory (-dir) applies. Repositories are
// discovered lazily and cached per worktree, so the server starts fine
// outside any Git worktree and linked worktrees share their run state. The
// server writes every protocol message to stdout; all diagnostics go to
// stderr.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"

	factorymcp "github.com/cfagiani/personal-software-factory/internal/mcp"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	var (
		dir     = flag.String("dir", ".", "default directory resolved when a tool call omits the repo input")
		version = flag.Bool("version", false, "print the server version and exit")
	)
	flag.Parse()

	if *version {
		fmt.Fprintf(os.Stdout, "%s %s\n", factorymcp.ServerName, factorymcp.ServerVersion)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := run(ctx, *dir); err != nil {
		logger.Error("factory-mcp failed", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dir string) error {
	slog.Info("factory-mcp started", "default_dir", dir)

	registry := factorymcp.NewRegistry(dir, func(msg, detail string) {
		slog.Info(msg, "detail", detail)
	})
	defer registry.Close()

	return factorymcp.Run(ctx, &factorymcp.Services{Registry: registry})
}
