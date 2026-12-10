// Package mcp binds the factory services to the Model Context Protocol.
//
// Tool names and transport-specific wiring live here (the host adapter);
// the request and result types they carry are versioned under contracts/v1.
// All protocol messages travel on stdout; diagnostics go to stderr.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
)

// Server identity advertised over the protocol.
const (
	ServerName    = "factory-mcp"
	ServerVersion = "0.1.0"
)

// Tool names exposed on the transport. Host adapters map these to their own
// discovery files; the contracts themselves are transport-independent.
const (
	ToolFactoryInfo = "factory_info"
)

// Services bundles the dependencies tool handlers dispatch into. Later
// phases attach the catalog, foreman and publication services here.
type Services struct {
	// Repo is the resolved Git environment of the launching worktree.
	Repo *gitstore.Repo
	// Log receives diagnostic messages; it must never write to stdout.
	Log func(msg, detail string)
}

// New builds the MCP server with every factory tool registered.
func New(svc *Services) *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{
		Name:        ServerName,
		Version:     ServerVersion,
		Title:       "Local software factory",
		Description: "Project catalog and run foreman for the local software factory.",
	}, nil)
	registerFactoryInfo(server, svc)
	return server
}

// Run serves the MCP protocol over stdio until ctx is cancelled or the
// peer disconnects. A clean peer disconnect (EOF) is not an error.
func Run(ctx context.Context, svc *Services) error {
	server := New(svc)
	err := server.Run(ctx, &sdk.StdioTransport{})
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func registerFactoryInfo(server *sdk.Server, svc *Services) {
	sdk.AddTool(server, &sdk.Tool{
		Name:        ToolFactoryInfo,
		Description: "Resolve the current project, worktree and factory state locations for this directory.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, _ v1.FactoryInfoInput) (*sdk.CallToolResult, v1.FactoryInfoOutput, error) {
		out, err := FactoryInfo(ctx, svc)
		if err != nil {
			return errorResult(err), v1.FactoryInfoOutput{}, nil
		}
		return nil, out, nil
	})
}

// FactoryInfo resolves project configuration and factory state locations.
func FactoryInfo(ctx context.Context, svc *Services) (v1.FactoryInfoOutput, error) {
	repo := svc.Repo
	out := v1.FactoryInfoOutput{
		WorktreeRoot: repo.WorktreeRoot,
		CommonDir:    repo.CommonDir,
		Branch:       repo.Branch,
		Detached:     repo.Detached,
		StateDBPath:  repo.StateDBPath(),
		RunsDir:      repo.RunsDir(),
	}
	cfg, source, err := repo.LoadProjectConfig(ctx)
	if err != nil {
		return out, err
	}
	out.ConfigSource = string(source)
	if cfg == nil {
		return out, nil
	}
	out.Configured = true
	out.ProjectID = cfg.ProjectID
	out.CanonicalBranch = cfg.CanonicalBranch
	out.Remote = cfg.Remote
	return out, nil
}

// errorResult converts any error into an MCP tool error result carrying the
// structured v1 error as JSON text content.
func errorResult(err error) *sdk.CallToolResult {
	domain := v1.AsError(err)
	payload, marshalErr := json.Marshal(map[string]any{"error": domain})
	if marshalErr != nil {
		payload = []byte(`{"error":{"code":"INTERNAL","message":"error serialization failed"}}`)
	}
	return &sdk.CallToolResult{
		IsError: true,
		Content: []sdk.Content{&sdk.TextContent{Text: string(payload)}},
	}
}