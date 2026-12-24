// Command factory-mcp is the local software factory MCP server.
//
// One server instance is registered once per host and serves every
// repository: each tool call names its repository with the optional repo
// input, or the server's default directory (-dir) applies. Repositories are
// discovered lazily and cached per worktree, so the server starts fine
// outside any Git worktree and linked worktrees share their run state. The
// server writes every protocol message to stdout; all diagnostics go to
// stderr.
//
// A non-empty FACTORY_PLUGIN_ROOT environment variable (set by the plugin
// launchers) starts the server in plugin mode: the host launches it from a
// plugin package outside any project, so there is no default directory and
// every call must name its repository with an absolute path.
//
// The "dashboard" subcommand (factory-mcp dashboard [-dir <repo>]
// [-port <p>]) instead serves the read-only view pages over a
// loopback-only HTTP server for local observation; it never speaks MCP.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"

	"github.com/cfagiani/personal-software-factory/internal/dashboard"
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

	if args := flag.Args(); len(args) > 0 && args[0] == "dashboard" {
		if err := runDashboard(ctx, args[1:]); err != nil {
			logger.Error("factory-mcp dashboard failed", "error", err)
			os.Exit(1)
		}
		return
	}

	if err := run(ctx, *dir); err != nil {
		logger.Error("factory-mcp failed", "error", err)
		os.Exit(1)
	}
}

// runDashboard serves the read-only views of one repository over the
// loopback-only dashboard. It parses its own flags after the subcommand.
func runDashboard(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("dashboard", flag.ContinueOnError)
	dir := fs.String("dir", ".", "repository worktree to serve")
	port := fs.Int("port", 0, "loopback port to bind (0 picks an available port)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	dash, err := dashboard.New(ctx, *dir)
	if err != nil {
		return err
	}
	url, ln, err := dash.Listen(*port)
	if err != nil {
		return err
	}
	// The URL never carries the access token: the browser bootstraps it
	// locally over the loopback connection.
	fmt.Fprintf(os.Stdout, "factory dashboard for %s\nlistening on %s (loopback only — do not expose it; Ctrl-C to stop)\n",
		dash.RepoRoot(), url)
	return dash.Serve(ctx, ln)
}

func run(ctx context.Context, dir string) error {
	log := func(msg, detail string) {
		slog.Info(msg, "detail", detail)
	}

	var registry *factorymcp.Registry
	if factorymcp.PluginMode() {
		// Plugin mode: the host launched this server from a plugin package
		// outside any project. There is no default directory to fall back to;
		// every call must name its repository with an absolute path.
		slog.Info("factory-mcp started in plugin mode", "plugin_root", os.Getenv(factorymcp.PluginRootEnv))
		registry = factorymcp.NewPluginRegistry(log)
	} else {
		slog.Info("factory-mcp started", "default_dir", dir)
		registry = factorymcp.NewRegistry(dir, log)
	}
	defer registry.Close()

	return factorymcp.Run(ctx, &factorymcp.Services{Registry: registry})
}
