// Package mcp binds the factory services to the Model Context Protocol.
//
// Tool names and transport-specific wiring live here (the host adapter);
// the request and result types they carry are versioned under contracts/v1.
// All protocol messages travel on stdout; diagnostics go to stderr.
//
// The server is registered once per host and serves every repository: each
// tool call names its repository with the optional repo input, or the
// server's default directory applies. The registry resolves the call to a
// per-worktree session; the repo selector is launch context, never request
// content, so it is cleared before the services see the input.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/foreman"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
)

// Server identity advertised over the protocol.
const (
	ServerName    = "factory-mcp"
	ServerVersion = "0.4.0"
)

// Tool names exposed on the transport. Host adapters map these to their own
// discovery files; the contracts themselves are transport-independent.
const (
	ToolFactoryInfo          = "factory_info"
	ToolConfigureProject     = "configure_project"
	ToolListFeatures         = "list_features"
	ToolGetRecord            = "get_record"
	ToolSearchMemory         = "search_memory"
	ToolGetContext           = "get_context"
	ToolStartRun             = "start_run"
	ToolFindRuns             = "find_runs"
	ToolGetRun               = "get_run"
	ToolClaimStep            = "claim_step"
	ToolClaimFeatures        = "claim_features"
	ToolSaveCheckpoint       = "save_checkpoint"
	ToolSubmitResult         = "submit_result"
	ToolResolveBlocker       = "resolve_blocker"
	ToolCancelRun            = "cancel_run"
	ToolListPendingWrites    = "list_pending_writes"
	ToolAckWrite             = "ack_write"
	ToolAnalyzeImpact        = "analyze_impact"
	ToolRecordDisposition    = "record_impact_disposition"
	ToolProposeChange        = "propose_change"
	ToolConfirmPublication   = "confirm_publication"
	ToolIntegratePublication = "integrate_publication"
)

// Services bundles the dependencies tool handlers dispatch into.
type Services struct {
	// Registry resolves tool calls to the session of the repository the
	// call names (or of the server's default directory).
	Registry *Registry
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
	registerConfigureProject(server, svc)
	registerCatalogTools(server, svc)
	registerRunTools(server, svc)
	registerViewTools(server, svc)
	registerViewResources(server)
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
		Description: "Resolve the project, worktree and factory state locations for the repo input, or for the server's default directory when repo is omitted.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in v1.FactoryInfoInput) (*sdk.CallToolResult, v1.FactoryInfoOutput, error) {
		sess, err := svc.Registry.Resolve(ctx, in.Repo)
		if err != nil {
			return errorResult(err), v1.FactoryInfoOutput{}, nil
		}
		in.ClearRepo()
		return nil, FactoryInfo(sess), nil
	})
}

// FactoryInfo reports the resolved project configuration and factory state
// locations of a session.
func FactoryInfo(sess *Session) v1.FactoryInfoOutput {
	return gitstore.BuildFactoryInfo(sess.Repo, sess.Config, sess.Source)
}

// registerConfigureProject binds the bootstrap tool. It works before a
// project is configured, so it resolves the session directly instead of
// going through bindRun (which requires a configured foreman).
func registerConfigureProject(server *sdk.Server, svc *Services) {
	sdk.AddTool(server, &sdk.Tool{
		Name: ToolConfigureProject,
		Description: "Write and commit factory/project.yaml, making the repository a factory project. " +
			"project_id defaults to a fresh UUID, canonical_branch defaults to the current branch " +
			"(pass it explicitly in a repository without commits), remote is optional. " +
			"Returns the resolved factory_info. Idempotent per request_id; refuses to overwrite an " +
			"existing configuration unless replace is true. Configuration is committed directly and " +
			"never travels through the change-set ledger.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in v1.ConfigureProjectInput) (*sdk.CallToolResult, v1.ConfigureProjectOutput, error) {
		sess, err := svc.Registry.Resolve(ctx, in.Repo)
		if err != nil {
			return errorResult(err), v1.ConfigureProjectOutput{}, nil
		}
		in.ClearRepo()
		out, err := foreman.ConfigureProject(ctx, sess.Repo, svc.Registry.Log(), in)
		if err != nil {
			return errorResult(err), v1.ConfigureProjectOutput{}, nil
		}
		// The session picks the new configuration up immediately.
		if rerr := svc.Registry.Refresh(ctx, sess); rerr != nil {
			return errorResult(rerr), v1.ConfigureProjectOutput{}, nil
		}
		return nil, out, nil
	})
}

