// Protocol-level tests for the show_* view tools and their MCP Apps
// resources: the tool metadata text-only and UI clients discover, the
// Markdown + structured content contract, and the read-only guarantee over
// the real stdio transport.
package integration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// decodeStructured encodes a tool result's structuredContent into out.
func decodeStructured[T any](t *testing.T, res *sdk.CallToolResult, what string) T {
	t.Helper()
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("encode %s structured content: %v", what, err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s structured content: %v", what, err)
	}
	return out
}

// requireTextContent returns the first text block of a tool result.
func requireTextContent(t *testing.T, res *sdk.CallToolResult, what string) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatalf("%s result has no content", what)
	}
	text, ok := res.Content[0].(*sdk.TextContent)
	if !ok {
		t.Fatalf("%s content is not text: %+v", what, res.Content[0])
	}
	return text.Text
}

// TestViewToolsAdvertiseMCPApps pins the discovery contract every host
// relies on: the three show_* tools carry the MCP Apps resource URI in both
// the canonical _meta.ui.resourceUri and the legacy flat key, and are
// annotated read-only.
func TestViewToolsAdvertiseMCPApps(t *testing.T) {
	bin := testutil.BuildFactoryMCP(t)
	session := startServer(t, bin, newProjectRepo(t))

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	byName := map[string]*sdk.Tool{}
	for _, tool := range tools.Tools {
		byName[tool.Name] = tool
	}

	for name, page := range map[string]string{
		"show_board":   "board.html",
		"show_run":     "run.html",
		"show_catalog": "catalog.html",
	} {
		tool, ok := byName[name]
		if !ok {
			t.Errorf("tool %s is not registered", name)
			continue
		}
		wantURI := "ui://factory/" + page
		ui, ok := tool.Meta["ui"].(map[string]any)
		if !ok {
			t.Errorf("%s: _meta.ui missing: %+v", name, tool.Meta)
		} else if got := ui["resourceUri"]; got != wantURI {
			t.Errorf("%s: _meta.ui.resourceUri = %v, want %s", name, got, wantURI)
		}
		// The deprecated flat key must carry the same value: hosts are
		// required to check both.
		if got := tool.Meta["ui/resourceUri"]; got != wantURI {
			t.Errorf("%s: _meta[\"ui/resourceUri\"] = %v, want %s", name, got, wantURI)
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s: tool is not annotated read-only: %+v", name, tool.Annotations)
		}
	}

	// show_run requires run_id in its input schema.
	schema, _ := byName["show_run"].InputSchema.(map[string]any)
	required, _ := schema["required"].([]any)
	var hasRunID bool
	for _, item := range required {
		if s, _ := item.(string); s == "run_id" {
			hasRunID = true
		}
	}
	if !hasRunID {
		t.Errorf("show_run input schema does not require run_id: %+v", schema)
	}
}

// TestViewResourcesServed checks the embedded page resources: listed with
// the MCP Apps MIME type and readable as fully self-contained documents.
func TestViewResourcesServed(t *testing.T) {
	bin := testutil.BuildFactoryMCP(t)
	session := startServer(t, bin, newProjectRepo(t))

	list, err := session.ListResources(context.Background(), nil)
	if err != nil {
		t.Fatalf("list resources: %v", err)
	}
	byURI := map[string]*sdk.Resource{}
	for _, res := range list.Resources {
		byURI[res.URI] = res
	}
	if len(list.Resources) != 3 {
		t.Errorf("expected exactly 3 view resources, got %d: %v", len(list.Resources), list.Resources)
	}

	for _, page := range []string{"board.html", "run.html", "catalog.html"} {
		uri := "ui://factory/" + page
		res, ok := byURI[uri]
		if !ok {
			t.Errorf("resource %s is not registered", uri)
			continue
		}
		if res.MIMEType != "text/html;profile=mcp-app" {
			t.Errorf("%s mimeType = %q", uri, res.MIMEType)
		}

		read, err := session.ReadResource(context.Background(), &sdk.ReadResourceParams{URI: uri})
		if err != nil {
			t.Errorf("read %s: %v", uri, err)
			continue
		}
		if len(read.Contents) != 1 {
			t.Errorf("%s: expected one content block, got %d", uri, len(read.Contents))
			continue
		}
		content := read.Contents[0]
		if content.URI != uri {
			t.Errorf("%s: content URI = %q", uri, content.URI)
		}
		if content.MIMEType != "text/html;profile=mcp-app" {
			t.Errorf("%s: content mimeType = %q", uri, content.MIMEType)
		}
		// The page must be self-contained: no network subresources, and the
		// document carries its own script and style.
		text := content.Text
		if !strings.HasPrefix(text, "<!DOCTYPE html>") {
			t.Errorf("%s: content is not an HTML document", uri)
		}
		if !strings.Contains(text, "<script>") || !strings.Contains(text, "<style>") {
			t.Errorf("%s: content does not carry inline script and style", uri)
		}
		for _, forbidden := range []string{"http://", "https://", "<script src", "<link "} {
			if strings.Contains(text, forbidden) {
				t.Errorf("%s: content references %q; view pages must load nothing from the network", uri, forbidden)
			}
		}
	}
}

