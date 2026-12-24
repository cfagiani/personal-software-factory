// Plugin-mode tests: a non-empty FACTORY_PLUGIN_ROOT environment variable
// (set by the plugin launchers) starts the server outside any project, so
// every call must name its repository with an absolute path.
package integration

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	factorymcp "github.com/cfagiani/personal-software-factory/internal/mcp"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// pluginEnv returns the environment entries that start a server in plugin
// mode with the given plugin root.
func pluginEnv(pluginRoot string) []string {
	return []string{factorymcp.PluginRootEnv + "=" + pluginRoot}
}

// callTool invokes a tool on a connected session and returns the raw result,
// whether or not it is an error result.
func callTool(t *testing.T, session *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return res
}

// callFactoryInfoArgs invokes factory_info with the given arguments and
// decodes its output.
func callFactoryInfoArgs(t *testing.T, session *sdk.ClientSession, args map[string]any) v1.FactoryInfoOutput {
	t.Helper()
	res := callTool(t, session, "factory_info", args)
	if res.IsError {
		t.Fatalf("factory_info returned an error: %+v", res.Content)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("encode factory_info result: %v", err)
	}
	var out v1.FactoryInfoOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode factory_info result: %v", err)
	}
	return out
}

// toolDomainError decodes the structured v1 error of an error result.
func toolDomainError(t *testing.T, res *sdk.CallToolResult) v1.Error {
	t.Helper()
	if !res.IsError {
		t.Fatalf("expected an error result, got content: %+v", res.Content)
	}
	if len(res.Content) == 0 {
		t.Fatal("error result has no content")
	}
	text, ok := res.Content[0].(*sdk.TextContent)
	if !ok {
		t.Fatalf("error result content is not text: %+v", res.Content[0])
	}
	var payload struct {
		Error v1.Error `json:"error"`
	}
	if err := json.Unmarshal([]byte(text.Text), &payload); err != nil {
		t.Fatalf("decode error payload %q: %v", text.Text, err)
	}
	return payload.Error
}

// requirePluginRepoError asserts that a tool result carries the plugin-mode
// repo error: INVALID_REQUEST, telling the agent to pass an absolute
// worktree path, with the plugin_mode detail.
func requirePluginRepoError(t *testing.T, res *sdk.CallToolResult, what string) {
	t.Helper()
	err := toolDomainError(t, res)
	if err.Code != v1.CodeInvalidRequest {
		t.Errorf("%s: error code = %q, want %q", what, err.Code, v1.CodeInvalidRequest)
	}
	if !strings.Contains(err.Message, "absolute") {
		t.Errorf("%s: error message does not name the absolute path requirement: %q", what, err.Message)
	}
	if mode, _ := err.Details["plugin_mode"].(bool); !mode {
		t.Errorf("%s: error details missing plugin_mode: %+v", what, err.Details)
	}
}

// TestPluginModeRejectsMissingAndRelativeRepo: a plugin-mode server keeps
// the full tool surface discoverable outside any worktree, but every tool
// registration path rejects a missing or relative repo.
func TestPluginModeRejectsMissingAndRelativeRepo(t *testing.T) {
	bin := testutil.BuildFactoryMCP(t)
	pluginDir := t.TempDir()
	// Launch from the plugin directory: outside any Git worktree, and not
	// the project either. The server must still start.
	session := startServerEnv(t, bin, pluginDir, pluginEnv(pluginDir))

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools.Tools) != 25 {
		t.Errorf("expected 25 tools, got %d: %v", len(tools.Tools), toolNames(tools))
	}

	// factory_info (its own registration path) rejects a missing repo.
	requirePluginRepoError(t, callTool(t, session, "factory_info", map[string]any{}),
		"factory_info without repo")

	// A catalog tool rejects a relative repo.
	requirePluginRepoError(t,
		callTool(t, session, "list_features", map[string]any{"repo": "some/relative/path"}),
		"list_features with relative repo")

	// A run tool (bindRun path) rejects a missing repo.
	requirePluginRepoError(t, callTool(t, session, "find_runs", map[string]any{}),
		"find_runs without repo")
}