// registerCatalogTools binds the catalog query tools.
func registerCatalogTools(server *sdk.Server, svc *Services) {
	sdk.AddTool(server, &sdk.Tool{
		Name:        ToolListFeatures,
		Description: "List features from the catalog. Presets: unimplemented (draft, fully-specified, revised) and ready (fully-specified, revised). Reads the canonical ref by default; view=worktree includes unpublished edits.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in v1.ListFeaturesInput) (*sdk.CallToolResult, v1.ListFeaturesOutput, error) {
		sess, err := svc.Registry.Resolve(ctx, in.Repo)
		if err != nil {
			return errorResult(err), v1.ListFeaturesOutput{}, nil
		}
		in.ClearRepo()
		if sess.Catalog == nil {
			return errorResult(catalogNotConfigured()), v1.ListFeaturesOutput{}, nil
		}
		out, err := sess.Catalog.ListFeatures(ctx, in)
		if err != nil {
			return errorResult(err), v1.ListFeaturesOutput{}, nil
		}
		return nil, out, nil
	})

	sdk.AddTool(server, &sdk.Tool{
		Name:        ToolGetRecord,
		Description: "Get one catalog record (feature, component, decision, standard, fact, exception, brief, architecture document, change or delivery) by ID, optionally at a historical revision.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in v1.GetRecordInput) (*sdk.CallToolResult, v1.RecordOutput, error) {
		sess, err := svc.Registry.Resolve(ctx, in.Repo)
		if err != nil {
			return errorResult(err), v1.RecordOutput{}, nil
		}
		in.ClearRepo()
		if sess.Catalog == nil {
			return errorResult(catalogNotConfigured()), v1.RecordOutput{}, nil
		}
		out, err := sess.Catalog.GetRecord(ctx, in)
		if err != nil {
			return errorResult(err), v1.RecordOutput{}, nil
		}
		return nil, out, nil
	})

	sdk.AddTool(server, &sdk.Tool{
		Name:        ToolSearchMemory,
		Description: "Search catalog memory (titles, bodies, reference fields) with match reasons and snippets.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in v1.SearchMemoryInput) (*sdk.CallToolResult, v1.SearchMemoryOutput, error) {
		sess, err := svc.Registry.Resolve(ctx, in.Repo)
		if err != nil {
			return errorResult(err), v1.SearchMemoryOutput{}, nil
		}
		in.ClearRepo()
		if sess.Catalog == nil {
			return errorResult(catalogNotConfigured()), v1.SearchMemoryOutput{}, nil
		}
		out, err := sess.Catalog.SearchMemory(ctx, in)
		if err != nil {
			return errorResult(err), v1.SearchMemoryOutput{}, nil
		}
		return nil, out, nil
	})
}