// TestShowBoardEmptyRepo: a repository without factory state yields an
// empty board — never an error, and never a created state database.
func TestShowBoardEmptyRepo(t *testing.T) {
	root := testutil.NewRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	session := startServer(t, bin, root)

	res := callTool(t, session, "show_board", map[string]any{})
	if res.IsError {
		t.Fatalf("show_board on an empty repo returned an error: %+v", res.Content)
	}
	out := decodeStructured[v1.ShowBoardResult](t, res, "show_board")
	if out.Board.SchemaVersion != v1.ViewsSchemaVersion {
		t.Errorf("board schema version = %d, want %d", out.Board.SchemaVersion, v1.ViewsSchemaVersion)
	}
	if out.Board.Counts != (v1.BoardCounts{}) {
		t.Errorf("board counts = %+v, want zero", out.Board.Counts)
	}
	if out.Summary == "" {
		t.Errorf("board result carries no summary")
	}
	markdown := requireTextContent(t, res, "show_board")
	if !strings.Contains(markdown, "board") && !strings.Contains(markdown, "Board") {
		t.Errorf("board text content does not look like the board Markdown:\n%s", markdown)
	}

	// The read-only guarantee end to end: no state database was created.
	if _, err := os.Stat(filepath.Join(root, "factory", "state.sqlite")); !os.IsNotExist(err) {
		t.Errorf("show_board created state database files (stat err = %v)", err)
	}

	// The catalog view needs a configured project; the run view needs an
	// existing run. Both fail with typed errors, not panics.
	catRes := callTool(t, session, "show_catalog", map[string]any{})
	if err := toolDomainError(t, catRes); err.Code != v1.CodeInvalidRequest {
		t.Errorf("show_catalog on an unconfigured repo: code = %q, want %q", err.Code, v1.CodeInvalidRequest)
	}
	runRes := callTool(t, session, "show_run", map[string]any{"run_id": "run-ghost"})
	if err := toolDomainError(t, runRes); err.Code != v1.CodeNotFound {
		t.Errorf("show_run without state: code = %q, want %q", err.Code, v1.CodeNotFound)
	}
}