// TestPluginModeResolvesAbsoluteRepos: in plugin mode an absolute repo input
// resolves like anywhere else — including a directory inside the worktree —
// while relative inputs are rejected even when they resolve from the
// server's working directory.
func TestPluginModeResolvesAbsoluteRepos(t *testing.T) {
	root := newProjectRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	pluginDir := t.TempDir()
	// Launch from the project root so relative paths would resolve from the
	// server's working directory outside plugin mode.
	session := startServerEnv(t, bin, root, pluginEnv(pluginDir))

	// Relative inputs are rejected despite being resolvable from cwd.
	requirePluginRepoError(t, callTool(t, session, "factory_info", map[string]any{"repo": "."}),
		"factory_info repo='.'")
	requirePluginRepoError(t, callTool(t, session, "factory_info", map[string]any{"repo": "factory"}),
		"factory_info repo='factory'")

	// An absolute repo resolves to the project.
	info := callFactoryInfoArgs(t, session, map[string]any{"repo": root})
	if !info.Configured {
		t.Errorf("project not configured (source=%q)", info.ConfigSource)
	}
	if testutil.RealPath(t, info.WorktreeRoot) != testutil.RealPath(t, root) {
		t.Errorf("worktree root = %q, want %q", info.WorktreeRoot, root)
	}

	// A directory inside the worktree resolves to the same worktree root.
	inner := callFactoryInfoArgs(t, session, map[string]any{"repo": filepath.Join(root, "factory")})
	if inner.WorktreeRoot != info.WorktreeRoot {
		t.Errorf("inner repo resolved to %q, want %q", inner.WorktreeRoot, info.WorktreeRoot)
	}
}

// TestPluginModeLinkedWorktree: a plugin-mode server resolves a linked
// worktree's own session, and the worktree shares the run state through the
// Git common directory.
func TestPluginModeLinkedWorktree(t *testing.T) {
	root := newProjectRepo(t)
	wt := filepath.Join(t.TempDir(), "linked-worktree")
	testutil.AddWorktree(t, root, wt, "feature/plugin-mode")
	bin := testutil.BuildFactoryMCP(t)
	pluginDir := t.TempDir()
	session := startServerEnv(t, bin, pluginDir, pluginEnv(pluginDir))

	infoMain := callFactoryInfoArgs(t, session, map[string]any{"repo": root})
	infoWt := callFactoryInfoArgs(t, session, map[string]any{"repo": wt})

	if !infoMain.Configured || !infoWt.Configured {
		t.Fatalf("projects not configured: main=%v worktree=%v", infoMain.Configured, infoWt.Configured)
	}
	if testutil.RealPath(t, infoWt.WorktreeRoot) != testutil.RealPath(t, wt) {
		t.Errorf("worktree root = %q, want %q", infoWt.WorktreeRoot, wt)
	}
	if infoWt.Branch != "feature/plugin-mode" {
		t.Errorf("linked branch = %q, want feature/plugin-mode", infoWt.Branch)
	}
	if testutil.RealPath(t, infoWt.CommonDir) != testutil.RealPath(t, infoMain.CommonDir) {
		t.Errorf("common dir mismatch: %q vs %q", infoWt.CommonDir, infoMain.CommonDir)
	}
	if infoWt.StateDBPath != infoMain.StateDBPath {
		t.Errorf("state db path mismatch: %q vs %q", infoWt.StateDBPath, infoMain.StateDBPath)
	}
}

// TestNonPluginModeUnchanged: outside plugin mode the server starts and
// lists tools outside any worktree, an omitted repo falls back to the
// default directory, and relative repos resolve against the working
// directory.
func TestNonPluginModeUnchanged(t *testing.T) {
	root := newProjectRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	outside := t.TempDir()

	// Outside any worktree the server starts and lists tools; factory_info
	// explains that the repo input is required.
	session := startServer(t, bin, outside)
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools.Tools) != 25 {
		t.Errorf("expected 25 tools, got %d: %v", len(tools.Tools), toolNames(tools))
	}
	infoErr := toolDomainError(t, callTool(t, session, "factory_info", map[string]any{}))
	if !strings.Contains(infoErr.Message, "not inside a Git worktree") {
		t.Errorf("expected the default-directory worktree error, got: %q", infoErr.Message)
	}

	// An absolute repo resolves even from outside the worktree.
	info := callFactoryInfoArgs(t, session, map[string]any{"repo": root})
	if !info.Configured {
		t.Errorf("project not configured (source=%q)", info.ConfigSource)
	}

	// Inside a worktree, a relative repo still resolves against the working
	// directory: plugin mode is what rejects relative paths.
	sessionIn := startServer(t, bin, root)
	infoIn := callFactoryInfoArgs(t, sessionIn, map[string]any{"repo": "factory"})
	if testutil.RealPath(t, infoIn.WorktreeRoot) != testutil.RealPath(t, root) {
		t.Errorf("relative repo resolved to %q, want %q", infoIn.WorktreeRoot, root)
	}
}
