// The show_* view tools: read-only presentation of the factory state. They
// are the single presentation entry point for every client: the structured
// content carries the versioned view payload, the tool's _meta.ui.resourceUri
// points MCP Apps hosts at the embedded single-file page that renders it,
// and the Markdown text block is the presentation for clients that do not
// advertise MCP Apps support. The two presentations are mutually exclusive:
// a host that renders the view never also receives the Markdown (see
// viewResult), so the text is never duplicated next to the UI.
//
// Views are assembled by internal/views from read-only sources: the run
// store opens through runstore.OpenReadOnly (never creating, migrating or
// writing state), catalog documents come from the canonical branch, and
// workflow definitions from the embedded package. A view call never updates
// run timestamps, leases, claims, events, Git refs or files, so the tools
// carry the read-only annotation.
package mcp

import (
	"context"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/views"
)

// View tool names exposed on the transport.
const (
	ToolShowBoard   = "show_board"
	ToolShowRun     = "show_run"
	ToolShowCatalog = "show_catalog"
)

// resourceMIMEType is the MCP Apps resource media type: an HTML document
// that runs as an embedded app view (SEP-1865). Text-only clients ignore
// the profile parameter and simply see an HTML resource.
const resourceMIMEType = "text/html;profile=mcp-app"

// View page assets and their ui:// resource URIs. The assets are embedded
// (go:embed) and pinned by the stale-assets test, so a lookup failure here
// is a build problem, not a runtime one.
var (
	boardResourceURI   = mustViewResourceURI("board.html")
	runResourceURI     = mustViewResourceURI("run.html")
	catalogResourceURI = mustViewResourceURI("catalog.html")
)

func mustViewResourceURI(page string) string {
	uri, err := views.ResourceURI(page)
	if err != nil {
		panic("factory-mcp: view asset " + page + ": " + err.Error())
	}
	return uri
}

// viewMeta builds the MCP Apps tool metadata. Hosts read the canonical
// _meta.ui.resourceUri; the flat _meta["ui/resourceUri"] form is the
// deprecated legacy key that hosts are still required to check, so both are
// emitted with the same value (the same normalization the official ext-apps
// server helper applies).
func viewMeta(resourceURI string) sdk.Meta {
	return sdk.Meta{
		"ui":             sdk.Meta{"resourceUri": resourceURI},
		"ui/resourceUri": resourceURI,
	}
}

// uiExtensionID is the MCP Apps extension identifier (SEP-1865). Hosts that
// can render views advertise it in the extensions field of the capabilities
// they send during initialize — an advertisement that reflects whether the
// host supports MCP Apps and has it enabled. The official ext-apps server
// helper applies the same check (getUiCapability).
const uiExtensionID = "io.modelcontextprotocol/ui"

// clientSupportsApps reports whether a client's initialize capabilities
// advertise MCP Apps support for the media type our view pages are served
// with. The extension settings object is optional; when a host lists
// mimeTypes, our resource media type must be among them — the condition the
// official getUiCapability example applies. A client that does not advertise
// the extension (or lists only foreign media types) gets the Markdown text
// presentation instead of the UI-only result.
func clientSupportsApps(caps *sdk.ClientCapabilities) bool {
	if caps == nil {
		return false
	}
	settings, ok := caps.Extensions[uiExtensionID]
	if !ok {
		return false
	}
	object, ok := settings.(map[string]any)
	if !ok {
		// Advertised with nil or unexpected settings: supported.
		return true
	}
	listed, ok := object["mimeTypes"]
	if !ok {
		return true
	}
	// The host listed media types; ours must be among them. The value is
	// []any after a wire round trip and []string when assigned in-process.
	switch types := listed.(type) {
	case []any:
		for _, item := range types {
			if mime, ok := item.(string); ok && mime == resourceMIMEType {
				return true
			}
		}
	case []string:
		for _, mime := range types {
			if mime == resourceMIMEType {
				return true
			}
		}
	}
	return false
}

// hostSupportsApps reports whether the client that issued req advertised MCP
// Apps support during the initialize handshake. Sessions without recorded
// initialize parameters fall back to the Markdown text presentation, so the
// text-only path stays the safe default.
func hostSupportsApps(req *sdk.CallToolRequest) bool {
	if req == nil || req.Session == nil {
		return false
	}
	ip := req.Session.InitializeParams()
	if ip == nil {
		return false
	}
	return clientSupportsApps(ip.Capabilities)
}

// viewResult builds the tool result of a successful view render. MCP Apps
// hosts get the view only: empty text content, with the payload in
// structuredContent and the page named by the tool's _meta.ui.resourceUri.
// Every other client gets the canonical Markdown text block (the SDK still
// fills structuredContent from the typed result).
func viewResult(req *sdk.CallToolRequest, markdown string) *sdk.CallToolResult {
	if hostSupportsApps(req) {
		// Content must be an empty, non-nil slice: the SDK replaces a nil
		// Content with a serialized-JSON text fallback, which would surface
		// raw JSON in UI hosts. An empty array is valid on the wire
		// ("content":[]) and renders as nothing.
		return &sdk.CallToolResult{Content: []sdk.Content{}}
	}
	return textResult(markdown)
}