// registerRunTools binds the foreman run lifecycle tools.
func registerRunTools(server *sdk.Server, svc *Services) {
	bindRun(server, svc, ToolStartRun, "Start or idempotently resume one workflow run. Pins the workflow definition, canonical base and feature spec revisions; acquires feature claims together.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.StartRunInput) (v1.StartRunOutput, error) {
			return fm.StartRun(ctx, in)
		})
	bindRun(server, svc, ToolFindRuns, "Search runs by feature, component, worktree and status. With no status the result covers active and paused runs only — an empty result does not mean no runs exist; status selects one of active, paused, completed or cancelled, and \"any\" lists every run regardless of status.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.FindRunsInput) (v1.FindRunsOutput, error) {
			return fm.FindRuns(ctx, in)
		})
	bindRun(server, svc, ToolGetRun, "Get one run in full: pinned revisions, step states, checkpoint, blockers and outstanding writes.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.GetRunInput) (v1.GetRunOutput, error) {
			return fm.GetRun(ctx, in)
		})
	bindRun(server, svc, ToolGetContext, "Assemble the durable context for features or a run: pinned revisions, architecture documents, components, standards, decisions, accepted changes and candidate features with match reasons.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.GetContextInput) (v1.GetContextOutput, error) {
			return fm.GetContext(ctx, in)
		})
	bindRun(server, svc, ToolClaimStep, "Claim or renew the current step of a run. Generation 0 claims afresh; a positive generation renews and fails with STALE_CLAIM when stale.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.ClaimStepInput) (v1.ClaimStepOutput, error) {
			return fm.ClaimStep(ctx, in)
		})
	bindRun(server, svc, ToolClaimFeatures, "Collect the feature claims of a run onto its affected features, atomically. A live claim of another run blocks with BLOCKED_BY_RUN unless the feature is transferred explicitly.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.ClaimFeaturesInput) (v1.ClaimFeaturesOutput, error) {
			return fm.ClaimFeatures(ctx, in)
		})
	bindRun(server, svc, ToolSaveCheckpoint, "Record recoverable run state and register temporary run files by path and digest.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.SaveCheckpointInput) (v1.SaveCheckpointOutput, error) {
			return fm.SaveCheckpoint(ctx, in)
		})
	bindRun(server, svc, ToolSubmitResult, "Complete the current step or pause the run with a blocker. Required outputs are validated against the pinned workflow definition.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.SubmitResultInput) (v1.SubmitResultOutput, error) {
			return fm.SubmitResult(ctx, in)
		})
	bindRun(server, svc, ToolResolveBlocker, "Resolve one blocker; the run resumes when no open blocker remains.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.ResolveBlockerInput) (v1.ResolveBlockerOutput, error) {
			return fm.ResolveBlocker(ctx, in)
		})
	bindRun(server, svc, ToolCancelRun, "Cancel one active or paused run: releases its feature claims immediately and cleans up its run directory. The escape hatch for an unrecoverable run; completed or cancelled runs are refused and a repeated request replays from the receipt.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.CancelRunInput) (v1.CancelRunOutput, error) {
			return fm.CancelRun(ctx, in)
		})
	bindRun(server, svc, ToolListPendingWrites, "List outstanding publication ledger entries.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.ListPendingWritesInput) (v1.ListPendingWritesOutput, error) {
			return fm.ListPendingWrites(ctx, in)
		})
	bindRun(server, svc, ToolAckWrite, "Acknowledge one publication operation after Git confirms it on the canonical branch.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.AckWriteInput) (v1.AckWriteOutput, error) {
			return fm.AckWrite(ctx, in)
		})
	bindRun(server, svc, ToolAnalyzeImpact, "Discover the features an accepted change may affect via reference graph and lexical matching; register candidates in the run and refresh its manifest.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.AnalyzeImpactInput) (v1.AnalyzeImpactOutput, error) {
			return fm.AnalyzeImpact(ctx, in)
		})
	bindRun(server, svc, ToolRecordDisposition, "Record the review decision for one impact candidate; the reason must explain the classification.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.RecordImpactDispositionInput) (v1.RecordImpactDispositionOutput, error) {
			return fm.RecordImpactDisposition(ctx, in)
		})
	bindRun(server, svc, ToolProposeChange, "Prepare a docs-only change set as a commit in the dedicated publication worktree, checked against the current canonical content.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.ProposeChangeInput) (v1.ProposeChangeOutput, error) {
			return fm.ProposeChange(ctx, in)
		})
	bindRun(server, svc, ToolConfirmPublication, "Publish a confirmed change set to the canonical branch; replays after a lost acknowledgment recognize the accepted commit.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.ConfirmPublicationInput) (v1.ConfirmPublicationOutput, error) {
			return fm.ConfirmPublication(ctx, in)
		})
	bindRun(server, svc, ToolIntegratePublication, "Integrate a confirmed publication onto the canonical branch: fast-forward merge only (never forced, never a merge commit, never a branch switch), pushes the canonical branch unless push is false, and acknowledges the ledger entry in the same call.",
		func(ctx context.Context, fm *foreman.Foreman, in v1.IntegratePublicationInput) (v1.IntegratePublicationOutput, error) {
			return fm.IntegratePublication(ctx, in)
		})
}

// repoScoped is implemented by every tool input that carries a repo
// selector: inputs embed v1.RepoSelector, whose methods are promoted.
type repoScoped interface {
	RepoPath() string
	ClearRepo()
}

// bindRun registers one foreman tool with its typed input and output. The
// repo selector resolves the session and is cleared from the input before
// the foreman sees it, so it never enters an idempotency payload hash.
func bindRun[In, Out any](server *sdk.Server, svc *Services, name, description string,
	handle func(context.Context, *foreman.Foreman, In) (Out, error)) {
	sdk.AddTool(server, &sdk.Tool{
		Name:        name,
		Description: description,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
		rs, ok := any(&in).(repoScoped)
		if !ok {
			var zero Out
			return errorResult(v1.NewError(v1.CodeInternal,
				"tool %s input does not carry a repo selector", name)), zero, nil
		}
		sess, err := svc.Registry.Resolve(ctx, rs.RepoPath())
		if err != nil {
			var zero Out
			return errorResult(err), zero, nil
		}
		rs.ClearRepo()
		if sess.Foreman == nil {
			var zero Out
			return errorResult(catalogNotConfigured()), zero, nil
		}
		out, err := handle(ctx, sess.Foreman, in)
		if err != nil {
			var zero Out
			return errorResult(err), zero, nil
		}
		return nil, out, nil
	})
}

// catalogNotConfigured builds the error returned when factory/project.yaml
// is missing or invalid.
func catalogNotConfigured() error {
	return v1.NewError(v1.CodeInvalidRequest,
		"project is not configured; commit factory/project.yaml first").
		WithDetails(map[string]any{"config_path": "factory/project.yaml"})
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