// TestShowBoardContentGatingByHostCapabilities pins the presentation
// contract decided at call time from the client's initialize capabilities:
// a host advertising the MCP Apps extension (io.modelcontextprotocol/ui)
// receives the view only — an empty content array, never a Markdown text
// block next to the UI — while clients that do not advertise it, or that
// list foreign media types, keep the canonical Markdown. structuredContent
// carries the payload either way, and errors always keep their text.
func TestShowBoardContentGatingByHostCapabilities(t *testing.T) {
	bin := testutil.BuildFactoryMCP(t)
	const mime = "text/html;profile=mcp-app"

	tests := []struct {
		name     string
		caps     *sdk.ClientCapabilities
		wantText bool
	}{
		{
			name: "apps host with matching mime type",
			caps: &sdk.ClientCapabilities{Extensions: map[string]any{
				"io.modelcontextprotocol/ui": map[string]any{"mimeTypes": []string{mime}},
			}},
		},
		{
			name: "apps host without settings",
			caps: &sdk.ClientCapabilities{Extensions: map[string]any{
				"io.modelcontextprotocol/ui": map[string]any{},
			}},
		},
		{
			name: "host listing a foreign mime type",
			caps: &sdk.ClientCapabilities{Extensions: map[string]any{
				"io.modelcontextprotocol/ui": map[string]any{
					"mimeTypes": []string{"application/vnd.example;profile=other"},
				},
			}},
			wantText: true,
		},
		{
			name:     "client without the extension",
			caps:     &sdk.ClientCapabilities{},
			wantText: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			session := startServerCaps(t, bin, testutil.NewRepo(t), tc.caps)
			res := callTool(t, session, "show_board", map[string]any{})
			if res.IsError {
				t.Fatalf("show_board returned an error: %+v", res.Content)
			}
			if tc.wantText {
				markdown := requireTextContent(t, res, "show_board")
				if !strings.Contains(markdown, "Factory board") {
					t.Errorf("text content does not look like the board Markdown:\n%s", markdown)
				}
			} else if len(res.Content) != 0 {
				t.Errorf("apps host got %d content blocks, want none: %+v", len(res.Content), res.Content)
			}
			// The view payload rides in structuredContent either way.
			out := decodeStructured[v1.ShowBoardResult](t, res, "show_board")
			if out.Board.SchemaVersion != v1.ViewsSchemaVersion {
				t.Errorf("board schema version = %d, want %d", out.Board.SchemaVersion, v1.ViewsSchemaVersion)
			}
		})
	}

	// Errors keep their text even for apps hosts: the view has nothing to
	// say about a failed call.
	t.Run("errors stay textual for apps hosts", func(t *testing.T) {
		session := startServerCaps(t, bin, testutil.NewRepo(t), &sdk.ClientCapabilities{
			Extensions: map[string]any{
				"io.modelcontextprotocol/ui": map[string]any{"mimeTypes": []string{mime}},
			},
		})
		res := callTool(t, session, "show_catalog", map[string]any{})
		if err := toolDomainError(t, res); err.Code != v1.CodeInvalidRequest {
			t.Fatalf("show_catalog on an unconfigured repo: code = %q, want %q", err.Code, v1.CodeInvalidRequest)
		}
		if len(res.Content) == 0 {
			t.Error("error result for an apps host carries no text content")
		}
	})
}

// seedViewRun writes one active run into the repository's state database
// through the read-write store. This is test setup only: the view tools
// themselves must never write.
func seedViewRun(t *testing.T, root string) {
	t.Helper()
	ctx := context.Background()
	repo, err := gitstore.Discover(ctx, root)
	if err != nil {
		t.Fatalf("discover repo: %v", err)
	}
	store, err := runstore.Open(repo.StateDBPath())
	if err != nil {
		t.Fatalf("open state db: %v", err)
	}
	defer store.Close()
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		return tx.InsertRun(runstore.Run{
			ID: "run-alpha", ProjectID: "3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d",
			WorkflowKey: "feature-implementation", Version: 1, Digest: "digest",
			Status: "active", CurrentStep: "implement",
			Worktree:  repo.WorktreeRoot,
			CreatedAt: "2026-06-15T09:00:00Z", UpdatedAt: "2026-06-15T10:00:00Z",
		}, []runstore.RunFeature{{RunID: "run-alpha", FeatureID: "F-alpha", SpecRevision: 1}}, nil)
	})
	if err != nil {
		t.Fatalf("seed run: %v", err)
	}
}

