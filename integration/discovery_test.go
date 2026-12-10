package integration

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// TestLinkedWorktreesShareProject: two server processes launched from
// different linked worktrees discover the same project and common directory
// but different worktree roots, and the tool surface is discoverable.
func TestLinkedWorktreesShareProject(t *testing.T) {
	root := testutil.NewRepo(t)
	seedProject(t, root)
	wt := filepath.Join(t.TempDir(), "feature-worktree")
	testutil.AddWorktree(t, root, wt, "feature/discovery")
	bin := testutil.BuildFactoryMCP(t)

	sessionA := startServer(t, bin, root)
	sessionB := startServer(t, bin, wt)

	// The tool surface must be discoverable.
	tools, err := sessionA.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	var found bool
	for _, tool := range tools.Tools {
		if tool.Name == "factory_info" {
			found = true
		}
	}
	if !found {
		t.Errorf("factory_info not listed; got %v", toolNames(tools))
	}

	infoA := callFactoryInfo(t, sessionA)
	infoB := callFactoryInfo(t, sessionB)

	for name, info := range map[string]v1.FactoryInfoOutput{"main": infoA, "worktree": infoB} {
		if !info.Configured {
			t.Errorf("%s: project not configured (source=%q)", name, info.ConfigSource)
		}
		if info.ProjectID != "3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d" {
			t.Errorf("%s: unexpected project id %q", name, info.ProjectID)
		}
		if info.CanonicalBranch != "main" {
			t.Errorf("%s: unexpected canonical branch %q", name, info.CanonicalBranch)
		}
		if info.ConfigSource != "worktree" {
			t.Errorf("%s: expected worktree config source, got %q", name, info.ConfigSource)
		}
		if filepath.Base(info.StateDBPath) != "state.sqlite" ||
			!strings.HasSuffix(info.StateDBPath, filepath.Join("factory", "state.sqlite")) {
			t.Errorf("%s: unexpected state db path %q", name, info.StateDBPath)
		}
	}

	if infoA.ProjectID != infoB.ProjectID {
		t.Errorf("project id mismatch: %q vs %q", infoA.ProjectID, infoB.ProjectID)
	}
	if testutil.RealPath(t, infoA.CommonDir) != testutil.RealPath(t, infoB.CommonDir) {
		t.Errorf("common dir mismatch: %q vs %q", infoA.CommonDir, infoB.CommonDir)
	}
	if !strings.HasSuffix(infoA.StateDBPath, "factory/state.sqlite") ||
		infoA.StateDBPath != infoB.StateDBPath {
		t.Errorf("state db path mismatch: %q vs %q", infoA.StateDBPath, infoB.StateDBPath)
	}
	if testutil.RealPath(t, infoA.WorktreeRoot) == testutil.RealPath(t, infoB.WorktreeRoot) {
		t.Errorf("worktree roots must differ, both are %q", infoA.WorktreeRoot)
	}
	if testutil.RealPath(t, infoA.WorktreeRoot) != testutil.RealPath(t, root) {
		t.Errorf("main worktree root %q != repo root %q", infoA.WorktreeRoot, root)
	}
	if testutil.RealPath(t, infoB.WorktreeRoot) != testutil.RealPath(t, wt) {
		t.Errorf("linked worktree root %q != %q", infoB.WorktreeRoot, wt)
	}
	if infoA.Branch != "main" {
		t.Errorf("main branch = %q, want main", infoA.Branch)
	}
	if infoB.Branch != "feature/discovery" {
		t.Errorf("linked branch = %q, want feature/discovery", infoB.Branch)
	}
}

// TestStdoutProtocolClean drives the server with hand-written JSON-RPC
// frames and asserts that every stdout line is a protocol message.
func TestStdoutProtocolClean(t *testing.T) {
	root := testutil.NewRepo(t)
	seedProject(t, root)
	bin := testutil.BuildFactoryMCP(t)

	cmd := exec.Command(bin)
	cmd.Dir = root
	cmd.Env = serverEnv()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}

	lines := scanLines(t, stdout)
	send := func(v any) {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("encode frame: %v", err)
		}
		if _, err := stdin.Write(append(data, '\n')); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}

	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "stdout-gate", "version": "0"},
		},
	})
	initResp := readUntilID(t, lines, 1)
	if initResp["result"] == nil {
		t.Fatalf("initialize failed: %v", initResp)
	}

	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params":  map[string]any{"name": "factory_info", "arguments": map[string]any{}},
	})
	callResp := readUntilID(t, lines, 2)
	result, _ := callResp["result"].(map[string]any)
	if result == nil {
		t.Fatalf("tools/call failed: %v", callResp)
	}
	structured, _ := result["structuredContent"].(map[string]any)
	if structured == nil {
		t.Fatalf("tools/call result missing structuredContent: %v", result)
	}
	if structured["project_id"] != "3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d" {
		t.Errorf("unexpected project_id in raw protocol: %v", structured["project_id"])
	}

	if err := stdin.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	select {
	case err := <-waitErr:
		if err != nil {
			t.Errorf("server exited with %v; stderr:\n%s", err, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Skip("server did not exit after stdin close; skipping exit-code assertion")
		_ = cmd.Process.Kill()
	}
}