// registerViewTools binds the three read-only view tools.
func registerViewTools(server *sdk.Server, svc *Services) {
	sdk.AddTool(server, &sdk.Tool{
		Name:        ToolShowBoard,
		Title:       "Factory board",
		Description: "Show the run board: runs that need attention (blocked), runs in flight, and recently finished runs, with step position, first blocker and next action. Read-only; renders as a board view in MCP Apps hosts and as Markdown text elsewhere.",
		Meta:        viewMeta(boardResourceURI),
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, Title: "Factory board"},
	}, func(ctx context.Context, req *sdk.CallToolRequest, in v1.ShowBoardInput) (*sdk.CallToolResult, v1.ShowBoardResult, error) {
		sess, err := svc.Registry.Resolve(ctx, in.Repo)
		if err != nil {
			return errorResult(err), v1.ShowBoardResult{}, nil
		}
		in.ClearRepo()
		board, err := views.New(sess.Repo, sess.Config, sess.Catalog).Board(ctx)
		if err != nil {
			return errorResult(err), v1.ShowBoardResult{}, nil
		}
		return viewResult(req, views.RenderBoard(board)), v1.ShowBoardResult{
			Summary: views.SummaryBoard(board),
			Board:   board,
		}, nil
	})

	sdk.AddTool(server, &sdk.Tool{
		Name:        ToolShowRun,
		Title:       "Factory run",
		Description: "Show the detail view of one run: step track, open and resolved blockers, checkpoint, verification progress, attempts, pending writes and the event timeline. Read-only; requires run_id.",
		Meta:        viewMeta(runResourceURI),
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, Title: "Factory run"},
	}, func(ctx context.Context, req *sdk.CallToolRequest, in v1.ShowRunInput) (*sdk.CallToolResult, v1.ShowRunResult, error) {
		sess, err := svc.Registry.Resolve(ctx, in.Repo)
		if err != nil {
			return errorResult(err), v1.ShowRunResult{}, nil
		}
		in.ClearRepo()
		detail, err := views.New(sess.Repo, sess.Config, sess.Catalog).Run(ctx, in.RunID)
		if err != nil {
			return errorResult(err), v1.ShowRunResult{}, nil
		}
		return viewResult(req, views.RenderRun(detail)), v1.ShowRunResult{
			Summary:   views.SummaryRun(detail),
			RunDetail: detail,
		}, nil
	})

	sdk.AddTool(server, &sdk.Tool{
		Name:        ToolShowCatalog,
		Title:       "Factory catalog",
		Description: "Show the catalog overview: every feature with its lifecycle state, spec revisions, unmet dependencies, active claims and the buildable verdict. Read-only; requires a configured project.",
		Meta:        viewMeta(catalogResourceURI),
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, Title: "Factory catalog"},
	}, func(ctx context.Context, req *sdk.CallToolRequest, in v1.ShowCatalogInput) (*sdk.CallToolResult, v1.ShowCatalogResult, error) {
		sess, err := svc.Registry.Resolve(ctx, in.Repo)
		if err != nil {
			return errorResult(err), v1.ShowCatalogResult{}, nil
		}
		in.ClearRepo()
		catalog, err := views.New(sess.Repo, sess.Config, sess.Catalog).Catalog(ctx)
		if err != nil {
			return errorResult(err), v1.ShowCatalogResult{}, nil
		}
		return viewResult(req, views.RenderCatalog(catalog)), v1.ShowCatalogResult{
			Summary: views.SummaryCatalog(catalog),
			Catalog: catalog,
		}, nil
	})
}

// registerViewResources serves the embedded single-file view pages as MCP
// resources. MCP Apps hosts read the resource named by a tool's
// _meta.ui.resourceUri and render it as an embedded view; the pages are
// fully self-contained (no network subresources), so they work both here
// and in the local dashboard.
func registerViewResources(server *sdk.Server) {
	pages := []struct{ page, uri, description string }{
		{"board.html", boardResourceURI, "The factory run board view (blocked, active, recent runs)."},
		{"run.html", runResourceURI, "The factory run detail view (steps, blockers, verification, events)."},
		{"catalog.html", catalogResourceURI, "The factory catalog overview view (features, claims, buildable)."},
	}
	for _, p := range pages {
		uri, description := p.uri, p.description
		server.AddResource(&sdk.Resource{
			Name:        "factory-view-" + strings.TrimSuffix(p.page, ".html"),
			URI:         uri,
			Description: description,
			MIMEType:    resourceMIMEType,
		}, func(_ context.Context, _ *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
			data, err := views.Asset(strings.TrimPrefix(uri, views.ResourceURIPrefix))
			if err != nil {
				return nil, err
			}
			return &sdk.ReadResourceResult{
				Contents: []*sdk.ResourceContents{{
					URI:      uri,
					MIMEType: resourceMIMEType,
					Text:     string(data),
				}},
			}, nil
		})
	}
}

// textResult wraps rendered Markdown as the tool's text content. The SDK
// keeps a non-nil Content as-is and still fills structuredContent from the
// typed result, so text-only clients get Markdown alongside the structured
// payload. viewResult is the entry point that decides between this and the
// UI-only result.
func textResult(markdown string) *sdk.CallToolResult {
	return &sdk.CallToolResult{
		Content: []sdk.Content{&sdk.TextContent{Text: markdown}},
	}
}