// TestShowRunWithSeededState exercises show_board, show_run and
// show_catalog against a configured repo with a feature and one seeded
// run, and pins that serving all three views leaves the state database
// byte-identical.
func TestShowRunWithSeededState(t *testing.T) {
	root := newProjectRepo(t)
	testutil.WriteFile(t, root, "factory/features/F-alpha.md", `---
schema_version: 1
id: F-alpha
title: Login flow
status: fully-specified
spec_revision: 1
---

## Outcome

Users can log in.
`)
	testutil.CommitAll(t, root, "seed feature")
	seedViewRun(t, root)

	repo, err := gitstore.Discover(context.Background(), root)
	if err != nil {
		t.Fatalf("discover repo: %v", err)
	}
	dbPath := repo.StateDBPath()
	before := fileDigest(t, dbPath)

	bin := testutil.BuildFactoryMCP(t)
	session := startServer(t, bin, root)

	// Board: the seeded run shows up as active, at its workflow step.
	boardRes := callTool(t, session, "show_board", map[string]any{})
	if boardRes.IsError {
		t.Fatalf("show_board: %+v", boardRes.Content)
	}
	board := decodeStructured[v1.ShowBoardResult](t, boardRes, "show_board")
	if board.Board.Counts.Active != 1 {
		t.Errorf("board counts = %+v, want one active run", board.Board.Counts)
	}
	if len(board.Board.Groups.Active) != 1 {
		t.Fatalf("active group = %+v, want one row", board.Board.Groups.Active)
	}
	row := board.Board.Groups.Active[0]
	if row.RunID != "run-alpha" || row.Status != v1.RunActive {
		t.Errorf("board row = %+v", row)
	}
	if row.StepPosition == 0 || row.StepCount == 0 {
		t.Errorf("board row has no step position: %+v", row)
	}
	if len(row.Features) != 1 || row.Features[0].ID != "F-alpha" {
		t.Errorf("board row features = %+v", row.Features)
	}
	if row.Features[0].Title != "Login flow" {
		t.Errorf("board row feature title = %q, want the canonical catalog title", row.Features[0].Title)
	}

	// Run detail: the full view of the seeded run.
	runRes := callTool(t, session, "show_run", map[string]any{"run_id": "run-alpha"})
	if runRes.IsError {
		t.Fatalf("show_run: %+v", runRes.Content)
	}
	run := decodeStructured[v1.ShowRunResult](t, runRes, "show_run")
	detail := run.RunDetail
	if detail.RunID != "run-alpha" || detail.Status != v1.RunActive {
		t.Errorf("run detail = %+v", detail)
	}
	if detail.CurrentStep != "implement" || detail.CurrentStepTitle == "" {
		t.Errorf("run step = %q (title %q)", detail.CurrentStep, detail.CurrentStepTitle)
	}
	if len(detail.Steps) == 0 {
		t.Errorf("run detail has no step track")
	}
	if len(detail.Features) != 1 || detail.Features[0].Title != "Login flow" {
		t.Errorf("run detail features = %+v", detail.Features)
	}
	if run.Summary == "" {
		t.Errorf("run result carries no summary")
	}
	markdown := requireTextContent(t, runRes, "show_run")
	if !strings.Contains(markdown, "run-alpha") {
		t.Errorf("run Markdown does not mention the run ID:\n%s", markdown)
	}

	// Unknown and empty run IDs fail with typed errors.
	ghost := callTool(t, session, "show_run", map[string]any{"run_id": "run-ghost"})
	if err := toolDomainError(t, ghost); err.Code != v1.CodeNotFound {
		t.Errorf("show_run ghost: code = %q, want %q", err.Code, v1.CodeNotFound)
	}
	empty := callTool(t, session, "show_run", map[string]any{"run_id": "  "})
	if err := toolDomainError(t, empty); err.Code != v1.CodeInvalidRequest {
		t.Errorf("show_run empty: code = %q, want %q", err.Code, v1.CodeInvalidRequest)
	}

	// Catalog: the seeded feature is listed and buildable.
	catRes := callTool(t, session, "show_catalog", map[string]any{})
	if catRes.IsError {
		t.Fatalf("show_catalog: %+v", catRes.Content)
	}
	catalog := decodeStructured[v1.ShowCatalogResult](t, catRes, "show_catalog")
	if len(catalog.Catalog.Features) != 1 {
		t.Fatalf("catalog features = %+v", catalog.Catalog.Features)
	}
	feature := catalog.Catalog.Features[0]
	if feature.ID != "F-alpha" || !feature.Buildable {
		t.Errorf("catalog feature = %+v, want F-alpha buildable", feature)
	}
	if catalog.Catalog.BuildableCount != 1 || catalog.Catalog.Counts["fully-specified"] != 1 {
		t.Errorf("catalog counts = %+v, buildable = %d", catalog.Catalog.Counts, catalog.Catalog.BuildableCount)
	}

	// The read-only guarantee end to end: every view call left the state
	// database byte-identical.
	if after := fileDigest(t, dbPath); after != before {
		t.Errorf("state database changed across view calls: %s -> %s", before, after)
	}
}

