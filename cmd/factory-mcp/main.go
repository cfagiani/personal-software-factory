// Command factory-mcp is the local software factory MCP server.
//
// OpenCode (or another host) launches it over stdio with the project
// worktree as its working directory. The server resolves the repository,
// exposes catalog and workflow tools, and writes every protocol message to
// stdout. All diagnostics go to stderr.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"

	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/foreman"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	factorymcp "github.com/cfagiani/personal-software-factory/internal/mcp"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	var (
		dir     = flag.String("dir", ".", "directory to resolve the project worktree from")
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
	repo, err := gitstore.Discover(ctx, dir)
	if err != nil {
		return err
	}
	slog.Info("factory-mcp started",
		"worktree", repo.WorktreeRoot,
		"common_dir", repo.CommonDir,
		"branch", repo.Branch,
		"state_db", repo.StateDBPath(),
	)

	cfg, source, cfgErr := repo.LoadProjectConfig(ctx)
	if cfgErr != nil {
		slog.Warn("project configuration unreadable", "error", cfgErr)
	} else if cfg == nil {
		slog.Info("project not configured yet", "config", gitstore.ConfigPath)
	} else {
		slog.Info("project resolved", "project_id", cfg.ProjectID,
			"canonical_branch", cfg.CanonicalBranch, "config_source", source)
	}

	svc := &factorymcp.Services{Repo: repo}
	if cfgErr == nil && cfg != nil {
		svc.Catalog = catalog.New(repo, cfg)
		svc.Foreman = foreman.New(repo, svc.Catalog, func(msg, detail string) {
			slog.Info(msg, "detail", detail)
		})
		defer svc.Foreman.Close()
	}
	return factorymcp.Run(ctx, svc)
}