// TestViewToolsPluginRepoSelector: the view tools go through the same
// registry as the workflow tools, so in plugin mode a missing or relative
// repo is rejected with the plugin-mode error before any view is assembled.
func TestViewToolsPluginRepoSelector(t *testing.T) {
	root := newProjectRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	pluginDir := t.TempDir()
	// Launch from the project root so a relative repo would otherwise
	// resolve from the server's working directory.
	session := startServerEnv(t, bin, root, pluginEnv(pluginDir))

	requirePluginRepoError(t, callTool(t, session, "show_board", map[string]any{}),
		"show_board without repo")
	requirePluginRepoError(t,
		callTool(t, session, "show_run", map[string]any{"run_id": "run-alpha", "repo": "some/relative/path"}),
		"show_run with relative repo")
	requirePluginRepoError(t, callTool(t, session, "show_catalog", map[string]any{}),
		"show_catalog without repo")

	// An absolute repo resolves like anywhere else.
	res := callTool(t, session, "show_board", map[string]any{"repo": root})
	if res.IsError {
		t.Fatalf("show_board with absolute repo: %+v", res.Content)
	}
}

// TestShowRunUntrustedStrings: view content assembled from untrusted
// repository strings (blocker messages, next actions, feature titles) must
// never crash the view, must not leak raw control characters into the
// Markdown, and must round-trip through structured content as data.
func TestShowRunUntrustedStrings(t *testing.T) {
	root := newProjectRepo(t)
	seedViewRun(t, root)

	// Inject a hostile blocker message and checkpoint next action straight
	// into the state database (test setup only).
	ctx := context.Background()
	repo, err := gitstore.Discover(ctx, root)
	if err != nil {
		t.Fatalf("discover repo: %v", err)
	}
	hostile := "<script>alert('xss')</script> # heading\n\n- bullet " +
		strings.Repeat("A", 500) + " `code` ![img](x) [link](javascript:alert(1))"
	store, err := runstore.Open(repo.StateDBPath())
	if err != nil {
		t.Fatalf("open state db: %v", err)
	}
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		if err := tx.InsertBlocker(runstore.Blocker{
			ID: "blk-hostile", RunID: "run-alpha", Kind: "blocker",
			Message: hostile, Status: "open", CreatedAt: "2026-06-15T11:00:00Z",
		}); err != nil {
			return err
		}
		return tx.UpsertCheckpoint(runstore.Checkpoint{
			RunID: "run-alpha", Generation: 1, NextAction: hostile,
			SavedAt: "2026-06-15T11:00:00Z",
		})
	})
	store.Close()
	if err != nil {
		t.Fatalf("seed hostile strings: %v", err)
	}

	bin := testutil.BuildFactoryMCP(t)
	session := startServer(t, bin, root)

	res := callTool(t, session, "show_run", map[string]any{"run_id": "run-alpha"})
	if res.IsError {
		t.Fatalf("show_run with hostile strings: %+v", res.Content)
	}
	detail := decodeStructured[v1.ShowRunResult](t, res, "show_run").RunDetail

	// The structured payload carries the hostile text as inert data.
	var found bool
	for _, b := range detail.Blockers {
		if b.ID == "blk-hostile" {
			found = true
			if b.Message != hostile {
				t.Errorf("blocker message was altered in structured content")
			}
		}
	}
	if !found {
		t.Errorf("hostile blocker missing from structured content")
	}
	if detail.NextAction != hostile {
		t.Errorf("next action was altered in structured content")
	}

	// The Markdown fallback collapses the hostile text onto single lines
	// (truncateText replaces newlines) and caps its length, so a 500-char
	// payload cannot flood the response.
	markdown := requireTextContent(t, res, "show_run")
	if strings.Contains(markdown, "<script>alert('xss')</script> # heading\n") {
		t.Errorf("Markdown kept a raw multi-line hostile payload:\n%s", markdown)
	}
	for _, line := range strings.Split(markdown, "\n") {
		if len(line) > 400 {
			t.Errorf("Markdown line exceeds the truncation cap (%d chars): %q", len(line), line[:60])
		}
	}
}
